package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/engine"
	"github.com/andrdru/reqpad/internal/scenario"
	"github.com/andrdru/reqpad/internal/script"
)

const (
	scenariosDirPerm    = 0o755
	scenarioFilePerm    = 0o600
	firstPrintableASCII = ' '
)

var callExprRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*\(.*\)$`)

const varSeparatorLine = "  # ---"

type scenarioListItem struct {
	Name   string   `json:"name"`
	Errors []string `json:"errors"`
}

type scenarioListResponse struct {
	Scenarios []scenarioListItem `json:"scenarios"`
}

type varDTO struct {
	Name       string   `json:"name"`
	Value      string   `json:"value"`
	Expression string   `json:"expression"`
	Type       string   `json:"type"`
	FormType   string   `json:"form_type"`
	Comment    *string  `json:"comment"`
	Options    []string `json:"options"`
	Label      string   `json:"label"`
	Generator  bool     `json:"generator"`
	Separator  bool     `json:"separator"`
	Line       int      `json:"line"`
}

type stepDTO struct {
	Name   string   `json:"name"`
	Line   int      `json:"line"`
	Script string   `json:"script"`
	Vars   []varDTO `json:"vars"`
}

type scenarioDTO struct {
	Name       string    `json:"name"`
	Version    string    `json:"version"`
	Entrypoint *string   `json:"entrypoint"`
	Vars       []varDTO  `json:"vars"`
	Steps      []stepDTO `json:"steps"`
	Errors     []string  `json:"errors"`
}

type saveScenarioRequest struct {
	Name string `json:"name"`
	YAML string `json:"yaml"`
}

type newVarRequest struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Comment string `json:"comment"`
}

type saveVarsRequest struct {
	Vars            map[string]string `json:"vars"`
	Add             []newVarRequest   `json:"add"`
	Remove          []string          `json:"remove"`
	Order           []string          `json:"order"`
	AddSeparator    bool              `json:"add_separator"`
	RemoveSeparator *int              `json:"remove_separator"`
	Version         string            `json:"version"`
}

type saveVarsResponse struct {
	Saved   []string `json:"saved"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Errors  []string `json:"errors"`
	Version string   `json:"version"`
}

type varEditRequest struct {
	Name      string   `json:"name"`
	Value     string   `json:"value"`
	Comment   string   `json:"comment"`
	Options   []string `json:"options"`
	Generator bool     `json:"generator"`
	Type      string   `json:"type"`
}

type stepEditRequest struct {
	Name   string           `json:"name"`
	Script string           `json:"script"`
	Vars   []varEditRequest `json:"vars"`
}

