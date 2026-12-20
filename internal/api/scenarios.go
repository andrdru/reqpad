package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/engine"
	"github.com/andrdru/reqpad/internal/scenario"
	"github.com/andrdru/reqpad/internal/script"
)

const (
	scenariosDirPerm = 0o755
	scenarioFilePerm = 0o600
)

type scenarioListItem struct {
	Name   string   `json:"name"`
	Errors []string `json:"errors"`
}

type scenarioListResponse struct {
	Scenarios []scenarioListItem `json:"scenarios"`
}

type varDTO struct {
	Name      string  `json:"name"`
	Value     string  `json:"value"`
	Type      string  `json:"type"`
	FormType  string  `json:"form_type"`
	Comment   *string `json:"comment"`
	Generator bool    `json:"generator"`
	Line      int     `json:"line"`
}

type stepDTO struct {
	Name string   `json:"name"`
	Line int      `json:"line"`
	Vars []varDTO `json:"vars"`
}

type scenarioDTO struct {
	Name       string    `json:"name"`
	Entrypoint *string   `json:"entrypoint"`
	Vars       []varDTO  `json:"vars"`
	Steps      []stepDTO `json:"steps"`
	Errors     []string  `json:"errors"`
}

type saveScenarioRequest struct {
	Name string `json:"name"`
	YAML string `json:"yaml"`
}

func (a *API) handleScenarioList(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(a.deps.ScenariosDir)
	if err != nil && !os.IsNotExist(err) {
		writeError(w, http.StatusInternalServerError, err.Error())

		return
	}

	items := make([]scenarioListItem, 0, len(entries))

	for _, entry := range entries {
		if entry.IsDir() || !isScenarioFile(entry.Name()) {
			continue
		}

		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}

		path := filepath.Join(a.deps.ScenariosDir, entry.Name())
		name := trimScenarioExt(entry.Name())

		if !scenarioNameRe.MatchString(name) {
			continue
		}

		data, readErr := os.ReadFile(path)
		if readErr != nil {
			items = append(items, scenarioListItem{Name: name, Errors: []string{readErr.Error()}})

			continue
		}

		sc, parseErr := scenario.Parse(string(data), path)
		if parseErr != nil {
			items = append(items, scenarioListItem{Name: name, Errors: []string{parseErr.Error()}})

			continue
		}

		errs, _ := a.validateScenario(r.Context(), sc)
		items = append(items, scenarioListItem{Name: name, Errors: errs})
	}

	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })

	writeJSON(w, http.StatusOK, scenarioListResponse{Scenarios: items})
}

func (a *API) handleScenarioGet(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), defaultTimeout)
	defer cancel()

	name := r.PathValue("name")

	path, ok := a.scenarioPath(name)
	if !ok {
		writeError(w, http.StatusNotFound, "scenario not found")

		return
	}

	if !isRegularFile(path) {
		writeError(w, http.StatusNotFound, "scenario not found")

		return
	}

	data, err := os.ReadFile(path) //nolint:gosec // path built from validated scenario name
	if err != nil {
		writeError(w, http.StatusNotFound, "scenario not found")

		return
	}

	sc, err := scenario.Parse(string(data), path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	errs, ep := a.validateScenario(ctx, sc)
	dto := a.buildScenarioDTO(ctx, name, sc, ep, errs)

	writeJSON(w, http.StatusOK, dto)
}

func (a *API) handleScenarioSave(w http.ResponseWriter, r *http.Request) {
	var req saveScenarioRequest

	if err := decodeJSON(w, r, &req); err != nil {
		writeRequestError(w, err)

		return
	}

	path, ok := a.scenarioPath(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid scenario name")

		return
	}

	sc, err := scenario.Parse(req.YAML, path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	if len(sc.Steps) == 0 {
		writeErrors(w, http.StatusBadRequest, "scenario validation failed", []string{"scenario has no steps"})

		return
	}

	errs, _ := a.validateScenario(r.Context(), sc)
	if len(errs) > 0 {
		writeErrors(w, http.StatusBadRequest, "scenario validation failed", errs)

		return
	}

	if err := os.MkdirAll(a.deps.ScenariosDir, scenariosDirPerm); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())

		return
	}

	if err := writeScenarioFile(path, []byte(req.YAML)); err != nil {
		if errors.Is(err, ErrInvalidRequest) {
			writeError(w, http.StatusBadRequest, err.Error())

			return
		}

		writeError(w, http.StatusInternalServerError, err.Error())

		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"name": req.Name})
}

