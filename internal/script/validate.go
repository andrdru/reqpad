package script

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/andrdru/reqpad/functions"
)

const headerFuncName = "HEADER"

var builtinVars = map[string]struct{}{
	"STATUS": {},
	"OUT":    {},
	"EXIT":   {},
}

var reservedWords = map[string]struct{}{
	"if":           {},
	"else":         {},
	"assert":       {},
	"break":        {},
	"fail":         {},
	"exists":       {},
	"contains":     {},
	"matches":      {},
	"true":         {},
	"false":        {},
	headerFuncName: {},
}

// IsBuiltinVar reports whether name is a builtin DSL variable (STATUS, OUT or EXIT).
func IsBuiltinVar(name string) bool {
	_, ok := builtinVars[name]

	return ok
}

var stdFuncNames = builtinNameSet()

func builtinNameSet() map[string]struct{} {
	names := functions.BuiltinNames()

	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}

	return set
}

// IsStdFuncName reports whether name is a registered built-in function name.
func IsStdFuncName(name string) bool {
	_, ok := stdFuncNames[name]

	return ok
}

var reservedEnv = map[string]struct{}{
	"PATH":     {},
	"TMPDIR":   {},
	"BASH_ENV": {},
	"HOME":     {},
	"IFS":      {},
	"SHELL":    {},
}

// IsReservedWord reports whether name cannot be used as a scenario variable name.
func IsReservedWord(name string) bool {
	if _, ok := builtinVars[name]; ok {
		return true
	}

	if _, ok := reservedWords[name]; ok {
		return true
	}

	if IsStdFuncName(name) {
		return true
	}

	if strings.HasPrefix(name, "REQ_") || strings.HasPrefix(name, "req_") {
		return true
	}

	_, ok := reservedEnv[name]

	return ok
}

// Validate checks variable references, function names and arity, returning the first error.
// A nil registry is treated as empty: all function calls are unknown.
func Validate(prog *Program, vars map[string]struct{}, reg *functions.Registry) error {
	errs := ValidateAll(prog, vars, reg)
	if len(errs) > 0 {
		return errs[0]
	}

	return nil
}

// ValidateAll checks the program and returns every validation error found.
// A nil registry is treated as empty: all function calls are unknown.
func ValidateAll(prog *Program, vars map[string]struct{}, reg *functions.Registry) []error {
	return ValidateAllWithExtra(prog, vars, reg, nil)
}

// ValidateAllWithExtra is ValidateAll with additional function arities, e.g. from an entrypoint.
func ValidateAllWithExtra(
	prog *Program,
	vars map[string]struct{},
	reg *functions.Registry,
	extra map[string]functions.Arity,
) []error {
	if prog == nil {
		return []error{&ValidationError{Line: 0, Msg: "nil program"}}
	}

	v := &validator{
		vars:      vars,
		arities:   mergeArities(reg, extra),
		allowRefs: true,
	}

	for _, stmt := range prog.Stmts {
		v.stmt(stmt)
	}

	return v.errs
}

// ValidateExpr checks a standalone expression such as a var generator declaration.
func ValidateExpr(expr Expr, reg *functions.Registry) error {
	return ValidateExprWithExtra(expr, reg, nil)
}

// ValidateExprWithExtra is ValidateExpr with additional function arities, e.g. from an entrypoint.
func ValidateExprWithExtra(expr Expr, reg *functions.Registry, extra map[string]functions.Arity) error {
	if expr == nil {
		return &ValidationError{Line: 0, Msg: "nil expression"}
	}

	v := &validator{
		arities: mergeArities(reg, extra),
	}

	v.expr(expr, false)

	if len(v.errs) > 0 {
		return v.errs[0]
	}

	return nil
}

type validator struct {
	vars      map[string]struct{}
	arities   map[string]functions.Arity
	errs      []error
	allowRefs bool
}

func mergeArities(reg *functions.Registry, extra map[string]functions.Arity) map[string]functions.Arity {
	arities := registryArities(reg)
	for name, ar := range extra {
		if _, exists := arities[name]; exists {
			continue
		}

		arities[name] = ar
	}

	return arities
}