type editScenarioRequest struct {
	Steps   []stepEditRequest `json:"steps"`
	Version string            `json:"version"`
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
		writeErrors(w, "scenario validation failed", []string{"scenario has no steps"})

		return
	}

	errs, _ := a.validateScenario(r.Context(), sc)
	if len(errs) > 0 {
		writeErrors(w, "scenario validation failed", errs)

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
	if info, err := os.Lstat(path); err == nil { //nolint:gosec // path built from validated scenario name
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

	if err := os.Chmod(tmpName, scenarioFilePerm); err != nil { //nolint:gosec // temp file in scenarios dir
		return fmt.Errorf("api.writeScenarioFile: %w", removeScenarioTemp(tmpName, err))
	}

	if err := os.Rename(tmpName, path); err != nil { //nolint:gosec // path built from validated scenario name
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
	if rerr := os.Remove(name); rerr != nil && !errors.Is(rerr, os.ErrNotExist) { //nolint:gosec // temp name from os.CreateTemp
		return errors.Join(cause, rerr)
	}

	return cause
}

func (a *API) handleScenarioVarsSave(w http.ResponseWriter, r *http.Request) {
	var req saveVarsRequest

	if err := decodeJSON(w, r, &req); err != nil {
		writeRequestError(w, err)

		return
	}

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

	if req.Version != "" && req.Version != scenarioVersion(data) {
		writeError(w, http.StatusConflict, "scenario was modified")

		return
	}

	sc, err := scenario.Parse(string(data), path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	if len(req.Order) > 0 {
		a.handleScenarioVarsOrder(w, r, path, data, sc, req)

		return
	}

	removedNames, removedSet, err := buildVarRemovals(sc, req.Remove)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	removedSepLines, err := buildSeparatorRemoval(sc, req.RemoveSeparator)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	lines := strings.Split(string(data), "\n")
	savedNames := make([]string, 0, len(req.Vars))

	for varName, value := range req.Vars {
		if _, removed := removedSet[varName]; removed {
			continue
		}

		v, exists := sc.Var(varName)
		if !exists || v.Kind != scenario.VarLiteral || v.Literal == value {
			continue
		}

		lines[v.LineIndex] = v.Prefix + scenario.FormatTypedValue(value, v.Type) + v.Suffix

		savedNames = append(savedNames, varName)
	}

	sort.Strings(savedNames)

	addedLines, addedNames, err := buildNewVarLines(sc, req.Add)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	if req.AddSeparator {
		addedLines = append(addedLines, varSeparatorLine)
	}

	sort.Strings(addedNames)

	lines, err = applyVarLineEdits(lines, sc, addedLines, removedSet, removedSepLines)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	if len(savedNames) == 0 && len(addedNames) == 0 && len(removedNames) == 0 &&
		!req.AddSeparator && len(removedSepLines) == 0 {
		writeJSON(w, http.StatusOK, saveVarsResponse{
			Saved: savedNames, Added: addedNames, Removed: removedNames, Version: scenarioVersion(data),
		})

		return
	}

	newText := strings.Join(lines, "\n")

	validationErrors, ok := a.writeScenarioText(w, r, path, newText, len(removedNames) > 0 || req.RemoveSeparator != nil)
	if !ok {
		return
	}

	writeJSON(w, http.StatusOK, saveVarsResponse{
		Saved:   savedNames,
		Added:   addedNames,
		Removed: removedNames,
		Errors:  validationErrors,
		Version: scenarioVersion([]byte(newText)),
	})
}

func buildNewVarLines(sc *scenario.Scenario, add []newVarRequest) (addedLines []string, addedNames []string, err error) {
	addedLines = make([]string, 0, len(add))
	addedNames = make([]string, 0, len(add))

	for _, nv := range add {
		newName := strings.TrimSpace(nv.Name)
		if !script.IsValidIdent(newName) {
			return nil, nil, fmt.Errorf("%w: invalid variable name %q", ErrInvalidRequest, nv.Name)
		}

		if script.IsReservedWord(newName) {
			return nil, nil, fmt.Errorf("%w: variable %q is reserved", ErrInvalidRequest, newName)
		}

		if _, exists := sc.Var(newName); exists {
			return nil, nil, fmt.Errorf("%w: variable %q already exists", ErrInvalidRequest, newName)
		}

		if slices.Contains(addedNames, newName) {
			return nil, nil, fmt.Errorf("%w: duplicate variable %q", ErrInvalidRequest, newName)
		}

		token, tokErr := editorValueToken(nv.Value, false, "")
		if tokErr != nil {
			return nil, nil, tokErr
		}

		line := "  " + newName + ": " + token
		if comment := sanitizeComment(nv.Comment); comment != "" {
			line += "  # " + comment
		}

		addedLines = append(addedLines, line)
		addedNames = append(addedNames, newName)
	}

	return addedLines, addedNames, nil
}

func (a *API) handleScenarioVarsOrder(
	w http.ResponseWriter,
	r *http.Request,
	path string,
	data []byte,
	sc *scenario.Scenario,
	req saveVarsRequest,
) {
	if len(req.Vars) > 0 || len(req.Add) > 0 || len(req.Remove) > 0 || req.AddSeparator || req.RemoveSeparator != nil {
		writeError(w, http.StatusBadRequest, "order cannot be combined with other changes")

		return
	}

	lines := strings.Split(string(data), "\n")

	reordered, err := reorderVarLines(lines, sc, req.Order)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	newText := strings.Join(reordered, "\n")

	if _, ok := a.writeScenarioText(w, r, path, newText, true); !ok {
		return
	}

	writeJSON(w, http.StatusOK, saveVarsResponse{
		Saved: []string{}, Added: []string{}, Removed: []string{}, Version: scenarioVersion([]byte(newText)),
	})
}

func reorderVarLines(lines []string, sc *scenario.Scenario, order []string) ([]string, error) {
	if len(order) != len(sc.Vars)+len(sc.VarSeparators) {
		return nil, fmt.Errorf("%w: order must include every variable and separator", ErrInvalidRequest)
	}

	lineForToken := make([]string, 0, len(order))
	seen := make(map[string]struct{}, len(order))

	for _, token := range order {
		if strings.HasPrefix(token, "#") {
			lineNum, err := strconv.Atoi(strings.TrimPrefix(token, "#"))
			if err != nil {
				return nil, fmt.Errorf("%w: invalid separator token %q", ErrInvalidRequest, token)
			}

			lineIdx := lineNum - 1
			if !slices.Contains(sc.VarSeparators, lineIdx) {
				return nil, fmt.Errorf("%w: unknown separator %q", ErrInvalidRequest, token)
			}

			key := "sep:" + strconv.Itoa(lineIdx)
			if _, dup := seen[key]; dup {
				return nil, fmt.Errorf("%w: duplicate order item %q", ErrInvalidRequest, token)
			}

			seen[key] = struct{}{}

			lineForToken = append(lineForToken, lines[lineIdx])

			continue
		}

		v, ok := sc.Var(token)
		if !ok {
			return nil, fmt.Errorf("%w: unknown variable %q", ErrInvalidRequest, token)
		}

		key := "var:" + token
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w: duplicate order item %q", ErrInvalidRequest, token)
		}

		seen[key] = struct{}{}

		lineForToken = append(lineForToken, lines[v.LineIndex])
	}

	tracked := make(map[int]struct{}, len(sc.Vars)+len(sc.VarSeparators))
	firstIdx := -1

	for i := range sc.Vars {
		idx := sc.Vars[i].LineIndex
		tracked[idx] = struct{}{}

		if firstIdx < 0 || idx < firstIdx {
			firstIdx = idx
		}
	}

	for _, idx := range sc.VarSeparators {
		tracked[idx] = struct{}{}

		if firstIdx < 0 || idx < firstIdx {
			firstIdx = idx
		}
	}

	if firstIdx < 0 {
		return nil, fmt.Errorf("%w: scenario has no variables to reorder", ErrInvalidRequest)
	}

	out := make([]string, 0, len(lines))

	for i, line := range lines {
		if i == firstIdx {
			out = append(out, lineForToken...)
		}

		if _, ok := tracked[i]; ok {
			continue
		}

		out = append(out, line)
	}

	return out, nil
}

func buildSeparatorRemoval(sc *scenario.Scenario, line *int) (map[int]struct{}, error) {
	if line == nil {
		return map[int]struct{}{}, nil
	}

	lineIdx := *line - 1
	if !slices.Contains(sc.VarSeparators, lineIdx) {
		return nil, fmt.Errorf("%w: unknown separator line %d", ErrInvalidRequest, *line)
	}

	return map[int]struct{}{lineIdx: {}}, nil
}

func buildVarRemovals(sc *scenario.Scenario, raw []string) (removed []string, removedSet map[string]struct{}, err error) {
	removed = make([]string, 0, len(raw))
	removedSet = make(map[string]struct{}, len(raw))

	for _, name := range raw {
		varName := strings.TrimSpace(name)
		if _, exists := sc.Var(varName); !exists {
			return nil, nil, fmt.Errorf("%w: unknown variable %q", ErrInvalidRequest, name)
		}

		if _, dup := removedSet[varName]; dup {
			continue
		}

		removedSet[varName] = struct{}{}
		removed = append(removed, varName)
	}

	sort.Strings(removed)

	return removed, removedSet, nil
}

func applyVarLineEdits(
	lines []string,
	sc *scenario.Scenario,
	addedLines []string,
	removedSet map[string]struct{},
	removedSepLines map[int]struct{},
) ([]string, error) {
	removedLines := make(map[int]struct{}, len(removedSet)+len(removedSepLines))
	remainingVars := 0
	lastRemainingIdx := -1

	for i := range sc.Vars {
		v := &sc.Vars[i]
		if _, removed := removedSet[v.Name]; removed {
			removedLines[v.LineIndex] = struct{}{}

			continue
		}

		remainingVars++

		if v.LineIndex > lastRemainingIdx {
			lastRemainingIdx = v.LineIndex
		}
	}

	for _, lineIdx := range sc.VarSeparators {
		if _, removed := removedSepLines[lineIdx]; removed {
			removedLines[lineIdx] = struct{}{}

			continue
		}

		if remainingVars == 0 {
			removedLines[lineIdx] = struct{}{}

			continue
		}

		if lineIdx > lastRemainingIdx {
			lastRemainingIdx = lineIdx
		}
	}

	varsHeaderIdx := findTopLevelKey(lines, "vars:")

	if len(addedLines) == 0 {
		return filterRemovedLines(lines, removedLines, remainingVars == 0, varsHeaderIdx), nil
	}

	anchorIdx := lastRemainingIdx

	if remainingVars == 0 {
		if varsHeaderIdx >= 0 {
			anchorIdx = varsHeaderIdx
		} else {
			stepsIdx := findTopLevelKey(lines, "steps:")
			if stepsIdx < 0 {
				return nil, fmt.Errorf("%w: scenario has no steps section", ErrInvalidRequest)
			}

			block := append([]string{"vars:"}, addedLines...)
			block = append(block, "")

			return insertLines(lines, stepsIdx, block), nil
		}
	}

	out := make([]string, 0, len(lines)+len(addedLines))
	for i, line := range lines {
		if _, removed := removedLines[i]; removed {
			continue
		}

		out = append(out, line)

		if i == anchorIdx {
			out = append(out, addedLines...)
		}
	}

	return out, nil
}

func filterRemovedLines(lines []string, removedLines map[int]struct{}, removeHeader bool, varsHeaderIdx int) []string {
	if removeHeader && varsHeaderIdx >= 0 {
		removedLines[varsHeaderIdx] = struct{}{}
	}

	out := make([]string, 0, len(lines))
	for i, line := range lines {
		if _, removed := removedLines[i]; removed {
			continue
		}

		out = append(out, line)
	}

	return out
}

func (a *API) handleScenarioEdit(w http.ResponseWriter, r *http.Request) {
	var req editScenarioRequest

	if err := decodeJSON(w, r, &req); err != nil {
		writeRequestError(w, err)

		return
	}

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

	if req.Version != "" && req.Version != scenarioVersion(data) {
		writeError(w, http.StatusConflict, "scenario was modified")

		return
	}

	text := string(data)

	if _, err = scenario.Parse(text, path); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	lines := strings.Split(text, "\n")

	stepsIdx := findTopLevelKey(lines, "steps:")
	if stepsIdx < 0 {
		writeError(w, http.StatusBadRequest, "scenario has no steps section")

		return
	}

	edits, err := validateStepEdits(req.Steps)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	stepsText, err := renderStepsSection(edits)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return
	}

	tail := strings.Join(lines[findStepsTailStart(lines, stepsIdx):], "\n")

	newText := stepsText
	if head := strings.Join(lines[:stepsIdx], "\n"); head != "" {
		newText = head + "\n" + stepsText
	}

	if tail != "" {
		newText += "\n" + tail
	}

	if !a.commitScenarioText(w, r, path, newText) {
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"name": name, "version": scenarioVersion([]byte(newText))})
}

