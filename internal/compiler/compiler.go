package compiler

import (
	"errors"
	"fmt"
	"strings"

	"github.com/andrdru/reqpad/internal/scenario"
	"github.com/andrdru/reqpad/internal/script"
)

const (
	headerFuncName   = "HEADER"
	cacheKeyFormat   = "step:%s:line:%d:%d"
	stepVarKeyFormat = "step:%s:var:%s"
)

// ErrInvalidScenario signals a nil scenario passed to Compile.
var ErrInvalidScenario = errors.New("invalid scenario")

// ErrCompile signals an internal compilation error.
var ErrCompile = errors.New("compile error")

// Options customizes compilation.
type Options struct {
	EntrypointFuncs   []string // names of scenario entrypoint functions
	StartStep         string   // scenario step to start from; empty runs from the first step
	PauseBetweenSteps bool     // pause after each step until the control pipe receives a line
}

type gen struct {
	prelude   strings.Builder
	steps     strings.Builder
	condFuncs strings.Builder

	sc    *scenario.Scenario
	top   map[string]struct{}
	step  string
	subst map[string]string

	programs        map[int]*script.Program
	entrypointFuncs []string
	startIdx        int
	pauseSteps      bool
	callSeq         int
	condSeq         int
	cmdSeq          int
}

// Compile compiles a scenario into a bash script that emits JSONL events to fd 3.
func Compile(sc *scenario.Scenario, opts Options) (string, error) {
	if sc == nil {
		return "", fmt.Errorf("compiler.Compile: %w", ErrInvalidScenario)
	}

	if len(opts.EntrypointFuncs) > 0 && sc.Entrypoint == "" {
		return "", fmt.Errorf("compiler.Compile: %w: entrypoint functions without entrypoint", ErrCompile)
	}

	startIdx, err := stepIndex(sc, opts.StartStep)
	if err != nil {
		return "", fmt.Errorf("compiler.Compile: %w", err)
	}

	g := &gen{
		sc:              sc,
		top:             make(map[string]struct{}, len(sc.Vars)),
		programs:        make(map[int]*script.Program, len(sc.Steps)),
		entrypointFuncs: opts.EntrypointFuncs,
		startIdx:        startIdx,
		pauseSteps:      opts.PauseBetweenSteps,
	}

	for i := range sc.Vars {
		g.top[sc.Vars[i].Name] = struct{}{}
	}

	for i := range sc.Steps {
		step := &sc.Steps[i]
		if step.Program != nil {
			g.programs[i] = step.Program

			continue
		}

		prog, err := script.ParseAt(step.Script, step.ScriptLine)
		if err != nil {
			return "", fmt.Errorf("compiler.Compile: step %s: %w", step.Name, err)
		}

		g.programs[i] = prog
	}

	g.prelude.WriteString(scriptPrelude)
	g.writeEntrypointDispatch()
	g.writeTopVars()

	for i := range sc.Steps {
		if err := g.compileStep(&sc.Steps[i], i+1); err != nil {
			return "", err
		}
	}

	var out strings.Builder

	out.WriteString(g.prelude.String())
	out.WriteString(g.steps.String())
	out.WriteString(g.condFuncs.String())
	g.writeMain(&out)

	return out.String(), nil
}

func stepIndex(sc *scenario.Scenario, name string) (int, error) {
	if name == "" {
		return 0, nil
	}

	for i := range sc.Steps {
		if sc.Steps[i].Name == name {
			return i, nil
		}
	}

	return 0, fmt.Errorf("%w: unknown start step %q", ErrCompile, name)
}

func (g *gen) writeEntrypointDispatch() {
	g.prelude.WriteString("req_is_entrypoint() {\n")

	if len(g.entrypointFuncs) > 0 {
		patterns := make([]string, 0, len(g.entrypointFuncs))
		for _, name := range g.entrypointFuncs {
			patterns = append(patterns, shQuote(name))
		}

		fmt.Fprintf(&g.prelude, "  case \"$1\" in\n    %s) return 0 ;;\n  esac\n", strings.Join(patterns, "|"))
	}

	g.prelude.WriteString("  return 1\n}\n\n")
}

