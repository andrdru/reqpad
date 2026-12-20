package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/andrdru/reqpad/app"
	"github.com/andrdru/reqpad/functions"
)

var fixedNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "__fn" || os.Args[1] == "__fn-list") {
		os.Exit(runFnCLI())
	}

	os.Exit(m.Run())
}

func runFnCLI() int {
	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Builtins()); err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 2
	}

	if os.Args[1] == "__fn-list" {
		data, err := json.Marshal(reg.List())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)

			return 2
		}

		fmt.Println(string(data))

		return 0
	}

	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: __fn NAME [args...]")

		return 2
	}

	stdin, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 2
	}

	out, err := reg.Invoke(context.Background(), os.Args[2], os.Args[3:], string(stdin))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	fmt.Print(out)

	return 0
}

type testServer struct {
	t            *testing.T
	app          *app.App
	srv          *httptest.Server
	scenariosDir string
	logsDir      string
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()

	dir := t.TempDir()
	scenariosDir := filepath.Join(dir, "scenarios")
	logsDir := filepath.Join(dir, "logs")

	if err := os.MkdirAll(scenariosDir, 0o755); err != nil {
		t.Fatalf("mkdir scenarios: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	opts := app.DefaultOptions()
	opts.ScenariosDir = scenariosDir
	opts.LogsDir = logsDir
	opts.Now = func() time.Time { return fixedNow }
	opts.ReqBin = exe

	a := app.New(opts)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)

	return &testServer{t: t, app: a, srv: srv, scenariosDir: scenariosDir, logsDir: logsDir}
}

func (ts *testServer) writeScenario(name, content string) {
	ts.t.Helper()

	if err := os.WriteFile(filepath.Join(ts.scenariosDir, name+".yaml"), []byte(content), 0o600); err != nil {
		ts.t.Fatalf("write scenario: %v", err)
	}
}

func (ts *testServer) do(method, path string, body any) (status int, respBody []byte) {
	ts.t.Helper()

	var reader io.Reader

	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			ts.t.Fatalf("marshal body: %v", err)
		}

		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(context.Background(), method, ts.srv.URL+path, reader)
	if err != nil {
		ts.t.Fatalf("new request: %v", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := ts.srv.Client().Do(req)
	if err != nil {
		ts.t.Fatalf("%s %s: %v", method, path, err)
	}

	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			ts.t.Errorf("close body: %v", cerr)
		}
	}()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		ts.t.Fatalf("read body: %v", err)
	}

	return resp.StatusCode, data
}

func (ts *testServer) doJSON(method, path string, body any, out any) int {
	ts.t.Helper()

	status, data := ts.do(method, path, body)
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			ts.t.Fatalf("unmarshal %s %s (%d): %v; body=%s", method, path, status, err, data)
		}
	}

	return status
}

type sseEvent struct {
	Event string
	Data  map[string]any
}

func (ts *testServer) openSSE(ctx context.Context, path string) (resp *http.Response, out <-chan sseEvent) {
	ts.t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.srv.URL+path, http.NoBody)
	if err != nil {
		ts.t.Fatalf("new sse request: %v", err)
	}

	resp, err = ts.srv.Client().Do(req)
	if err != nil {
		ts.t.Fatalf("sse GET %s: %v", path, err)
	}

	events := make(chan sseEvent, 128)
	out = events

	go func() {
		defer close(events)
		defer func() {
			if cerr := resp.Body.Close(); cerr != nil {
				ts.t.Errorf("close sse body: %v", cerr)
			}
		}()

		reader := bufio.NewReader(resp.Body)

		var eventName string

		for {
			line, readErr := reader.ReadString('\n')
			line = strings.TrimRight(line, "\r\n")

			switch {
			case strings.HasPrefix(line, "event: "):
				eventName = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				payload := strings.TrimPrefix(line, "data: ")

				var data map[string]any
				if err := json.Unmarshal([]byte(payload), &data); err != nil {
					continue
				}

				events <- sseEvent{Event: eventName, Data: data}
			}

			if readErr != nil {
				return
			}
		}
	}()

	return resp, out
}

func waitSSE(t *testing.T, events <-chan sseEvent, wantType string, timeout time.Duration) sseEvent {
	t.Helper()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("SSE closed while waiting for %q", wantType)
			}

			if ev.Event == wantType {
				return ev
			}
		case <-timer.C:
			t.Fatalf("timeout waiting for SSE event %q", wantType)
		}
	}
}

