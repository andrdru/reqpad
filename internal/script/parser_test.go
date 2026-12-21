package script_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/script"
)

const canonicalScript = `if USER_ID != 0 { break }
curl -X POST ${API_URL}/users \
  -H "Content-Type: application/json" \
  -H "X-Client: ${X_CLIENT}" \
  -H "Idempotency-Key: ${IDEMPODENCY}" \
  -H "X-Request-Id: ${RAND_UUID()}" \
  -d '{"company_id": ${COMPANY_ID}, "username": "test"}'
assert "user created": STATUS == 201
USER_ID = JQ(".id")
`

func testRegistry(t *testing.T) *functions.Registry {
	t.Helper()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Builtins()); err != nil {
		t.Fatalf("register builtins: %v", err)
	}

	return reg
}

func TestParseCanonical(t *testing.T) {
	t.Parallel()

	prog, err := script.Parse(canonicalScript)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if len(prog.Stmts) != 4 {
		t.Fatalf("stmts = %d, want 4", len(prog.Stmts))
	}

	ifStmt, ok := prog.Stmts[0].(*script.If)
	if !ok {
		t.Fatalf("stmt 0 = %T, want *If", prog.Stmts[0])
	}

	if ifStmt.Line != 1 || len(ifStmt.Then) != 1 || len(ifStmt.Else) != 0 {
		t.Fatalf("unexpected if: %+v", ifStmt)
	}

	if _, isBreak := ifStmt.Then[0].(*script.Break); !isBreak {
		t.Fatalf("if body = %T, want *Break", ifStmt.Then[0])
	}

	cmp, ok := ifStmt.Cond.(*script.Compare)
	if !ok || cmp.Op != "!=" {
		t.Fatalf("cond = %+v, want Compare !=", ifStmt.Cond)
	}

	cmd, ok := prog.Stmts[1].(*script.Command)
	if !ok {
		t.Fatalf("stmt 1 = %T, want *Command", prog.Stmts[1])
	}

	if !cmd.IsCurl || cmd.Line != 2 {
		t.Fatalf("cmd = %+v, want curl at line 2", cmd)
	}

	if len(cmd.Substs) != 5 {
		t.Fatalf("substs = %d, want 5: %+v", len(cmd.Substs), cmd.Substs)
	}

	if !strings.Contains(cmd.Text, "\n") || !strings.Contains(cmd.Text, `-H "X-Request-Id: ${RAND_UUID()}"`) {
		t.Fatalf("cmd text not joined: %q", cmd.Text)
	}

	wantSubsts := []struct {
		kind script.SubstKind
		name string
		line int
	}{
		{script.SubstVar, "API_URL", 2},
		{script.SubstVar, "X_CLIENT", 4},
		{script.SubstVar, "IDEMPODENCY", 5},
		{script.SubstCall, "RAND_UUID", 6},
		{script.SubstVar, "COMPANY_ID", 7},
	}

	for i, want := range wantSubsts {
		if cmd.Substs[i].Kind != want.kind || cmd.Substs[i].Name != want.name {
			t.Fatalf("subst %d = %+v, want %+v", i, cmd.Substs[i], want)
		}

		if cmd.Substs[i].Line != want.line {
			t.Fatalf("subst %d line = %d, want %d", i, cmd.Substs[i].Line, want.line)
		}
	}

	assertStmt, ok := prog.Stmts[2].(*script.Assert)
	if !ok {
		t.Fatalf("stmt 2 = %T, want *Assert", prog.Stmts[2])
	}

	if assertStmt.Name != "user created" || assertStmt.Line != 8 {
		t.Fatalf("assert = %+v", assertStmt)
	}

	assign, ok := prog.Stmts[3].(*script.Assign)
	if !ok {
		t.Fatalf("stmt 3 = %T, want *Assign", prog.Stmts[3])
	}

	if assign.Name != "USER_ID" {
		t.Fatalf("assign name = %q", assign.Name)
	}

	call, ok := assign.Value.(*script.Call)
	if !ok || call.Name != "JQ" || len(call.Args) != 1 || call.Args[0] != ".id" {
		t.Fatalf("assign value = %#v, want JQ(.id)", assign.Value)
	}
}

