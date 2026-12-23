package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrdru/reqpad/app"
	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/engine"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

type failReader struct{}

func (failReader) Read([]byte) (int, error) {
	return 0, errors.New("stdin must not be read")
}

func testOptions() app.Options {
	opts := app.DefaultOptions()
	opts.Listen = "127.0.0.1:0"
	opts.Args = []string{}
	opts.Stdin = failReader{}
	opts.Stdout = new(bytes.Buffer)
	opts.Now = func() time.Time {
		return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	}
	opts.Rand = zeroReader{}
	opts.Getenv = func(name string) (string, bool) {
		if name == "REQPAD_TEST_ENV" {
			return "env-value", true
		}

		return "", false
	}

	return opts
}

func TestFuncsRegistration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		code    func(a *app.App) error
		wantErr error
	}{
		{
			name: "map success",
			code: func(a *app.App) error {
				return a.Funcs(functions.Map{"MY_FN": func() string { return "ok" }})
			},
		},
		{
			name: "single success",
			code: func(a *app.App) error {
				return a.Func("MY_FN", func() string { return "ok" })
			},
		},
		{
			name: "conflict with builtin",
			code: func(a *app.App) error {
				return a.Func("RAND_UUID", func() string { return "x" })
			},
			wantErr: functions.ErrDuplicateFunction,
		},
		{
			name: "conflict between custom",
			code: func(a *app.App) error {
				fn := func() string { return "x" }
				if err := a.Func("MY_FN", fn); err != nil {
					return err
				}

				return a.Func("MY_FN", fn)
			},
			wantErr: functions.ErrDuplicateFunction,
		},
		{
			name: "invalid signature",
			code: func(a *app.App) error {
				return a.Func("MY_FN", 42)
			},
			wantErr: functions.ErrInvalidSignature,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := app.New(testOptions())
			err := tt.code(a)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestFuncsRejectedAfterRun(t *testing.T) {
	t.Parallel()

	opts := testOptions()
	opts.Listen = "127.0.0.1:99999"
	opts.LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	a := app.New(opts)

	if err := a.Run(); err == nil {
		t.Fatalf("Run with invalid listen address must fail")
	}

	if err := a.Func("MY_FN", func() string { return "" }); !errors.Is(err, app.ErrAlreadyStarted) {
		t.Fatalf("Func err = %v, want ErrAlreadyStarted", err)
	}

	if err := a.Funcs(functions.Map{"MY_FN": func() string { return "" }}); !errors.Is(err, app.ErrAlreadyStarted) {
		t.Fatalf("Funcs err = %v, want ErrAlreadyStarted", err)
	}
}

func TestInvokeFn(t *testing.T) {
	t.Parallel()

	a := app.New(testOptions())

	tests := []struct {
		name    string
		fn      string
		args    []string
		stdin   string
		want    string
		wantErr error
	}{
		{name: "uuid v4", fn: "RAND_UUID", want: "00000000-0000-4000-8000-000000000000"},
		{name: "now default", fn: "NOW", want: "2026-12-20T12:00:00Z"},
		{name: "now custom", fn: "NOW", args: []string{"2006-01-02"}, want: "2026-12-20"},
		{name: "jq", fn: "JQ", args: []string{".id"}, stdin: `{"id":"7"}`, want: "7"},
		{name: "unknown", fn: "NOPE", wantErr: functions.ErrUnknownFunction},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := a.InvokeFn(context.Background(), tt.fn, tt.args, tt.stdin)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("InvokeFn: %v", err)
			}

			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFnListJSON(t *testing.T) {
	t.Parallel()

	a := app.New(testOptions())

	data, err := a.FnListJSON()
	if err != nil {
		t.Fatalf("FnListJSON: %v", err)
	}

	var got map[string]functions.Arity
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	want := map[string]functions.Arity{
		"RAND_UUID":   {Min: 0, Max: 0},
		"RAND_UUID7":  {Min: 0, Max: 0},
		"RAND_HEX":    {Min: 1, Max: 1},
		"RAND_STRING": {Min: 1, Max: 1},
		"RAND_INT":    {Min: 2, Max: 2},
		"NOW":         {Min: 0, Max: -1},
		"ENV":         {Min: 1, Max: 1},
		"JQ":          {Min: 1, Max: 1},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list = %v, want %v", got, want)
	}
}

func TestRunSubcommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args       []string
		stdin      string
		wantOut    string
		wantJSON   bool
		wantErr    error
		wantAnyErr bool
	}{
		{name: "fn now ignores stdin", args: []string{"__fn", "NOW"}, wantOut: "2026-12-20T12:00:00Z"},
		{name: "fn rand int", args: []string{"__fn", "RAND_INT", "3", "3"}, wantOut: "3"},
		{name: "fn env", args: []string{"__fn", "ENV", "REQPAD_TEST_ENV"}, wantOut: "env-value"},
		{name: "fn jq reads stdin", args: []string{"__fn", "JQ", ".id"}, stdin: `{"id":"9"}`, wantOut: "9"},
		{name: "fn list", args: []string{"__fn-list"}, wantJSON: true},
		{name: "fn without name", args: []string{"__fn"}, wantErr: app.ErrUsage},
		{name: "fn list with args", args: []string{"__fn-list", "extra"}, wantErr: app.ErrUsage},
		{name: "fn unknown", args: []string{"__fn", "NOPE"}, wantErr: functions.ErrUnknownFunction},
		{name: "server invalid listen", args: []string{}, wantAnyErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := testOptions()
			opts.Args = tt.args
			if tt.stdin != "" {
				opts.Stdin = strings.NewReader(tt.stdin)
			}

			if len(tt.args) == 0 {
				opts.Listen = "127.0.0.1:99999"
				opts.LookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
			}

			out := new(bytes.Buffer)
			opts.Stdout = out

			err := app.New(opts).Run()
			if tt.wantAnyErr {
				if err == nil {
					t.Fatalf("Run must fail")
				}

				return
			}

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("Run: %v", err)
			}

			if tt.wantJSON {
				var got map[string]functions.Arity
				if err := json.Unmarshal(out.Bytes(), &got); err != nil {
					t.Fatalf("unmarshal %q: %v", out.String(), err)
				}

				if got["RAND_UUID"] != (functions.Arity{Min: 0, Max: 0}) {
					t.Fatalf("unexpected list: %v", got)
				}

				return
			}

			if out.String() != tt.wantOut {
				t.Fatalf("stdout = %q, want %q", out.String(), tt.wantOut)
			}
		})
	}
}