const basicScenario = `vars:
  A: 1
steps:
  s:
    script: |
      A = 2
      assert A == 2, "bad"
`

func TestStaticUI(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)

	status, body := ts.do(http.MethodGet, "/", nil)
	if status != http.StatusOK || !strings.Contains(string(body), "reqpad") {
		t.Fatalf("GET / = %d %q", status, body)
	}

	status, _ = ts.do(http.MethodGet, "/api/unknown", nil)
	if status != http.StatusNotFound {
		t.Fatalf("GET unknown = %d, want 404", status)
	}
}

func TestScenariosListGetSave(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("basic", basicScenario)
	ts.writeScenario("withgen", "vars:\n  GEN: RAND_UUID()\nsteps:\n  s:\n    script: |\n      break\n")
	ts.writeScenario("broken", "vars:\n  REQ_BIN: /bin/x\nsteps:\n  s:\n    script: |\n      break\n")
	ts.writeScenario("syntax", "vars:\n  A: [\n")

	var list struct {
		Scenarios []struct {
			Name   string   `json:"name"`
			Errors []string `json:"errors"`
		} `json:"scenarios"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios", nil, &list); status != http.StatusOK {
		t.Fatalf("list status = %d", status)
	}

	if len(list.Scenarios) != 4 {
		t.Fatalf("list = %+v", list.Scenarios)
	}

	byName := map[string][]string{}
	for _, item := range list.Scenarios {
		byName[item.Name] = item.Errors
	}

	if len(byName["basic"]) != 0 {
		t.Fatalf("basic errors = %v", byName["basic"])
	}

	if len(byName["withgen"]) != 0 {
		t.Fatalf("withgen errors = %v", byName["withgen"])
	}

	if len(byName["broken"]) == 0 {
		t.Fatalf("broken must have validation errors")
	}

	if len(byName["syntax"]) == 0 {
		t.Fatalf("syntax must have parse errors")
	}

	var detail struct {
		Name string `json:"name"`
		Vars []struct {
			Name      string `json:"name"`
			Value     string `json:"value"`
			Type      string `json:"type"`
			FormType  string `json:"form_type"`
			Generator bool   `json:"generator"`
		} `json:"vars"`
		Steps []struct {
			Name string `json:"name"`
		} `json:"steps"`
		Errors []string `json:"errors"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/withgen", nil, &detail); status != http.StatusOK {
		t.Fatalf("detail status = %d", status)
	}

	if len(detail.Vars) != 1 || !detail.Vars[0].Generator || len(detail.Vars[0].Value) != 36 {
		t.Fatalf("generator var = %+v", detail.Vars)
	}

	if detail.Vars[0].FormType != "text" || len(detail.Steps) != 1 {
		t.Fatalf("detail = %+v", detail)
	}

	if status, _ := ts.do(http.MethodGet, "/api/scenarios/missing", nil); status != http.StatusNotFound {
		t.Fatalf("missing detail = %d, want 404", status)
	}

	newScenario := "vars:\n  X: 1\nsteps:\n  s:\n    script: |\n      break\n"

	if status := ts.doJSON(http.MethodPost, "/api/scenarios", map[string]string{
		"name": "created",
		"yaml": newScenario,
	}, nil); status != http.StatusOK {
		t.Fatalf("save status = %d", status)
	}

	data, err := os.ReadFile(filepath.Join(ts.scenariosDir, "created.yaml"))
	if err != nil || string(data) != newScenario {
		t.Fatalf("saved file = %q err=%v", data, err)
	}

	if status := ts.doJSON(http.MethodPost, "/api/scenarios", map[string]string{
		"name": "../bad",
		"yaml": newScenario,
	}, nil); status != http.StatusBadRequest {
		t.Fatalf("bad name status = %d, want 400", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/scenarios", map[string]string{
		"name": "invalid",
		"yaml": "vars:\n  REQ_BIN: x\nsteps:\n  s:\n    script: |\n      break\n",
	}, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid save status = %d, want 400", status)
	}
}

