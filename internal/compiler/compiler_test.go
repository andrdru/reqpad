package compiler_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/scenario"
)

const canonicalScenario = `vars:
  COMPANY_ID: 12345
  USER_ID: 0                      # will be set with first step
  REQUEST_ID: RAND_UUID()         # генератор
  API_URL: https://api.example.local
  X_CLIENT: reqpad
  ORDER_ID: 0

steps:
  create_user:
    vars:
      IDEMPODENCY: RAND_UUID()    # локально для шага
    script: |
      if USER_ID != 0 { break }
      curl -X POST ${API_URL}/users \
        -H "Content-Type: application/json" \
        -H "X-Client: ${X_CLIENT}" \
        -H "Idempotency-Key: ${IDEMPODENCY}" \
        -H "X-Request-Id: ${RAND_UUID()}" \
        -d '{"company_id": ${COMPANY_ID}, "username": "test"}'
      assert "user created": STATUS == 201
      USER_ID = JQ(".id")

  create_order:
    vars:
      ORDER_IDEM: RAND_UUID()
    script: |
      curl -X POST ${API_URL}/orders \
        -H "Idempotency-Key: ${ORDER_IDEM}" \
        -d '{"user_id": ${USER_ID}, "company_id": ${COMPANY_ID}}'
      assert "order created": STATUS == 201
      ORDER_ID = JQ(".id")
`

func testRegistry(t *testing.T) *functions.Registry {
	t.Helper()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Builtins()); err != nil {
		t.Fatalf("register builtins: %v", err)
	}

	return reg
}

func parseScenario(t *testing.T, text string) *scenario.Scenario {
	t.Helper()

	sc, err := scenario.Parse(text, filepath.Join(t.TempDir(), "test.yaml"))
	if err != nil {
		t.Fatalf("scenario.Parse: %v", err)
	}

	return sc
}

