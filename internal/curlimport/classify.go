package curlimport

import (
	"encoding/json"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/andrdru/reqpad/internal/script"
)

// Role defines how an imported field is rendered in the scenario.
type Role string

const (
	// RoleHardcode keeps the value inline in the curl command.
	RoleHardcode Role = "hardcode"
	// RoleInput creates a scenario variable with the value as default.
	RoleInput Role = "input"
	// RoleRandom creates a scenario variable with a RAND_UUID() generator.
	RoleRandom Role = "random"
)

// FieldKind classifies an imported curl request field.
type FieldKind string

const (
	// KindBaseURL is the scheme+host part of the URL.
	KindBaseURL FieldKind = "base_url"
	// KindQuery is a URL query parameter.
	KindQuery FieldKind = "query"
	// KindHeader is an HTTP header.
	KindHeader FieldKind = "header"
	// KindBody is the request body or a JSON body leaf.
	KindBody FieldKind = "body"
	// KindDataURLEncode is a --data-urlencode value.
	KindDataURLEncode FieldKind = "data_urlencode"
	// KindForm is a -F form field.
	KindForm FieldKind = "form"
	// KindUser is a curl -u credential.
	KindUser FieldKind = "user"
	// KindCookie is a curl -b cookie value.
	KindCookie FieldKind = "cookie"
	// KindUserAgent is a curl -A user agent.
	KindUserAgent FieldKind = "user_agent"
	// KindReferer is a curl -e referer.
	KindReferer FieldKind = "referer"
)

// Field is a single editable/classified item of an imported curl request.
type Field struct {
	ID      string    `json:"id"`
	Kind    FieldKind `json:"kind"`
	Name    string    `json:"name"`
	Value   string    `json:"value"`
	Type    string    `json:"type"`
	Path    string    `json:"path,omitempty"`
	Role    Role      `json:"role"`
	VarName string    `json:"var_name"`
	Hint    string    `json:"hint,omitempty"`
	File    bool      `json:"file,omitempty"`
}

type jsonNode struct {
	Kind     string
	Key      string
	Value    string
	Children []*jsonNode
}

type fieldBuilder struct {
	fields []Field
	used   map[string]struct{}
	next   map[string]int
}

func newFieldBuilder() *fieldBuilder {
	return &fieldBuilder{used: make(map[string]struct{}), next: make(map[string]int)}
}

func (b *fieldBuilder) add(f Field) {
	f.VarName = b.uniqueName(f.VarName)
	b.fields = append(b.fields, f)
}

func (b *fieldBuilder) uniqueName(name string) string {
	if name == "" {
		name = "VALUE"
	}

	if script.IsReservedWord(name) {
		name = "V_" + name
	}

	if _, exists := b.used[name]; !exists {
		b.used[name] = struct{}{}

		return name
	}

	next := b.next[name]
	if next < 2 {
		next = 2
	}

	for {
		candidate := name + "_" + strconv.Itoa(next)
		next++

		if _, exists := b.used[candidate]; exists {
			continue
		}

		b.used[candidate] = struct{}{}
		b.next[name] = next

		return candidate
	}
}

// Classify returns editable field views of a parsed curl request with suggested roles.
// ToScenario rebuilds values from the request and only applies role overrides by field id.
func Classify(req *ParsedRequest) []Field {
	b := newFieldBuilder()

	if req == nil {
		return nil
	}

	classifyURL(b, req.URL)

	headerIdx := 0

	for _, h := range req.Headers {
		if h.Derived {
			continue
		}

		role := suggestRole(h.Name, h.Value)
		hint := "заголовок " + h.Name

		b.add(Field{
			ID:      "header:" + strconv.Itoa(headerIdx),
			Kind:    KindHeader,
			Name:    h.Name,
			Value:   h.Value,
			Type:    "string",
			Role:    role,
			VarName: snakeUpper(h.Name),
			Hint:    hint,
		})

		headerIdx++
	}

	classifyData(b, req)
	classifyForm(b, req.Form)

	if req.User != "" {
		b.add(Field{
			ID:      "user",
			Kind:    KindUser,
			Name:    "user",
			Value:   req.User,
			Type:    "string",
			Role:    suggestRole("user", req.User),
			VarName: "USER_CRED",
			Hint:    "curl -u",
		})
	}

	if len(req.Cookies) > 0 {
		value := strings.Join(req.Cookies, "; ")

		b.add(Field{
			ID:      "cookie",
			Kind:    KindCookie,
			Name:    "cookie",
			Value:   value,
			Type:    "string",
			Role:    suggestRole("cookie", value),
			VarName: "COOKIE",
			Hint:    "curl -b",
		})
	}

	if req.UserAgent != "" {
		b.add(Field{
			ID:      "user_agent",
			Kind:    KindUserAgent,
			Name:    "User-Agent",
			Value:   req.UserAgent,
			Type:    "string",
			Role:    suggestRole("User-Agent", req.UserAgent),
			VarName: "USER_AGENT",
			Hint:    "curl -A",
		})
	}

	if req.Referer != "" {
		b.add(Field{
			ID:      "referer",
			Kind:    KindReferer,
			Name:    "Referer",
			Value:   req.Referer,
			Type:    "string",
			Role:    suggestRole("Referer", req.Referer),
			VarName: "REFERER",
			Hint:    "curl -e",
		})
	}

	return b.fields
}