func TestImportCurl(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)

	curl := `curl -X POST 'https://api.example.local/users' \
  -H 'Idempotency-Key: ' \
  -H 'Content-Type: application/json' \
  -d '{"company_id":12345,"username":"test"}'`

	var resp struct {
		Fields []struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"fields"`
		YAML string `json:"yaml"`
	}

	status := ts.doJSON(http.MethodPost, "/api/import/curl", map[string]any{"curl": curl}, &resp)
	if status != http.StatusOK {
		t.Fatalf("import status = %d", status)
	}

	if len(resp.Fields) == 0 {
		t.Fatalf("fields empty")
	}

	if !strings.Contains(resp.YAML, "API_URL") || !strings.Contains(resp.YAML, "IDEMPOTENCY_KEY: RAND_UUID()") {
		t.Fatalf("yaml = \n%s", resp.YAML)
	}

	var withRoles struct {
		Fields []struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"fields"`
		YAML string `json:"yaml"`
	}

	status = ts.doJSON(http.MethodPost, "/api/import/curl", map[string]any{
		"curl":  curl,
		"roles": map[string]string{"body:/username": "input"},
	}, &withRoles)
	if status != http.StatusOK {
		t.Fatalf("import roles status = %d", status)
	}

	if !strings.Contains(withRoles.YAML, "USERNAME:") {
		t.Fatalf("roles yaml = \n%s", withRoles.YAML)
	}

	found := false

	for _, f := range withRoles.Fields {
		if f.ID == "body:/username" {
			found = true

			if f.Role != "input" {
				t.Fatalf("role = %q, want input", f.Role)
			}
		}
	}

	if !found {
		t.Fatalf("username field missing")
	}

	if status = ts.doJSON(http.MethodPost, "/api/scenarios", map[string]string{
		"name": "imported",
		"yaml": resp.YAML,
	}, nil); status != http.StatusOK {
		t.Fatalf("save imported status = %d", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/import/curl", map[string]any{"curl": "wget x"}, nil); status != http.StatusBadRequest {
		t.Fatalf("bad curl status = %d, want 400", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/import/curl", map[string]any{
		"curl":  "curl https://x",
		"roles": map[string]string{"base_url": "bogus"},
	}, nil); status != http.StatusBadRequest {
		t.Fatalf("bad role status = %d, want 400", status)
	}
}

func TestRunEventsLogsPersist(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("basic", basicScenario)

	var created struct {
		RunID string `json:"run_id"`
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "basic"}, &created); status != http.StatusOK {
		t.Fatalf("run create status = %d", status)
	}

	if created.RunID == "" {
		t.Fatalf("empty run id")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp, events := ts.openSSE(ctx, "/api/runs/"+created.RunID+"/events")
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Errorf("close sse body: %v", cerr)
		}
	}()

	var types []string

	for ev := range events {
		types = append(types, ev.Event)

		if ev.Event == "run_done" {
			if ev.Data["status"] != "success" {
				t.Fatalf("run_done = %+v", ev.Data)
			}

			break
		}
	}

	joined := strings.Join(types, ",")
	for _, want := range []string{"step_started", "var_set", "assert", "persisted", "step_done", "run_done"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("SSE events missing %q: %s", want, joined)
		}
	}

	loaded, err := os.ReadFile(filepath.Join(ts.scenariosDir, "basic.yaml"))
	if err != nil {
		t.Fatalf("read scenario: %v", err)
	}

	if !strings.Contains(string(loaded), "A: 2") {
		t.Fatalf("var not persisted:\n%s", loaded)
	}

	if _, err := os.Stat(filepath.Join(ts.logsDir, created.RunID+".log")); err != nil {
		t.Fatalf("log file missing: %v", err)
	}

	replayCtx, replayCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer replayCancel()

	replayResp, replayEvents := ts.openSSE(replayCtx, "/api/runs/"+created.RunID+"/events")
	defer func() {
		if cerr := replayResp.Body.Close(); cerr != nil {
			t.Errorf("close replay sse body: %v", cerr)
		}
	}()

	replayed := false

	for ev := range replayEvents {
		if ev.Event == "run_done" {
			replayed = true

			break
		}
	}

	if !replayed {
		t.Fatalf("log replay did not deliver run_done")
	}

	var logList struct {
		Logs []struct {
			File   string `json:"file"`
			Time   string `json:"time"`
			Status string `json:"status"`
		} `json:"logs"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/basic/logs", nil, &logList); status != http.StatusOK {
		t.Fatalf("logs list status = %d", status)
	}

	if len(logList.Logs) != 1 || logList.Logs[0].File != created.RunID+".log" || logList.Logs[0].Status != "success" {
		t.Fatalf("logs = %+v", logList.Logs)
	}

	if logList.Logs[0].Time == "" {
		t.Fatalf("log time empty")
	}

	status, content := ts.do(http.MethodGet, "/api/scenarios/basic/logs/"+created.RunID+".log", nil)
	if status != http.StatusOK {
		t.Fatalf("log get status = %d", status)
	}

	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) == 0 {
		t.Fatalf("empty log")
	}

	var last map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last["type"] != "run_done" {
		t.Fatalf("last log line = %q err=%v", lines[len(lines)-1], err)
	}
}

func TestRunCancelSSE(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("slow", "steps:\n  s:\n    script: |\n      sleep 30\n")

	var created struct {
		RunID string `json:"run_id"`
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "slow"}, &created); status != http.StatusOK {
		t.Fatalf("run create status = %d", status)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	resp, events := ts.openSSE(ctx, "/api/runs/"+created.RunID+"/events")
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Errorf("close sse body: %v", cerr)
		}
	}()

	waitSSE(t, events, "request", 5*time.Second)

	if status := ts.doJSON(http.MethodPost, "/api/runs/"+created.RunID+"/cancel", nil, nil); status != http.StatusOK {
		t.Fatalf("cancel status = %d", status)
	}

	var doneStatus string

	for ev := range events {
		if ev.Event == "run_done" {
			doneStatus, _ = ev.Data["status"].(string)

			break
		}
	}

	if doneStatus != "canceled" {
		t.Fatalf("run_done status = %q, want canceled", doneStatus)
	}

	var logList struct {
		Logs []struct {
			File   string `json:"file"`
			Status string `json:"status"`
		} `json:"logs"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/slow/logs", nil, &logList); status != http.StatusOK {
		t.Fatalf("logs list status = %d", status)
	}

	if len(logList.Logs) != 1 || logList.Logs[0].Status != "canceled" {
		t.Fatalf("logs = %+v", logList.Logs)
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs/"+created.RunID+"/cancel", nil, nil); status != http.StatusConflict {
		t.Fatalf("cancel finished status = %d, want 409", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs/unknown-id/cancel", nil, nil); status != http.StatusNotFound {
		t.Fatalf("cancel unknown status = %d, want 404", status)
	}
}

