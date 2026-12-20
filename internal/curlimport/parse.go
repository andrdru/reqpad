package curlimport

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
)

const (
	maxInputLen       = 2 * 1024 * 1024
	flagRequest       = "request"
	flagURL           = "url"
	flagHeader        = "header"
	flagData          = "data"
	flagDataRaw       = "data-raw"
	flagDataBinary    = "data-binary"
	flagDataASCII     = "data-ascii"
	flagDataURLEncode = "data-urlencode"
	flagJSON          = "json"
	flagForm          = "form"
	flagFormString    = "form-string"
	flagUser          = "user"
	flagCookie        = "cookie"
	flagUserAgent     = "user-agent"
	flagReferer       = "referer"
	flagGet           = "get"
	flagCompressed    = "compressed"

	DataUnknown DataKind = 0
	// DataRaw is a plain -d/--data value.
	DataRaw DataKind = 1
	// DataURLEncode is a --data-urlencode value.
	DataURLEncode DataKind = 2

	noopShortFlags = "sSiLkvf"
	hexBase        = 10
)

// ErrParse signals a malformed curl command.
var ErrParse = errors.New("curl parse error")

var noopLongFlags = map[string]struct{}{
	"silent":            {},
	"show-error":        {},
	"include":           {},
	"verbose":           {},
	"location":          {},
	"insecure":          {},
	"no-progress-meter": {},
	"fail":              {},
}

// ParseError is a curl parsing error with an input position.
type ParseError struct {
	Pos int
	Msg string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("curl parse error at position %d: %s", e.Pos, e.Msg)
}

// Unwrap returns ErrParse.
func (*ParseError) Unwrap() error {
	return ErrParse
}

// DataKind distinguishes raw and urlencoded data parts.
type DataKind int

// DataPart is a single data flag value of a curl command.
type DataPart struct {
	Kind  DataKind
	Flag  string
	Value string
}

// Header is an HTTP header from the curl command.
type Header struct {
	Name    string
	Value   string
	Derived bool
}

// FormField is a single -F/--form field.
type FormField struct {
	Name       string
	Value      string
	File       bool
	FormString bool
}

// ParsedRequest is a structured representation of a curl command.
type ParsedRequest struct {
	Method         string
	ExplicitMethod bool
	URL            string
	GetMode        bool
	Headers        []Header
	Data           []DataPart
	Form           []FormField
	JSON           bool
	User           string
	Cookies        []string
	UserAgent      string
	Referer        string
	Compressed     bool
	Ignored        []string
}

// RawBody returns the plain -d payload (multiple parts joined with &).
func (r *ParsedRequest) RawBody() string {
	parts := make([]string, 0, len(r.Data))
	for _, d := range r.Data {
		if d.Kind == DataRaw {
			parts = append(parts, d.Value)
		}
	}

	return strings.Join(parts, "&")
}

// JSONBody reports whether the request body should be treated as JSON.
func (r *ParsedRequest) JSONBody() bool {
	if len(r.Data) != 1 || r.Data[0].Kind != DataRaw {
		return false
	}

	if r.JSON {
		return true
	}

	for _, h := range r.Headers {
		if strings.EqualFold(h.Name, "Content-Type") && strings.Contains(strings.ToLower(h.Value), "json") {
			return true
		}
	}

	trimmed := strings.TrimSpace(r.Data[0].Value)

	return strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")
}

type token struct {
	text string
	pos  int
}