func validateStepEdits(steps []stepEditRequest) ([]stepEditRequest, error) {
	if len(steps) == 0 {
		return nil, fmt.Errorf("%w: scenario has no steps", ErrInvalidRequest)
	}

	seen := make(map[string]struct{}, len(steps))
	out := make([]stepEditRequest, 0, len(steps))

	for _, stepEdit := range steps {
		name := strings.TrimSpace(stepEdit.Name)
		if !scenario.IsValidStepName(name) {
			return nil, fmt.Errorf("%w: invalid step name %q", ErrInvalidRequest, stepEdit.Name)
		}

		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("%w: duplicate step %q", ErrInvalidRequest, name)
		}

		seen[name] = struct{}{}
		stepEdit.Name = name
		out = append(out, stepEdit)
	}

	return out, nil
}

func renderStepsSection(steps []stepEditRequest) (string, error) {
	var sb strings.Builder

	sb.WriteString("steps:\n")

	for i := range steps {
		edit := &steps[i]

		if i > 0 {
			sb.WriteString("\n")
		}

		fmt.Fprintf(&sb, "  %s:\n", edit.Name)

		if err := writeStepVars(&sb, edit.Vars); err != nil {
			return "", err
		}

		if err := writeStepScript(&sb, edit.Script); err != nil {
			return "", err
		}
	}

	return sb.String(), nil
}