func stripFragment(s string) string {
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		return s[:idx]
	}

	return s
}

func classifyURL(b *fieldBuilder, rawURL string) {
	base, rest, ok := splitBaseURL(rawURL)
	if ok {
		b.add(Field{
			ID:      "base_url",
			Kind:    KindBaseURL,
			Name:    "URL",
			Value:   base,
			Type:    "string",
			Role:    RoleInput,
			VarName: "API_URL",
			Hint:    "схема+хост URL",
		})
	}

	rest = stripFragment(rest)

	queryIdx := strings.IndexByte(rest, '?')
	if queryIdx < 0 {
		return
	}

	query := rest[queryIdx+1:]
	if query == "" {
		return
	}

	for i, part := range splitQueryParts(query) {
		if !strings.Contains(part.Raw, "=") {
			continue
		}

		value := part.Value
		role := suggestRole(part.Key, value)

		if decoded, err := url.QueryUnescape(part.Value); err == nil && decoded != part.Value {
			role = RoleHardcode
		}

		name := part.Key
		if name == "" {
			name = "query"
		}

		b.add(Field{
			ID:      "query:" + strconv.Itoa(i),
			Kind:    KindQuery,
			Name:    name,
			Value:   value,
			Type:    "string",
			Role:    role,
			VarName: snakeUpper(name),
			Hint:    "query-параметр " + name,
		})
	}
}

func classifyData(b *fieldBuilder, req *ParsedRequest) {
	if len(req.Data) == 0 {
		return
	}

	if req.JSONBody() {
		if classifyJSONBody(b, req.RawBody()) {
			return
		}
	}

	hasRaw := false

	for _, part := range req.Data {
		if part.Kind == DataRaw {
			hasRaw = true

			break
		}
	}

	raw := req.RawBody()
	if hasRaw {
		role := suggestRole("body", raw)

		b.add(Field{
			ID:      "body",
			Kind:    KindBody,
			Name:    "body",
			Value:   raw,
			Type:    "raw",
			Role:    role,
			VarName: "BODY",
			Hint:    "тело запроса",
		})
	}

	idx := 0

	for _, part := range req.Data {
		if part.Kind != DataURLEncode {
			continue
		}

		name, valPart := dataURLEncodeParts(part.Value)
		role := suggestRole(name, valPart)

		b.add(Field{
			ID:      "data_urlencode:" + strconv.Itoa(idx),
			Kind:    KindDataURLEncode,
			Name:    name,
			Value:   part.Value,
			Type:    "string",
			Role:    role,
			VarName: snakeUpper(name),
			Hint:    "data-urlencode",
		})

		idx++
	}
}

func classifyJSONBody(b *fieldBuilder, raw string) bool {
	root, err := parseJSONTree(raw)
	if err != nil {
		return false
	}

	leaves := make([]*jsonLeaf, 0)
	collectLeaves(root, "", "", &leaves)

	if len(leaves) == 0 {
		b.add(Field{
			ID:      "body",
			Kind:    KindBody,
			Name:    "body",
			Value:   raw,
			Type:    "raw",
			Role:    RoleHardcode,
			VarName: "BODY",
			Hint:    "тело запроса",
		})

		return true
	}

	for _, leaf := range leaves {
		role := RoleHardcode

		if leaf.node.Kind == "string" && isPlaceholder(leaf.node.Value) {
			role = RoleInput
		}

		name := leafVarName(leaf.path)

		b.add(Field{
			ID:      "body:" + leaf.pointer,
			Kind:    KindBody,
			Name:    leaf.path,
			Value:   leaf.node.Value,
			Type:    leaf.node.Kind,
			Path:    leaf.pointer,
			Role:    role,
			VarName: name,
			Hint:    "JSON body " + leaf.path,
		})
	}

	return true
}