func writeScenarioFile(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("api.writeScenarioFile: %w: scenario file is a symlink", ErrInvalidRequest)
		}
	}

	dir := filepath.Dir(path)

	tmp, err := os.CreateTemp(dir, ".scenario-*.tmp")
	if err != nil {
		return fmt.Errorf("api.writeScenarioFile: %w", err)
	}

	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("api.writeScenarioFile: %w", closeScenarioTemp(tmp, tmpName, err))
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("api.writeScenarioFile: %w", removeScenarioTemp(tmpName, err))
	}

	if err := os.Chmod(tmpName, scenarioFilePerm); err != nil {
		return fmt.Errorf("api.writeScenarioFile: %w", removeScenarioTemp(tmpName, err))
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("api.writeScenarioFile: %w", removeScenarioTemp(tmpName, err))
	}

	return nil
}

func closeScenarioTemp(f *os.File, name string, cause error) error {
	err := cause
	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, cerr)
	}

	return removeScenarioTemp(name, err)
}

func removeScenarioTemp(name string, cause error) error {
	if rerr := os.Remove(name); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return errors.Join(cause, rerr)
	}

	return cause
}

func (a *API) validateScenario(ctx context.Context, sc *scenario.Scenario) ([]string, compiler.Entrypoint) {
	errs := make([]string, 0)

	ep, err := a.resolver.Resolve(ctx, sc)
	if err != nil {
		errs = append(errs, err.Error())
	}

	verrs := scenario.ValidateWithExtra(sc, a.deps.Registry, ep.Arities)
	for _, verr := range verrs {
		errs = append(errs, verr.Error())
	}

	return errs, ep
}

func (a *API) buildScenarioDTO(
	ctx context.Context,
	name string,
	sc *scenario.Scenario,
	ep compiler.Entrypoint,
	errs []string,
) scenarioDTO {
	var entrypoint *string
	if sc.Entrypoint != "" {
		entrypoint = &sc.Entrypoint
	}

	dto := scenarioDTO{
		Name:       name,
		Entrypoint: entrypoint,
		Vars:       a.varsDTO(ctx, sc.Vars, ep, &errs),
		Steps:      make([]stepDTO, 0, len(sc.Steps)),
	}

	for i := range sc.Steps {
		step := &sc.Steps[i]

		dto.Steps = append(dto.Steps, stepDTO{
			Name: step.Name,
			Line: step.Line,
			Vars: a.varsDTO(ctx, step.Vars, ep, &errs),
		})
	}

	sort.Strings(errs)
	dto.Errors = errs

	return dto
}

func (a *API) varsDTO(
	ctx context.Context,
	vars []scenario.Var,
	ep compiler.Entrypoint,
	errs *[]string,
) []varDTO {
	out := make([]varDTO, 0, len(vars))

	for i := range vars {
		v := &vars[i]
		value := v.Literal

		if v.Kind == scenario.VarGenerator {
			evaluated, err := a.evalGenerator(ctx, v, ep)
			if err != nil {
				*errs = append(*errs, fmt.Sprintf("var %s: %v", v.Name, err))
			} else {
				value = evaluated
			}
		}

		var comment *string
		if v.Comment != "" {
			comment = &v.Comment
		}

		out = append(out, varDTO{
			Name:      v.Name,
			Value:     value,
			Type:      string(v.Type),
			FormType:  v.FormType(),
			Comment:   comment,
			Generator: v.IsGenerator(),
			Line:      v.Line,
		})
	}

	return out
}

func (a *API) evalGenerator(ctx context.Context, v *scenario.Var, ep compiler.Entrypoint) (string, error) {
	call, ok := v.Expr.(*script.Call)
	if !ok {
		return "", fmt.Errorf("api.evalGenerator: %w: var %q has no call expression", ErrInvalidRequest, v.Name)
	}

	if ep.Path != "" {
		callCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()

		out, err := engine.InvokeEntrypoint(callCtx, ep.Path, call.Name, call.Args, "")
		if err != nil {
			return "", fmt.Errorf("api.evalGenerator: %w", err)
		}

		return out, nil
	}

	out, err := a.deps.Registry.Invoke(ctx, call.Name, call.Args, "")
	if err != nil {
		return "", fmt.Errorf("api.evalGenerator: %w", err)
	}

	return out, nil
}

func isScenarioFile(name string) bool {
	return strings.HasSuffix(name, ".yaml")
}

func trimScenarioExt(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name))
}

func joinPath(dir, name string) string {
	return filepath.Join(dir, name)
}
