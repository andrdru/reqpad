package curlimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/scenario"
)

const (
	stepName         = "request"
	apiURLFieldID    = "base_url"
	apiURLVarName    = "API_URL"
	controlCharLimit = 0x20
	piecesCapacity   = 4
)

// ErrRole signals an unknown role value passed to ToScenario.
var ErrRole = errors.New("invalid role")

// ErrUnknownField signals a role override for an unknown field id.
var ErrUnknownField = errors.New("unknown field")

// ErrUnsupportedValue signals a hardcoded value that cannot be embedded into the DSL command.
var ErrUnsupportedValue = errors.New("unsupported value")

// ErrBuild signals a generated scenario that failed round-trip validation.
var ErrBuild = errors.New("scenario build error")

type piece struct {
	literal string
	varName string
}

type varDecl struct {
	name    string
	expr    string
	comment string
}

type scenarioBuilder struct {
	req     *ParsedRequest
	fields  []Field
	byID    map[string]*Field
	roles   map[string]Role
	vars    []varDecl
	varUsed map[string]struct{}
}

// ToScenario converts a parsed curl request into a scenario and its YAML text.
func ToScenario(req *ParsedRequest, roles map[string]Role) (*scenario.Scenario, string, error) {
	if req == nil {
		return nil, "", fmt.Errorf("curlimport.ToScenario: %w: nil request", ErrParse)
	}

	b := &scenarioBuilder{
		req:     req,
		fields:  Classify(req),
		byID:    make(map[string]*Field),
		roles:   make(map[string]Role),
		varUsed: make(map[string]struct{}),
	}

	for i := range b.fields {
		f := &b.fields[i]
		b.byID[f.ID] = f
		b.roles[f.ID] = f.Role
	}

	for id, role := range roles {
		if role != RoleHardcode && role != RoleInput && role != RoleRandom {
			return nil, "", fmt.Errorf("curlimport.ToScenario: %w: %q", ErrRole, role)
		}

		if _, ok := b.byID[id]; !ok {
			return nil, "", fmt.Errorf("curlimport.ToScenario: %w: %q", ErrUnknownField, id)
		}

		b.roles[id] = role
	}

	if err := b.validateRoles(); err != nil {
		return nil, "", err
	}

	if err := b.collectVars(); err != nil {
		return nil, "", err
	}

	parts, err := b.buildCommandParts()
	if err != nil {
		return nil, "", err
	}

	yaml := b.renderYAML(parts)

	sc, err := scenario.Parse(yaml, "")
	if err != nil {
		return nil, "", fmt.Errorf("curlimport.ToScenario: %w: %w", ErrBuild, err)
	}

	reg, regErr := builtinRegistry()
	if regErr != nil {
		return nil, "", fmt.Errorf("curlimport.ToScenario: %w", regErr)
	}

	if errs := scenario.Validate(sc, reg); len(errs) > 0 {
		return nil, "", fmt.Errorf("curlimport.ToScenario: %w: %w", ErrBuild, errors.Join(errs...))
	}

	return sc, yaml, nil
}

func builtinRegistry() (*functions.Registry, error) {
	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Builtins()); err != nil {
		return nil, fmt.Errorf("curlimport.builtinRegistry: %w", err)
	}

	return reg, nil
}

func (b *scenarioBuilder) validateRoles() error {
	for i := range b.fields {
		f := &b.fields[i]

		if !b.isVar(f.ID) {
			continue
		}

		if f.Kind != KindBody || f.Type == "raw" {
			continue
		}

		if f.Type != "string" && f.Type != "number" && f.Type != "bool" {
			return fmt.Errorf("curlimport.ToScenario: %w: field %q of type %s cannot be a variable", ErrRole, f.Name, f.Type)
		}

		if b.roleOf(f.ID) == RoleRandom && f.Type != "string" {
			return fmt.Errorf("curlimport.ToScenario: %w: field %q of type %s cannot be random", ErrRole, f.Name, f.Type)
		}
	}

	return nil
}

func (b *scenarioBuilder) roleOf(id string) Role {
	return b.roles[id]
}

func (b *scenarioBuilder) varNameOf(id string) string {
	return b.byID[id].VarName
}

func (b *scenarioBuilder) isVar(id string) bool {
	role := b.roleOf(id)

	return role == RoleInput || role == RoleRandom
}

