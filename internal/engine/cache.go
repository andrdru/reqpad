package engine

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/scenario"
	"github.com/andrdru/reqpad/internal/script"
)

func initialVars(
	ctx context.Context,
	sc *scenario.Scenario,
	reg *functions.Registry,
	entrypointPath string,
	formVars map[string]string,
) (map[string]string, error) {
	vars := make(map[string]string, len(sc.Vars))

	for i := range sc.Vars {
		v := &sc.Vars[i]

		if value, ok := formVars[v.Name]; ok {
			vars[v.Name] = value

			continue
		}

		value, err := defaultVarValue(ctx, reg, entrypointPath, v)
		if err != nil {
			return nil, fmt.Errorf("engine.initialVars: %w", err)
		}

		vars[v.Name] = value
	}

	return vars, nil
}

func defaultVarValue(
	ctx context.Context,
	reg *functions.Registry,
	entrypointPath string,
	v *scenario.Var,
) (string, error) {
	if v.Kind == scenario.VarLiteral || v.Kind == scenario.VarEnum {
		return v.Literal, nil
	}

	call, ok := v.Expr.(*script.Call)
	if !ok {
		return "", fmt.Errorf("engine.defaultVarValue: %w: var %q has no generator call", ErrInvalidScenario, v.Name)
	}

	if reg == nil && entrypointPath == "" {
		return "", fmt.Errorf("engine.defaultVarValue: %w: nil registry for var %q", ErrInvalidScenario, v.Name)
	}

	out, err := InvokeFunction(ctx, reg, entrypointPath, call.Name, call.Args, "")
	if err != nil {
		return "", fmt.Errorf("engine.defaultVarValue: var %q: %w", v.Name, err)
	}

	return out, nil
}

// InvokeFunction calls a function from the registry or, if the registry does not have it, from the entrypoint.
func InvokeFunction(
	ctx context.Context,
	reg *functions.Registry,
	entrypointPath string,
	name string,
	args []string,
	stdin string,
) (string, error) {
	if reg != nil && reg.Has(name) {
		return reg.Invoke(ctx, name, args, stdin)
	}

	if entrypointPath != "" {
		return InvokeEntrypoint(ctx, entrypointPath, name, args, stdin)
	}

	if reg == nil {
		return "", fmt.Errorf("engine.InvokeFunction: %w", ErrInvalidScenario)
	}

	return reg.Invoke(ctx, name, args, stdin)
}

func entrypointFuncs(ep compiler.Entrypoint) []string {
	names := make([]string, 0, len(ep.Arities))

	for name := range ep.Arities {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

// InvokeEntrypoint calls an entrypoint binary using the __fn protocol.
func InvokeEntrypoint(ctx context.Context, path, name string, args []string, stdin string) (string, error) {
	cmdArgs := make([]string, 0, len(args)+2)
	cmdArgs = append(cmdArgs, "__fn", name)
	cmdArgs = append(cmdArgs, args...)

	cmd := exec.CommandContext(ctx, path, cmdArgs...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = entrypointWaitDelay

	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("engine.InvokeEntrypoint: %w", err)
	}

	return strings.TrimRight(string(out), "\n"), nil
}

func mergeEnv(base []string, overrides map[string]string) []string {
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}

	sort.Strings(names)

	keep := make([]string, 0, len(base)+len(names))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}

		if _, overridden := overrides[key]; overridden {
			continue
		}

		keep = append(keep, entry)
	}

	for _, name := range names {
		keep = append(keep, name+"="+overrides[name])
	}

	return keep
}

func scenarioName(path string) string {
	base := filepath.Base(path)
	base = strings.TrimSuffix(base, filepath.Ext(base))

	if base == "" || base == "." {
		return "scenario"
	}

	return base
}

func logFilename(name string, now time.Time) string {
	return fmt.Sprintf("%s_%s.log", name, now.Format("20060102-150405"))
}

func cloneScenario(sc *scenario.Scenario) *scenario.Scenario {
	cp := *sc

	cp.Vars = append([]scenario.Var(nil), sc.Vars...)
	cp.Steps = append([]scenario.Step(nil), sc.Steps...)

	for i := range cp.Steps {
		step := &cp.Steps[i]
		vars := make([]scenario.Var, len(step.Vars))
		copy(vars, step.Vars)
		step.Vars = vars

		if step.Program != nil {
			prog := *step.Program
			step.Program = &prog
		}
	}

	return &cp
}