func TestParseStatements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		script string
		check  func(t *testing.T, prog *script.Program)
	}{
		{
			name:   "assign literal number",
			script: "X = 42",
			check: func(t *testing.T, prog *script.Program) {
				a := prog.Stmts[0].(*script.Assign)
				lit, ok := a.Value.(*script.Literal)
				if !ok || lit.Kind != script.LiteralNumber || lit.Value != "42" {
					t.Fatalf("value = %#v", a.Value)
				}
			},
		},
		{
			name:   "assign string",
			script: `X = "a\nb"`,
			check: func(t *testing.T, prog *script.Program) {
				a := prog.Stmts[0].(*script.Assign)
				lit := a.Value.(*script.Literal)
				if lit.Kind != script.LiteralString || lit.Value != "a\nb" {
					t.Fatalf("value = %#v", lit)
				}
			},
		},
		{
			name:   "assign bool",
			script: "X = true",
			check: func(t *testing.T, prog *script.Program) {
				a := prog.Stmts[0].(*script.Assign)
				lit := a.Value.(*script.Literal)
				if lit.Kind != script.LiteralBool || lit.Value != "true" {
					t.Fatalf("value = %#v", lit)
				}
			},
		},
		{
			name:   "assign var ref",
			script: "X = OUT",
			check: func(t *testing.T, prog *script.Program) {
				a := prog.Stmts[0].(*script.Assign)
				if ref, ok := a.Value.(*script.VarRef); !ok || ref.Name != "OUT" {
					t.Fatalf("value = %#v", a.Value)
				}
			},
		},
		{
			name:   "assign header call",
			script: `X = HEADER("X-Request-Id")`,
			check: func(t *testing.T, prog *script.Program) {
				a := prog.Stmts[0].(*script.Assign)
				if call, ok := a.Value.(*script.Call); !ok || call.Name != "HEADER" || call.Args[0] != "X-Request-Id" {
					t.Fatalf("value = %#v", a.Value)
				}
			},
		},
		{
			name:   "fail",
			script: `fail "boom"`,
			check: func(t *testing.T, prog *script.Program) {
				f := prog.Stmts[0].(*script.Fail)
				if f.Message != "boom" {
					t.Fatalf("message = %q", f.Message)
				}
			},
		},
		{
			name:   "break",
			script: "break",
			check: func(t *testing.T, prog *script.Program) {
				if _, ok := prog.Stmts[0].(*script.Break); !ok {
					t.Fatalf("stmt = %T", prog.Stmts[0])
				}
			},
		},
		{
			name:   "if else with semicolons",
			script: `if A == 1 { X = 1; break } else { X = 2; fail "no" }`,
			check: func(t *testing.T, prog *script.Program) {
				stmt := prog.Stmts[0].(*script.If)
				if len(stmt.Then) != 2 || len(stmt.Else) != 2 {
					t.Fatalf("then=%d else=%d", len(stmt.Then), len(stmt.Else))
				}

				if _, ok := stmt.Else[1].(*script.Fail); !ok {
					t.Fatalf("else[1] = %T", stmt.Else[1])
				}
			},
		},
		{
			name:   "nested if",
			script: `if A == 1 { if B == 2 { break } }`,
			check: func(t *testing.T, prog *script.Program) {
				outer := prog.Stmts[0].(*script.If)
				inner, ok := outer.Then[0].(*script.If)
				if !ok || len(inner.Then) != 1 {
					t.Fatalf("inner = %#v", outer.Then[0])
				}
			},
		},
		{
			name:   "condition and or not",
			script: `if !exists X && A != 1 || B contains "x" { break }`,
			check: func(t *testing.T, prog *script.Program) {
				orStmt, ok := prog.Stmts[0].(*script.If).Cond.(*script.Or)
				if !ok {
					t.Fatalf("cond = %T, want *Or", prog.Stmts[0].(*script.If).Cond)
				}

				andStmt, ok := orStmt.Left.(*script.And)
				if !ok {
					t.Fatalf("left = %T, want *And", orStmt.Left)
				}

				if _, ok := andStmt.Left.(*script.Not); !ok {
					t.Fatalf("and.left = %T, want *Not", andStmt.Left)
				}

				if _, ok := andStmt.Right.(*script.Compare); !ok {
					t.Fatalf("and.right = %T, want *Compare", andStmt.Right)
				}
			},
		},
		{
			name:   "all comparison ops",
			script: "if A < 1 { break }\nif A <= 1 { break }\nif A > 1 { break }\nif A >= 1 { break }\nif A matches \"^x$\" { break }",
			check: func(t *testing.T, prog *script.Program) {
				if len(prog.Stmts) != 5 {
					t.Fatalf("stmts = %d", len(prog.Stmts))
				}
			},
		},
		{
			name:   "command keeps url slashes",
			script: "curl https://example.local/users?id=1 // trailing comment",
			check: func(t *testing.T, prog *script.Program) {
				cmd := prog.Stmts[0].(*script.Command)
				if !strings.Contains(cmd.Text, "https://example.local/users?id=1") || strings.Contains(cmd.Text, "trailing") {
					t.Fatalf("cmd text = %q", cmd.Text)
				}
			},
		},
		{
			name:   "non curl command",
			script: "echo hello",
			check: func(t *testing.T, prog *script.Program) {
				cmd := prog.Stmts[0].(*script.Command)
				if cmd.IsCurl {
					t.Fatalf("IsCurl = true, want false")
				}
			},
		},
		{
			name:   "comment only lines skipped",
			script: "// comment\n\nbreak\n",
			check: func(t *testing.T, prog *script.Program) {
				if len(prog.Stmts) != 1 {
					t.Fatalf("stmts = %d, want 1", len(prog.Stmts))
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			prog, err := script.Parse(tt.script)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			tt.check(t, prog)
		})
	}
}

