package scenario

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/andrdru/reqpad/internal/script"
)

var (
	varNumberRe    = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	callPrefixRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*\(`)
	varSeparatorRe = regexp.MustCompile(`^#\s*-{3,}\s*(.*)$`)
)

func parseVarsMapping(node *yaml.Node, lines []string) ([]Var, error) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil, nil
	}

	if node.Kind != yaml.MappingNode {
		return nil, &LoadError{Line: node.Line, Msg: "vars must be a mapping"}
	}

	if node.Style&yaml.FlowStyle != 0 {
		return nil, &LoadError{Line: node.Line, Msg: "flow style is not supported"}
	}

	vars := make([]Var, 0, len(node.Content)/2)

	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		val := node.Content[i+1]

		v, err := parseVarNode(key, val, lines)
		if err != nil {
			return nil, err
		}

		vars = append(vars, v)
	}

	return vars, nil
}

func parseVarNode(key, val *yaml.Node, lines []string) (Var, error) {
	if key.Kind != yaml.ScalarNode {
		return Var{}, &LoadError{Line: key.Line, Msg: "variable name must be a scalar"}
	}

	name := key.Value
	if !script.IsValidIdent(name) {
		return Var{}, &LoadError{Line: key.Line, Msg: fmt.Sprintf("invalid variable name %q", name)}
	}

	if val.Kind == yaml.SequenceNode {
		return parseEnumVar(name, key, val, lines)
	}

	if val.Kind != yaml.ScalarNode {
		return Var{}, &LoadError{Line: val.Line, Msg: fmt.Sprintf("variable %q must be a scalar or a list", name)}
	}

	if val.Anchor != "" {
		return Var{}, &LoadError{Line: val.Line, Msg: "anchors are not supported"}
	}

	if val.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return Var{}, &LoadError{Line: val.Line, Msg: fmt.Sprintf("variable %q must be a single-line scalar", name)}
	}

	if val.Tag == "!!null" {
		return Var{}, &LoadError{Line: val.Line, Msg: fmt.Sprintf("empty value for %q", name)}
	}

	lineIdx := val.Line - 1
	if lineIdx < 0 || lineIdx >= len(lines) {
		return Var{}, &LoadError{Line: val.Line, Msg: "internal line reference out of range"}
	}

	body := strings.TrimSuffix(lines[lineIdx], "\r")
	cr := lines[lineIdx][len(body):]

	start := val.Column - 1
	if start < 0 || start > len(body) {
		return Var{}, &LoadError{Line: val.Line, Msg: "internal column reference out of range"}
	}

	valueRaw, valueEnd, err := scanValueToken(body, start, val.Line)
	if err != nil {
		return Var{}, err
	}

	v := Var{
		Name:      name,
		Comment:   extractComment(val.LineComment, body[valueEnd:]),
		Line:      val.Line,
		LineIndex: lineIdx,
		Prefix:    body[:start],
		Suffix:    body[valueEnd:] + cr,
		ValueRaw:  valueRaw,
	}

	if err := buildVarValue(&v, val, val.Line); err != nil {
		return Var{}, err
	}

	return v, nil
}

func parseEnumVar(name string, key, val *yaml.Node, lines []string) (Var, error) {
	if val.Anchor != "" {
		return Var{}, &LoadError{Line: val.Line, Msg: "anchors are not supported"}
	}

	if len(val.Content) == 0 {
		return Var{}, &LoadError{Line: val.Line, Msg: fmt.Sprintf("enum for %q must have at least one value", name)}
	}

	options := make([]string, 0, len(val.Content))
	seen := make(map[string]struct{}, len(val.Content))

	for _, item := range val.Content {
		value, err := enumItemValue(name, item)
		if err != nil {
			return Var{}, err
		}

		if _, dup := seen[value]; dup {
			return Var{}, &LoadError{Line: item.Line, Msg: fmt.Sprintf("duplicate enum value %q for %q", value, name)}
		}

		seen[value] = struct{}{}
		options = append(options, value)
	}

	lineIdx := val.Line - 1
	if lineIdx < 0 || lineIdx >= len(lines) {
		return Var{}, &LoadError{Line: val.Line, Msg: "internal line reference out of range"}
	}

	comment := val.LineComment
	if comment == "" {
		comment = key.LineComment
	}

	v := Var{
		Name:      name,
		Kind:      VarEnum,
		Type:      TypeString,
		Literal:   options[0],
		Options:   options,
		Comment:   extractComment(comment, ""),
		Line:      val.Line,
		LineIndex: lineIdx,
	}

	return v, nil
}

func enumItemValue(name string, item *yaml.Node) (string, error) {
	if item.Kind != yaml.ScalarNode {
		return "", &LoadError{Line: item.Line, Msg: fmt.Sprintf("enum for %q must contain scalars", name)}
	}

	if item.Anchor != "" {
		return "", &LoadError{Line: item.Line, Msg: "anchors are not supported"}
	}

	if item.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return "", &LoadError{Line: item.Line, Msg: fmt.Sprintf("enum for %q must use single-line values", name)}
	}

	if item.Tag == "!!null" {
		return "", &LoadError{Line: item.Line, Msg: fmt.Sprintf("empty enum value for %q", name)}
	}

	switch item.Tag {
	case "!!str", "!!int", "!!float":
		return item.Value, nil
	case "!!bool":
		return strings.ToLower(item.Value), nil
	default:
		return "", &LoadError{Line: item.Line, Msg: fmt.Sprintf("unsupported enum value type %q for %q", item.Tag, name)}
	}
}