func TestCheckDeps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		missing string
		wantErr error
	}{
		{name: "all present"},
		{name: "curl and jq optional", missing: "curl", wantErr: nil},
		{name: "missing bash", missing: "bash", wantErr: app.ErrMissingTool},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := testOptions()
			opts.LookPath = func(name string) (string, error) {
				if name == tt.missing || (tt.name == "curl and jq optional" && (name == "curl" || name == "jq")) {
					return "", exec.ErrNotFound
				}

				return "/usr/bin/" + name, nil
			}

			err := app.New(opts).CheckDeps()
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestHandlerStub(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(app.New(testOptions()).Handler())
	defer srv.Close()

	status, body := getPage(t, srv, "/")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}

	if !strings.Contains(body, "reqpad") {
		t.Fatalf("body = %q, want stub page", body)
	}

	if status2, _ := getPage(t, srv, "/unknown"); status2 != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", status2)
	}
}

func getPage(t *testing.T, srv *httptest.Server, path string) (status int, body string) {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}

	defer func() {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Errorf("close body: %v", cerr)
		}
	}()

	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}

	return resp.StatusCode, buf.String()
}

func TestRunScenarioWiring(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scenariosDir := filepath.Join(dir, "scenarios")
	logsDir := filepath.Join(dir, "logs")

	if werr := os.MkdirAll(scenariosDir, 0o755); werr != nil {
		t.Fatalf("mkdir: %v", werr)
	}

	entry := `#!/usr/bin/env bash
if [[ "$1" == "__fn-list" ]]; then
  echo '{"MY_FN":{"min":0,"max":0}}'
  exit 0
fi
if [[ "$1" == "__fn" ]]; then
  printf 'orig'
  exit 0
fi
exit 1
`
	entryPath := filepath.Join(scenariosDir, "entry.sh")
	if err := os.WriteFile(entryPath, []byte(entry), 0o600); err != nil {
		t.Fatalf("write entry: %v", err)
	}

	if err := os.Chmod(entryPath, 0o700); err != nil {
		t.Fatalf("chmod entry: %v", err)
	}

	scenarioText := `entrypoint: ./entry.sh
vars:
  R: ""
steps:
  s:
    script: |
      R = MY_FN()
      assert "bad value": R == "orig"
`
	path := filepath.Join(scenariosDir, "demo.yaml")
	if werr := os.WriteFile(path, []byte(scenarioText), 0o600); werr != nil {
		t.Fatalf("write scenario: %v", werr)
	}

	opts := testOptions()
	opts.ScenariosDir = scenariosDir
	opts.LogsDir = logsDir

	a := app.New(opts)

	res, err := a.RunScenario(context.Background(), "demo", nil, nil)
	if err != nil {
		t.Fatalf("RunScenario: %v", err)
	}

	if res.Status != engine.StatusSuccess {
		t.Fatalf("result = %+v", res)
	}

	if _, statErr := os.Stat(res.LogPath); statErr != nil {
		t.Fatalf("log not created: %v", statErr)
	}

	updated := strings.Replace(scenarioText, `assert "bad value": R == "orig"`, `assert "bad value": R == "other"`, 1)
	if werr := os.WriteFile(path, []byte(updated), 0o600); werr != nil {
		t.Fatalf("update scenario: %v", werr)
	}

	future := time.Now().Add(time.Hour)
	if werr := os.Chtimes(path, future, future); werr != nil {
		t.Fatalf("chtimes: %v", werr)
	}

	res, err = a.RunScenario(context.Background(), "demo", nil, nil)
	if err != nil {
		t.Fatalf("RunScenario after reload: %v", err)
	}

	if res.Status != engine.StatusFailed {
		t.Fatalf("expected reloaded scenario failure, got %+v", res)
	}
}

