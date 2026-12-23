package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/engine"
	"github.com/andrdru/reqpad/internal/scenario"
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

func newTestRunner(t *testing.T) (runner *engine.Runner, logsDir string) {
	t.Helper()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Builtins()); err != nil {
		t.Fatalf("register builtins: %v", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	logsDir = filepath.Join(t.TempDir(), "logs")
	runner = engine.NewRunner(reg, engine.Options{
		ReqBin:  exe,
		LogsDir: logsDir,
		Now:     func() time.Time { return fixedNow },
	})

	return runner, logsDir
}

func writeScenario(t *testing.T, dir, name, content string) string {
	t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	path := filepath.Join(dir, name+".yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write scenario: %v", err)
	}

	return path
}

func loadScenario(t *testing.T, path string) *scenario.Scenario {
	t.Helper()

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("scenario.Load: %v", err)
	}

	return sc
}

func readLogEvents(t *testing.T, path string) []engine.Event {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}

	events, err := engine.ParseLog(strings.NewReader(string(data)))
	if err != nil {
		t.Fatalf("parse log: %v\n%s", err, data)
	}

	return events
}

func eventTypes(events []engine.Event) []string {
	types := make([]string, 0, len(events))
	for _, ev := range events {
		types = append(types, ev.Type())
	}

	return types
}

func containsType(events []engine.Event, want string) bool {
	for _, ev := range events {
		if ev.Type() == want {
			return true
		}
	}

	return false
}

func TestRunCommandStderrLogging(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		script      string
		wantOut     string
		wantStderr  string
		wantExit    string
		wantFailed  bool
		wantStepErr string
	}{
		{
			name:       "stderr success",
			script:     "printf 'out'; printf 'warn' >&2",
			wantOut:    "out",
			wantStderr: "warn",
			wantExit:   "0",
		},
		{
			name:        "stderr failure",
			script:      "printf 'partial'; printf 'boom' >&2; exit 7",
			wantOut:     "partial",
			wantStderr:  "boom",
			wantExit:    "7",
			wantFailed:  true,
			wantStepErr: "command failed (exit 7)",
		},
		{
			name:       "stderr redacted",
			script:     "printf 'Authorization: Bearer secret-token' >&2",
			wantOut:    "",
			wantStderr: "Authorization: ***",
			wantExit:   "0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := writeScenario(t, filepath.Join(dir, "scenarios"), "stderr", fmt.Sprintf(
				"steps:\n  s:\n    script: |\n      %s\n", tt.script,
			))

			runner, _ := newTestRunner(t)

			var events []engine.Event

			res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
				events = append(events, ev)
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}

			if tt.wantFailed && res.Status != engine.StatusFailed {
				t.Fatalf("status = %q, want failed", res.Status)
			}

			if !tt.wantFailed && res.Status != engine.StatusSuccess {
				t.Fatalf("status = %q, error = %q", res.Status, res.Error)
			}

			resp := findResponseEvent(t, events, "command")
			if fmt.Sprint(resp["exit"]) != tt.wantExit || eventText(resp["out"]) != tt.wantOut ||
				eventText(resp["stderr"]) != tt.wantStderr {
				t.Fatalf("response = %+v", resp)
			}

			if tt.wantFailed && !strings.Contains(res.Error, tt.wantStepErr) {
				t.Fatalf("run error = %q, want %q", res.Error, tt.wantStepErr)
			}
		})
	}
}