func (g *gen) writeTopVars() {
	for i := range g.sc.Vars {
		v := &g.sc.Vars[i]
		def := ""

		if v.Kind == scenario.VarLiteral || v.Kind == scenario.VarEnum {
			def = v.Literal
		}

		fmt.Fprintf(&g.prelude, "if [[ -z \"${%s+x}\" ]]; then %s=%s; fi\nexport %s\n", v.Name, v.Name, shQuote(def), v.Name)
	}

	g.prelude.WriteString("\n")
}

func (g *gen) compileStep(step *scenario.Step, idx int) error {
	g.step = step.Name
	g.subst = make(map[string]string)
	g.callSeq = 0

	prog := g.programs[idx-1]

	g.collectSubstCalls(prog.Stmts)

	fn := fmt.Sprintf("req_step_%d", idx)

	fmt.Fprintf(&g.steps, "%s() {\n", fn)
	fmt.Fprintf(&g.steps, "  REQ_STEP=%s\n", shQuote(step.Name))
	g.steps.WriteString("  REQ_OUT=\"\"\n  REQ_STATUS=\"\"\n  REQ_EXIT=0\n  REQ_HEADERS=\"\"\n  REQ_BODY=\"\"\n  req_sync_stdin\n")
	fmt.Fprintf(&g.steps, "  req_emit_step_started %d\n", step.Line)

	g.writeStepVars(step.Vars)

	for _, stmt := range prog.Stmts {
		if err := g.stmt(stmt); err != nil {
			return fmt.Errorf("compiler.Compile: step %s: %w", step.Name, err)
		}
	}

	g.steps.WriteString("  req_emit_step_done 'done' ''\n  return 0\n}\n\n")

	return nil
}

func (g *gen) collectSubstCalls(stmts []script.Stmt) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *script.Command:
			for _, sub := range s.Substs {
				if sub.Kind != script.SubstCall {
					continue
				}

				posKey := posKey(sub.Line, sub.Col)
				if _, ok := g.subst[posKey]; ok {
					continue
				}

				g.callSeq++
				g.subst[posKey] = fmt.Sprintf("REQ_FN_%d", g.callSeq)
			}
		case *script.If:
			g.collectSubstCalls(s.Then)
			g.collectSubstCalls(s.Else)
		}
	}
}

func posKey(line, col int) string {
	return fmt.Sprintf("%d:%d", line, col)
}

func (g *gen) writeStepVars(vars []scenario.Var) {
	for i := range vars {
		v := &vars[i]

		switch {
		case v.Kind == scenario.VarGenerator && v.Expr != nil:
			call, ok := v.Expr.(*script.Call)
			if !ok {
				continue
			}

			key := fmt.Sprintf(stepVarKeyFormat, g.step, v.Name)
			fmt.Fprintf(&g.steps, "  if ! req_fn %s %s; then\n", shQuote(key), callArgs(call))
			fmt.Fprintf(&g.steps, "    req_step_fail %s\n", shQuote("generator "+call.Name+" failed"))
			g.steps.WriteString("    return 1\n  fi\n")
			fmt.Fprintf(&g.steps, "  %s=\"$REQ_FN_RESULT\"\n", v.Name)
		case v.Kind == scenario.VarLiteral || v.Kind == scenario.VarEnum:
			fmt.Fprintf(&g.steps, "  %s=%s\n", v.Name, shQuote(v.Literal))
		default:
			fmt.Fprintf(&g.steps, "  %s=\"\"\n", v.Name)
		}

		fmt.Fprintf(&g.steps, "  export %s\n", v.Name)
	}
}

func (g *gen) stmt(stmt script.Stmt) error {
	switch s := stmt.(type) {
	case *script.Command:
		return g.command(s)
	case *script.Assign:
		return g.assign(s)
	case *script.Assert:
		return g.assert(s)
	case *script.Break:
		g.steps.WriteString("  req_emit_step_done 'stopped' ''\n  return 0\n")

		return nil
	case *script.Fail:
		fmt.Fprintf(&g.steps, "  req_step_fail %s\n  return 1\n", shQuote(s.Message))

		return nil
	case *script.If:
		return g.ifStmt(s)
	default:
		return fmt.Errorf("compiler.stmt: %w: unsupported statement %T", ErrCompile, stmt)
	}
}