func TestRunScenarioValidation(t *testing.T) {
	t.Parallel()

	a := app.New(testOptions())

	if _, err := a.RunScenario(context.Background(), "../bad", nil, nil); !errors.Is(err, app.ErrUsage) {
		t.Fatalf("err = %v, want ErrUsage", err)
	}

	if _, err := a.RunScenario(context.Background(), "missing", nil, nil); err == nil {
		t.Fatalf("expected missing scenario error")
	}
}

func TestRunScenarioConcurrent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scenariosDir := filepath.Join(dir, "scenarios")
	logsDir := filepath.Join(dir, "logs")

	if werr := os.MkdirAll(scenariosDir, 0o755); werr != nil {
		t.Fatalf("mkdir: %v", werr)
	}

	entry := "#!/usr/bin/env bash\nif [[ \"$1\" == \"__fn-list\" ]]; then echo '{}'; exit 0; fi\nexit 1\n"
	entryPath := filepath.Join(scenariosDir, "noop.sh")
	if werr := os.WriteFile(entryPath, []byte(entry), 0o600); werr != nil {
		t.Fatalf("write entry: %v", werr)
	}

	if werr := os.Chmod(entryPath, 0o700); werr != nil {
		t.Fatalf("chmod entry: %v", werr)
	}

	scenarioText := "entrypoint: ./noop.sh\nsteps:\n  s:\n    script: |\n      printf 'ok'\n      assert \"ok\": OUT == \"ok\"\n"
	path := filepath.Join(scenariosDir, "conc.yaml")
	if werr := os.WriteFile(path, []byte(scenarioText), 0o600); werr != nil {
		t.Fatalf("write scenario: %v", werr)
	}

	opts := testOptions()
	opts.ScenariosDir = scenariosDir
	opts.LogsDir = logsDir

	a := app.New(opts)

	const workers = 2

	var wg sync.WaitGroup

	errs := make(chan error, workers)

	for range workers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			res, err := a.RunScenario(context.Background(), "conc", nil, nil)
			if err != nil {
				errs <- err

				return
			}

			if res.Status != engine.StatusSuccess {
				errs <- fmt.Errorf("status %q: %s", res.Status, res.Error)
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent RunScenario: %v", err)
	}
}