type jsonLeaf struct {
	path    string
	pointer string
	node    *jsonNode
}

func collectLeaves(node *jsonNode, path, pointer string, out *[]*jsonLeaf) {
	switch node.Kind {
	case "object":
		if len(node.Children) == 0 {
			*out = append(*out, &jsonLeaf{path: path, pointer: pointer, node: node})

			return
		}

		for _, child := range node.Children {
			collectLeaves(child, path+"."+child.Key, pointer+"/"+jsonPointerEscape(child.Key), out)
		}
	case "array":
		if len(node.Children) == 0 {
			*out = append(*out, &jsonLeaf{path: path, pointer: pointer, node: node})

			return
		}

		for i, child := range node.Children {
			idx := strconv.Itoa(i)
			collectLeaves(child, path+"["+idx+"]", pointer+"/"+idx, out)
		}
	default:
		*out = append(*out, &jsonLeaf{path: path, pointer: pointer, node: node})
	}
}

func jsonPointerEscape(key string) string {
	key = strings.ReplaceAll(key, "~", "~0")

	return strings.ReplaceAll(key, "/", "~1")
}

func leafVarName(path string) string {
	segment := path

	for strings.HasSuffix(segment, "]") {
		open := strings.LastIndexByte(segment, '[')
		if open < 0 {
			break
		}

		if _, err := strconv.Atoi(segment[open+1 : len(segment)-1]); err != nil {
			break
		}

		segment = segment[:open]
	}

	if idx := strings.LastIndexAny(segment, ".["); idx >= 0 {
		segment = segment[idx+1:]
	}

	if segment == "" {
		return snakeUpper(path)
	}

	return snakeUpper(segment)
}

func classifyForm(b *fieldBuilder, form []FormField) {
	for i, f := range form {
		role := suggestRole(f.Name, f.Value)
		if f.File {
			role = RoleHardcode
		}

		b.add(Field{
			ID:      "form:" + f.Name + ":" + strconv.Itoa(i),
			Kind:    KindForm,
			Name:    f.Name,
			Value:   f.Value,
			Type:    "string",
			Role:    role,
			VarName: snakeUpper(f.Name),
			Hint:    "form-поле " + f.Name,
			File:    f.File,
		})
	}
}

func dataURLEncodeParts(value string) (name, val string) {
	if namePart, valPart, ok := strings.Cut(value, "="); ok {
		if namePart == "" {
			return "data", valPart
		}

		return namePart, valPart
	}

	if namePart, valPart, ok := strings.Cut(value, "@"); ok && namePart != "" {
		return namePart, valPart
	}

	return "data", value
}

func suggestRole(name, value string) Role {
	if strings.EqualFold(name, "Idempotency-Key") || strings.EqualFold(name, "X-Request-Id") {
		return RoleRandom
	}

	if isPlaceholder(value) {
		return RoleInput
	}

	return RoleHardcode
}

func isPlaceholder(value string) bool {
	if value == "" {
		return true
	}

	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}

	lower := strings.ToLower(trimmed)

	switch lower {
	case "todo", "changeme", "change_me", "xxx", "placeholder", "...":
		return true
	}

	if strings.HasPrefix(trimmed, "{{") && strings.HasSuffix(trimmed, "}}") {
		return true
	}

	if strings.HasPrefix(trimmed, "<") && strings.HasSuffix(trimmed, ">") {
		return true
	}

	if strings.HasPrefix(trimmed, "${") && strings.HasSuffix(trimmed, "}") {
		return true
	}

	return false
}