func writeStepVars(sb *strings.Builder, all []varEditRequest) error {
	vars := make([]varEditRequest, 0, len(all))
	for _, v := range all {
		if strings.TrimSpace(v.Name) == "" && strings.TrimSpace(v.Value) == "" && strings.TrimSpace(v.Comment) == "" {
			continue
		}

		vars = append(vars, v)
	}

	if len(vars) == 0 {
		return nil
	}

	sb.WriteString("    vars:\n")

	for _, v := range vars {
		varName := strings.TrimSpace(v.Name)
		if !script.IsValidIdent(varName) {
			return fmt.Errorf("%w: invalid variable name %q", ErrInvalidRequest, v.Name)
		}

		token, err := stepVarToken(v)
		if err != nil {
			return err
		}

		fmt.Fprintf(sb, "      %s: %s", varName, token)

		if comment := sanitizeComment(v.Comment); comment != "" {
			fmt.Fprintf(sb, "  # %s", comment)
		}

		sb.WriteByte('\n')
	}

	return nil
}

func stepVarToken(v varEditRequest) (string, error) {
	if len(v.Options) == 0 {
		return editorValueToken(v.Value, v.Generator, v.Type)
	}

	parts := make([]string, 0, len(v.Options))

	for _, option := range v.Options {
		for _, r := range option {
			if r < firstPrintableASCII {
				return "", fmt.Errorf("%w: enum value contains control characters", ErrInvalidRequest)
			}
		}

		parts = append(parts, scenario.FormatTypedValue(option, scenario.TypeString))
	}

	return "[" + strings.Join(parts, ", ") + "]", nil
}