func TestRunCreateErrorsAndSSENotFound(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("broken", "steps:\n  s:\n    script: |\n      X = NOPE()\n")

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "missing"}, nil); status != http.StatusNotFound {
		t.Fatalf("missing scenario status = %d, want 404", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "broken"}, nil); status != http.StatusBadRequest {
		t.Fatalf("invalid scenario status = %d, want 400", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "../x"}, nil); status != http.StatusBadRequest {
		t.Fatalf("bad name status = %d, want 400", status)
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "broken"}, nil); status != http.StatusBadRequest {
		t.Fatalf("repeat invalid status = %d, want 400", status)
	}

	if status, _ := ts.do(http.MethodGet, "/api/runs/unknown-id/events", nil); status != http.StatusNotFound {
		t.Fatalf("unknown events status = %d, want 404", status)
	}
}

func TestLogsTraversalAndValidation(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("basic", basicScenario)

	if err := os.MkdirAll(ts.logsDir, 0o700); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}

	if err := os.WriteFile(filepath.Join(ts.logsDir, "basic_20261220-120000.log"), []byte(`{"type":"run_done","status":"success"}`), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}

	if err := os.WriteFile(filepath.Join(ts.dir(), "secret.log"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	paths := []string{
		"/api/scenarios/missing/logs",
		"/api/scenarios/basic/logs/missing.log",
		"/api/scenarios/basic/logs/other_20261220-120000.log",
		"/api/scenarios/basic/logs/..%2Fsecret.log",
		"/api/scenarios/basic/logs/..%5Csecret.log",
		"/api/scenarios/basic/logs/basic_..%2Fsecret.log",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			status, body := ts.do(http.MethodGet, path, nil)
			if status != http.StatusNotFound && status != http.StatusMovedPermanently && status != http.StatusBadRequest {
				t.Fatalf("GET %s = %d %s, want rejected", path, status, body)
			}

			if strings.Contains(string(body), "secret") && !strings.Contains(string(body), "log not found") {
				t.Fatalf("secret leaked: %s", body)
			}
		})
	}

	if status, _ := ts.do(http.MethodGet, "/api/scenarios/basic/logs", nil); status != http.StatusOK {
		t.Fatalf("valid logs list status = %d", status)
	}

	if status, content := ts.do(http.MethodGet, "/api/scenarios/basic/logs/basic_20261220-120000.log", nil); status != http.StatusOK ||
		!strings.Contains(string(content), "run_done") {
		t.Fatalf("valid log get = %d %q", status, content)
	}
}