func TestRunCurlResponseLogging(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"userId":1,"ok":true}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "curlresp", fmt.Sprintf(
		"vars:\n  API_URL: %s\nsteps:\n  s:\n    script: |\n"+
			"      curl -X POST ${API_URL}/ok -H 'X-Test: req' -d '{\"a\": 1}'\n",
		srv.URL,
	))

	runner, _ := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	reqEv := findEvent(t, events, "request")
	if reqEv["method"] != "POST" || reqEv["url"] != srv.URL+"/ok" {
		t.Fatalf("request = %+v", reqEv)
	}

	if !strings.Contains(eventText(reqEv["headers"]), "X-Test: req") ||
		eventText(reqEv["body"]) != `{"a":1}` {
		t.Fatalf("request headers/body = %+v", reqEv)
	}

	resp := findResponseEvent(t, events, "curl")
	if fmt.Sprint(resp["status"]) != "201" || fmt.Sprint(resp["exit"]) != "0" ||
		eventText(resp["body"]) != `{"userId":1,"ok":true}` {
		t.Fatalf("response = %+v", resp)
	}

	headers := eventText(resp["headers"])
	if !strings.Contains(headers, "X-Test: yes") || eventText(resp["stderr"]) != "" {
		t.Fatalf("headers = %q stderr = %v", headers, resp["stderr"])
	}

	logText, readErr := os.ReadFile(res.LogPath)
	if readErr != nil {
		t.Fatalf("read log: %v", readErr)
	}

	if !strings.Contains(string(logText), "command: |") || !strings.Contains(string(logText), `"userId": 1`) {
		t.Fatalf("log must contain YAML text request/response:\n%s", logText)
	}

	if strings.Contains(string(logText), `\"`) {
		t.Fatalf("log must not contain escaped quotes:\n%s", logText)
	}

	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := closed.URL
	closed.Close()

	dir2 := t.TempDir()
	path2 := writeScenario(t, filepath.Join(dir2, "scenarios"), "curlfail", fmt.Sprintf(
		"steps:\n  s:\n    script: |\n      curl %s\n", deadURL,
	))

	runner2, _ := newTestRunner(t)

	var events2 []engine.Event

	res2, err := runner2.Run(context.Background(), loadScenario(t, path2), nil, func(ev engine.Event) {
		events2 = append(events2, ev)
	})
	if err != nil {
		t.Fatalf("Run failed curl: %v", err)
	}

	if res2.Status != engine.StatusFailed {
		t.Fatalf("status = %q, want failed", res2.Status)
	}

	resp2 := findResponseEvent(t, events2, "curl")
	if fmt.Sprint(resp2["exit"]) == "0" {
		t.Fatalf("response exit = %v, want nonzero", resp2["exit"])
	}

	stderr := eventText(resp2["stderr"])
	if stderr == "" {
		t.Fatalf("response stderr is empty: %+v", resp2)
	}
}

func findResponseEvent(t *testing.T, events []engine.Event, kind string) engine.Event {
	t.Helper()

	for _, ev := range events {
		if ev.Type() == "response" && ev["kind"] == kind {
			return ev
		}
	}

	t.Fatalf("response event %q not found in %v", kind, eventTypes(events))

	return nil
}

func findEvent(t *testing.T, events []engine.Event, typ string) engine.Event {
	t.Helper()

	for _, ev := range events {
		if ev.Type() == typ {
			return ev
		}
	}

	t.Fatalf("event %q not found in %v", typ, eventTypes(events))

	return nil
}