func writeStepScript(sb *strings.Builder, scriptText string) error {
	normalized, err := normalizeScriptText(scriptText)
	if err != nil {
		return err
	}

	sb.WriteString("    script: |\n")

	if normalized == "" {
		return nil
	}

	for _, line := range strings.Split(normalized, "\n") {
		if strings.TrimSpace(line) == "" {
			sb.WriteByte('\n')

			continue
		}

		sb.WriteString("      " + line + "\n")
	}

	return nil
}

func normalizeScriptText(scriptText string) (string, error) {
	normalized := strings.ReplaceAll(scriptText, "\r\n", "\n")

	for _, r := range normalized {
		if r != '\n' && r != '\t' && r < firstPrintableASCII {
			return "", fmt.Errorf("%w: script contains control characters", ErrInvalidRequest)
		}
	}

	return strings.TrimSuffix(normalized, "\n"), nil
}

func (a *API) commitScenarioText(w http.ResponseWriter, r *http.Request, path, newText string) bool {
	_, ok := a.writeScenarioText(w, r, path, newText, false)

	return ok
}

func (a *API) writeScenarioText(
	w http.ResponseWriter,
	r *http.Request,
	path, newText string,
	allowValidationErrors bool,
) ([]string, bool) {
	updated, err := scenario.Parse(newText, path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())

		return nil, false
	}

	errs, _ := a.validateScenario(r.Context(), updated)
	if len(errs) > 0 && !allowValidationErrors {
		writeErrors(w, "scenario validation failed", errs)

		return nil, false
	}

	if err := writeScenarioFile(path, []byte(newText)); err != nil {
		if errors.Is(err, ErrInvalidRequest) {
			writeError(w, http.StatusBadRequest, err.Error())

			return nil, false
		}

		writeError(w, http.StatusInternalServerError, err.Error())

		return nil, false
	}

	return errs, true
}

func editorValueToken(value string, generator bool, typ string) (string, error) {
	for _, r := range value {
		if r < firstPrintableASCII {
			return "", fmt.Errorf("%w: value contains control characters", ErrInvalidRequest)
		}
	}

	if generator {
		token := strings.TrimSpace(value)
		if !callExprRe.MatchString(token) {
			return "", fmt.Errorf("%w: invalid generator expression %q", ErrInvalidRequest, value)
		}

		return token, nil
	}

	if typ != "" {
		return scenario.FormatTypedValue(value, scenario.ValueType(typ)), nil
	}

	if callExprRe.MatchString(strings.TrimSpace(value)) {
		return strings.TrimSpace(value), nil
	}

	return scenario.FormatValue(value), nil
}

func sanitizeComment(comment string) string {
	comment = strings.ReplaceAll(comment, "\r", " ")
	comment = strings.ReplaceAll(comment, "\n", " ")

	return strings.TrimSpace(comment)
}