func (g *gen) assign(s *script.Assign) error {
	lines, err := evalExpr(s.Value, "req_val", 1)
	if err != nil {
		return err
	}

	g.writeLines(lines)

	top := 0
	if _, ok := g.top[s.Name]; ok {
		top = 1
	}

	fmt.Fprintf(&g.steps, "  %s=$req_val\n  export %s\n", s.Name, s.Name)
	fmt.Fprintf(&g.steps, "  req_emit_var_set %s \"$req_val\" %d %d\n", shQuote(s.Name), s.Line, top)

	return nil
}

func (g *gen) assert(s *script.Assert) error {
	cond, err := g.buildCond(s.Cond)
	if err != nil {
		return err
	}

	fmt.Fprintf(&g.steps, "  %s\n  req_crc=$?\n", cond)
	g.writeConditionCheck()
	g.steps.WriteString("  if (( req_crc == 0 )); then\n")
	fmt.Fprintf(&g.steps, "    req_emit_assert 1 %s %d\n", shQuote(s.Name), s.Line)
	g.steps.WriteString("  else\n")
	fmt.Fprintf(&g.steps, "    req_emit_assert 0 %s %d\n", shQuote(s.Name), s.Line)
	fmt.Fprintf(&g.steps, "    req_step_fail %s\n", shQuote(fmt.Sprintf("assertion %q failed", s.Name)))
	g.steps.WriteString("    return 1\n  fi\n")

	return nil
}

func (g *gen) ifStmt(s *script.If) error {
	cond, err := g.buildCond(s.Cond)
	if err != nil {
		return err
	}

	fmt.Fprintf(&g.steps, "  %s\n  req_crc=$?\n", cond)
	g.writeConditionCheck()
	g.steps.WriteString("  if (( req_crc == 0 )); then\n")

	for _, inner := range s.Then {
		if err := g.stmt(inner); err != nil {
			return err
		}
	}

	if len(s.Else) > 0 {
		g.steps.WriteString("  else\n")

		for _, inner := range s.Else {
			if err := g.stmt(inner); err != nil {
				return err
			}
		}
	}

	g.steps.WriteString("  fi\n")

	return nil
}

type quoteState int

const (
	quoteUnknown quoteState = 0
	quoteNone    quoteState = 1
	quoteSingle  quoteState = 2
	quoteDouble  quoteState = 3
)

