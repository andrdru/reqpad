package scenario_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/scenario"
	"github.com/andrdru/reqpad/internal/script"
)

const canonicalScenario = `entrypoint: ../examples/custom/run-custom.sh

vars:
  COMPANY_ID: 12345
  USER_ID: 0                      # will be set with first step
  REQUEST_ID: RAND_UUID()         # генератор: значение показано в форме и редактируется
  API_URL: https://api.example.local
  X_CLIENT: reqpad
  ORDER_ID: 0

steps:
  create_user:
    vars:
      IDEMPODENCY: RAND_UUID()    # локально для шага, в файл не пишется
    script: |
      if USER_ID != 0 { break }
      curl -X POST ${API_URL}/users \
        -H "Content-Type: application/json" \
        -H "X-Client: ${X_CLIENT}" \
        -H "Idempotency-Key: ${IDEMPODENCY}" \
        -H "X-Request-Id: ${RAND_UUID()}" \
        -d '{"company_id": ${COMPANY_ID}, "username": "test"}'
      assert "user not created": STATUS == 201
      USER_ID = JQ(".id")

  create_order:
    vars:
      ORDER_IDEM: RAND_UUID()
    script: |
      curl -X POST ${API_URL}/orders \
        -H "Content-Type: application/json" \
        -H "X-Client: ${X_CLIENT}" \
        -H "Idempotency-Key: ${ORDER_IDEM}" \
        -d '{"user_id": ${USER_ID}, "company_id": ${COMPANY_ID}}'
      assert "order not created": STATUS == 201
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

func writeTemp(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "scenario.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write scenario: %v", err)
	}

	return path
}

func TestLoadCanonical(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if sc.Entrypoint != "../examples/custom/run-custom.sh" || sc.EntrypointLine != 1 {
		t.Fatalf("entrypoint = %q line %d", sc.Entrypoint, sc.EntrypointLine)
	}

	if len(sc.Vars) != 6 {
		t.Fatalf("vars = %d, want 6", len(sc.Vars))
	}

	tests := []struct {
		name        string
		kind        scenario.VarKind
		valueType   scenario.ValueType
		literal     string
		comment     string
		line        int
		formType    string
		isGenerator bool
	}{
		{name: "COMPANY_ID", kind: scenario.VarLiteral, valueType: scenario.TypeNumber, literal: "12345", line: 4, formType: "number"},
		{
			name: "USER_ID", kind: scenario.VarLiteral, valueType: scenario.TypeNumber,
			literal: "0", comment: "will be set with first step", line: 5, formType: "number",
		},
		{
			name: "REQUEST_ID", kind: scenario.VarGenerator, valueType: scenario.TypeString,
			comment: "генератор: значение показано в форме и редактируется", line: 6, formType: "text", isGenerator: true,
		},
		{
			name: "API_URL", kind: scenario.VarLiteral, valueType: scenario.TypeString,
			literal: "https://api.example.local", line: 7, formType: "text",
		},
		{name: "X_CLIENT", kind: scenario.VarLiteral, valueType: scenario.TypeString, literal: "reqpad", line: 8, formType: "text"},
		{name: "ORDER_ID", kind: scenario.VarLiteral, valueType: scenario.TypeNumber, literal: "0", line: 9, formType: "number"},
	}

	for _, tt := range tests {
		v, ok := sc.Var(tt.name)
		if !ok {
			t.Fatalf("var %s not found", tt.name)
		}

		if v.Kind != tt.kind || v.Type != tt.valueType || v.Comment != tt.comment || v.Line != tt.line {
			t.Fatalf("var %s = %+v", tt.name, v)
		}

		if v.IsGenerator() != tt.isGenerator {
			t.Fatalf("var %s IsGenerator = %v", tt.name, v.IsGenerator())
		}

		if v.Literal != tt.literal {
			t.Fatalf("var %s literal = %q, want %q", tt.name, v.Literal, tt.literal)
		}

		if v.FormType() != tt.formType {
			t.Fatalf("var %s form type = %q, want %q", tt.name, v.FormType(), tt.formType)
		}
	}

	if len(sc.Steps) != 2 || sc.Steps[0].Name != "create_user" || sc.Steps[1].Name != "create_order" {
		t.Fatalf("step order = %+v", sc.Steps)
	}

	if sc.Steps[0].Line != 12 || sc.Steps[0].ScriptLine != 16 {
		t.Fatalf("step lines = %d/%d", sc.Steps[0].Line, sc.Steps[0].ScriptLine)
	}

	if !strings.HasPrefix(sc.Steps[0].Script, "if USER_ID != 0 { break }") {
		t.Fatalf("script = %q", sc.Steps[0].Script)
	}

	if len(sc.Steps[0].Vars) != 1 || sc.Steps[0].Vars[0].Name != "IDEMPODENCY" {
		t.Fatalf("step vars = %+v", sc.Steps[0].Vars)
	}

	if !sc.Steps[0].Vars[0].IsGenerator() {
		t.Fatalf("step var must be generator")
	}

	errs := scenario.Validate(sc, testRegistry(t))
	if len(errs) != 0 {
		t.Fatalf("Validate errors: %v", errs)
	}

	if sc.Steps[0].Program == nil || len(sc.Steps[0].Program.Stmts) == 0 {
		t.Fatalf("step program not parsed")
	}
}

func TestParseEnumVars(t *testing.T) {
	t.Parallel()

	text := `vars:
  ENV: [dev, stage, "prod env"]   # окружение
  PORT: [80, 443]
  FLAG: [true, false]
  BLOCK:
    - one
    - two