// Parse parses a curl command into a structured request.
func Parse(input string) (*ParsedRequest, error) {
	if strings.HasPrefix(strings.TrimSpace(input), "$ ") {
		idx := strings.Index(input, "$ ")

		input = input[idx+2:]
	}

	if len(input) > maxInputLen {
		return nil, &ParseError{Pos: 0, Msg: fmt.Sprintf("command is too long: %d bytes (limit %d)", len(input), maxInputLen)}
	}

	tokens, err := tokenize(input)
	if err != nil {
		return nil, err
	}

	if len(tokens) == 0 {
		return nil, &ParseError{Pos: 0, Msg: "empty command"}
	}

	if filepath.Base(tokens[0].text) != "curl" {
		return nil, &ParseError{Pos: tokens[0].pos, Msg: fmt.Sprintf("expected curl, got %q", tokens[0].text)}
	}

	req := &ParsedRequest{}
	positionalOnly := false

	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]

		if positionalOnly {
			if err := setURL(req, tok); err != nil {
				return nil, err
			}

			continue
		}

		if tok.text == "--" {
			positionalOnly = true

			continue
		}

		if strings.HasPrefix(tok.text, "--") {
			consumed, err := parseLongFlag(req, tok, tokens, i)
			if err != nil {
				return nil, err
			}

			i += consumed

			continue
		}

		if strings.HasPrefix(tok.text, "-") && len(tok.text) > 1 {
			consumed, err := parseShortFlags(req, tok, tokens, i)
			if err != nil {
				return nil, err
			}

			i += consumed

			continue
		}

		if err := setURL(req, tok); err != nil {
			return nil, err
		}
	}

	if err := finalizeRequest(req); err != nil {
		return nil, err
	}

	return req, nil
}

func setURL(req *ParsedRequest, tok token) error {
	if req.URL != "" {
		return &ParseError{Pos: tok.pos, Msg: "multiple URLs are not supported"}
	}

	req.URL = tok.text

	return nil
}

func parseLongFlag(req *ParsedRequest, tok token, tokens []token, idx int) (int, error) {
	name := strings.TrimPrefix(tok.text, "--")
	value := ""
	hasValue := false

	if eq := strings.IndexByte(name, '='); eq >= 0 {
		value = name[eq+1:]
		name = name[:eq]
		hasValue = true
	}

	needValue := func() (string, int, error) {
		if hasValue {
			return value, 0, nil
		}

		if idx+1 >= len(tokens) {
			return "", 0, &ParseError{Pos: tok.pos, Msg: fmt.Sprintf("flag --%s requires a value", name)}
		}

		return tokens[idx+1].text, 1, nil
	}

	switch name {
	case flagRequest, flagURL, flagHeader:
		val, consumed, err := needValue()
		if err != nil {
			return 0, err
		}

		if err := applyValueFlag(req, name, val, tok.pos); err != nil {
			return 0, err
		}

		return consumed, nil
	case flagData, flagDataRaw, flagDataBinary, flagDataASCII, flagDataURLEncode,
		flagForm, flagFormString, flagUser, flagCookie, flagUserAgent, flagReferer:
		val, consumed, err := needValue()
		if err != nil {
			return 0, err
		}

		if err := applyValueFlag(req, name, val, tok.pos); err != nil {
			return 0, err
		}

		return consumed, nil
	case flagJSON:
		val, consumed, err := needValue()
		if err != nil {
			return 0, err
		}

		req.JSON = true
		req.Data = append(req.Data, DataPart{Kind: DataRaw, Flag: flagDataRaw, Value: val})

		return consumed, nil
	case flagGet:
		if hasValue {
			return 0, &ParseError{Pos: tok.pos, Msg: "flag --get does not take a value"}
		}

		req.GetMode = true

		return 0, nil
	case flagCompressed:
		if hasValue {
			return 0, &ParseError{Pos: tok.pos, Msg: "flag --compressed does not take a value"}
		}

		req.Compressed = true

		return 0, nil
	}

	if _, ok := noopLongFlags[name]; ok {
		if hasValue {
			return 0, &ParseError{Pos: tok.pos, Msg: fmt.Sprintf("flag --%s does not take a value", name)}
		}

		req.Ignored = append(req.Ignored, "--"+name)

		return 0, nil
	}

	return 0, &ParseError{Pos: tok.pos, Msg: fmt.Sprintf("unsupported curl flag %q", tok.text)}
}

