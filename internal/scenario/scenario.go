package scenario

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/andrdru/reqpad/internal/script"
)

const (
	keyEntrypoint = "entrypoint"
	keyVars       = "vars"
	keySteps      = "steps"
	keyScript     = "script"
)

// ErrLoad signals a structural error while loading a scenario file.
var ErrLoad = errors.New("scenario load error")

// ErrVarsModified signals that top-level vars lines were changed manually since load.
var ErrVarsModified = errors.New("vars lines modified")

// ErrUnknownVar signals a reference to a variable that is not declared.
var ErrUnknownVar = errors.New("unknown var")

// ErrNoPath signals an attempt to save a scenario without a file path.
var ErrNoPath = errors.New("scenario path is empty")

// LoadError is a scenario loading error with a file line number.
type LoadError struct {
	Line int
	Msg  string
}

func (e *LoadError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("scenario load error at line %d: %s", e.Line, e.Msg)
	}

	return fmt.Sprintf("scenario load error: %s", e.Msg)
}

// Unwrap returns ErrLoad.
func (*LoadError) Unwrap() error {
	return ErrLoad
}

// ValueType is the form/type classification of a literal variable value.
type ValueType string

const (
	// TypeNumber is an integer or decimal literal.
	TypeNumber ValueType = "number"
	// TypeString is a string literal or a generator.
	TypeString ValueType = "string"
	// TypeBool is a true/false literal.
	TypeBool ValueType = "bool"
)

// VarKind distinguishes literal variables from generator expressions.
type VarKind int

const (
	VarUnknown VarKind = 0
	// VarLiteral is a constant scalar value.
	VarLiteral VarKind = 1
	// VarGenerator is a function call re-evaluated per run.
	VarGenerator VarKind = 2
	// VarEnum is a variable whose YAML value is a list of allowed options.
	VarEnum VarKind = 3
)

// Var is a flat scenario variable declaration.
type Var struct {
	Name      string
	Kind      VarKind
	Type      ValueType
	Literal   string
	Options   []string
	Expr      script.Expr
	Comment   string
	Line      int
	LineIndex int
	Prefix    string
	Suffix    string
	ValueRaw  string
}

// IsGenerator reports whether the variable value is a generator expression.
func (v Var) IsGenerator() bool {
	return v.Kind == VarGenerator
}

// FormType returns the UI form field type of the variable.
func (v Var) FormType() string {
	if v.Kind == VarEnum {
		return "select"
	}

	switch v.Type {
	case TypeNumber:
		return "number"
	case TypeBool:
		return "checkbox"
	default:
		return "text"
	}
}

// Step is a named scenario step with local vars and a DSL script.
type Step struct {
	Name       string
	Line       int
	Vars       []Var
	Script     string
	ScriptLine int
	Program    *script.Program
}

// Scenario is a parsed scenario file.
type Scenario struct {
	Path               string
	Entrypoint         string
	EntrypointLine     int
	Vars               []Var
	VarSeparators      []int
	VarSeparatorLabels map[int]string
	Steps              []Step
}

// Var returns a top-level variable by name.
func (s *Scenario) Var(name string) (*Var, bool) {
	for i := range s.Vars {
		if s.Vars[i].Name == name {
			return &s.Vars[i], true
		}
	}

	return nil, false
}

// Step returns a step by name.
func (s *Scenario) Step(name string) (*Step, bool) {
	for i := range s.Steps {
		if s.Steps[i].Name == name {
			return &s.Steps[i], true
		}
	}

	return nil, false
}

// Var returns a step-local variable by name.
func (st *Step) Var(name string) (*Var, bool) {
	for i := range st.Vars {
		if st.Vars[i].Name == name {
			return &st.Vars[i], true
		}
	}

	return nil, false
}

// Load reads and parses a YAML scenario file from disk.
func Load(path string) (*Scenario, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("scenario.Load: %w", err)
	}

	return Parse(string(data), path)
}

// Parse parses YAML scenario text; path is only recorded for later SaveVars calls.
func Parse(text, path string) (*Scenario, error) {
	var doc yaml.Node

	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, &LoadError{Msg: err.Error()}
	}

	sc := &Scenario{Path: path}

	if doc.Kind == 0 || len(doc.Content) == 0 {
		return sc, nil
	}

	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return sc, nil
	}

	if root.Kind != yaml.MappingNode {
		return nil, &LoadError{Line: root.Line, Msg: "top-level must be a mapping"}
	}

	if root.Style&yaml.FlowStyle != 0 {
		return nil, &LoadError{Line: root.Line, Msg: "flow style is not supported"}
	}

	lines := strings.Split(text, "\n")
	seen := make(map[string]bool)

	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i]
		val := root.Content[i+1]

		if key.Kind != yaml.ScalarNode {
			return nil, &LoadError{Line: key.Line, Msg: "top-level key must be a scalar"}
		}

		if seen[key.Value] {
			return nil, &LoadError{Line: key.Line, Msg: fmt.Sprintf("duplicate key %q", key.Value)}
		}

		seen[key.Value] = true

		switch key.Value {
		case keyEntrypoint:
			value, err := parseEntrypoint(val)
			if err != nil {
				return nil, err
			}

			sc.Entrypoint = value
			sc.EntrypointLine = val.Line
		case keyVars:
			vars, err := parseVarsMapping(val, lines)
			if err != nil {
				return nil, err
			}

			sc.Vars = vars
			sc.VarSeparators, sc.VarSeparatorLabels = parseVarSeparators(
				lines, key.Line, nextTopLevelLine(root, i, len(lines)),
			)
		case keySteps:
			steps, err := parseStepsMapping(val, lines)
			if err != nil {
				return nil, err
			}

			sc.Steps = steps
		default:
			return nil, &LoadError{Line: key.Line, Msg: fmt.Sprintf("unknown key %q", key.Value)}
		}
	}

	return sc, nil
}