func eventText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.RawMessage:
		return string(v)
	case []string:
		return strings.Join(v, "\n")
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func TestRunChainPersistAndSecondRun(t *testing.T) {
	t.Parallel()

	var (
		mu     sync.Mutex
		reqs   []string
		bodies []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		mu.Lock()
		reqs = append(reqs, r.URL.Path)
		bodies = append(bodies, string(body))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/users":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"42"}`)
		case "/orders":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":77}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
  COMPANY_ID: 12345
  USER_ID: 0
  ORDER_ID: 0
  X_CLIENT: reqpad

steps:
  create_user:
    vars:
      IDEMPODENCY: RAND_UUID()
    script: |
      if USER_ID != 0 { break }
      curl -X POST ${API_URL}/users \
        -H "Content-Type: application/json" \
        -H "X-Client: ${X_CLIENT}" \
        -H "Idempotency-Key: ${IDEMPODENCY}" \
        -d '{"company_id": ${COMPANY_ID}, "username": "test"}'
      assert "user not created": STATUS == 201
      USER_ID = JQ(".id")
  create_order:
    vars:
      ORDER_IDEM: RAND_UUID()
    script: |
      curl -X POST ${API_URL}/orders \
        -H "Content-Type: application/json" \
        -H "Idempotency-Key: ${ORDER_IDEM}" \
        -d '{"user_id": ${USER_ID}, "company_id": ${COMPANY_ID}}'
      assert "order not created": STATUS == 201
      ORDER_ID = JQ(".id")
      assert "bad order": ORDER_ID == 77
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "chain", text)

	runner, logsDir := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	for _, want := range []string{"step_started", "request", "response", "var_set", "assert", "persisted", "step_done", "run_done"} {
		if !containsType(events, want) {
			t.Fatalf("missing event %q in %v", want, eventTypes(events))
		}
	}

	if !strings.HasPrefix(res.LogPath, logsDir) {
		t.Fatalf("log path = %q, want under %q", res.LogPath, logsDir)
	}

	if filepath.Base(res.LogPath) != "chain_20261220-120000.log" {
		t.Fatalf("log name = %q", filepath.Base(res.LogPath))
	}

	logEvents := readLogEvents(t, res.LogPath)
	if len(logEvents) == 0 || logEvents[len(logEvents)-1]["type"] != "run_done" {
		t.Fatalf("log events = %v", logEvents)
	}

	t.Logf("events types=%v log=%s", eventTypes(events), res.LogPath)

	if data, rerr := os.ReadFile(res.LogPath); rerr == nil {
		t.Logf("log:\n%s", string(data))
	}

	loaded := loadScenario(t, path)
	if v, _ := loaded.Var("USER_ID"); v.Literal != "42" {
		t.Fatalf("USER_ID = %q, want 42", v.Literal)
	}

	if v, _ := loaded.Var("ORDER_ID"); v.Literal != "77" {
		t.Fatalf("ORDER_ID = %q, want 77", v.Literal)
	}

	if len(bodies) != 2 || !strings.Contains(bodies[1], `"user_id": 42`) {
		t.Fatalf("bodies = %v", bodies)
	}

	mu.Lock()
	beforeReqs := len(reqs)
	mu.Unlock()

	var events2 []engine.Event

	res2, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events2 = append(events2, ev)
	})
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}

	if res2.Status != engine.StatusSuccess {
		t.Fatalf("second status = %q, error = %q", res2.Status, res2.Error)
	}

	mu.Lock()
	afterReqs := reqs[beforeReqs:]
	mu.Unlock()

	if len(afterReqs) != 1 || afterReqs[0] != "/orders" {
		t.Fatalf("second run requests = %v, want only /orders", afterReqs)
	}

	stopped := false

	for _, ev := range events2 {
		if ev.Type() == "step_done" && ev.Step() == "create_user" && ev.Status() == "stopped" {
			stopped = true
		}
	}

	if !stopped {
		t.Fatalf("expected stopped step in second run: %v", eventTypes(events2))
	}
}

func TestRunNamedAssertEvents(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scenariosDir := filepath.Join(dir, "scenarios")

	okText := `steps:
  s:
    script: |
      assert "HTTP 200": 1 == 1
      assert "id поста": 1 == 1
`
	okPath := writeScenario(t, scenariosDir, "namedok", okText)
	runner, _ := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, okPath), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil || res.Status != engine.StatusSuccess {
		t.Fatalf("success run = %+v, err=%v", res, err)
	}

	assertEvents := make([]engine.Event, 0, 2)
	for _, ev := range events {
		if ev.Type() == "assert" {
			assertEvents = append(assertEvents, ev)
		}
	}

	if len(assertEvents) != 2 {
		t.Fatalf("assert events = %v", assertEvents)
	}

	if assertEvents[0]["name"] != "HTTP 200" || assertEvents[0]["passed"] != true {
		t.Fatalf("first assert event = %v", assertEvents[0])
	}

	if assertEvents[1]["name"] != "id поста" || assertEvents[1]["passed"] != true {
		t.Fatalf("second assert event = %v", assertEvents[1])
	}

	failText := `steps:
  s:
    script: |
      assert "имя проверки": 1 == 2
`
	failPath := writeScenario(t, scenariosDir, "namedfail", failText)

	events = nil

	res, err = runner.Run(context.Background(), loadScenario(t, failPath), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run fail: %v", err)
	}

	if res.Status != engine.StatusFailed || !strings.Contains(res.Error, `assertion "имя проверки" failed`) {
		t.Fatalf("fail result = %+v", res)
	}

	found := false

	for _, ev := range events {
		if ev.Type() != "assert" {
			continue
		}

		found = true

		if ev["name"] != "имя проверки" || ev["passed"] != false {
			t.Fatalf("fail assert event = %v", ev)
		}
	}

	if !found {
		t.Fatalf("no assert event in %v", eventTypes(events))
	}
}