steps:
  s:
    script: |
      break
`
	sc, err := scenario.Parse(text, "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if len(sc.Vars) != 4 {
		t.Fatalf("vars = %d, want 4", len(sc.Vars))
	}

	tests := []struct {
		name    string
		options []string
		literal string
		comment string
	}{
		{name: "ENV", options: []string{"dev", "stage", "prod env"}, literal: "dev", comment: "окружение"},
		{name: "PORT", options: []string{"80", "443"}, literal: "80"},
		{name: "FLAG", options: []string{"true", "false"}, literal: "true"},
		{name: "BLOCK", options: []string{"one", "two"}, literal: "one"},
	}

	for i, tt := range tests {
		v := sc.Vars[i]
		if v.Name != tt.name || v.Kind != scenario.VarEnum || v.FormType() != "select" || v.Literal != tt.literal {
			t.Fatalf("var %d = %+v, want %+v", i, v, tt)
		}

		if strings.Join(v.Options, "|") != strings.Join(tt.options, "|") {
			t.Fatalf("%s options = %v, want %v", tt.name, v.Options, tt.options)
		}

		if v.Comment != tt.comment {
			t.Fatalf("%s comment = %q, want %q", tt.name, v.Comment, tt.comment)
		}
	}

	bad := []string{
		"vars:\n  ENV: []\nsteps:\n  s:\n    script: |\n      break\n",
		"vars:\n  ENV: [a, a]\nsteps:\n  s:\n    script: |\n      break\n",
		"vars:\n  ENV: [a, [b]]\nsteps:\n  s:\n    script: |\n      break\n",
		"vars:\n  ENV: [a, null]\nsteps:\n  s:\n    script: |\n      break\n",
	}

	for _, text := range bad {
		if _, err := scenario.Parse(text, ""); !errors.Is(err, scenario.ErrLoad) {
			t.Fatalf("err = %v, want ErrLoad for %q", err, text)
		}
	}
}

func TestParseVarSeparators(t *testing.T) {
	t.Parallel()

	text := `vars:
  A: 1
  # --- окружение
  B: two
  # --
  # --- определено сценарием
  C: 3

steps:
  s:
    script: |
      echo "# ---"