func parseShortFlags(req *ParsedRequest, tok token, tokens []token, idx int) (int, error) {
	body := strings.TrimPrefix(tok.text, "-")
	consumed := 0

	for j := range len(body) {
		ch := body[j]

		if strings.ContainsRune(noopShortFlags, rune(ch)) {
			req.Ignored = append(req.Ignored, "-"+string(ch))

			continue
		}

		if ch == 'G' {
			req.GetMode = true

			continue
		}

		name, ok := shortFlagName(ch)
		if !ok {
			return 0, &ParseError{Pos: tok.pos, Msg: fmt.Sprintf("unsupported curl flag %q", tok.text)}
		}

		var val string

		if j+1 < len(body) {
			val = body[j+1:]
		} else {
			if idx+1 >= len(tokens) {
				return 0, &ParseError{Pos: tok.pos, Msg: fmt.Sprintf("flag -%c requires a value", ch)}
			}

			val = tokens[idx+1].text
			consumed = 1
		}

		if err := applyValueFlag(req, name, val, tok.pos); err != nil {
			return 0, err
		}

		return consumed, nil
	}

	return 0, nil
}

func shortFlagName(ch byte) (string, bool) {
	switch ch {
	case 'X':
		return flagRequest, true
	case 'H':
		return flagHeader, true
	case 'd':
		return flagData, true
	case 'F':
		return flagForm, true
	case 'u':
		return flagUser, true
	case 'b':
		return flagCookie, true
	case 'A':
		return flagUserAgent, true
	case 'e':
		return flagReferer, true
	default:
		return "", false
	}
}

func applyValueFlag(req *ParsedRequest, name, value string, pos int) error {
	switch name {
	case flagRequest:
		method := strings.ToUpper(strings.TrimSpace(value))
		if !isValidMethod(method) {
			return &ParseError{Pos: pos, Msg: fmt.Sprintf("invalid HTTP method %q", value)}
		}

		req.Method = method
		req.ExplicitMethod = true
	case flagURL:
		if err := setURL(req, token{text: value, pos: pos}); err != nil {
			return err
		}
	case flagHeader:
		headerName, headerValue, ok := splitHeader(value)
		if !ok {
			return &ParseError{Pos: pos, Msg: fmt.Sprintf("invalid header %q", value)}
		}

		req.Headers = append(req.Headers, Header{Name: headerName, Value: headerValue})
	case flagData:
		req.Data = append(req.Data, DataPart{Kind: DataRaw, Flag: "-d", Value: value})
	case flagDataRaw:
		req.Data = append(req.Data, DataPart{Kind: DataRaw, Flag: "--data-raw", Value: value})
	case flagDataBinary:
		req.Data = append(req.Data, DataPart{Kind: DataRaw, Flag: "--data-binary", Value: value})
	case flagDataASCII:
		req.Data = append(req.Data, DataPart{Kind: DataRaw, Flag: "--data-ascii", Value: value})
	case flagDataURLEncode:
		req.Data = append(req.Data, DataPart{Kind: DataURLEncode, Flag: "--data-urlencode", Value: value})
	case flagForm, flagFormString:
		fieldName, fieldValue, ok := strings.Cut(value, "=")
		if !ok || fieldName == "" {
			return &ParseError{Pos: pos, Msg: fmt.Sprintf("form field must be name=value: %q", value)}
		}

		file := name == flagForm && (strings.HasPrefix(fieldValue, "@") || strings.HasPrefix(fieldValue, "<"))
		req.Form = append(req.Form, FormField{
			Name:       fieldName,
			Value:      fieldValue,
			File:       file,
			FormString: name == flagFormString,
		})
	case flagUser:
		req.User = value
	case flagCookie:
		req.Cookies = append(req.Cookies, value)
	case flagUserAgent:
		req.UserAgent = value
	case flagReferer:
		req.Referer = value
	}

	return nil
}

func splitHeader(value string) (name, val string, ok bool) {
	idx := strings.IndexByte(value, ':')
	if idx <= 0 {
		if strings.HasSuffix(value, ";") {
			return strings.TrimSpace(strings.TrimSuffix(value, ";")), "", true
		}

		return "", "", false
	}

	return strings.TrimSpace(value[:idx]), strings.TrimSpace(value[idx+1:]), true
}