func (b *scenarioBuilder) collectVars() error {
	base, ok := b.byID[apiURLFieldID]
	if ok {
		baseRole := b.roleOf(apiURLFieldID)
		if baseRole == RoleRandom {
			return fmt.Errorf("curlimport.ToScenario: %w: base_url cannot be random", ErrRole)
		}

		if baseRole != RoleHardcode {
			b.addVar(varDecl{
				name:    apiURLVarName,
				expr:    yamlQuote(base.Value),
				comment: base.Hint,
			})
		}
	}

	for i := range b.fields {
		f := &b.fields[i]
		if f.ID == apiURLFieldID {
			continue
		}

		role := b.roleOf(f.ID)

		switch role {
		case RoleRandom:
			if err := b.addVarChecked(varDecl{name: f.VarName, expr: "RAND_UUID()", comment: f.Hint}); err != nil {
				return err
			}
		case RoleInput:
			if err := b.addVarChecked(varDecl{name: f.VarName, expr: varValueToken(f), comment: f.Hint}); err != nil {
				return err
			}
		case RoleHardcode:
		default:
			return fmt.Errorf("curlimport.ToScenario: %w: %q", ErrRole, role)
		}
	}

	return nil
}

func (b *scenarioBuilder) addVar(vd varDecl) {
	b.vars = append(b.vars, vd)
	b.varUsed[vd.name] = struct{}{}
}

func (b *scenarioBuilder) addVarChecked(vd varDecl) error {
	if _, exists := b.varUsed[vd.name]; exists {
		return fmt.Errorf("curlimport.ToScenario: %w: duplicate variable %q", ErrBuild, vd.name)
	}

	b.addVar(vd)

	return nil
}

func varValueToken(f *Field) string {
	switch f.Type {
	case "number":
		if isJSONNumber(f.Value) {
			return f.Value
		}
	case "bool":
		if f.Value == "true" || f.Value == "false" {
			return f.Value
		}
	}

	return yamlQuote(f.Value)
}

func tryParseJSONTree(raw string) (*jsonNode, bool) {
	root, err := parseJSONTree(raw)
	if err != nil {
		return nil, false
	}

	return root, true
}

func isJSONNumber(value string) bool {
	if value == "" {
		return false
	}

	_, err := strconv.ParseFloat(value, 64)

	return err == nil
}

func yamlQuote(value string) string {
	var sb strings.Builder

	sb.WriteByte('"')

	for i := range len(value) {
		ch := value[i]

		switch ch {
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
			if ch < controlCharLimit {
				fmt.Fprintf(&sb, `\x%02x`, ch)

				continue
			}

			sb.WriteByte(ch)
		}
	}

	sb.WriteByte('"')

	return sb.String()
}

func (b *scenarioBuilder) buildCommandParts() ([]string, error) {
	urlArg, err := b.buildURL()
	if err != nil {
		return nil, err
	}

	first := "curl"

	if b.req.Method != "" && (b.req.Method != "GET" || b.req.ExplicitMethod) {
		if !isValidMethod(b.req.Method) {
			return nil, fmt.Errorf("curlimport.ToScenario: %w: invalid HTTP method %q", ErrUnsupportedValue, b.req.Method)
		}

		first += " -X " + b.req.Method
	}

	first += " " + urlArg

	parts := []string{first}

	headerParts, err := b.buildHeaderParts()
	if err != nil {
		return nil, err
	}

	parts = append(parts, headerParts...)

	dataParts, err := b.buildDataParts()
	if err != nil {
		return nil, err
	}

	parts = append(parts, dataParts...)

	formParts, err := b.buildFormParts()
	if err != nil {
		return nil, err
	}

	parts = append(parts, formParts...)

	authParts, err := b.buildAuthParts()
	if err != nil {
		return nil, err
	}

	parts = append(parts, authParts...)

	if b.req.Compressed {
		parts = append(parts, "--compressed")
	}

	return parts, nil
}

func (b *scenarioBuilder) buildURL() (string, error) {
	base, rest, ok := splitBaseURL(b.req.URL)
	if !ok {
		base = ""
		rest = b.req.URL
	}

	pathPart, queryRaw, hashPart := splitRestQuery(rest)

	pieces := make([]piece, 0, piecesCapacity)
	if ok && b.roleOf(apiURLFieldID) != RoleHardcode {
		pieces = append(pieces, piece{varName: apiURLVarName})
	} else {
		pieces = append(pieces, piece{literal: base})
	}

	pieces = append(pieces, piece{literal: pathPart})

	if queryRaw != "" {
		pieces = append(pieces, piece{literal: "?"})
		pieces = append(pieces, b.queryPieces(splitQueryParts(queryRaw))...)
	}

	pieces = append(pieces, piece{literal: hashPart})

	return buildDoubleArg(pieces)
}