`
	sc, err := scenario.Parse(text, "")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := []int{2, 5}
	if len(sc.VarSeparators) != len(want) {
		t.Fatalf("separators = %v, want %v", sc.VarSeparators, want)
	}

	for i, lineIdx := range want {
		if sc.VarSeparators[i] != lineIdx {
			t.Fatalf("separators = %v, want %v", sc.VarSeparators, want)
		}
	}

	if sc.VarSeparatorLabels[2] != "окружение" || sc.VarSeparatorLabels[5] != "определено сценарием" {
		t.Fatalf("labels = %v", sc.VarSeparatorLabels)
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		line int
	}{
		{name: "unknown top key", text: "foo: bar\n", line: 1},
		{name: "duplicate top key", text: "entrypoint: a\nentrypoint: b\n", line: 2},
		{name: "top not mapping", text: "vars\n", line: 1},
		{name: "empty entrypoint", text: "entrypoint: \"\"\n", line: 1},
		{name: "null entrypoint", text: "entrypoint:\n", line: 1},
		{name: "entrypoint not string", text: "entrypoint: [a]\n", line: 1},
		{name: "flow vars", text: "vars: {A: 1}\n", line: 1},
		{name: "flow steps", text: "steps: {}\n", line: 1},
		{name: "steps not mapping", text: "steps: [a]\n", line: 1},
		{name: "vars not mapping", text: "vars: [a]\n", line: 1},
		{name: "var invalid name", text: "vars:\n  1A: 1\n", line: 2},
		{name: "var non-scalar", text: "vars:\n  A:\n    B: 1\n", line: 3},
		{name: "var multiline literal", text: "vars:\n  A: |\n    x\n", line: 2},
		{name: "var empty value", text: "vars:\n  A:\n", line: 2},
		{name: "var substitution", text: "vars:\n  A: ${B}\n", line: 2},
		{name: "var bad generator", text: "vars:\n  A: RAND_UUID(\n", line: 2},
		{name: "var anchor", text: "vars:\n  A: &x 1\n  B: *x\n", line: 2},
		{name: "step body without name", text: "steps:\n    script: |\n      break\n", line: 2},
		{name: "invalid step name", text: "steps:\n  bad name:\n    script: |\n      break\n", line: 2},
		{name: "empty step name", text: "steps:\n  \"\":\n    script: |\n      break\n", line: 2},
		{name: "step not mapping", text: "steps:\n  s: 1\n", line: 2},
		{name: "unknown step key", text: "steps:\n  s:\n    foo: bar\n", line: 3},
		{name: "duplicate step vars", text: "steps:\n  s:\n    vars:\n      A: 1\n    vars:\n      B: 2\n    script: |\n      break\n", line: 5},
		{name: "duplicate step script", text: "steps:\n  s:\n    script: |\n      break\n    script: |\n      break\n", line: 5},
		{name: "script not string", text: "steps:\n  s:\n    script:\n      - a\n", line: 4},
		{name: "yaml syntax error", text: "vars:\n\tA: 1\n", line: 0},
		{name: "unclosed quote", text: "entrypoint: \"unclosed\n", line: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := scenario.Parse(tt.text, "test.yaml")
			if !errors.Is(err, scenario.ErrLoad) {
				t.Fatalf("err = %v, want ErrLoad", err)
			}

			le := &scenario.LoadError{}
			if !errors.As(err, &le) {
				t.Fatalf("err = %v, want *LoadError", err)
			}

			if tt.line > 0 && le.Line != tt.line {
				t.Fatalf("line = %d, want %d (%v)", le.Line, tt.line, err)
			}
		})
	}
}

func TestValidateErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		line int
	}{
		{
			name: "duplicate top var",
			text: "vars:\n  A: 1\n  A: 2\n",
			line: 3,
		},
		{
			name: "reserved var",
			text: "vars:\n  STATUS: 1\n",
			line: 2,
		},
		{
			name: "reserved keyword var",
			text: "vars:\n  if: 1\n",
			line: 2,
		},
		{
			name: "unknown generator",
			text: "vars:\n  A: NOPE()\n",
			line: 2,
		},
		{
			name: "generator arity",
			text: "vars:\n  A: RAND_INT(1)\n",
			line: 2,
		},
		{
			name: "duplicate step",
			text: "steps:\n  s:\n    script: |\n      break\n  s:\n    script: |\n      break\n",
			line: 5,
		},
		{
			name: "step shadows var",
			text: "vars:\n  USER_ID: 1\nsteps:\n  USER_ID:\n    script: |\n      break\n",
			line: 4,
		},
		{
			name: "step var shadows top",
			text: "vars:\n  USER_ID: 1\nsteps:\n  s:\n    vars:\n      USER_ID: 2\n    script: |\n      break\n",
			line: 6,
		},
		{
			name: "duplicate step var",
			text: "steps:\n  s:\n    vars:\n      X: 1\n      X: 2\n    script: |\n      break\n",
			line: 5,
		},
		{
			name: "reserved step var",
			text: "steps:\n  s:\n    vars:\n      OUT: 1\n    script: |\n      break\n",
			line: 4,
		},
		{
			name: "undefined var in script",
			text: "steps:\n  s:\n    script: |\n      X = 1\n",
			line: 4,
		},
		{
			name: "unknown function in script",
			text: "vars:\n  X: 1\nsteps:\n  s:\n    script: |\n      X = NOPE()\n",
			line: 6,
		},
		{
			name: "syntax error in script line offset",
			text: "steps:\n  s:\n    script: |\n      break\n      if X == {\n",
			line: 5,
		},
		{
			name: "step generator unknown",
			text: "steps:\n  s:\n    vars:\n      X: NOPE()\n    script: |\n      break\n",
			line: 4,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sc, err := scenario.Parse(tt.text, "test.yaml")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			errs := scenario.Validate(sc, testRegistry(t))
			if len(errs) == 0 {
				t.Fatalf("expected validation error")
			}

			ve := &script.ValidationError{}
			pe := &script.ParseError{}

			switch {
			case errors.As(errs[0], &ve):
				if ve.Line != tt.line {
					t.Fatalf("line = %d, want %d (%v)", ve.Line, tt.line, errs[0])
				}
			case errors.As(errs[0], &pe):
				if pe.Line != tt.line {
					t.Fatalf("line = %d, want %d (%v)", pe.Line, tt.line, errs[0])
				}
			default:
				t.Fatalf("unexpected error type %T: %v", errs[0], errs[0])
			}
		})
	}
}

func TestSaveVarsPreservesFile(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"USER_ID": "42"}); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	want := strings.Replace(canonicalScenario, "  USER_ID: 0 ", "  USER_ID: 42 ", 1)

	if string(data) != want {
		t.Fatalf("file changed beyond value token:\n%s", diffLines(want, string(data)))
	}

	reloaded, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	v, ok := reloaded.Var("USER_ID")
	if !ok || v.Literal != "42" || v.Type != scenario.TypeNumber || v.Comment != "will be set with first step" {
		t.Fatalf("reloaded var = %+v", v)
	}
}

func TestSaveVarsUpdatesSnapshot(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"USER_ID": "42"}); err != nil {
		t.Fatalf("first SaveVars: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"USER_ID": "43"}); err != nil {
		t.Fatalf("second SaveVars: %v", err)
	}

	reloaded, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	if v, _ := reloaded.Var("USER_ID"); v.Literal != "43" {
		t.Fatalf("literal = %q, want 43", v.Literal)
	}
}

func TestSaveVarsQuoting(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "vars:\n  A: 1\n  B: old # note\n")

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	values := map[string]string{
		"A": "hello world",
		"B": `he said "hi"\\`,
	}

	if err = scenario.SaveVars(sc, values); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	reloaded, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	for name, want := range values {
		v, _ := reloaded.Var(name)
		if v.Literal != want || v.Type != scenario.TypeString || v.Kind != scenario.VarLiteral {
			t.Fatalf("var %s = %+v, want literal %q", name, v, want)
		}
	}

	b, _ := reloaded.Var("B")
	if b.Comment != "note" {
		t.Fatalf("comment = %q, want note", b.Comment)
	}
}

func TestSaveVarsConflict(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	edited := strings.Replace(canonicalScenario, "USER_ID: 0 ", "USER_ID: 7 ", 1)
	if werr := os.WriteFile(path, []byte(edited), 0o600); werr != nil {
		t.Fatalf("write edited: %v", werr)
	}

	err = scenario.SaveVars(sc, map[string]string{"USER_ID": "42"})
	if !errors.Is(err, scenario.ErrVarsModified) {
		t.Fatalf("err = %v, want ErrVarsModified", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if string(data) != edited {
		t.Fatalf("file must not change on conflict")
	}
}

func TestSaveVarsLineRemoved(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	edited := strings.Replace(canonicalScenario, "  X_CLIENT: reqpad\n", "", 1)
	if werr := os.WriteFile(path, []byte(edited), 0o600); werr != nil {
		t.Fatalf("write edited: %v", werr)
	}

	err = scenario.SaveVars(sc, map[string]string{"X_CLIENT": "other"})
	if !errors.Is(err, scenario.ErrVarsModified) {
		t.Fatalf("err = %v, want ErrVarsModified", err)
	}
}

func TestSaveVarsErrors(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"NOPE": "1"}); !errors.Is(err, scenario.ErrUnknownVar) {
		t.Fatalf("unknown var err = %v, want ErrUnknownVar", err)
	}

	noPath := &scenario.Scenario{Vars: sc.Vars}
	if err = scenario.SaveVars(noPath, map[string]string{"USER_ID": "1"}); !errors.Is(err, scenario.ErrNoPath) {
		t.Fatalf("no path err = %v, want ErrNoPath", err)
	}

	if err = scenario.SaveVars(nil, map[string]string{"USER_ID": "1"}); !errors.Is(err, scenario.ErrNoPath) {
		t.Fatalf("nil scenario err = %v, want ErrNoPath", err)
	}

	if err = scenario.SaveVars(sc, nil); err != nil {
		t.Fatalf("empty change err = %v, want nil", err)
	}
}

func TestSaveVarsCRLFPreserved(t *testing.T) {
	t.Parallel()

	crlf := "vars:\r\n  A: 1 # note\r\n"
	path := writeTemp(t, crlf)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"A": "2"}); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if want := "vars:\r\n  A: 2 # note\r\n"; string(data) != want {
		t.Fatalf("data = %q, want %q", string(data), want)
	}
}

func TestSaveVarsNoTempLeftovers(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, canonicalScenario)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"USER_ID": "42"}); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}

	if len(entries) != 1 {
		t.Fatalf("leftover files in dir: %d", len(entries))
	}
}

func TestFormatValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		value string
		want  string
	}{
		{value: "123", want: "123"},
		{value: "-1.5", want: "-1.5"},
		{value: "true", want: "true"},
		{value: "false", want: "false"},
		{value: "reqpad", want: "reqpad"},
		{value: "", want: `""`},
		{value: "hello world", want: `"hello world"`},
		{value: `a"b`, want: `"a\"b"`},
		{value: `a\b`, want: `a\b`},
		{value: "a\nb", want: `"a\nb"`},
		{value: "a\tb", want: `"a\tb"`},
		{value: "a:b", want: `"a:b"`},
		{value: "=x", want: `"=x"`},
		{value: "#x", want: `"#x"`},
		{value: "-x", want: `"-x"`},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Parallel()

			if got := scenario.FormatValue(tt.value); got != tt.want {
				t.Fatalf("FormatValue(%q) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestVarFormTypeBool(t *testing.T) {
	t.Parallel()

	sc, err := scenario.Parse("vars:\n  FLAG: true\n  NUM: 3\n  STR: \"x\"\n", "test.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := map[string]string{"FLAG": "checkbox", "NUM": "number", "STR": "text"}
	for name, formType := range want {
		v, ok := sc.Var(name)
		if !ok || v.FormType() != formType {
			t.Fatalf("var %s form type = %q, want %q", name, v.FormType(), formType)
		}
	}

	if v, _ := sc.Var("FLAG"); v.Type != scenario.TypeBool || v.Literal != "true" {
		t.Fatalf("FLAG = %+v", v)
	}
}

func TestEntrypointParsing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		text    string
		want    string
		wantErr bool
	}{
		{name: "plain", text: "entrypoint: ./run.sh\n", want: "./run.sh"},
		{name: "with comment", text: "entrypoint: ./run.sh # note\n", want: "./run.sh"},
		{name: "quoted with comment", text: "entrypoint: \"./run.sh\" # note\n", want: "./run.sh"},
		{name: "quoted", text: "entrypoint: \"../x.sh\"\n", want: "../x.sh"},
		{name: "empty quoted", text: "entrypoint: \"   \"\n", wantErr: true},
		{name: "comment only", text: "entrypoint: # note\n", wantErr: true},
		{name: "unclosed quoted", text: "entrypoint: \"unclosed\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sc, err := scenario.Parse(tt.text, "t.yaml")
			if tt.wantErr {
				if !errors.Is(err, scenario.ErrLoad) {
					t.Fatalf("err = %v, want ErrLoad", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			if sc.Entrypoint != tt.want {
				t.Fatalf("entrypoint = %q, want %q", sc.Entrypoint, tt.want)
			}
		})
	}
}

func TestScriptBlockLeadingBlanksLineNumbers(t *testing.T) {
	t.Parallel()

	text := "steps:\n  s:\n    script: |\n\n      if X == {\n"

	sc, err := scenario.Parse(text, "t.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if sc.Steps[0].ScriptLine != 4 {
		t.Fatalf("script line = %d, want 4", sc.Steps[0].ScriptLine)
	}

	errs := scenario.Validate(sc, testRegistry(t))
	if len(errs) == 0 {
		t.Fatalf("expected error")
	}

	pe := &script.ParseError{}
	if !errors.As(errs[0], &pe) || pe.Line != 5 {
		t.Fatalf("err = %v, want parse error at line 5", errs[0])
	}
}

func TestScriptStyles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		text    string
		wantErr bool
	}{
		{name: "literal", text: "steps:\n  s:\n    script: |\n      break\n"},
		{name: "strip", text: "steps:\n  s:\n    script: |-\n      break\n"},
		{name: "keep", text: "steps:\n  s:\n    script: |+\n      break\n"},
		{name: "plain scalar", text: "steps:\n  s:\n    script: break\n"},
		{name: "quoted scalar", text: "steps:\n  s:\n    script: \"break\"\n"},
		{name: "bad suffix", text: "steps:\n  s:\n    script: |extra\n      break\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := scenario.Parse(tt.text, "t.yaml")
			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestVarValueParsingFixes(t *testing.T) {
	t.Parallel()

	text := "vars:\n  UA: Mozilla/5.0 (X11)\n  MSG: don't # note\n  QUOTED: \"price ${x}\"\n"

	sc, err := scenario.Parse(text, "t.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	ua, _ := sc.Var("UA")
	if ua.Kind != scenario.VarLiteral || ua.Literal != "Mozilla/5.0 (X11)" || ua.Type != scenario.TypeString {
		t.Fatalf("UA = %+v", ua)
	}

	msg, _ := sc.Var("MSG")
	if msg.Literal != "don't" || msg.Comment != "note" {
		t.Fatalf("MSG = %+v", msg)
	}

	quoted, _ := sc.Var("QUOTED")
	if quoted.Literal != "price ${x}" || quoted.Type != scenario.TypeString {
		t.Fatalf("QUOTED = %+v", quoted)
	}
}

func TestValidateReservedWords(t *testing.T) {
	t.Parallel()

	names := []string{
		"if", "else", "assert", "break", "fail", "exists", "contains", "matches", "true", "false",
		"STATUS", "HEADER", "REQ_BIN", "REQ_OUT", "REQ_STATUS", "PATH", "TMPDIR", "BASH_ENV", "req_val", "req_disp", "NOW", "RAND_UUID",
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sc, err := scenario.Parse("vars:\n  "+name+": 1\n", "t.yaml")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			errs := scenario.Validate(sc, testRegistry(t))
			if len(errs) == 0 {
				t.Fatalf("reserved name %q must be rejected", name)
			}
		})
	}
}

func TestValidateStepWithoutScriptAndMultipleErrors(t *testing.T) {
	t.Parallel()

	text := "steps:\n  empty:\n    vars:\n      A: 1\n  multi:\n    script: |\n      X = NOPE1()\n      Y = NOPE2()\n"
	sc, err := scenario.Parse(text, "t.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	errs := scenario.Validate(sc, testRegistry(t))
	if len(errs) != 3 {
		t.Fatalf("errs = %d, want 3: %v", len(errs), errs)
	}

	sc2, err := scenario.Parse("vars:\n  A: 1\n  B: \"123\"\n  C: 0\nsteps:\n  s:\n    script: |\n      break\n", "t.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	sc2.Vars = append(sc2.Vars, scenario.Var{Name: "D", Kind: scenario.VarGenerator, Line: 4})

	if errs := scenario.Validate(sc2, testRegistry(t)); len(errs) != 1 {
		t.Fatalf("nil generator expr errs = %v", errs)
	}

	if sc3, perr := scenario.Parse("steps:\n  s:\n    script: |\n      break\n      X = NOPE()\n", "t.yaml"); perr == nil {
		if errs := scenario.Validate(sc3, testRegistry(t)); len(errs) != 1 {
			t.Fatalf("errs = %v", errs)
		}
	} else {
		t.Fatalf("Parse: %v", perr)
	}
}

func TestSaveVarsTypePreservation(t *testing.T) {
	t.Parallel()

	text := "vars:\n  NUM: 1\n  STR: \"123\"\n  FLAG: false\n"
	path := writeTemp(t, text)

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{
		"NUM":  "2",
		"STR":  "123",
		"FLAG": "true",
	}); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	want := "vars:\n  NUM: 2\n  STR: \"123\"\n  FLAG: true\n"
	if string(data) != want {
		t.Fatalf("data = %q, want %q", string(data), want)
	}

	reloaded, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	if v, _ := reloaded.Var("STR"); v.Type != scenario.TypeString {
		t.Fatalf("STR type = %q, want string", v.Type)
	}
}

func TestSaveVarsTrickyValues(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "vars:\n  A: 1\n  B: \"x\"\n")

	sc, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	values := map[string]string{"A": "=x", "B": "${env}"}

	if err = scenario.SaveVars(sc, values); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	reloaded, err := scenario.Load(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	for name, want := range values {
		v, ok := reloaded.Var(name)
		if !ok || v.Literal != want || v.Type != scenario.TypeString {
			t.Fatalf("var %s = %+v, want literal %q", name, v, want)
		}
	}
}

func TestSaveVarsSymlinkPreserved(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "real.yaml")
	link := filepath.Join(dir, "link.yaml")

	if err := os.WriteFile(target, []byte("vars:\n  A: 1 # note\n"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}

	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	sc, err := scenario.Load(link)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if err = scenario.SaveVars(sc, map[string]string{"A": "2"}); err != nil {
		t.Fatalf("SaveVars: %v", err)
	}

	lf, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	if lf.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was replaced by a regular file")
	}

	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}

	if want := "vars:\n  A: 2 # note\n"; string(data) != want {
		t.Fatalf("target = %q, want %q", string(data), want)
	}
}

func TestFormatValueLeadingEquals(t *testing.T) {
	t.Parallel()

	if got := scenario.FormatValue("=x"); got != `"=x"` {
		t.Fatalf("FormatValue(=x) = %q", got)
	}
}

func diffLines(want, got string) string {
	wantLines := strings.Split(want, "\n")
	gotLines := strings.Split(got, "\n")

	var sb strings.Builder

	for i := range max(len(wantLines), len(gotLines)) {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}

		if i < len(gotLines) {
			g = gotLines[i]
		}

		if w != g {
			sb.WriteString("line ")
			sb.WriteString(string(rune('0' + i%10)))
			sb.WriteString(":\n  want: " + w + "\n  got:  " + g + "\n")
		}
	}

	return sb.String()
}