func TestRunAssertFailureNoPersist(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"boom"}`)
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
  USER_ID: 0

steps:
  s:
    script: |
      curl -X POST ${API_URL}/fail
      USER_ID = 99
      assert "expected created": STATUS == 201
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "assertfail", text)

	runner, _ := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusFailed || !strings.Contains(res.Error, "expected created") {
		t.Fatalf("result = %+v", res)
	}

	if containsType(events, "persisted") {
		t.Fatalf("failed run must not persist: %v", eventTypes(events))
	}

	if v, _ := loadScenario(t, path).Var("USER_ID"); v.Literal != "0" {
		t.Fatalf("USER_ID changed: %q", v.Literal)
	}

	if res.LogPath == "" {
		t.Fatalf("failed run must create log")
	}

	logEvents := readLogEvents(t, res.LogPath)
	if logEvents[len(logEvents)-1]["status"] != "failed" {
		t.Fatalf("last log event = %v", logEvents[len(logEvents)-1])
	}
}

func TestRunCommandFailure(t *testing.T) {
	t.Parallel()

	text := `vars:
  A: 1
steps:
  s:
    script: |
      false
      A = 2
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "cmdfail", text)

	runner, _ := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusFailed || !strings.Contains(res.Error, "command failed") {
		t.Fatalf("result = %+v", res)
	}

	if containsType(events, "persisted") {
		t.Fatalf("command failure must not persist")
	}

	if v, _ := loadScenario(t, path).Var("A"); v.Literal != "1" {
		t.Fatalf("A = %q, want 1", v.Literal)
	}
}

func TestRunCancelKillsProcess(t *testing.T) {
	t.Parallel()

	text := `steps:
  s:
    script: |
      sleep 30
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "cancel", text)

	runner, _ := newTestRunner(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	closeOnce := sync.Once{}

	done := make(chan struct {
		res engine.Result
		err error
	}, 1)

	go func() {
		res, err := runner.Run(ctx, loadScenario(t, path), nil, func(ev engine.Event) {
			if ev.Type() == "request" {
				closeOnce.Do(func() { close(started) })
			}
		})
		done <- struct {
			res engine.Result
			err error
		}{res: res, err: err}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("run did not start")
	}

	start := time.Now()
	cancel()

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Run: %v", out.err)
		}

		if out.res.Status != engine.StatusCanceled {
			t.Fatalf("status = %q, want canceled", out.res.Status)
		}

		if time.Since(start) > 3*time.Second {
			t.Fatalf("cancel took too long: %v", time.Since(start))
		}

		logEvents := readLogEvents(t, out.res.LogPath)
		last := logEvents[len(logEvents)-1]

		if last["type"] != "run_done" || last["status"] != "canceled" {
			t.Fatalf("last log event = %v", last)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("run did not stop after cancel")
	}
}

func TestRunLogCollisionSuffix(t *testing.T) {
	t.Parallel()

	text := "steps:\n  s:\n    script: |\n      break\n"
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "dup", text)

	runner, _ := newTestRunner(t)

	res1, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run1: %v", err)
	}

	res2, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run2: %v", err)
	}

	if filepath.Base(res1.LogPath) != "dup_20261220-120000.log" {
		t.Fatalf("log1 = %q", filepath.Base(res1.LogPath))
	}

	if filepath.Base(res2.LogPath) != "dup_20261220-120000-2.log" {
		t.Fatalf("log2 = %q", filepath.Base(res2.LogPath))
	}
}

func TestRunGeneratorCacheAndHeaders(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		headers []http.Header
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		mu.Unlock()

		w.Header().Set("X-Custom", "hello")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s

steps:
  s:
    vars:
      IDEM: RAND_UUID()
    script: |
      curl ${API_URL}/a -H "Idempotency-Key: ${IDEM}" -H "X-A: ${RAND_UUID()}" -H "X-B: ${RAND_UUID()}"
      assert "header missing": HEADER("x-custom") == "hello"
      assert "missing header must be empty": HEADER("X-Missing") == ""
      curl ${API_URL}/b -H "Idempotency-Key: ${IDEM}" -H "X-A: ${RAND_UUID()}"
      assert "bad status": STATUS == 201
      assert "bad body": OUT == "{\"ok\":true}"
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "cache", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(headers) != 2 {
		t.Fatalf("requests = %d, want 2", len(headers))
	}

	idem0 := headers[0].Get("Idempotency-Key")
	idem1 := headers[1].Get("Idempotency-Key")

	if idem0 == "" || idem0 != idem1 {
		t.Fatalf("step var cache broken: %q vs %q", idem0, idem1)
	}

	if headers[0].Get("X-A") == headers[0].Get("X-B") {
		t.Fatalf("different inline call sites must differ: %q", headers[0].Get("X-A"))
	}

	if headers[0].Get("X-A") == headers[1].Get("X-A") {
		t.Fatalf("different inline call sites across commands must differ: %q", headers[0].Get("X-A"))
	}
}

func TestRunCommandsConditionsAndLogic(t *testing.T) {
	t.Parallel()

	text := `vars:
  A: 10
  B: "hello"
  FLAG: true

steps:
  s:
    vars:
      LOCAL: init
    script: |
      printf 'abc'
      assert "out mismatch": OUT == "abc"
      assert "exit mismatch": EXIT == 0
      assert "numeric compare failed": A > 9
      assert "numeric eq failed": A == 10
      assert "contains failed": B contains "ell"
      assert "matches failed": B matches "^h.*o$"
      assert "exists failed": exists A && ! A == 9
      assert "bool string compare": FLAG == "true"
      false || true
      assert "neutralized command failed": EXIT == 0
      if A != 10 { fail "should not happen" } else { LOCAL = "changed" }
      assert "else branch failed": LOCAL == "changed"
      B = "persisted"
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "logic", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	stored := loadScenario(t, path)

	if step, ok := stored.Step("s"); ok {
		if v, ok := step.Var("LOCAL"); ok && v.Literal == "changed" {
			t.Fatalf("step var must not be persisted: %+v", v)
		}
	}

	if v, _ := stored.Var("B"); v.Literal != "persisted" {
		t.Fatalf("B = %q, want persisted", v.Literal)
	}
}