func registryArities(reg *functions.Registry) map[string]functions.Arity {
	if reg == nil {
		return map[string]functions.Arity{}
	}

	return reg.List()
}

func (v *validator) addf(line int, format string, args ...any) {
	v.errs = append(v.errs, &ValidationError{Line: line, Msg: fmt.Sprintf(format, args...)})
}

func (v *validator) stmt(stmt Stmt) {
	switch s := stmt.(type) {
	case *Command:
		v.substs(s.Substs)
	case *Assign:
		if IsBuiltinVar(s.Name) {
			v.addf(s.Line, "cannot assign to builtin %q", s.Name)

			return
		}

		if _, ok := v.vars[s.Name]; !ok {
			v.addf(s.Line, "undefined variable %q", s.Name)

			return
		}

		v.expr(s.Value, true)
	case *Assert:
		v.cond(s.Cond)
	case *Break, *Fail:
	case *If:
		v.cond(s.Cond)

		for _, inner := range s.Then {
			v.stmt(inner)
		}

		for _, inner := range s.Else {
			v.stmt(inner)
		}
	default:
		v.addf(stmt.StmtLine(), "unknown statement type")
	}
}

func (v *validator) cond(cond Cond) {
	switch c := cond.(type) {
	case *Compare:
		v.expr(c.Left, true)
		v.expr(c.Right, true)

		if c.Op == "matches" {
			if lit, ok := c.Right.(*Literal); ok && lit.Kind == LiteralString {
				if _, err := regexp.CompilePOSIX(lit.Value); err != nil {
					v.addf(c.Line, "invalid regexp %q: %v", lit.Value, err)
				}
			}
		}
	case *And:
		v.cond(c.Left)
		v.cond(c.Right)
	case *Or:
		v.cond(c.Left)
		v.cond(c.Right)
	case *Not:
		v.cond(c.Inner)
	case *Exists:
		if IsBuiltinVar(c.Name) || v.hasVar(c.Name) {
			return
		}

		v.addf(c.Line, "undefined variable %q", c.Name)
	default:
		v.addf(cond.CondLine(), "unknown condition type")
	}
}

func (v *validator) expr(expr Expr, allowHeader bool) {
	switch e := expr.(type) {
	case *Literal:
	case *VarRef:
		if !v.allowRefs {
			v.addf(e.Line, "variable references are not allowed in var declarations")

			return
		}

		if IsBuiltinVar(e.Name) || v.hasVar(e.Name) {
			return
		}

		v.addf(e.Line, "undefined variable %q", e.Name)
	case *Call:
		v.call(e.Name, len(e.Args), e.Line, allowHeader)
	default:
		v.addf(expr.ExprLine(), "unknown expression type")
	}
}

func (v *validator) hasVar(name string) bool {
	_, ok := v.vars[name]

	return ok
}

func (v *validator) call(name string, argCount, line int, allowHeader bool) {
	if name == headerFuncName {
		if !allowHeader {
			v.addf(line, "%s is not allowed in var declarations", headerFuncName)

			return
		}

		if argCount != 1 {
			v.addf(line, "%s expects exactly 1 argument, got %d", name, argCount)
		}

		return
	}

	ar, ok := v.arities[name]
	if !ok {
		v.addf(line, "unknown function %q", name)

		return
	}

	if argCount < ar.Min || (ar.Max >= 0 && argCount > ar.Max) {
		v.addf(line, "function %s expects %s, got %d", name, arityText(ar), argCount)
	}
}

func arityText(ar functions.Arity) string {
	if ar.Max < 0 {
		return fmt.Sprintf("at least %d arguments", ar.Min)
	}

	if ar.Min == ar.Max {
		return fmt.Sprintf("%d arguments", ar.Min)
	}

	return fmt.Sprintf("%d..%d arguments", ar.Min, ar.Max)
}

func (v *validator) substs(substs []Subst) {
	for _, s := range substs {
		switch s.Kind {
		case SubstVar:
			if IsBuiltinVar(s.Name) || v.hasVar(s.Name) {
				continue
			}

			v.addf(s.Line, "undefined variable %q", s.Name)
		case SubstCall:
			v.call(s.Name, len(s.Args), s.Line, true)
		default:
			v.addf(s.Line, "unknown substitution type")
		}
	}
}