func addDerivedJSONHeaders(req *ParsedRequest) {
	hasContentType := false
	hasAccept := false

	for _, h := range req.Headers {
		if strings.EqualFold(h.Name, "Content-Type") {
			hasContentType = true
		}

		if strings.EqualFold(h.Name, "Accept") {
			hasAccept = true
		}
	}

	if !hasContentType {
		req.Headers = append(req.Headers, Header{Name: "Content-Type", Value: "application/json", Derived: true})
	}

	if !hasAccept {
		req.Headers = append(req.Headers, Header{Name: "Accept", Value: "application/json", Derived: true})
	}
}

func finalizeRequest(req *ParsedRequest) error {
	if req.URL == "" {
		return &ParseError{Pos: 0, Msg: "missing URL"}
	}

	if req.JSON {
		addDerivedJSONHeaders(req)
	}

	if req.GetMode {
		if err := applyGetMode(req); err != nil {
			return err
		}
	}

	if !req.ExplicitMethod {
		switch {
		case req.GetMode:
			req.Method = "GET"
		case len(req.Form) > 0 || len(req.Data) > 0 || req.JSON:
			req.Method = "POST"
		default:
			req.Method = "GET"
		}
	}

	return nil
}

func applyGetMode(req *ParsedRequest) error {
	appended, err := buildQueryData(req.Data)
	if err != nil {
		return err
	}

	req.Data = nil

	if !req.ExplicitMethod {
		req.Method = "GET"
	}

	if appended == "" {
		return nil
	}

	base, fragment := req.URL, ""
	if idx := strings.IndexByte(base, '#'); idx >= 0 {
		base, fragment = base[:idx], base[idx:]
	}

	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}

	req.URL = base + separator + appended + fragment

	return nil
}

func buildQueryData(parts []DataPart) (string, error) {
	encoded := make([]string, 0, len(parts))

	for _, part := range parts {
		if part.Kind == DataURLEncode {
			if strings.Contains(part.Value, "@") && !strings.Contains(part.Value, "=") {
				return "", &ParseError{Pos: 0, Msg: fmt.Sprintf("file data-urlencode is not supported with -G: %q", part.Value)}
			}

			encoded = append(encoded, encodeDataURLEncode(part.Value))

			continue
		}

		encoded = append(encoded, part.Value)
	}

	return strings.Join(encoded, "&"), nil
}

func encodeDataURLEncode(value string) string {
	if name, val, ok := strings.Cut(value, "="); ok {
		if name == "" {
			return percentEncode(val)
		}

		return name + "=" + percentEncode(val)
	}

	return percentEncode(value)
}

func percentEncode(value string) string {
	return strings.ReplaceAll(url.QueryEscape(value), "+", "%20")
}

func tokenize(input string) ([]token, error) {
	tokens := make([]token, 0)
	i := 0

	for i < len(input) {
		i = skipShellSpaces(input, i)

		if i >= len(input) {
			break
		}

		start := i

		var sb strings.Builder

		started := false

		for i < len(input) && !isShellSpace(input[i]) {
			ch := input[i]

			switch ch {
			case '\\':
				if i+1 < len(input) && input[i+1] == '\n' {
					i += 2

					continue
				}

				if i+2 < len(input) && input[i+1] == '\r' && input[i+2] == '\n' {
					i += 3

					continue
				}

				started = true

				if i+1 < len(input) {
					sb.WriteByte(input[i+1])
					i += 2

					continue
				}

				sb.WriteByte(ch)

				i++
			case '\'':
				started = true

				next, err := lexSingleQuoted(input, i, &sb)
				if err != nil {
					return nil, err
				}

				i = next
			case '"':
				started = true

				next, err := lexDoubleQuoted(input, i, &sb)
				if err != nil {
					return nil, err
				}

				i = next
			case '$':
				started = true

				if i+1 < len(input) && input[i+1] == '"' {
					next, err := lexDoubleQuoted(input, i+1, &sb)
					if err != nil {
						return nil, err
					}

					i = next

					continue
				}

				if i+1 < len(input) && input[i+1] == '\'' {
					next, err := lexANSICQuoted(input, i, &sb)
					if err != nil {
						return nil, err
					}

					i = next

					continue
				}

				sb.WriteByte(ch)

				i++
			default:
				started = true

				sb.WriteByte(ch)

				i++
			}
		}

		if started {
			tokens = append(tokens, token{text: sb.String(), pos: start})
		}
	}

	return tokens, nil
}