func TestRunFailStatement(t *testing.T) {
	t.Parallel()

	text := "steps:\n  s:\n    script: |\n      fail \"boom\"\n"
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "fail", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusFailed || res.Error != "boom" {
		t.Fatalf("result = %+v", res)
	}
}

func TestRunEntrypoint(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scenarioDir := filepath.Join(dir, "scenarios")

	if err := os.MkdirAll(scenarioDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	entry := `#!/usr/bin/env bash
if [[ "$1" == "__fn-list" ]]; then
  echo '{"MY_UPPER":{"min":1,"max":1}}'
  exit 0
fi
if [[ "$1" == "__fn" ]]; then
  shift
  name="$1"
  shift
  if [[ "$name" == "MY_UPPER" ]]; then
    printf '%s' "$1" | tr 'a-z' 'A-Z'
    exit 0
  fi
  echo "unknown function: $name" >&2
  exit 1
fi
exit 1
`
	entryPath := filepath.Join(scenarioDir, "custom.sh")
	if err := os.WriteFile(entryPath, []byte(entry), 0o600); err != nil {
		t.Fatalf("write entry: %v", err)
	}

	if err := os.Chmod(entryPath, 0o700); err != nil {
		t.Fatalf("chmod entry: %v", err)
	}

	text := `entrypoint: ./custom.sh

vars:
  TOP: MY_UPPER("top")
  RESULT: ""
steps:
  s:
    script: |
      assert "top-level entrypoint generator failed": TOP == "TOP"
      RESULT = MY_UPPER("abc")
      assert "custom function failed": RESULT == "ABC"
`
	path := writeScenario(t, scenarioDir, "entry", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	stored := loadScenario(t, path)
	if v, _ := stored.Var("RESULT"); v.Literal != "ABC" {
		t.Fatalf("RESULT = %q, want ABC", v.Literal)
	}
}

func TestRunEntrypointRejectsBuiltinOverride(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scenarioDir := filepath.Join(dir, "scenarios")

	if err := os.MkdirAll(scenarioDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	entry := `#!/usr/bin/env bash
if [[ "$1" == "__fn-list" ]]; then
  echo '{"MY_UPPER":{"min":1,"max":1},"RAND_UUID":{"min":1,"max":1}}'
  exit 0
fi
exit 1
`
	entryPath := filepath.Join(scenarioDir, "custom.sh")
	if err := os.WriteFile(entryPath, []byte(entry), 0o600); err != nil {
		t.Fatalf("write entry: %v", err)
	}

	if err := os.Chmod(entryPath, 0o700); err != nil {
		t.Fatalf("chmod entry: %v", err)
	}

	text := `entrypoint: ./custom.sh

steps:
  s:
    script: |
      break
`
	path := writeScenario(t, scenarioDir, "entry", text)

	runner, _ := newTestRunner(t)

	if _, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil); !errors.Is(err, compiler.ErrEntrypoint) {
		t.Fatalf("err = %v, want ErrEntrypoint", err)
	}
}

func TestRunEntrypointMergesWithBuiltins(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scenarioDir := filepath.Join(dir, "scenarios")

	if err := os.MkdirAll(scenarioDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	entry := `#!/usr/bin/env bash
if [[ "$1" == "__fn-list" ]]; then
  echo '{"MY_UPPER":{"min":1,"max":1}}'
  exit 0
fi
if [[ "$1" == "__fn" ]]; then
  shift
  name="$1"
  shift
  if [[ "$name" == "MY_UPPER" ]]; then
    printf '%s' "$1" | tr 'a-z' 'A-Z'
    exit 0
  fi
  echo "unknown function: $name" >&2
  exit 1
fi
exit 1
`
	entryPath := filepath.Join(scenarioDir, "custom.sh")
	if err := os.WriteFile(entryPath, []byte(entry), 0o600); err != nil {
		t.Fatalf("write entry: %v", err)
	}

	if err := os.Chmod(entryPath, 0o700); err != nil {
		t.Fatalf("chmod entry: %v", err)
	}

	text := `entrypoint: ./custom.sh

vars:
  TOP: RAND_UUID()
  RESULT: ""
steps:
  s:
    script: |
      assert "top builtin uuid": TOP matches "^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"
      assert "custom": MY_UPPER("abc") == "ABC"
      RESULT = "ok"
`
	path := writeScenario(t, scenarioDir, "entry", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	stored := loadScenario(t, path)
	if v, _ := stored.Var("RESULT"); v.Literal != "ok" {
		t.Fatalf("RESULT = %q, want ok", v.Literal)
	}
}

func TestRunEntrypointErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		entry string
	}{
		{name: "missing", entry: "./nope.sh"},
		{name: "not executable", entry: "./noexec.sh"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			scenarioDir := filepath.Join(dir, "scenarios")
			_ = os.MkdirAll(scenarioDir, 0o755)

			if tt.name == "not executable" {
				if err := os.WriteFile(filepath.Join(scenarioDir, "noexec.sh"), []byte("#!/bin/sh\n"), 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}
			}

			text := "entrypoint: " + tt.entry + "\nsteps:\n  s:\n    script: |\n      break\n"
			path := writeScenario(t, scenarioDir, "badentry", text)

			runner, _ := newTestRunner(t)

			_, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
			if !errors.Is(err, compiler.ErrEntrypoint) {
				t.Fatalf("err = %v, want ErrEntrypoint", err)
			}
		})
	}
}

func TestRunShellSafety(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "pwned")
	evil := "$(touch " + marker + ") `touch " + marker + "` ; echo hi 'quote' \"dquote\" \\ $HOME"

	var (
		mu      sync.Mutex
		gotHdr  string
		gotBody string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		mu.Lock()
		gotHdr = r.Header.Get("X-Evil")
		gotBody = string(body)
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
  EVIL: "default"

steps:
  s:
    script: |
      curl -d '{"v": "${EVIL}"}' -H "X-Evil: ${EVIL}" ${API_URL}/echo
      assert "bad status": STATUS == 200
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "safety", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), map[string]string{"EVIL": evil}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("shell injection executed: marker created")
	}

	mu.Lock()
	defer mu.Unlock()

	if gotHdr != evil {
		t.Fatalf("header = %q, want %q", gotHdr, evil)
	}

	if !strings.Contains(gotBody, evil) {
		t.Fatalf("body = %q, want literal %q", gotBody, evil)
	}
}