func scanValueToken(body string, start, line int) (token string, endPos int, err error) {
	if start >= len(body) {
		return "", 0, &LoadError{Line: line, Msg: "empty value"}
	}

	if body[start] == '"' || body[start] == '\'' {
		end := scanQuotedEnd(body, start)
		if end > len(body) || end == start+1 {
			return "", 0, &LoadError{Line: line, Msg: "unterminated quoted value"}
		}

		return body[start:end], end, nil
	}

	regionEnd := len(body)
	for i := start; i < len(body); i++ {
		if body[i] == '#' && (i == start || isSpaceByte(body[i-1])) {
			regionEnd = i

			break
		}
	}

	end := regionEnd
	for end > start && isSpaceByte(body[end-1]) {
		end--
	}

	if end == start {
		return "", 0, &LoadError{Line: line, Msg: "empty value"}
	}

	return body[start:end], end, nil
}

func buildVarValue(v *Var, val *yaml.Node, line int) error {
	if val.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
		v.Kind = VarLiteral
		v.Type = TypeString
		v.Literal = val.Value
		v.Expr = &script.Literal{Kind: script.LiteralString, Value: val.Value, Line: line}

		return nil
	}

	switch val.Tag {
	case "!!int", "!!float":
		v.Kind = VarLiteral
		v.Type = TypeNumber
		v.Literal = val.Value
		v.Expr = &script.Literal{Kind: script.LiteralNumber, Value: val.Value, Line: line}
	case "!!bool":
		normalized := strings.ToLower(val.Value)
		v.Kind = VarLiteral
		v.Type = TypeBool
		v.Literal = normalized
		v.Expr = &script.Literal{Kind: script.LiteralBool, Value: normalized, Line: line}
	case "!!str":
		if strings.Contains(val.Value, "${") {
			return &LoadError{Line: line, Msg: fmt.Sprintf("substitutions are not allowed in vars: %q", val.Value)}
		}

		if callPrefixRe.MatchString(val.Value) {
			expr, err := script.ParseExpr(val.Value, line)
			if err != nil {
				return &LoadError{Line: line, Msg: fmt.Sprintf("invalid generator %q: %v", val.Value, err)}
			}

			call, ok := expr.(*script.Call)
			if !ok {
				return &LoadError{Line: line, Msg: fmt.Sprintf("invalid generator %q", val.Value)}
			}

			v.Kind = VarGenerator
			v.Type = TypeString
			v.Expr = call

			return nil
		}

		v.Kind = VarLiteral
		v.Type = TypeString
		v.Literal = val.Value
		v.Expr = &script.Literal{Kind: script.LiteralString, Value: val.Value, Line: line}
	default:
		return &LoadError{Line: line, Msg: fmt.Sprintf("unsupported value type %q", val.Tag)}
	}

	return nil
}

func extractComment(lineComment, suffix string) string {
	comment := lineComment

	if comment == "" {
		if idx := strings.IndexByte(suffix, '#'); idx >= 0 {
			comment = suffix[idx:]
		}
	}

	comment = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(comment), "#"))

	return comment
}

func scanQuotedEnd(s string, open int) int {
	quote := s[open]

	for i := open + 1; i < len(s); i++ {
		if quote == '"' && s[i] == '\\' {
			i++

			continue
		}

		if s[i] == quote {
			if quote == '\'' && i+1 < len(s) && s[i+1] == '\'' {
				i++

				continue
			}

			return i + 1
		}
	}

	return len(s)
}

func isSpaceByte(ch byte) bool {
	return ch == ' ' || ch == '\t'
}

// FormatValue renders a runtime value as a YAML scalar token, quoting strings when needed.
func FormatValue(value string) string {
	if varNumberRe.MatchString(value) || value == "true" || value == "false" {
		return value
	}

	if isPlainYAMLSafe(value) {
		return value
	}

	return quoteString(value)
}

// FormatTypedValue renders a runtime value as a YAML scalar token for the given variable type.
func FormatTypedValue(value string, typ ValueType) string {
	return formatValueForType(value, typ)
}

func formatValueForType(value string, typ ValueType) string {
	switch typ {
	case TypeNumber:
		if varNumberRe.MatchString(value) {
			return value
		}

		return quoteString(value)
	case TypeBool:
		if value == "true" || value == "false" {
			return value
		}

		return quoteString(value)
	case TypeString:
		return quoteString(value)
	default:
		return FormatValue(value)
	}
}

func isPlainYAMLSafe(value string) bool {
	if value == "" || strings.ContainsAny(value, "#:]{[}&*!|>'\"%@` \t") || strings.HasPrefix(value, "=") {
		return false
	}

	first := value[0]
	if first == '-' || first == '?' || first == ',' || first == ' ' || first == '\t' {
		return false
	}

	return !strings.ContainsAny(value, "\n\r\t")
}

func quoteString(value string) string {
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
		case '\t':
			sb.WriteString(`\t`)
		case '\r':
			sb.WriteString(`\r`)
		default:
			sb.WriteByte(value[i])
		}
	}

	sb.WriteByte('"')

	return sb.String()
}