func nextTopLevelLine(root *yaml.Node, contentIdx, totalLines int) int {
	if contentIdx+2 >= len(root.Content) {
		return totalLines
	}

	lineIdx := root.Content[contentIdx+2].Line - 1
	if lineIdx > totalLines {
		return totalLines
	}

	return lineIdx
}

func parseVarSeparators(lines []string, startIdx, endIdx int) (indices []int, labels map[int]string) {
	if startIdx < 0 {
		startIdx = 0
	}

	if endIdx > len(lines) {
		endIdx = len(lines)
	}

	for i := startIdx; i < endIdx; i++ {
		match := varSeparatorRe.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if match == nil {
			continue
		}

		indices = append(indices, i)

		label := strings.TrimSpace(match[1])
		if label != "" {
			if labels == nil {
				labels = make(map[int]string)
			}

			labels[i] = label
		}
	}

	return indices, labels
}

func parseEntrypoint(node *yaml.Node) (string, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", &LoadError{Line: node.Line, Msg: "entrypoint must be a string"}
	}

	if node.Anchor != "" {
		return "", &LoadError{Line: node.Line, Msg: "anchors are not supported"}
	}

	if strings.TrimSpace(node.Value) == "" {
		return "", &LoadError{Line: node.Line, Msg: "entrypoint value is empty"}
	}

	return node.Value, nil
}

func parseStepsMapping(node *yaml.Node, lines []string) ([]Step, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}

	if node.Kind != yaml.MappingNode {
		return nil, &LoadError{Line: node.Line, Msg: "steps must be a mapping"}
	}

	if node.Style&yaml.FlowStyle != 0 {
		return nil, &LoadError{Line: node.Line, Msg: "flow style is not supported"}
	}

	steps := make([]Step, 0, len(node.Content)/2)

	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		val := node.Content[i+1]

		if key.Kind != yaml.ScalarNode {
			return nil, &LoadError{Line: key.Line, Msg: "step name must be a scalar"}
		}

		if !isStepName(key.Value) {
			return nil, &LoadError{Line: key.Line, Msg: fmt.Sprintf("invalid step name %q", key.Value)}
		}

		if strings.TrimSpace(key.Value) == "" {
			return nil, &LoadError{Line: key.Line, Msg: "empty step name"}
		}

		step, err := parseStep(key.Value, key.Line, val, lines)
		if err != nil {
			return nil, err
		}

		steps = append(steps, step)
	}

	return steps, nil
}

func parseStep(name string, line int, node *yaml.Node, lines []string) (Step, error) {
	step := Step{Name: name, Line: line}

	if node.Kind != yaml.MappingNode || node.Style&yaml.FlowStyle != 0 {
		return Step{}, &LoadError{Line: node.Line, Msg: fmt.Sprintf("step %q must be a block mapping", name)}
	}

	seen := make(map[string]bool)

	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		val := node.Content[i+1]

		if key.Kind != yaml.ScalarNode {
			return Step{}, &LoadError{Line: key.Line, Msg: "step key must be a scalar"}
		}

		if seen[key.Value] {
			return Step{}, &LoadError{Line: key.Line, Msg: fmt.Sprintf("duplicate step key %q", key.Value)}
		}

		seen[key.Value] = true

		switch key.Value {
		case keyVars:
			vars, err := parseVarsMapping(val, lines)
			if err != nil {
				return Step{}, err
			}

			step.Vars = vars
		case keyScript:
			src, err := parseScript(val)
			if err != nil {
				return Step{}, err
			}

			step.Script = src.text
			step.ScriptLine = src.line
		default:
			return Step{}, &LoadError{Line: key.Line, Msg: fmt.Sprintf("unknown step key %q", key.Value)}
		}
	}

	return step, nil
}

type parsedScript struct {
	text string
	line int
}

func parseScript(node *yaml.Node) (parsedScript, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return parsedScript{}, &LoadError{Line: node.Line, Msg: "script must be a string"}
	}

	if node.Anchor != "" {
		return parsedScript{}, &LoadError{Line: node.Line, Msg: "anchors are not supported"}
	}

	line := node.Line
	if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		line++
	}

	return parsedScript{text: node.Value, line: line}, nil
}

// IsValidStepName reports whether name can be used as a step key in a scenario.
func IsValidStepName(name string) bool {
	return isStepName(name)
}

func isStepName(name string) bool {
	if name == "" {
		return false
	}

	for i := range len(name) {
		ch := name[i]
		isLetter := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
		isDigit := ch >= '0' && ch <= '9'

		if i == 0 && !isLetter {
			return false
		}

		if !isLetter && !isDigit && ch != '-' {
			return false
		}
	}

	return true
}