func TestRunInitialGeneratorVar(t *testing.T) {
	t.Parallel()

	text := `vars:
  TOKEN: RAND_UUID()
steps:
  s:
    script: |
      assert "bad token": TOKEN matches "^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "genvar", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}
}

func TestRunVarsSaveSkippedOnConflict(t *testing.T) {
	t.Parallel()

	text := `vars:
  A: 0
steps:
  s:
    script: |
      A = 5
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "conflict", text)

	runner, _ := newTestRunner(t)
	sc := loadScenario(t, path)

	edited := strings.Replace(text, "A: 0", "A: 7", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatalf("edit scenario: %v", err)
	}

	var events []engine.Event

	res, err := runner.Run(context.Background(), sc, nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	if !res.VarsSaveSkipped || !containsType(events, "vars_save_skipped") {
		t.Fatalf("expected vars_save_skipped: %+v %v", res, eventTypes(events))
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(data) != edited {
		t.Fatalf("file must stay edited")
	}
}

func TestRunValidationError(t *testing.T) {
	t.Parallel()

	text := "steps:\n  s:\n    script: |\n      X = NOPE()\n"
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "invalid", text)

	runner, _ := newTestRunner(t)

	if _, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil); !errors.Is(err, engine.ErrInvalidScenario) {
		t.Fatalf("err = %v, want ErrInvalidScenario", err)
	}
}