func (g *gen) command(s *script.Command) error {
	cmdText := s.Text
	substs := s.Substs

	var execCode strings.Builder

	dispLines := []string{`req_disp=""`}
	headerLines := make([]string, 0)
	callLines := make([]string, 0)
	pos := 0
	state := quoteNone

	appendDispLiteral := func(literal string) {
		if literal == "" {
			return
		}

		dispLines = append(dispLines, "req_disp+="+shQuote(literal))
	}

	for i := range substs {
		sub := substs[i]
		literal := cmdText[pos:sub.Start]

		displayLiteral := literal
		if pos == 0 && s.IsCurl {
			literal = injectCurlFlags(literal)
		}

		execCode.WriteString(literal)
		appendDispLiteral(displayLiteral)

		nextState, err := scanQuoteState(displayLiteral, state)
		if err != nil {
			return err
		}

		state = nextState

		var ref string

		switch sub.Kind {
		case script.SubstVar:
			ref = rawVarName(sub.Name)
		case script.SubstCall:
			ref = g.subst[posKey(sub.Line, sub.Col)]

			if sub.Name == headerFuncName {
				if len(sub.Args) == 1 {
					headerLines = append(headerLines, ref+"=$(req_header "+shQuote(sub.Args[0])+")")
				}
			} else {
				callLines = append(callLines, g.inlineCallLines(sub, ref)...)
			}
		default:
			return fmt.Errorf("compiler.command: %w: unknown substitution kind", ErrCompile)
		}

		switch state {
		case quoteSingle:
			execCode.WriteString(`'"${` + ref + `}"'`)
		case quoteDouble:
			execCode.WriteString(`${` + ref + `}`)
		default:
			execCode.WriteString(`"${` + ref + `}"`)
		}

		dispLines = append(dispLines, `req_disp+="${`+ref+`}"`)
		pos = sub.End
	}

	tail := cmdText[pos:]
	execCode.WriteString(tail)
	appendDispLiteral(tail)

	g.cmdSeq++
	headerFile := fmt.Sprintf("$REQ_TMPDIR/headers_%d", g.cmdSeq)
	bodyFile := fmt.Sprintf("$REQ_TMPDIR/body_%d", g.cmdSeq)
	stderrFile := fmt.Sprintf("$REQ_TMPDIR/stderr_%d", g.cmdSeq)

	g.writeLines(headerLines)

	if s.IsCurl {
		fmt.Fprintf(&g.steps, "  REQ_HEADERS=%s\n  REQ_BODY=%s\n", headerFile, bodyFile)
	}

	g.writeLines(callLines)
	g.writeLines(dispLines)

	fmt.Fprintf(&g.steps, "  req_emit_request %d \"$req_disp\"\n", s.Line)

	code := strings.TrimSpace(execCode.String())

	if s.IsCurl {
		fmt.Fprintf(&g.steps, "  REQ_STATUS=$(\n  (\n%s\n  ) 2>%s\n  )\n  REQ_EXIT=$?\n", code, stderrFile)
		writeReadFile(&g.steps, "REQ_STDERR", stderrFile)
		g.steps.WriteString("  REQ_OUT=\"\"\n  if [[ -f \"$REQ_BODY\" ]]; then REQ_OUT=$(cat \"$REQ_BODY\"); fi\n")
		writeReadFile(&g.steps, "REQ_HEADERS_TEXT", `"$REQ_HEADERS"`)
		g.steps.WriteString("  req_sync_stdin\n")
		g.steps.WriteString("  req_emit_response_curl \"$REQ_STATUS\" \"$REQ_EXIT\" \"$REQ_OUT\" \"$REQ_HEADERS_TEXT\" \"$REQ_STDERR\"\n")
		g.writeCommandCheck("  ")

		return nil
	}

	fmt.Fprintf(&g.steps, "  REQ_OUT=$(\n  (\n%s\n  ) 2>%s\n  )\n  REQ_EXIT=$?\n", code, stderrFile)
	writeReadFile(&g.steps, "REQ_STDERR", stderrFile)
	g.steps.WriteString("  req_sync_stdin\n")
	g.steps.WriteString("  req_emit_response_cmd \"$REQ_EXIT\" \"$REQ_OUT\" \"$REQ_STDERR\"\n")
	g.writeCommandCheck("  ")

	return nil
}

func writeReadFile(sb *strings.Builder, varName, path string) {
	fmt.Fprintf(sb, "  %s=\"\"\n  if [[ -f %s ]]; then %s=$(cat %s); fi\n", varName, path, varName, path)
}

func (g *gen) inlineCallLines(sub script.Subst, varName string) []string {
	call := &script.Call{Name: sub.Name, Args: sub.Args, Line: sub.Line}
	key := fmt.Sprintf(cacheKeyFormat, g.step, sub.Line, sub.Col)

	return []string{
		"if ! req_fn " + shQuote(key) + " " + callArgs(call) + "; then",
		"  req_step_fail " + shQuote("function "+sub.Name+" failed"),
		"  return 1",
		"fi",
		varName + `="$REQ_FN_RESULT"`,
	}
}

func rawVarName(name string) string {
	switch name {
	case "STATUS":
		return "REQ_STATUS"
	case "OUT":
		return "REQ_OUT"
	case "EXIT":
		return "REQ_EXIT"
	default:
		return name
	}
}

func (g *gen) writeConditionCheck() {
	g.steps.WriteString("  if (( req_crc == 3 )); then\n    return 1\n  fi\n")
	g.steps.WriteString("  if (( req_crc > 1 )); then\n    req_step_fail \"condition evaluation failed\"\n    return 1\n  fi\n")
}