func TestParseFixes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		text  string
		check func(t *testing.T, prog *script.Program)
	}{
		{
			name: "crlf continuation",
			text: "curl https://example/x \\\r\n  -H \"A: b\"\r\n",
			check: func(t *testing.T, prog *script.Program) {
				if len(prog.Stmts) != 1 {
					t.Fatalf("stmts = %d, want 1", len(prog.Stmts))
				}

				cmd := prog.Stmts[0].(*script.Command)
				if strings.Contains(cmd.Text, "\r") || !strings.Contains(cmd.Text, "\n") {
					t.Fatalf("text = %q", cmd.Text)
				}
			},
		},
		{
			name: "blank and comment lines inside continuation",
			text: "curl x \\\n\n// comment\n  -H y\n",
			check: func(t *testing.T, prog *script.Program) {
				if len(prog.Stmts) != 1 {
					t.Fatalf("stmts = %d, want 1", len(prog.Stmts))
				}

				if cmd := prog.Stmts[0].(*script.Command); !strings.Contains(cmd.Text, "-H y") {
					t.Fatalf("text = %q", cmd.Text)
				}
			},
		},
		{
			name: "brace inside quoted subst arg",
			text: `curl ${JQ("a}b")}`,
			check: func(t *testing.T, prog *script.Program) {
				cmd := prog.Stmts[0].(*script.Command)
				if len(cmd.Substs) != 1 || len(cmd.Substs[0].Args) != 1 || cmd.Substs[0].Args[0] != "a}b" {
					t.Fatalf("substs = %+v", cmd.Substs)
				}
			},
		},
		{
			name: "nested parens in subst args",
			text: "curl ${FUNC(A(1,2), 3)}",
			check: func(t *testing.T, prog *script.Program) {
				cmd := prog.Stmts[0].(*script.Command)
				if len(cmd.Substs[0].Args) != 2 {
					t.Fatalf("args = %+v", cmd.Substs[0].Args)
				}
			},
		},
		{
			name: "comment requires space after slashes",
			text: "echo hi //not-comment",
			check: func(t *testing.T, prog *script.Program) {
				cmd := prog.Stmts[0].(*script.Command)
				if !strings.Contains(cmd.Text, "//not-comment") {
					t.Fatalf("text = %q", cmd.Text)
				}
			},
		},
		{
			name: "quote state across continuation",
			text: "X = \"a\\\n//b\"",
			check: func(t *testing.T, prog *script.Program) {
				if _, ok := prog.Stmts[0].(*script.Assign); !ok {
					t.Fatalf("stmt = %T", prog.Stmts[0])
				}
			},
		},
		{
			name: "subst column after trim",
			text: "  curl ${X}",
			check: func(t *testing.T, prog *script.Program) {
				cmd := prog.Stmts[0].(*script.Command)
				if cmd.Substs[0].Col != 6 {
					t.Fatalf("col = %d, want 6", cmd.Substs[0].Col)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			prog, err := script.Parse(tt.text)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			tt.check(t, prog)
		})
	}
}

func TestParseFixesErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
	}{
		{name: "unbalanced parens in subst", text: "${FUNC(a)(b)}"},
		{name: "standalone else", text: "else { break }"},
		{name: "comparison as statement", text: "X == 1"},
		{name: "condition depth", text: "if " + strings.Repeat("!", 40) + "A == 1 { break }"},
		{name: "if nesting depth", text: strings.Repeat("if A == 1 { ", 40) + "break" + strings.Repeat(" }", 40)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, err := script.Parse(tt.text); !errors.Is(err, script.ErrParse) {
				t.Fatalf("err = %v, want ErrParse", err)
			}
		})
	}
}

func TestParseNamedAssert(t *testing.T) {
	t.Parallel()

	prog, err := script.Parse("assert \"HTTP 200\": STATUS == 200\nassert 'id': OUT contains \"x\"\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if len(prog.Stmts) != 2 {
		t.Fatalf("stmts = %d, want 2", len(prog.Stmts))
	}

	first, ok := prog.Stmts[0].(*script.Assert)
	if !ok || first.Name != "HTTP 200" || first.Line != 1 {
		t.Fatalf("first assert = %+v", prog.Stmts[0])
	}

	second, ok := prog.Stmts[1].(*script.Assert)
	if !ok || second.Name != "id" || second.Line != 2 {
		t.Fatalf("second assert = %+v", prog.Stmts[1])
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		line int
	}{
		{name: "unterminated string expr", text: `X = "abc`, line: 1},
		{name: "empty assignment", text: "X =", line: 1},
		{name: "assert without name", text: "assert A == 1", line: 1},
		{name: "assert without colon", text: `assert "x" A == 1`, line: 1},
		{name: "assert empty name", text: `assert "": A == 1`, line: 1},
		{name: "assert empty condition", text: `assert "x":`, line: 1},
		{name: "assert with message", text: `assert "x": A == 1, "msg"`, line: 1},
		{name: "assert with non-string message", text: `assert "x": A == 1, 42`, line: 1},
		{name: "fail without message", text: "fail", line: 1},
		{name: "fail non-string", text: "fail 42", line: 1},
		{name: "if without brace", text: "if A == 1 break", line: 1},
		{name: "if empty cond", text: "if { break }", line: 1},
		{name: "if unclosed", text: "if A == 1 { break", line: 1},
		{name: "if empty block", text: "if A == 1 { }", line: 1},
		{name: "if command inside", text: "if A == 1 { echo hi }", line: 1},
		{name: "if trailing garbage", text: "if A == 1 { break } xyz", line: 1},
		{name: "else without brace", text: "if A == 1 { break } else break", line: 1},
		{name: "else trailing garbage", text: "if A == 1 { break } else { break } zzz", line: 1},
		{name: "unclosed substitution", text: "echo ${VAR", line: 1},
		{name: "empty substitution", text: "echo ${}", line: 1},
		{name: "complex substitution", text: "echo ${VAR:-default}", line: 1},
		{name: "bad substitution func name", text: `echo ${1FN()}`, line: 1},
		{name: "empty subst arg", text: `echo ${FUNC("a",)}`, line: 1},
		{name: "unexpected char in expr", text: "X = $bad", line: 1},
		{name: "unexpected token in expr", text: "X = )", line: 1},
		{name: "call bad arg", text: "X = FUNC(a)", line: 1},
		{name: "call missing paren", text: `X = FUNC("a"`, line: 1},
		{name: "cond missing op", text: "if A { break }", line: 1},
		{name: "cond parens unsupported", text: "if !(A == 1) { break }", line: 1},
		{name: "cond unexpected token", text: "if A == 1 2 { break }", line: 1},
		{name: "exists without name", text: "if exists { break }", line: 1},
		{name: "continuation at end", text: "curl \\", line: 1},
		{name: "error line offset", text: "\n\nX = )", line: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := script.Parse(tt.text)
			if err == nil {
				t.Fatalf("expected error")
			}

			if !errors.Is(err, script.ErrParse) {
				t.Fatalf("err = %v, want ErrParse", err)
			}

			assertParseLine(t, err, tt.line)
		})
	}
}

func assertParseLine(t *testing.T, err error, wantLine int) {
	t.Helper()

	pe := &script.ParseError{}
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *ParseError", err)
	}

	if pe.Line != wantLine {
		t.Fatalf("line = %d, want %d (%v)", pe.Line, wantLine, err)
	}
}

