package compiler

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/andrdru/reqpad/internal/script"
)

func evalExpr(expr script.Expr, target string, failReturn int) ([]string, error) {
	switch e := expr.(type) {
	case *script.Literal:
		return []string{target + "=" + shQuote(e.Value)}, nil
	case *script.VarRef:
		return []string{target + "=" + shellVarRef(e.Name)}, nil
	case *script.Call:
		return evalCall(e, target, failReturn)
	default:
		return nil, fmt.Errorf("compiler.evalExpr: %w: unsupported expression %T", ErrCompile, expr)
	}
}

func evalCall(call *script.Call, target string, failReturn int) ([]string, error) {
	if call.Name == headerFuncName {
		if len(call.Args) != 1 {
			return nil, fmt.Errorf("compiler.evalCall: %w: HEADER expects 1 argument, got %d", ErrCompile, len(call.Args))
		}

		return []string{target + "=$(req_header " + shQuote(call.Args[0]) + ")"}, nil
	}

	lines := []string{
		"if ! req_call " + callArgs(call) + "; then",
		"  req_step_fail " + shQuote("function "+call.Name+" failed"),
		"  return " + strconv.Itoa(failReturn),
		"fi",
		target + `="$REQ_CALL_RESULT"`,
	}

	return lines, nil
}

func callArgs(call *script.Call) string {
	parts := make([]string, 0, len(call.Args)+1)
	parts = append(parts, shQuote(call.Name))

	for _, arg := range call.Args {
		parts = append(parts, shQuote(arg))
	}

	return strings.Join(parts, " ")
}

func shellVarRef(name string) string {
	switch name {
	case "STATUS":
		return `"${REQ_STATUS}"`
	case "OUT":
		return `"${REQ_OUT}"`
	case "EXIT":
		return `"${REQ_EXIT}"`
	default:
		return `"${` + name + `-}"`
	}
}

func (g *gen) buildCond(cond script.Cond) (string, error) {
	switch c := cond.(type) {
	case *script.Compare:
		return g.buildCompare(c)
	case *script.And:
		left, err := g.buildCond(c.Left)
		if err != nil {
			return "", err
		}

		right, err := g.buildCond(c.Right)
		if err != nil {
			return "", err
		}

		fn := g.nextCondFunc()
		fmt.Fprintf(&g.condFuncs, `%s() {
  local req_crc
  %s
  req_crc=$?
  if (( req_crc == 3 )); then
    return 2
  fi
  if (( req_crc != 0 )); then
    return 1
  fi
  %s
  return $?
}

`, fn, left, right)

		return fn, nil
	case *script.Or:
		left, err := g.buildCond(c.Left)
		if err != nil {
			return "", err
		}

		right, err := g.buildCond(c.Right)
		if err != nil {
			return "", err
		}

		fn := g.nextCondFunc()
		fmt.Fprintf(&g.condFuncs, `%s() {
  local req_crc
  %s
  req_crc=$?
  if (( req_crc == 3 )); then
    return 2
  fi
  if (( req_crc == 0 )); then
    return 0
  fi
  %s
  return $?
}

`, fn, left, right)

		return fn, nil
	case *script.Not:
		inner, err := g.buildCond(c.Inner)
		if err != nil {
			return "", err
		}

		fn := g.nextCondFunc()
		fmt.Fprintf(&g.condFuncs, `%s() {
  local req_crc
  %s
  req_crc=$?
  if (( req_crc == 3 )); then
    return 2
  fi
  if (( req_crc == 0 )); then
    return 1
  fi
  return 0
}

`, fn, inner)

		return fn, nil
	case *script.Exists:
		fn := g.nextCondFunc()
		if script.IsBuiltinVar(c.Name) {
			fmt.Fprintf(&g.condFuncs, "%s() {\n  true\n}\n\n", fn)
		} else {
			fmt.Fprintf(&g.condFuncs, "%s() {\n  [[ -n \"${%s+x}\" ]]\n}\n\n", fn, c.Name)
		}

		return fn, nil
	default:
		return "", fmt.Errorf("compiler.buildCond: %w: unsupported condition %T", ErrCompile, cond)
	}
}

func (g *gen) nextCondFunc() string {
	id := g.condSeq
	g.condSeq++

	return fmt.Sprintf("req_cond_%d", id)
}

func (g *gen) buildCompare(c *script.Compare) (string, error) {
	fn := g.nextCondFunc()

	leftLines, err := evalExpr(c.Left, "REQ_L", 3)
	if err != nil {
		return "", err
	}

	rightLines, err := evalExpr(c.Right, "REQ_R", 3)
	if err != nil {
		return "", err
	}

	body := make([]string, 0, len(leftLines)+len(rightLines)+1)
	body = append(body, leftLines...)
	body = append(body, rightLines...)

	var check string

	switch c.Op {
	case "==", "!=", "<", "<=", ">", ">=":
		check = fmt.Sprintf(`  if req_is_int "$REQ_L" && req_is_int "$REQ_R"; then
    REQ_LD=$(req_dec "$REQ_L")
    REQ_RD=$(req_dec "$REQ_R")
    if (( ${#REQ_LD} <= 18 )) && (( ${#REQ_RD} <= 18 )); then
      (( REQ_LD %s REQ_RD ))
    else
      %s
    fi
  else
    %s
  fi`, c.Op, indentLines(stringTest(c.Op, "REQ_L", "REQ_R"), "      "),
			indentLines(stringTest(c.Op, "REQ_L", "REQ_R"), "    "))
	case "contains":
		check = `  [[ "$REQ_L" == *"$REQ_R"* ]]`
	case "matches":
		check = `  [[ "$REQ_L" =~ $REQ_R ]]`
	default:
		return "", fmt.Errorf("compiler.buildCompare: %w: unsupported operator %q", ErrCompile, c.Op)
	}

	var sb strings.Builder

	fmt.Fprintf(&sb, "%s() {\n  local REQ_L REQ_R REQ_LD REQ_RD\n", fn)

	for _, line := range body {
		sb.WriteString("  " + line + "\n")
	}

	sb.WriteString(check + "\n}\n\n")

	g.condFuncs.WriteString(sb.String())

	return fn, nil
}

func indentLines(text, pad string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = pad + lines[i]
	}

	return strings.Join(lines, "\n")
}

func stringTest(op, left, right string) string {
	switch op {
	case "==":
		return fmt.Sprintf(`[[ "$%s" == "$%s" ]]`, left, right)
	case "!=":
		return fmt.Sprintf(`[[ "$%s" != "$%s" ]]`, left, right)
	case "<":
		return fmt.Sprintf(`[[ "$%s" < "$%s" ]]`, left, right)
	case ">":
		return fmt.Sprintf(`[[ "$%s" > "$%s" ]]`, left, right)
	case "<=":
		return fmt.Sprintf(`[[ "$%s" < "$%s" || "$%s" == "$%s" ]]`, left, right, left, right)
	case ">=":
		return fmt.Sprintf(`[[ "$%s" > "$%s" || "$%s" == "$%s" ]]`, left, right, left, right)
	default:
		return "false"
	}
}