func (g *gen) writeCommandCheck(indent string) {
	fmt.Fprintf(&g.steps, "%sif (( REQ_EXIT != 0 )); then\n", indent)
	fmt.Fprintf(&g.steps, "%s  req_step_fail \"command failed (exit $REQ_EXIT)\"\n", indent)
	fmt.Fprintf(&g.steps, "%s  return 1\n%s fi\n", indent, indent)
}

func (g *gen) writeLines(lines []string) {
	const indent = "  "

	for _, line := range lines {
		g.steps.WriteString(indent + line + "\n")
	}
}

func (g *gen) writeMain(out *strings.Builder) {
	for i := g.startIdx; i < len(g.sc.Steps); i++ {
		fmt.Fprintf(out, "if req_step_%d; then :; else req_emit_run_done failed; exit 1; fi\n", i+1)

		if g.pauseSteps && i+1 < len(g.sc.Steps) {
			fmt.Fprintf(out, "req_pause %s\n", shQuote(g.sc.Steps[i].Name))
		}
	}

	out.WriteString("req_emit_run_done success\n")
}

func scanQuoteState(s string, st quoteState) (quoteState, error) {
	for i := 0; i < len(s); i++ {
		ch := s[i]

		switch st {
		case quoteNone:
			switch ch {
			case '\\':
				if i+1 >= len(s) {
					return st, fmt.Errorf("compiler.scanQuoteState: %w: dangling backslash before substitution", ErrCompile)
				}

				i++
			case '\'':
				st = quoteSingle
			case '"':
				st = quoteDouble
			case '$':
				if i+1 < len(s) && (s[i+1] == '\'' || s[i+1] == '"') {
					return st, fmt.Errorf("compiler.scanQuoteState: %w: ANSI-C quoting is not supported", ErrCompile)
				}
			case '<':
				if i+1 < len(s) && s[i+1] == '<' {
					return st, fmt.Errorf("compiler.scanQuoteState: %w: heredoc/herestring is not supported", ErrCompile)
				}
			}
		case quoteSingle:
			if ch == '\'' {
				st = quoteNone
			}
		case quoteDouble:
			switch ch {
			case '\\':
				if i+1 >= len(s) {
					return st, fmt.Errorf("compiler.scanQuoteState: %w: dangling backslash before substitution", ErrCompile)
				}

				i++
			case '"':
				st = quoteNone
			}
		}
	}

	return st, nil
}