func (ts *testServer) dir() string {
	return filepath.Dir(ts.scenariosDir)
}

func TestRequestGuard(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)

	send := func(method, path string, body []byte, mutate func(r *http.Request)) int {
		t.Helper()

		req, err := http.NewRequestWithContext(context.Background(), method, ts.srv.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}

		mutate(req)

		resp, err := ts.srv.Client().Do(req)
		if err != nil {
			t.Fatalf("do request: %v", err)
		}

		if cerr := resp.Body.Close(); cerr != nil {
			t.Fatalf("close body: %v", cerr)
		}

		return resp.StatusCode
	}

	payload := []byte(`{"curl":"curl https://x"}`)

	tests := []struct {
		name   string
		method string
		path   string
		body   []byte
		mutate func(*http.Request)
		want   int
	}{
		{
			name:   "cross origin POST",
			method: http.MethodPost,
			path:   "/api/import/curl",
			body:   payload,
			mutate: func(r *http.Request) {
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", "http://evil.example")
			},
			want: http.StatusForbidden,
		},
		{
			name:   "cross fetch site",
			method: http.MethodGet,
			path:   "/api/scenarios",
			body:   nil,
			mutate: func(r *http.Request) {
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			},
			want: http.StatusForbidden,
		},
		{
			name:   "foreign host",
			method: http.MethodGet,
			path:   "/api/scenarios",
			body:   nil,
			mutate: func(r *http.Request) {
				r.Host = "evil.example"
			},
			want: http.StatusForbidden,
		},
		{
			name:   "plain text content type",
			method: http.MethodPost,
			path:   "/api/import/curl",
			body:   payload,
			mutate: func(r *http.Request) {
				r.Header.Set("Content-Type", "text/plain")
			},
			want: http.StatusUnsupportedMediaType,
		},
		{
			name:   "other loopback port forbidden",
			method: http.MethodPost,
			path:   "/api/import/curl",
			body:   payload,
			mutate: func(r *http.Request) {
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", "http://127.0.0.1:3000")
			},
			want: http.StatusForbidden,
		},
		{
			name:   "same origin allowed",
			method: http.MethodPost,
			path:   "/api/import/curl",
			body:   payload,
			mutate: func(r *http.Request) {
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", ts.srv.URL)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			},
			want: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := send(tt.method, tt.path, tt.body, tt.mutate); got != tt.want {
				t.Fatalf("status = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRunInvalidYAMLSyntax(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("syntax", "vars:\n  A: [\n")

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "syntax"}, nil); status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", status)
	}
}

func TestLogPrefixIsolation(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("a", basicScenario)
	ts.writeScenario("a_b", basicScenario)

	if err := os.MkdirAll(ts.logsDir, 0o700); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}

	logName := "a_b_20261220-120000.log"
	if err := os.WriteFile(filepath.Join(ts.logsDir, logName), []byte(`{"type":"run_done","status":"success"}`), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}

	var listA struct {
		Logs []struct {
			File string `json:"file"`
		} `json:"logs"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/a/logs", nil, &listA); status != http.StatusOK || len(listA.Logs) != 0 {
		t.Fatalf("a logs = %d %+v, want empty", status, listA.Logs)
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/a_b/logs", nil, &listA); status != http.StatusOK || len(listA.Logs) != 1 {
		t.Fatalf("a_b logs = %d %+v, want one", status, listA.Logs)
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/a/logs/"+logName, nil, nil); status != http.StatusNotFound {
		t.Fatalf("a get foreign log = %d, want 404", status)
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/a_b/logs/"+logName, nil, nil); status != http.StatusOK {
		t.Fatalf("a_b get log = %d, want 200", status)
	}
}

func TestE2EFlow(t *testing.T) {
	t.Parallel()

	var (
		gotHeader string
		gotBody   string
	)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotHeader = r.Header.Get("Idempotency-Key")
		gotBody = string(body)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id":"42"}`)
	}))
	defer target.Close()

	ts := newTestServer(t)

	curlCmd := fmt.Sprintf(
		"curl -X POST '%s/users' -H 'Idempotency-Key: ' -H 'Content-Type: application/json' "+
			"-d '{\"company_id\":12345,\"username\":\"test\"}'",
		target.URL,
	)

	var imported struct {
		YAML string `json:"yaml"`
	}

	if status := ts.doJSON(http.MethodPost, "/api/import/curl", map[string]any{"curl": curlCmd}, &imported); status != http.StatusOK {
		t.Fatalf("import status = %d", status)
	}

	yamlText := strings.Replace(imported.YAML, "vars:\n", "vars:\n  USER_ID: 0\n", 1)
	yamlText = strings.TrimRight(yamlText, "\n") +
		"\n      USER_ID = JQ(\".id\")\n      assert USER_ID == \"42\", \"bad id\"\n"

	if status := ts.doJSON(http.MethodPost, "/api/scenarios", map[string]string{
		"name": "e2e",
		"yaml": yamlText,
	}, nil); status != http.StatusOK {
		t.Fatalf("save status = %d", status)
	}

	var detail struct {
		Vars []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"vars"`
		Errors []string `json:"errors"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/e2e", nil, &detail); status != http.StatusOK || len(detail.Errors) != 0 {
		t.Fatalf("detail status = %d errors=%v", status, detail.Errors)
	}

	var created struct {
		RunID string `json:"run_id"`
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "e2e"}, &created); status != http.StatusOK {
		t.Fatalf("run create status = %d", status)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	resp, events := ts.openSSE(ctx, "/api/runs/"+created.RunID+"/events")
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Errorf("close sse body: %v", cerr)
		}
	}()

	var runStatus string

	for ev := range events {
		if ev.Event == "run_done" {
			runStatus, _ = ev.Data["status"].(string)

			break
		}
	}

	if runStatus != "success" {
		t.Fatalf("run_done status = %q", runStatus)
	}

	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(gotHeader) {
		t.Fatalf("Idempotency-Key = %q, want UUID v4", gotHeader)
	}

	if !strings.Contains(gotBody, `"company_id": 12345`) || !strings.Contains(gotBody, `"username": "test"`) {
		t.Fatalf("request body = %q", gotBody)
	}

	loaded, err := os.ReadFile(filepath.Join(ts.scenariosDir, "e2e.yaml"))
	if err != nil {
		t.Fatalf("read saved scenario: %v", err)
	}

	if !strings.Contains(string(loaded), "USER_ID: 42") {
		t.Fatalf("USER_ID not persisted:\n%s", loaded)
	}

	var logList struct {
		Logs []struct {
			File   string `json:"file"`
			Status string `json:"status"`
		} `json:"logs"`
	}

	if status := ts.doJSON(http.MethodGet, "/api/scenarios/e2e/logs", nil, &logList); status != http.StatusOK {
		t.Fatalf("logs list status = %d", status)
	}

	if len(logList.Logs) != 1 || logList.Logs[0].Status != "success" {
		t.Fatalf("logs = %+v", logList.Logs)
	}

	status, logContent := ts.do(http.MethodGet, "/api/scenarios/e2e/logs/"+logList.Logs[0].File, nil)
	if status != http.StatusOK || !strings.Contains(string(logContent), `\"id\":\"42\"`) {
		t.Fatalf("log = %d %s", status, logContent)
	}
}

func TestRunEventsLastEventID(t *testing.T) {
	t.Parallel()

	ts := newTestServer(t)
	ts.writeScenario("lsid", basicScenario)

	var created struct {
		RunID string `json:"run_id"`
	}

	if status := ts.doJSON(http.MethodPost, "/api/runs", map[string]any{"scenario": "lsid"}, &created); status != http.StatusOK {
		t.Fatalf("run create status = %d", status)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	firstResp, events := ts.openSSE(ctx, "/api/runs/"+created.RunID+"/events")

	for ev := range events {
		if ev.Event == "run_done" {
			break
		}
	}

	if cerr := firstResp.Body.Close(); cerr != nil {
		t.Errorf("close first sse body: %v", cerr)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		ts.srv.URL+"/api/runs/"+created.RunID+"/events", http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Last-Event-ID", "1")

	resp, err := ts.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}

	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Errorf("close body: %v", cerr)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	text := string(body)
	if strings.Contains(text, "id: 0\n") || strings.Contains(text, "id: 1\n") || !strings.Contains(text, "event: run_done") {
		t.Fatalf("unexpected replay with Last-Event-ID=1:\n%s", text)
	}
}