func TestRunLogRedactionAndPermissions(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
steps:
  s:
    script: |
      curl ${API_URL}/auth -H "Authorization: Bearer secret-token" -H "Cookie: session=secret-cookie" -u user:secret-pass
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "redact", text)

	runner, logsDir := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	data, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}

	logText := string(data)

	for _, secret := range []string{"secret-token", "secret-cookie", "secret-pass"} {
		if strings.Contains(logText, secret) {
			t.Fatalf("log leaks %q: %s", secret, logText)
		}

		for _, ev := range events {
			if ev.Type() == "request" {
				cmd, _ := ev["command"].(string)
				if strings.Contains(cmd, secret) {
					t.Fatalf("event command leaks %q: %s", secret, cmd)
				}
			}
		}
	}

	if !strings.Contains(logText, "***") {
		t.Fatalf("expected redaction marker in log: %s", logText)
	}

	info, err := os.Stat(res.LogPath)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("log perm = %o, want 600", info.Mode().Perm())
	}

	dirInfo, err := os.Stat(logsDir)
	if err != nil {
		t.Fatalf("stat logs dir: %v", err)
	}

	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("logs dir perm = %o, want 700", dirInfo.Mode().Perm())
	}
}

func TestRunCancelCleansTempDir(t *testing.T) {
	base := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	t.Setenv("TMPDIR", base)

	text := "steps:\n  s:\n    script: |\n      sleep 30\n"
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "canceltmp", text)

	runner, _ := newTestRunner(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	var once sync.Once

	done := make(chan error, 1)

	go func() {
		_, err := runner.Run(ctx, loadScenario(t, path), nil, func(ev engine.Event) {
			if ev.Type() == "request" {
				once.Do(func() { close(started) })
			}
		})
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("run did not start")
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("cancel did not finish")
	}

	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("read tmp base: %v", err)
	}

	if len(entries) != 0 {
		t.Fatalf("temp dir not cleaned up: %d entries", len(entries))
	}
}

func TestRunShortCircuitConditions(t *testing.T) {
	t.Parallel()

	text := `vars:
  A: 1
  R: ""
steps:
  s:
    script: |
      if A == 1 || ENV("MISSING") == "x" { R = "or" }
      if A == 2 && JQ(".id") == "1" { R = "bad" }
      assert "short-circuit failed": R == "or"
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "shortcircuit", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}
}

func TestRunLeadingZeroNumerics(t *testing.T) {
	t.Parallel()

	text := `vars:
  X: "08"
  Y: "-010"
steps:
  s:
    script: |
      assert "eq failed": X == 8
      assert "ne failed": X != 9
      assert "lt failed": X < 9
      assert "gt failed": X > 7
      assert "negative failed": Y == -10
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "leadingzero", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}
}

func TestRunLargeOutBeforeFunction(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("x", 200*1024)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, big)
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
  X: ""
steps:
  s:
    script: |
      curl ${API_URL}/big
      X = RAND_UUID()
      assert "generator failed after big out": X matches "^[0-9a-f-]{36}$"
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "bigout", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}
}

