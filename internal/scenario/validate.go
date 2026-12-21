package scenario

import (
	"errors"
	"fmt"
	"strings"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/script"
)

// Validate checks scenario variables, steps and scripts against the function registry.
// It returns all errors with file line numbers and fills Step.Program for valid scripts.
func Validate(sc *Scenario, reg *functions.Registry) []error {
	return ValidateWithExtra(sc, reg, nil)
}

// ValidateWithExtra is Validate with additional function arities, e.g. from an entrypoint.
func ValidateWithExtra(sc *Scenario, reg *functions.Registry, extra map[string]functions.Arity) []error {
	if sc == nil {
		return []error{&script.ValidationError{Line: 0, Msg: "nil scenario"}}
	}

	var errs []error

	topVars := make(map[string]struct{}, len(sc.Vars))

	for i := range sc.Vars {
		v := &sc.Vars[i]

		if script.IsReservedWord(v.Name) {
			errs = append(errs, &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("variable %q is reserved", v.Name)})

			continue
		}

		if _, dup := topVars[v.Name]; dup {
			errs = append(errs, &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("duplicate variable %q", v.Name)})

			continue
		}

		topVars[v.Name] = struct{}{}

		if err := validateVarDecl(v, reg, extra); err != nil {
			errs = append(errs, err)
		}
	}

	if len(sc.Steps) == 0 {
		errs = append(errs, &script.ValidationError{Line: 0, Msg: "scenario has no steps"})
	}

	stepNames := make(map[string]struct{}, len(sc.Steps))

	for i := range sc.Steps {
		step := &sc.Steps[i]

		if _, dup := stepNames[step.Name]; dup {
			errs = append(errs, &script.ValidationError{Line: step.Line, Msg: fmt.Sprintf("duplicate step %q", step.Name)})
		}

		stepNames[step.Name] = struct{}{}

		if _, shadows := topVars[step.Name]; shadows {
			errs = append(errs, &script.ValidationError{Line: step.Line, Msg: fmt.Sprintf("step name %q shadows variable", step.Name)})
		}

		stepVars := make(map[string]struct{}, len(step.Vars))

		scope := make(map[string]struct{}, len(topVars)+len(step.Vars))
		for name := range topVars {
			scope[name] = struct{}{}
		}

		for j := range step.Vars {
			v := &step.Vars[j]

			if script.IsReservedWord(v.Name) {
				errs = append(errs, &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("variable %q is reserved", v.Name)})

				continue
			}

			if _, shadowsTop := topVars[v.Name]; shadowsTop {
				errs = append(errs, &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("step variable %q shadows top-level variable", v.Name)})

				continue
			}

			if _, dup := stepVars[v.Name]; dup {
				errs = append(errs, &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("duplicate step variable %q", v.Name)})

				continue
			}

			stepVars[v.Name] = struct{}{}
			scope[v.Name] = struct{}{}

			if err := validateVarDecl(v, reg, extra); err != nil {
				errs = append(errs, err)
			}
		}

		step.Program = nil

		if strings.TrimSpace(step.Script) == "" {
			errs = append(errs, &script.ValidationError{Line: step.Line, Msg: fmt.Sprintf("step %q has no script", step.Name)})

			continue
		}

		prog, err := script.ParseAt(step.Script, step.ScriptLine)
		if err != nil {
			var parseErr *script.ParseError
			if errors.As(err, &parseErr) {
				errs = append(errs, parseErr)
			} else {
				errs = append(errs, &script.ValidationError{Line: step.ScriptLine, Msg: err.Error()})
			}

			continue
		}

		step.Program = prog

		errs = append(errs, script.ValidateAllWithExtra(prog, scope, reg, extra)...)
	}

	return errs
}

func validateVarDecl(v *Var, reg *functions.Registry, extra map[string]functions.Arity) error {
	switch v.Kind {
	case VarLiteral, VarEnum:
		return nil
	case VarGenerator:
		if v.Expr == nil {
			return &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("empty generator expression for %q", v.Name)}
		}

		if err := script.ValidateExprWithExtra(v.Expr, reg, extra); err != nil {
			return err
		}

		return nil
	default:
		return &script.ValidationError{Line: v.Line, Msg: fmt.Sprintf("unknown variable kind for %q", v.Name)}
	}
}