func snakeUpper(s string) string {
	var sb strings.Builder

	prevLowerOrDigit := false
	lastUnderscore := false

	for i := range len(s) {
		ch := s[i]
		isLetter := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		isDigit := ch >= '0' && ch <= '9'

		if !isLetter && !isDigit {
			if sb.Len() > 0 && !lastUnderscore {
				sb.WriteByte('_')

				lastUnderscore = true
			}

			prevLowerOrDigit = false

			continue
		}

		if ch >= 'A' && ch <= 'Z' && prevLowerOrDigit && sb.Len() > 0 && !lastUnderscore {
			sb.WriteByte('_')
		}

		sb.WriteByte(toUpper(ch))

		lastUnderscore = false
		prevLowerOrDigit = (ch >= 'a' && ch <= 'z') || isDigit
	}

	res := strings.Trim(sb.String(), "_")
	if res == "" {
		return "VALUE"
	}

	if res[0] >= '0' && res[0] <= '9' {
		res = "V_" + res
	}

	return res
}

func toUpper(ch byte) byte {
	if ch >= 'a' && ch <= 'z' {
		return ch - ('a' - 'A')
	}

	return ch
}

func splitBaseURL(raw string) (base, rest string, ok bool) {
	schemeIdx := strings.Index(raw, "://")
	if schemeIdx <= 0 {
		return "", raw, false
	}

	afterScheme := raw[schemeIdx+3:]
	hostEnd := len(afterScheme)

	for i := range len(afterScheme) {
		if afterScheme[i] == '/' || afterScheme[i] == '?' || afterScheme[i] == '#' {
			hostEnd = i

			break
		}
	}

	if hostEnd == 0 {
		return "", raw, false
	}

	base = raw[:schemeIdx+3+hostEnd]
	rest = afterScheme[hostEnd:]

	return base, rest, true
}

type queryPart struct {
	Key   string
	Value string
	Raw   string
}

func splitQueryParts(query string) []queryPart {
	rawParts := strings.Split(query, "&")
	parts := make([]queryPart, 0, len(rawParts))

	for _, raw := range rawParts {
		key, value, ok := strings.Cut(raw, "=")
		if !ok {
			parts = append(parts, queryPart{Key: raw, Raw: raw})

			continue
		}

		parts = append(parts, queryPart{Key: key, Value: value, Raw: raw})
	}

	return parts
}

func parseJSONTree(raw string) (*jsonNode, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()

	node, err := decodeJSONValue(dec)
	if err != nil {
		return nil, err
	}

	if _, err := dec.Token(); err != io.EOF {
		return nil, &ParseError{Pos: 0, Msg: "trailing JSON data"}
	}

	return node, nil
}

const maxJSONDepth = 64

func decodeJSONValue(dec *json.Decoder) (*jsonNode, error) {
	return decodeJSONValueAt(dec, 0)
}

func decodeJSONValueAt(dec *json.Decoder, depth int) (*jsonNode, error) {
	if depth > maxJSONDepth {
		return nil, &ParseError{Pos: 0, Msg: "JSON nesting is too deep"}
	}

	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}

	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			node := &jsonNode{Kind: "object"}
			seen := make(map[string]struct{})

			for dec.More() {
				keyTok, keyErr := dec.Token()
				if keyErr != nil {
					return nil, keyErr
				}

				key, ok := keyTok.(string)
				if !ok {
					return nil, &ParseError{Pos: 0, Msg: "invalid JSON object key"}
				}

				if _, dup := seen[key]; dup {
					return nil, &ParseError{Pos: 0, Msg: "duplicate JSON object key " + key}
				}

				seen[key] = struct{}{}

				child, childErr := decodeJSONValueAt(dec, depth+1)
				if childErr != nil {
					return nil, childErr
				}

				child.Key = key
				node.Children = append(node.Children, child)
			}

			if _, err := dec.Token(); err != nil {
				return nil, err
			}

			return node, nil
		case '[':
			node := &jsonNode{Kind: "array"}

			for dec.More() {
				child, childErr := decodeJSONValueAt(dec, depth+1)
				if childErr != nil {
					return nil, childErr
				}

				node.Children = append(node.Children, child)
			}

			if _, err := dec.Token(); err != nil {
				return nil, err
			}

			return node, nil
		default:
			return nil, &ParseError{Pos: 0, Msg: "unexpected JSON delimiter"}
		}
	case string:
		return &jsonNode{Kind: "string", Value: t}, nil
	case json.Number:
		return &jsonNode{Kind: "number", Value: t.String()}, nil
	case bool:
		return &jsonNode{Kind: "bool", Value: strconv.FormatBool(t)}, nil
	case nil:
		return &jsonNode{Kind: "null"}, nil
	default:
		return nil, &ParseError{Pos: 0, Msg: "unexpected JSON token"}
	}
}