func TestCompileBash32Compatible(t *testing.T) {
	t.Parallel()

	sc := parseScenario(t, canonicalScenario)
	if errs := scenario.Validate(sc, testRegistry(t)); len(errs) > 0 {
		t.Fatalf("Validate: %v", errs)
	}

	script, err := compiler.Compile(sc, compiler.Options{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	for _, banned := range []string{"declare -A", "mapfile", "readarray", ",,"} {
		if strings.Contains(script, banned) {
			t.Fatalf("script uses Bash 4+ construct %q", banned)
		}
	}

	if !strings.Contains(script, `mktemp -d "${TMPDIR:-/tmp}/reqpad.XXXXXX"`) {
		t.Fatalf("script must use portable mktemp template")
	}

	assertBashSyntax(t, script)
}

func TestCompileCanonical(t *testing.T) {
	t.Parallel()

	sc := parseScenario(t, canonicalScenario)
	reg := testRegistry(t)

	if errs := scenario.Validate(sc, reg); len(errs) > 0 {
		t.Fatalf("Validate: %v", errs)
	}

	script, err := compiler.Compile(sc, compiler.Options{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	checks := []string{
		"#!/usr/bin/env bash",
		"set -o pipefail",
		"mktemp -d",
		"trap ",
		"req_fn 'step:create_user:var:IDEMPODENCY' 'RAND_UUID'",
		"step:create_user:line:",
		"-sS -D",
		"REQ_HEADERS",
		"REQ_BODY",
		"%{http_code}",
		"req_emit_var_set 'USER_ID'",
		"req_emit_assert 1 'user created'",
		"req_emit_step_started 10",
		"req_emit_step_done 'stopped'",
		"req_emit_run_done success",
	}

	for _, want := range checks {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q", want)
		}
	}

	assertBashSyntax(t, script)
}

func TestCompileNilScenario(t *testing.T) {
	t.Parallel()

	if _, err := compiler.Compile(nil, compiler.Options{}); !errors.Is(err, compiler.ErrInvalidScenario) {
		t.Fatalf("err = %v, want ErrInvalidScenario", err)
	}
}

func TestCompileUnvalidatedSteps(t *testing.T) {
	t.Parallel()

	sc := parseScenario(t, "steps:\n  s:\n    script: |\n      break\n")

	script, err := compiler.Compile(sc, compiler.Options{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	assertBashSyntax(t, script)

	bad := parseScenario(t, "steps:\n  s:\n    script: |\n      if X == {\n")

	if _, err := compiler.Compile(bad, compiler.Options{}); err == nil {
		t.Fatalf("expected parse error")
	}
}

func TestCompileConditions(t *testing.T) {
	t.Parallel()

	text := `vars:
  A: 1
  B: "x"
steps:
  s:
    script: |
      if A == 1 && B contains "x" || !exists A { break }
      if A matches "^[0-9]+$" { fail "bad" } else { fail "good" }
      assert "eq": A != 2
`
	sc := parseScenario(t, text)
	reg := testRegistry(t)

	if errs := scenario.Validate(sc, reg); len(errs) > 0 {
		t.Fatalf("Validate: %v", errs)
	}

	script, err := compiler.Compile(sc, compiler.Options{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	for _, want := range []string{"req_cond_", "req_is_int", "req_dec", `== *"$REQ_R"*`, `=~ $REQ_R`} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing %q", want)
		}
	}

	assertBashSyntax(t, script)
}

func TestCompileStartStepAndPause(t *testing.T) {
	t.Parallel()

	sc := parseScenario(t, `steps:
  a:
    script: |
      echo a
  b:
    script: |
      echo b
  c:
    script: |
      echo c
`)
	reg := testRegistry(t)

	if errs := scenario.Validate(sc, reg); len(errs) > 0 {
		t.Fatalf("Validate: %v", errs)
	}

	if _, err := compiler.Compile(sc, compiler.Options{StartStep: "nope"}); !errors.Is(err, compiler.ErrCompile) {
		t.Fatalf("err = %v, want ErrCompile", err)
	}

	script, err := compiler.Compile(sc, compiler.Options{StartStep: "b", PauseBetweenSteps: true})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	wantTail := "if req_step_2; then :; else req_emit_run_done failed; exit 1; fi\n" +
		"req_pause 'b'\n" +
		"if req_step_3; then :; else req_emit_run_done failed; exit 1; fi\n" +
		"req_emit_run_done success\n"
	if !strings.HasSuffix(script, wantTail) {
		t.Fatalf("script tail mismatch:\n%s", script)
	}

	assertBashSyntax(t, script)
}

func TestResolveEntrypoint(t *testing.T) {
	t.Parallel()

	t.Run("empty", func(t *testing.T) {
		t.Parallel()

		ep, err := compiler.NewEntrypointResolver().Resolve(context.Background(), &scenario.Scenario{}, nil)
		if err != nil || ep.Path != "" {
			t.Fatalf("ep = %+v, err = %v", ep, err)
		}
	})

	t.Run("valid with arities and cache", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		callsFile := filepath.Join(dir, "calls")
		scriptPath := filepath.Join(dir, "entry.sh")
		body := `#!/usr/bin/env bash
if [[ "$1" == "__fn-list" ]]; then
  echo x >> ` + callsFile + `
  echo '{"MY_FN":{"min":1,"max":-1}}'
  exit 0
fi
exit 1
`
		if err := os.WriteFile(scriptPath, []byte(body), 0o600); err != nil {
			t.Fatalf("write entry: %v", err)
		}

		if err := os.Chmod(scriptPath, 0o700); err != nil {
			t.Fatalf("chmod entry: %v", err)
		}

		sc := &scenario.Scenario{Path: filepath.Join(dir, "s.yaml"), Entrypoint: "./entry.sh"}
		resolver := compiler.NewEntrypointResolver()

		ep, err := resolver.Resolve(context.Background(), sc, nil)
		if err != nil {
			t.Fatalf("ResolveEntrypoint: %v", err)
		}

		if ep.Path != scriptPath {
			t.Fatalf("path = %q, want %q", ep.Path, scriptPath)
		}

		if ar, ok := ep.Arities["MY_FN"]; !ok || ar.Min != 1 || ar.Max != -1 {
			t.Fatalf("arities = %+v", ep.Arities)
		}

		if _, err = resolver.Resolve(context.Background(), sc, nil); err != nil {
			t.Fatalf("cached ResolveEntrypoint: %v", err)
		}

		data, err := os.ReadFile(callsFile)
		if err != nil {
			t.Fatalf("read calls: %v", err)
		}

		if strings.Count(string(data), "x\n") != 1 {
			t.Fatalf("__fn-list must be cached, calls = %q", string(data))
		}
	})

	t.Run("missing", func(t *testing.T) {
		t.Parallel()

		sc := &scenario.Scenario{Path: filepath.Join(t.TempDir(), "s.yaml"), Entrypoint: "./nope.sh"}
		resolver := compiler.NewEntrypointResolver()
		if _, err := resolver.Resolve(context.Background(), sc, nil); !errors.Is(err, compiler.ErrEntrypoint) {
			t.Fatalf("err = %v, want ErrEntrypoint", err)
		}
	})

	t.Run("not executable", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := filepath.Join(dir, "entry.sh")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}

		sc := &scenario.Scenario{Path: filepath.Join(dir, "s.yaml"), Entrypoint: "./entry.sh"}
		resolver := compiler.NewEntrypointResolver()
		if _, err := resolver.Resolve(context.Background(), sc, nil); !errors.Is(err, compiler.ErrEntrypoint) {
			t.Fatalf("err = %v, want ErrEntrypoint", err)
		}
	})

	t.Run("bad fn list json", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := filepath.Join(dir, "entry.sh")
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho not-json\n"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}

		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatalf("chmod: %v", err)
		}

		sc := &scenario.Scenario{Path: filepath.Join(dir, "s.yaml"), Entrypoint: "./entry.sh"}
		resolver := compiler.NewEntrypointResolver()
		if _, err := resolver.Resolve(context.Background(), sc, nil); !errors.Is(err, compiler.ErrEntrypoint) {
			t.Fatalf("err = %v, want ErrEntrypoint", err)
		}
	})

	t.Run("bad fn name", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := filepath.Join(dir, "entry.sh")
		body := "#!/bin/sh\nprintf '%s' '{\"BAD\\\\u0000NAME\":{\"min\":0,\"max\":0}}'\n"

		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}

		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatalf("chmod: %v", err)
		}

		sc := &scenario.Scenario{Path: filepath.Join(dir, "s.yaml"), Entrypoint: "./entry.sh"}
		resolver := compiler.NewEntrypointResolver()
		if _, err := resolver.Resolve(context.Background(), sc, nil); !errors.Is(err, compiler.ErrEntrypoint) {
			t.Fatalf("err = %v, want ErrEntrypoint", err)
		}
	})

	t.Run("conflict with registry", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		path := filepath.Join(dir, "entry.sh")
		body := "#!/bin/sh\necho '{\"RAND_UUID\":{\"min\":0,\"max\":0},\"MY_FN\":{\"min\":1,\"max\":1}}'\n"

		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}

		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatalf("chmod: %v", err)
		}

		reg := functions.NewRegistry()
		if err := reg.RegisterMap(functions.Builtins()); err != nil {
			t.Fatalf("register builtins: %v", err)
		}

		sc := &scenario.Scenario{Path: filepath.Join(dir, "s.yaml"), Entrypoint: "./entry.sh"}
		resolver := compiler.NewEntrypointResolver()
		if _, err := resolver.Resolve(context.Background(), sc, reg); !errors.Is(err, compiler.ErrEntrypoint) {
			t.Fatalf("err = %v, want ErrEntrypoint", err)
		}
	})
}

func assertBashSyntax(t *testing.T, script string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "script.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	cmd := exec.CommandContext(context.Background(), "bash", "-n", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bash -n failed: %v\n%s", err, string(out))
	}
}