func (b *scenarioBuilder) queryPieces(queryParts []queryPart) []piece {
	pieces := make([]piece, 0, len(queryParts)*2)

	for i, qp := range queryParts {
		if i > 0 {
			pieces = append(pieces, piece{literal: "&"})
		}

		id := "query:" + strconv.Itoa(i)
		if _, exists := b.byID[id]; !exists || !b.isVar(id) {
			pieces = append(pieces, piece{literal: qp.Raw})

			continue
		}

		if strings.Contains(qp.Raw, "=") {
			pieces = append(pieces, piece{literal: qp.Key + "="})
		} else {
			pieces = append(pieces, piece{literal: qp.Key})
		}

		pieces = append(pieces, piece{varName: b.varNameOf(id)})
	}

	return pieces
}

func splitRestQuery(rest string) (pathPart, query, hash string) {
	if idx := strings.IndexByte(rest, '#'); idx >= 0 {
		hash = rest[idx:]
		rest = rest[:idx]
	}

	if idx := strings.IndexByte(rest, '?'); idx >= 0 {
		return rest[:idx], rest[idx+1:], hash
	}

	return rest, "", hash
}

func (b *scenarioBuilder) buildHeaderParts() ([]string, error) {
	parts := make([]string, 0, len(b.req.Headers))
	headerIdx := 0

	for _, h := range b.req.Headers {
		pieces := make([]piece, 0, 2)
		pieces = append(pieces, piece{literal: h.Name + ": "})

		valuePiece, err := b.headerValuePiece(h, &headerIdx)
		if err != nil {
			return nil, err
		}

		pieces = append(pieces, valuePiece)

		arg, err := buildDoubleArg(pieces)
		if err != nil {
			return nil, err
		}

		parts = append(parts, "-H "+arg)
	}

	return parts, nil
}

func (b *scenarioBuilder) headerValuePiece(h Header, headerIdx *int) (piece, error) {
	if !h.Derived {
		id := "header:" + strconv.Itoa(*headerIdx)
		(*headerIdx)++

		if b.isVar(id) {
			return piece{varName: b.varNameOf(id)}, nil
		}
	}

	if err := checkLiteral(h.Value); err != nil {
		return piece{}, err
	}

	return piece{literal: h.Value}, nil
}

func (b *scenarioBuilder) buildDataParts() ([]string, error) {
	if len(b.req.Data) == 0 {
		return nil, nil
	}

	parts := make([]string, 0, len(b.req.Data))

	if b.req.JSONBody() {
		arg, ok, err := b.buildJSONBodyArg()
		if err != nil {
			return nil, err
		}

		if ok {
			return []string{"-d " + arg}, nil
		}
	}

	rawParts := 0

	for _, d := range b.req.Data {
		if d.Kind == DataRaw {
			rawParts++
		}
	}

	raw := b.req.RawBody()
	urlIdx := 0

	for _, d := range b.req.Data {
		flag := d.Flag
		if flag == "" {
			flag = "-d"
		}

		if d.Kind == DataRaw {
			part, err := b.buildRawDataPart(d, flag, rawParts, raw)
			if err != nil {
				return nil, err
			}

			parts = append(parts, part)

			continue
		}

		id := "data_urlencode:" + strconv.Itoa(urlIdx)
		urlIdx++

		if _, ok := b.byID[id]; ok && b.isVar(id) {
			parts = append(parts, flag+` "${`+b.varNameOf(id)+`}"`)

			continue
		}

		arg, err := buildSingleArg([]piece{{literal: d.Value}})
		if err != nil {
			return nil, err
		}

		parts = append(parts, flag+" "+arg)
	}

	return parts, nil
}

func (b *scenarioBuilder) buildRawDataPart(d DataPart, flag string, rawParts int, raw string) (string, error) {
	if rawParts == 1 {
		if _, ok := b.byID["body"]; ok && b.isVar("body") {
			return flag + ` "${` + b.varNameOf("body") + `}"`, nil
		}

		arg, err := buildSingleArg([]piece{{literal: raw}})
		if err != nil {
			return "", err
		}

		return flag + " " + arg, nil
	}

	arg, err := buildSingleArg([]piece{{literal: d.Value}})
	if err != nil {
		return "", err
	}

	return flag + " " + arg, nil
}