func skipShellSpaces(input string, i int) int {
	for i < len(input) {
		if isShellSpace(input[i]) {
			i++

			continue
		}

		if input[i] == '\\' && i+1 < len(input) && input[i+1] == '\n' {
			i += 2

			continue
		}

		if input[i] == '\\' && i+2 < len(input) && input[i+1] == '\r' && input[i+2] == '\n' {
			i += 3

			continue
		}

		break
	}

	return i
}

func isShellSpace(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
}

func lexSingleQuoted(input string, start int, out *strings.Builder) (int, error) {
	for i := start + 1; i < len(input); i++ {
		if input[i] == '\'' {
			return i + 1, nil
		}

		out.WriteByte(input[i])
	}

	return 0, &ParseError{Pos: start, Msg: "unterminated single quote"}
}

func lexDoubleQuoted(input string, start int, out *strings.Builder) (int, error) {
	for i := start + 1; i < len(input); i++ {
		ch := input[i]
		if ch == '"' {
			return i + 1, nil
		}

		if ch == '\\' && i+1 < len(input) {
			next := input[i+1]
			if next == '\n' {
				i++

				continue
			}

			if next == '\r' && i+2 < len(input) && input[i+2] == '\n' {
				i += 2

				continue
			}

			if next == '"' || next == '\\' || next == '$' || next == '`' {
				out.WriteByte(next)

				i++

				continue
			}
		}

		out.WriteByte(ch)
	}

	return 0, &ParseError{Pos: start, Msg: "unterminated double quote"}
}

func lexANSICQuoted(input string, start int, out *strings.Builder) (int, error) {
	for i := start + 2; i < len(input); i++ {
		ch := input[i]
		if ch == '\'' {
			return i + 1, nil
		}

		if ch != '\\' || i+1 >= len(input) {
			out.WriteByte(ch)

			continue
		}

		i++

		switch input[i] {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'r':
			out.WriteByte('\r')
		case 'a':
			out.WriteByte('\a')
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case 'v':
			out.WriteByte('\v')
		case '\\', '\'', '"':
			out.WriteByte(input[i])
		case 'x':
			i = lexANSICHex(input, i, out)
		default:
			out.WriteByte(input[i])
		}
	}

	return 0, &ParseError{Pos: start, Msg: "unterminated $'...' quote"}
}

func lexANSICHex(input string, pos int, out *strings.Builder) int {
	digits := 0
	val := byte(0)

	for digits < 2 && pos+1 < len(input) {
		ch := input[pos+1]

		nibble, ok := hexDigit(ch)
		if !ok {
			break
		}

		val = val*16 + nibble
		pos++
		digits++
	}

	if digits == 0 {
		out.WriteByte('x')

		return pos
	}

	out.WriteByte(val)

	return pos
}

func hexDigit(ch byte) (byte, bool) {
	switch {
	case ch >= '0' && ch <= '9':
		return ch - '0', true
	case ch >= 'a' && ch <= 'f':
		return ch - 'a' + hexBase, true
	case ch >= 'A' && ch <= 'F':
		return ch - 'A' + hexBase, true
	default:
		return 0, false
	}
}

func isValidMethod(method string) bool {
	if method == "" || len(method) > 16 {
		return false
	}

	for i := range len(method) {
		if method[i] < 'A' || method[i] > 'Z' {
			return false
		}
	}

	return true
}