func insertLines(lines []string, at int, insert []string) []string {
	out := make([]string, 0, len(lines)+len(insert))
	out = append(out, lines[:at]...)
	out = append(out, insert...)
	out = append(out, lines[at:]...)

	return out
}

func findStepsTailStart(lines []string, stepsIdx int) int {
	pendingComment := -1

	for i := stepsIdx + 1; i < len(lines); i++ {
		line := lines[i]
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "#") {
			if pendingComment < 0 {
				pendingComment = i
			}

			continue
		}

		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			pendingComment = -1

			continue
		}

		if pendingComment >= 0 {
			return pendingComment
		}

		return i
	}

	if pendingComment >= 0 {
		return pendingComment
	}

	return len(lines)
}

func findTopLevelKey(lines []string, key string) int {
	for i, line := range lines {
		if strings.HasPrefix(line, key) {
			return i
		}
	}

	return -1
}

func (a *API) validateScenario(ctx context.Context, sc *scenario.Scenario) ([]string, compiler.Entrypoint) {
	errs := make([]string, 0)

	ep, err := a.resolver.Resolve(ctx, sc, a.deps.Registry)
	if err != nil {
		errs = append(errs, err.Error())
	}

	verrs := scenario.ValidateWithExtra(sc, a.deps.Registry, ep.Arities)
	for _, verr := range verrs {
		errs = append(errs, verr.Error())
	}

	return errs, ep
}

func (a *API) scenarioVersionFor(name string) string {
	path, ok := a.scenarioPath(name)
	if !ok {
		return ""
	}

	data, err := os.ReadFile(path) //nolint:gosec // path built from validated scenario name
	if err != nil {
		return ""
	}

	return scenarioVersion(data)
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
		Version:    a.scenarioVersionFor(name),
		Entrypoint: entrypoint,
		Vars:       a.formVarsDTO(ctx, sc, ep, &errs),
		Steps:      make([]stepDTO, 0, len(sc.Steps)),
	}

	for i := range sc.Steps {
		step := &sc.Steps[i]

		dto.Steps = append(dto.Steps, stepDTO{
			Name:   step.Name,
			Line:   step.Line,
			Script: step.Script,
			Vars:   a.varsDTO(ctx, step.Vars, ep, &errs),
		})
	}

	sort.Strings(errs)
	dto.Errors = errs

	return dto
}

func (a *API) formVarsDTO(
	ctx context.Context,
	sc *scenario.Scenario,
	ep compiler.Entrypoint,
	errs *[]string,
) []varDTO {
	out := a.varsDTO(ctx, sc.Vars, ep, errs)

	for _, lineIdx := range sc.VarSeparators {
		out = append(out, varDTO{
			Separator: true,
			Line:      lineIdx + 1,
			Label:     sc.VarSeparatorLabels[lineIdx],
		})
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })

	return out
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
			Name:       v.Name,
			Value:      value,
			Expression: varExpression(v),
			Type:       string(v.Type),
			FormType:   v.FormType(),
			Comment:    comment,
			Options:    v.Options,
			Generator:  v.IsGenerator(),
			Line:       v.Line,
		})
	}

	return out
}

func scenarioVersion(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func varExpression(v *scenario.Var) string {
	if !v.IsGenerator() {
		return v.Literal
	}

	call, ok := v.Expr.(*script.Call)
	if !ok {
		return v.Literal
	}

	args := make([]string, 0, len(call.Args))
	for _, arg := range call.Args {
		args = append(args, quoteDSLString(arg))
	}

	return call.Name + "(" + strings.Join(args, ", ") + ")"
}

func quoteDSLString(value string) string {
	var sb strings.Builder

	sb.WriteByte('"')

	for i := range len(value) {
		switch value[i] {
		case '\\':
			sb.WriteString(`\\`)
		case '"':
			sb.WriteString(`\"`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			sb.WriteByte(value[i])
		}
	}

	sb.WriteByte('"')

	return sb.String()
}

func (a *API) evalGenerator(ctx context.Context, v *scenario.Var, ep compiler.Entrypoint) (string, error) {
	call, ok := v.Expr.(*script.Call)
	if !ok {
		return "", fmt.Errorf("api.evalGenerator: %w: var %q has no call expression", ErrInvalidRequest, v.Name)
	}

	callCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	out, err := engine.InvokeFunction(callCtx, a.deps.Registry, ep.Path, call.Name, call.Args, "")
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