func (b *scenarioBuilder) buildJSONBodyArg() (result string, ok bool, err error) {
	root, parsedOK := tryParseJSONTree(b.req.RawBody())
	if !parsedOK {
		return "", false, nil
	}

	pieces, err := b.jsonPieces(root, "", "")
	if err != nil {
		return "", false, err
	}

	bodyArg, err := buildSingleArg(pieces)
	if err != nil {
		return "", false, err
	}

	return bodyArg, true, nil
}

func (b *scenarioBuilder) jsonPieces(node *jsonNode, path, pointer string) ([]piece, error) {
	switch node.Kind {
	case "object":
		if len(node.Children) == 0 {
			return b.jsonLeafPieces(node, pointer)
		}

		pieces := []piece{{literal: "{"}}

		for i, child := range node.Children {
			if i > 0 {
				pieces = append(pieces, piece{literal: ", "})
			}

			keyJSON, err := json.Marshal(child.Key)
			if err != nil {
				return nil, fmt.Errorf("curlimport.jsonPieces: %w", err)
			}

			pieces = append(pieces, piece{literal: string(keyJSON) + ": "})

			childPieces, err := b.jsonPieces(child, path+"."+child.Key, pointer+"/"+jsonPointerEscape(child.Key))
			if err != nil {
				return nil, err
			}

			pieces = append(pieces, childPieces...)
		}

		pieces = append(pieces, piece{literal: "}"})

		return pieces, nil
	case "array":
		if len(node.Children) == 0 {
			return b.jsonLeafPieces(node, pointer)
		}

		pieces := []piece{{literal: "["}}

		for i, child := range node.Children {
			if i > 0 {
				pieces = append(pieces, piece{literal: ", "})
			}

			childPieces, err := b.jsonPieces(child, path+"["+strconv.Itoa(i)+"]", pointer+"/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}

			pieces = append(pieces, childPieces...)
		}

		pieces = append(pieces, piece{literal: "]"})

		return pieces, nil
	default:
		return b.jsonLeafPieces(node, pointer)
	}
}

func (b *scenarioBuilder) jsonLeafPieces(node *jsonNode, pointer string) ([]piece, error) {
	id := "body:" + pointer
	f, ok := b.byID[id]

	if ok && b.isVar(id) {
		if node.Kind == "string" && hasUnsafeJSONStringDefault(node.Value) {
			return nil, fmt.Errorf("curlimport: %w: JSON string default contains unsafe characters", ErrUnsupportedValue)
		}

		varName := f.VarName
		if node.Kind == "string" {
			return []piece{{literal: `"`}, {varName: varName}, {literal: `"`}}, nil
		}

		return []piece{{varName: varName}}, nil
	}

	literal, err := jsonNodeLiteral(node)
	if err != nil {
		return nil, err
	}

	return []piece{{literal: literal}}, nil
}

func hasUnsafeJSONStringDefault(value string) bool {
	if strings.ContainsAny(value, "\"\\") {
		return true
	}

	for i := range len(value) {
		if value[i] < 0x20 || value[i] == 0x7f {
			return true
		}
	}

	return strings.ContainsAny(value, "\u0085\u2028\u2029")
}

func jsonNodeLiteral(node *jsonNode) (string, error) {
	switch node.Kind {
	case "string":
		data, err := json.Marshal(node.Value)
		if err != nil {
			return "", fmt.Errorf("curlimport.jsonNodeLiteral: %w", err)
		}

		return string(data), nil
	case "number", "bool":
		return node.Value, nil
	case "null":
		return "null", nil
	case "object":
		return "{}", nil
	case "array":
		return "[]", nil
	default:
		return "", fmt.Errorf("curlimport.jsonNodeLiteral: %w: unknown kind %q", ErrBuild, node.Kind)
	}
}

func (b *scenarioBuilder) buildFormParts() ([]string, error) {
	parts := make([]string, 0, len(b.req.Form))

	for i, f := range b.req.Form {
		id := "form:" + f.Name + ":" + strconv.Itoa(i)
		pieces := []piece{{literal: f.Name + "="}}

		if _, ok := b.byID[id]; ok && b.isVar(id) {
			pieces = append(pieces, piece{varName: b.varNameOf(id)})
		} else {
			if err := checkLiteral(f.Value); err != nil {
				return nil, err
			}

			pieces = append(pieces, piece{literal: f.Value})
		}

		arg, err := buildDoubleArg(pieces)
		if err != nil {
			return nil, err
		}

		flag := "-F"
		if f.FormString {
			flag = "--form-string"
		}

		parts = append(parts, flag+" "+arg)
	}

	return parts, nil
}

func (b *scenarioBuilder) buildAuthParts() ([]string, error) {
	parts := make([]string, 0, piecesCapacity)

	if b.req.User != "" {
		arg, err := b.simpleFieldArg("user", "user")
		if err != nil {
			return nil, err
		}

		parts = append(parts, "-u "+arg)
	}

	if len(b.req.Cookies) > 0 {
		arg, err := b.simpleFieldArg("cookie", strings.Join(b.req.Cookies, "; "))
		if err != nil {
			return nil, err
		}

		parts = append(parts, "-b "+arg)
	}

	if b.req.UserAgent != "" {
		arg, err := b.simpleFieldArg("user_agent", b.req.UserAgent)
		if err != nil {
			return nil, err
		}

		parts = append(parts, "-A "+arg)
	}

	if b.req.Referer != "" {
		arg, err := b.simpleFieldArg("referer", b.req.Referer)
		if err != nil {
			return nil, err
		}

		parts = append(parts, "-e "+arg)
	}

	return parts, nil
}

func (b *scenarioBuilder) simpleFieldArg(id, value string) (string, error) {
	if _, ok := b.byID[id]; ok && b.isVar(id) {
		return `"${` + b.varNameOf(id) + `}"`, nil
	}

	if err := checkLiteral(value); err != nil {
		return "", err
	}

	return buildDoubleArg([]piece{{literal: value}})
}

func (b *scenarioBuilder) renderYAML(parts []string) string {
	var sb strings.Builder

	sb.WriteString("# generated by reqpad curl import\n\n")

	if len(b.vars) > 0 {
		sb.WriteString("vars:\n")

		for _, v := range b.vars {
			fmt.Fprintf(&sb, "  %s: %s", v.name, v.expr)

			if v.comment != "" {
				fmt.Fprintf(&sb, "  # %s", sanitizeComment(v.comment))
			}

			sb.WriteByte('\n')
		}

		sb.WriteByte('\n')
	}

	sb.WriteString("steps:\n  " + stepName + ":\n    script: |\n")

	for i, part := range parts {
		sb.WriteString("      " + part)

		if i < len(parts)-1 {
			sb.WriteString(" \\")
		}

		sb.WriteByte('\n')
	}

	return sb.String()
}

func sanitizeComment(comment string) string {
	var sb strings.Builder

	for _, r := range comment {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 {
			sb.WriteByte(' ')

			continue
		}

		sb.WriteRune(r)
	}

	return sb.String()
}

func checkLiteral(value string) error {
	if strings.Contains(value, "${") {
		return fmt.Errorf("curlimport: %w: value contains ${", ErrUnsupportedValue)
	}

	for i := range len(value) {
		if value[i] < 0x20 || value[i] == 0x7f {
			return fmt.Errorf("curlimport: %w: control character in value", ErrUnsupportedValue)
		}
	}

	if strings.ContainsAny(value, "\u0085\u2028\u2029") {
		return fmt.Errorf("curlimport: %w: line separator in value", ErrUnsupportedValue)
	}

	return nil
}

func buildDoubleArg(pieces []piece) (string, error) {
	var sb strings.Builder

	sb.WriteByte('"')

	for _, p := range pieces {
		if p.varName != "" {
			sb.WriteString("${" + p.varName + "}")

			continue
		}

		if err := checkLiteral(p.literal); err != nil {
			return "", err
		}

		for i := range len(p.literal) {
			ch := p.literal[i]

			switch ch {
			case '\\', '"', '$', '`':
				sb.WriteByte('\\')
				sb.WriteByte(ch)
			default:
				sb.WriteByte(ch)
			}
		}
	}

	sb.WriteByte('"')

	return sb.String(), nil
}

func buildSingleArg(pieces []piece) (string, error) {
	var sb strings.Builder

	sb.WriteByte('\'')

	for _, p := range pieces {
		if p.varName != "" {
			sb.WriteString("${" + p.varName + "}")

			continue
		}

		if err := checkLiteral(p.literal); err != nil {
			return "", err
		}

		sb.WriteString(strings.ReplaceAll(p.literal, "'", `'\''`))
	}

	sb.WriteByte('\'')

	return sb.String(), nil
}