const scriptPrelude = `#!/usr/bin/env bash
set -o pipefail

REQ_STEP=""
REQ_STATUS=""
REQ_OUT=""
REQ_EXIT=0
REQ_ERR=""
REQ_HEADERS=""
REQ_BODY=""
REQ_TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/reqpad.XXXXXX")
REQ_STDIN_FILE="$REQ_TMPDIR/stdin"
trap 'rm -rf "$REQ_TMPDIR"' EXIT
REQ_CACHE_KEYS=()
REQ_CACHE_VALS=()
printf '' > "$REQ_STDIN_FILE"

req_sync_stdin() {
  printf '%s' "$REQ_OUT" > "$REQ_STDIN_FILE"
}

req_dec() {
  local s="$1"

  if [[ "$s" == -* ]]; then
    printf '%s' "-$((10#${s#-}))"
  else
    printf '%s' "$((10#$s))"
  fi
}

req_json_esc() {
  local out
  out=$(printf '%s' "$1" | tr -d '\000-\010\013\014\016-\037')
  out="${out//\\/\\\\}"
  out="${out//\"/\\\"}"
  out="${out//$'\n'/\\n}"
  out="${out//$'\r'/\\r}"
  out="${out//$'\t'/\\t}"
  printf '%s' "$out"
}

req_emit_step_started() {
  printf '{"type":"step_started","step":"%s","line":%s}\n' "$(req_json_esc "$REQ_STEP")" "$1" >&3
}

req_emit_step_done() {
  printf '{"type":"step_done","step":"%s","status":"%s","error":"%s"}\n' "$(req_json_esc "$REQ_STEP")" "$1" "$(req_json_esc "$2")" >&3
}

req_emit_request() {
  printf '{"type":"request","step":"%s","line":%s,"command":"%s"}\n' "$(req_json_esc "$REQ_STEP")" "$1" "$(req_json_esc "$2")" >&3
}

req_emit_response_curl() {
  local status="$1"

  if [[ ! "$status" =~ ^[0-9]+$ ]]; then
    status=0
  fi

  printf '{"type":"response","step":"%s","kind":"curl","status":%s,"exit":%s,"body":"%s","headers":"%s","stderr":"%s"}\n' \
    "$(req_json_esc "$REQ_STEP")" "$status" "$2" "$(req_json_esc "$3")" "$(req_json_esc "$4")" "$(req_json_esc "$5")" >&3
}

req_emit_response_cmd() {
  printf '{"type":"response","step":"%s","kind":"command","exit":%s,"out":"%s","stderr":"%s"}\n' \
    "$(req_json_esc "$REQ_STEP")" "$1" "$(req_json_esc "$2")" "$(req_json_esc "$3")" >&3
}

req_emit_var_set() {
  local top=false

  if [[ "$4" == "1" ]]; then
    top=true
  fi

  printf '{"type":"var_set","step":"%s","name":"%s","value":"%s","line":%s,"top":%s}\n' \
    "$(req_json_esc "$REQ_STEP")" "$(req_json_esc "$1")" "$(req_json_esc "$2")" "$3" "$top" >&3
}

req_emit_assert() {
  local passed=false

  if [[ "$1" == "1" ]]; then
    passed=true
  fi

  printf '{"type":"assert","step":"%s","name":"%s","passed":%s,"line":%s}\n' \
    "$(req_json_esc "$REQ_STEP")" "$(req_json_esc "$2")" "$passed" "$3" >&3
}

req_emit_run_done() {
  printf '{"type":"run_done","status":"%s","error":"%s"}\n' "$1" "$(req_json_esc "$REQ_ERR")" >&3
}

req_step_fail() {
  REQ_ERR="$1"
  req_emit_step_done "failed" "$1"
}

req_pause() {
  printf '{"type":"step_paused","step":"%s"}\n' "$(req_json_esc "$1")" >&3
  if ! read -r _ <&4; then
    exit 1
  fi
}

req_run_fn() {
  local name="$1"
  shift

  if req_is_entrypoint "$name"; then
    "$REQ_ENTRYPOINT" __fn "$name" "$@"
    return $?
  fi

  "$REQ_BIN" __fn "$name" "$@"
}

req_cache_get() {
  local key="$1"
  local i

  for ((i = 0; i < ${#REQ_CACHE_KEYS[@]}; i++)); do
    if [[ "${REQ_CACHE_KEYS[$i]}" == "$key" ]]; then
      REQ_FN_RESULT="${REQ_CACHE_VALS[$i]}"
      return 0
    fi
  done

  return 1
}

req_cache_put() {
  local idx="${#REQ_CACHE_KEYS[@]}"
  REQ_CACHE_KEYS[$idx]="$1"
  REQ_CACHE_VALS[$idx]="$2"
}

req_fn() {
  local key="$1"
  shift

  if req_cache_get "$key"; then
    return 0
  fi

  local val
  if ! val=$(req_run_fn "$@" < "$REQ_STDIN_FILE"); then
    return 1
  fi

  req_cache_put "$key" "$val"
  REQ_FN_RESULT="$val"
  return 0
}

req_call() {
  local val
  if ! val=$(req_run_fn "$@" < "$REQ_STDIN_FILE"); then
    return 1
  fi

  REQ_CALL_RESULT="$val"
  return 0
}

req_lower() {
  printf '%s' "$1" | tr '[:upper:]' '[:lower:]'
}

req_header() {
  local name
  name=$(req_lower "$1")
  local line key val

  if [[ ! -f "$REQ_HEADERS" ]]; then
    return 0
  fi

  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    key="${line%%:*}"
    key=$(req_lower "$key")

    if [[ "$key" == "$name" ]]; then
      val="${line#*:}"
      val="${val#"${val%%[![:space:]]*}"}"
      printf '%s' "$val"
      return 0
    fi
  done < "$REQ_HEADERS"
}

req_is_int() {
  [[ "$1" =~ ^-?[0-9]+$ ]]
}

`