func TestRunLeadingSubstitutionCommandDisplay(t *testing.T) {
	t.Parallel()

	text := `vars:
  CMD: printf
steps:
  s:
    script: |
      ${CMD} 'hello'
      assert "bad out": OUT == "hello"
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "leadsub", text)

	runner, _ := newTestRunner(t)

	var commands []string

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		if ev.Type() == "request" {
			cmd, _ := ev["command"].(string)
			commands = append(commands, cmd)
		}
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	if len(commands) != 1 || commands[0] != "printf 'hello'" {
		t.Fatalf("commands = %v", commands)
	}
}

func TestRunReservedRuntimeVarRejected(t *testing.T) {
	t.Parallel()

	text := "vars:\n  REQ_BIN: /bin/false\nsteps:\n  s:\n    script: |\n      break\n"
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "reserved", text)

	runner, _ := newTestRunner(t)

	if _, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil); !errors.Is(err, engine.ErrInvalidScenario) {
		t.Fatalf("err = %v, want ErrInvalidScenario", err)
	}
}

func TestRunUnchangedVarNotPersisted(t *testing.T) {
	t.Parallel()

	text := "vars:\n  A: 1\nsteps:\n  s:\n    script: |\n      A = 1\n"
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "unchanged", text)

	oldTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	before, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	runner, _ := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	if containsType(events, "persisted") {
		t.Fatalf("unchanged var must not be persisted: %v", eventTypes(events))
	}

	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after: %v", err)
	}

	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("file modified: %v -> %v", before.ModTime(), after.ModTime())
	}
}

func TestRunInlineSubstAtCommandPosition(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		gotID   string
		gotCopy string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		switch r.URL.Path {
		case "/first":
			w.Header().Set("X-Custom", "hello")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"id":"42"}`)
		case "/second":
			gotID = r.Header.Get("X-Id")
			gotCopy = r.Header.Get("X-Copy")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"ok":true}`)
		}
		mu.Unlock()
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
  USER_ID: 0
steps:
  s:
    script: |
      if USER_ID != 0 { break }
      curl ${API_URL}/first
      curl ${API_URL}/second -H "X-Id: ${JQ(".id")}" -H "X-Copy: ${HEADER("X-Custom")}"
      assert "bad status": STATUS == 200
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "inlinepos", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}

	mu.Lock()
	defer mu.Unlock()

	if gotID != "42" {
		t.Fatalf("X-Id = %q, want 42", gotID)
	}

	if gotCopy != "hello" {
		t.Fatalf("X-Copy = %q, want hello", gotCopy)
	}
}

func TestRunInlineSubstSkippedByBreak(t *testing.T) {
	t.Parallel()

	text := `vars:
  USER_ID: 1
steps:
  s:
    script: |
      if USER_ID != 0 { break }
      curl http://127.0.0.1:1/never -H "X: ${ENV("MISSING")}"
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "breaksubst", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}
}

func TestRunConditionEvalFailure(t *testing.T) {
	t.Parallel()

	text := `vars:
  PATTERN: "["
steps:
  s:
    script: |
      assert "bad": OUT matches PATTERN
`
	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "badregex", text)

	runner, _ := newTestRunner(t)

	var events []engine.Event

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, func(ev engine.Event) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusFailed || !strings.Contains(res.Error, "condition evaluation failed") {
		t.Fatalf("result = %+v", res)
	}

	stepFailed := false

	for _, ev := range events {
		if ev.Type() == "step_done" && ev.Status() == "failed" {
			stepFailed = true
		}
	}

	if !stepFailed {
		t.Fatalf("expected step_done failed: %v", eventTypes(events))
	}
}

func TestRunHeadersResetBetweenSteps(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Custom", "hello")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	text := fmt.Sprintf(`vars:
  API_URL: %s
steps:
  first:
    script: |
      curl ${API_URL}/a
  second:
    script: |
      assert "stale header": HEADER("X-Custom") == ""
`, srv.URL)

	dir := t.TempDir()
	path := writeScenario(t, filepath.Join(dir, "scenarios"), "resetheaders", text)

	runner, _ := newTestRunner(t)

	res, err := runner.Run(context.Background(), loadScenario(t, path), nil, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("status = %q, error = %q", res.Status, res.Error)
	}
}