func TestParseAtBaseLine(t *testing.T) {
	t.Parallel()

	prog, err := script.ParseAt("break\ncurl ${URL}", 10)
	if err != nil {
		t.Fatalf("ParseAt: %v", err)
	}

	if prog.Stmts[0].StmtLine() != 10 {
		t.Fatalf("stmt 0 line = %d, want 10", prog.Stmts[0].StmtLine())
	}

	cmd := prog.Stmts[1].(*script.Command)
	if cmd.Line != 11 || cmd.Substs[0].Line != 11 {
		t.Fatalf("stmt 1 lines = %d/%d, want 11", cmd.Line, cmd.Substs[0].Line)
	}

	_, err = script.ParseAt("break\nif A == 1 {", 10)
	if !errors.Is(err, script.ErrParse) {
		t.Fatalf("err = %v, want ErrParse", err)
	}

	assertParseLine(t, err, 11)
}

func TestSubstPositions(t *testing.T) {
	t.Parallel()

	prog, err := script.Parse(`curl -H "A: ${VAR}" ${FUNC("a,b", 2)}`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	cmd := prog.Stmts[0].(*script.Command)
	if len(cmd.Substs) != 2 {
		t.Fatalf("substs = %d, want 2", len(cmd.Substs))
	}

	if cmd.Substs[0].Col != 13 || cmd.Substs[0].Name != "VAR" {
		t.Fatalf("subst 0 = %+v", cmd.Substs[0])
	}

	if cmd.Substs[1].Kind != script.SubstCall || len(cmd.Substs[1].Args) != 2 || cmd.Substs[1].Args[0] != "a,b" {
		t.Fatalf("subst 1 = %+v", cmd.Substs[1])
	}
}

func TestParseExpr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		text    string
		wantErr bool
	}{
		{name: "string", text: `"abc"`},
		{name: "single quoted", text: `'abc'`},
		{name: "number", text: "42"},
		{name: "negative", text: "-1.5"},
		{name: "bool", text: "true"},
		{name: "var ref", text: "STATUS"},
		{name: "call no args", text: "RAND_UUID()"},
		{name: "call args", text: `JQ(".id")`},
		{name: "call multiple", text: `RAND_INT(1, 10)`},
		{name: "trailing token", text: `"a" "b"`, wantErr: true},
		{name: "empty", text: "", wantErr: true},
		{name: "unclosed call", text: `FUNC("a"`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := script.ParseExpr(tt.text, 5)
			if tt.wantErr {
				if !errors.Is(err, script.ErrParse) {
					t.Fatalf("err = %v, want ErrParse", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("ParseExpr: %v", err)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()

	reg := testRegistry(t)
	vars := map[string]struct{}{"API_URL": {}, "USER_ID": {}, "IDEMPODENCY": {}, "COMPANY_ID": {}, "X_CLIENT": {}}

	prog, err := script.Parse(canonicalScript)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if err = script.Validate(prog, vars, reg); err != nil {
		t.Fatalf("Validate canonical: %v", err)
	}

	if err = script.ValidateExpr(&script.Call{Name: "RAND_UUID", Line: 2}, reg); err != nil {
		t.Fatalf("ValidateExpr generator: %v", err)
	}

	existsProg, err := script.Parse("if exists STATUS { break }")
	if err != nil {
		t.Fatalf("Parse exists STATUS: %v", err)
	}

	if err := script.Validate(existsProg, nil, reg); err != nil {
		t.Fatalf("exists STATUS must be valid: %v", err)
	}
}

func TestValidateExtraDoesNotOverrideRegistry(t *testing.T) {
	t.Parallel()

	reg := testRegistry(t)
	extra := map[string]functions.Arity{
		"RAND_UUID": {Min: 1, Max: 2},
		"CUSTOM":    {Min: 1, Max: 1},
	}

	prog, err := script.Parse("X = RAND_UUID()\nY = CUSTOM(\"a\")")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	errs := script.ValidateAllWithExtra(prog, map[string]struct{}{"X": {}, "Y": {}}, reg, extra)
	if len(errs) != 0 {
		t.Fatalf("ValidateAllWithExtra: %v", errs)
	}

	if err := script.ValidateExprWithExtra(&script.Call{Name: "RAND_UUID"}, reg, extra); err != nil {
		t.Fatalf("ValidateExprWithExtra: %v", err)
	}
}

func TestValidateAllCollectsErrors(t *testing.T) {
	t.Parallel()

	reg := testRegistry(t)
	prog, err := script.Parse("X = NOPE()\nY = NOPE2()")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	errs := script.ValidateAll(prog, map[string]struct{}{"X": {}, "Y": {}}, reg)
	if len(errs) != 2 {
		t.Fatalf("errs = %d, want 2: %v", len(errs), errs)
	}

	if errs := script.ValidateAll(nil, nil, reg); len(errs) != 1 {
		t.Fatalf("ValidateAll(nil) = %v", errs)
	}

	if err := script.ValidateExpr(nil, reg); err == nil {
		t.Fatalf("ValidateExpr(nil) must fail")
	}
}

func TestValidateErrors(t *testing.T) {
	t.Parallel()

	reg := testRegistry(t)

	tests := []struct {
		name string
		text string
		vars map[string]struct{}
		line int
	}{
		{name: "undefined var in assign", text: "X = 1", vars: map[string]struct{}{}, line: 1},
		{name: "undefined var in expr", text: "Y = FOO", vars: map[string]struct{}{"Y": {}}, line: 1},
		{name: "undefined var in subst", text: "curl ${NOPE}", vars: map[string]struct{}{}, line: 1},
		{name: "undefined var in exists", text: "if exists NOPE { break }", vars: map[string]struct{}{}, line: 1},
		{name: "unknown function", text: "X = NOPE()", vars: map[string]struct{}{"X": {}}, line: 1},
		{name: "unknown function subst", text: "curl ${NOPE()}", vars: map[string]struct{}{}, line: 1},
		{name: "wrong arity", text: "X = RAND_INT(1)", vars: map[string]struct{}{"X": {}}, line: 1},
		{name: "header arity", text: `X = HEADER()`, vars: map[string]struct{}{"X": {}}, line: 1},
		{name: "header bad arity subst", text: `curl ${HEADER("a", "b")}`, vars: map[string]struct{}{}, line: 1},
		{name: "assign to builtin", text: "STATUS = 200", vars: map[string]struct{}{"STATUS": {}}, line: 1},
		{name: "invalid regexp", text: `if OUT matches "[" { break }`, vars: map[string]struct{}{}, line: 1},
		{name: "error line 2", text: "break\nX = NOPE()", vars: map[string]struct{}{"X": {}}, line: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			prog, err := script.Parse(tt.text)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			err = script.Validate(prog, tt.vars, reg)
			if !errors.Is(err, script.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}

			ve := &script.ValidationError{}
			if !errors.As(err, &ve) {
				t.Fatalf("err = %v, want *ValidationError", err)
			}

			if ve.Line != tt.line {
				t.Fatalf("line = %d, want %d (%v)", ve.Line, tt.line, err)
			}
		})
	}
}

func TestValidateExprErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		expr script.Expr
	}{
		{name: "unknown function", expr: &script.Call{Name: "NOPE", Line: 3}},
		{name: "wrong arity", expr: &script.Call{Name: "RAND_INT", Args: []string{"1"}, Line: 3}},
		{name: "header not allowed in vars", expr: &script.Call{Name: "HEADER", Args: []string{"X"}, Line: 3}},
		{name: "var ref not allowed", expr: &script.VarRef{Name: "OTHER", Line: 3}},
	}

	headerReg := testRegistry(t)
	if err := headerReg.Register("HEADER", func(string) string { return "" }); err != nil {
		t.Fatalf("register HEADER: %v", err)
	}

	headerTests := append([]struct {
		name string
		expr script.Expr
	}{}, tests...)
	headerTests = append(headerTests, struct {
		name string
		expr script.Expr
	}{name: "registered HEADER still rejected", expr: &script.Call{Name: "HEADER", Args: []string{"X"}, Line: 3}})

	for _, tt := range headerTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := script.ValidateExpr(tt.expr, headerReg)
			if !errors.Is(err, script.ErrValidation) {
				t.Fatalf("err = %v, want ErrValidation", err)
			}

			ve := &script.ValidationError{}
			if !errors.As(err, &ve) || ve.Line != 3 {
				t.Fatalf("err = %v, want line 3", err)
			}
		})
	}
}
