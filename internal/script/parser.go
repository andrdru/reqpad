package script

import (
	"fmt"
	"strings"
)

const (
	substPrefixLen  = 2
	braceOpen       = '{'
	braceClose      = '}'
	elseKeyword     = "else"
	maxNestingDepth = 32
)

// Parse parses a DSL script with line numbers starting at 1.
func Parse(text string) (*Program, error) {
	return ParseAt(text, 1)
}

// ParseAt parses a DSL script where the first line has the given line number.
func ParseAt(text string, baseLine int) (*Program, error) {
	logical, err := logicalLines(text, baseLine)
	if err != nil {
		return nil, err
	}

	prog := &Program{Stmts: make([]Stmt, 0, len(logical))}

	for _, ll := range logical {
		stmt, err := parseStatement(ll.text, ll.line, 1)
		if err != nil {
			return nil, err
		}

		prog.Stmts = append(prog.Stmts, stmt)
	}

	return prog, nil
}

// ParseExpr parses a single expression (literal, variable reference or function call).
func ParseExpr(text string, line int) (Expr, error) {
	p, err := newTokenParser(text, line)
	if err != nil {
		return nil, err
	}

	expr, err := p.parseExpr()
	if err != nil {
		return nil, err
	}

	if p.tok.kind != tokEOF {
		return nil, &ParseError{Line: line, Msg: fmt.Sprintf("unexpected token %q", p.tok.text)}
	}

	return expr, nil
}

type logicalLine struct {
	text string
	line int
}

func logicalLines(text string, baseLine int) ([]logicalLine, error) {
	rawLines := strings.Split(text, "\n")
	out := make([]logicalLine, 0, len(rawLines))

	var (
		cur       strings.Builder
		curLine   int
		curActive bool
		quote     byte
	)

	for i, raw := range rawLines {
		lineNo := baseLine + i
		body := strings.TrimSuffix(raw, "\r")
		clean, nextQuote := stripComment(body, quote)
		clean = strings.TrimRight(clean, " \t")

		if strings.TrimSpace(clean) == "" {
			continue
		}

		if !curActive {
			curActive = true
			curLine = lineNo

			cur.Reset()
		}

		quote = nextQuote

		if hasContinuation(clean) {
			cur.WriteString(clean)
			cur.WriteByte('\n')

			continue
		}

		cur.WriteString(clean)
		out = append(out, logicalLine{text: cur.String(), line: curLine})
		curActive = false
		quote = 0
	}

	if curActive {
		return nil, &ParseError{Line: curLine, Msg: "line continuation without next line"}
	}

	return out, nil
}

func stripComment(line string, quote byte) (text string, nextQuote byte) {
	for i := 0; i < len(line); i++ {
		ch := line[i]

		if quote != 0 {
			if ch == '\\' && quote == '"' {
				i++

				continue
			}

			if ch == quote {
				quote = 0
			}

			continue
		}

		if ch == '\\' && i+1 < len(line) {
			i++

			continue
		}

		if ch == '"' || ch == '\'' {
			quote = ch

			continue
		}

		if ch == '/' && i+1 < len(line) && line[i+1] == '/' && isCommentStart(line, i) {
			return line[:i], quote
		}
	}

	return line, quote
}

func isCommentStart(line string, i int) bool {
	if i == 0 {
		return true
	}

	if !isSpace(line[i-1]) {
		return false
	}

	after := i + 2

	return after >= len(line) || isSpace(line[after])
}

func hasContinuation(s string) bool {
	count := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}

	return count%2 == 1
}

func isSpace(ch byte) bool {
	return ch == ' ' || ch == '\t'
}

func parseStatement(text string, line, depth int) (Stmt, error) {
	if depth > maxNestingDepth {
		return nil, &ParseError{Line: line, Msg: "nesting depth limit exceeded"}
	}

	trimmed := strings.TrimSpace(text)

	switch {
	case trimmed == "break":
		return &Break{Line: line}, nil
	case hasKeyword(trimmed, "if"):
		return parseIf(trimmed, line, depth)
	case hasKeyword(trimmed, "assert"):
		return parseAssert(trimmed, line)
	case hasKeyword(trimmed, "fail"):
		return parseFail(trimmed, line)
	case hasKeyword(trimmed, elseKeyword):
		return nil, &ParseError{Line: line, Msg: "unexpected 'else' without matching 'if'"}
	}

	if isComparisonLike(trimmed) {
		return nil, &ParseError{Line: line, Msg: "unexpected comparison: use 'assert' or '=' assignment"}
	}

	if name, rhs, ok := splitAssignment(trimmed); ok {
		if rhs == "" {
			return nil, &ParseError{Line: line, Msg: "empty assignment expression"}
		}

		expr, err := ParseExpr(rhs, line)
		if err != nil {
			return nil, err
		}

		return &Assign{Name: name, Value: expr, Line: line}, nil
	}

	return parseCommand(text, line)
}

func hasKeyword(s, kw string) bool {
	if !strings.HasPrefix(s, kw) {
		return false
	}

	if len(s) == len(kw) {
		return true
	}

	next := s[len(kw)]

	return next == ' ' || next == '\t' || next == '(' || next == '"'
}

func isComparisonLike(s string) bool {
	i := 0
	for i < len(s) && isIdentPart(s[i]) {
		i++
	}

	if i == 0 || !isIdentStart(s[0]) {
		return false
	}

	for i < len(s) && isSpace(s[i]) {
		i++
	}

	return i+1 < len(s) && s[i] == '=' && s[i+1] == '='
}

func splitAssignment(s string) (name, rhs string, ok bool) {
	i := 0
	for i < len(s) && isIdentPart(s[i]) {
		i++
	}

	if i == 0 || !isIdentStart(s[0]) {
		return "", "", false
	}

	name = s[:i]

	j := i
	for j < len(s) && isSpace(s[j]) {
		j++
	}

	if j >= len(s) || s[j] != '=' {
		return "", "", false
	}

	if j+1 < len(s) && s[j+1] == '=' {
		return "", "", false
	}

	return name, strings.TrimSpace(s[j+1:]), true
}

func parseFail(text string, line int) (Stmt, error) {
	rest := strings.TrimSpace(text[len("fail"):])
	if rest == "" {
		return nil, &ParseError{Line: line, Msg: "fail requires a message string"}
	}

	msg, err := parseStringLiteral(rest, line)
	if err != nil {
		return nil, err
	}

	return &Fail{Message: msg, Line: line}, nil
}

func parseAssert(text string, line int) (Stmt, error) {
	rest := strings.TrimSpace(text[len("assert"):])

	name, after, ok, err := splitLeadingStringLiteral(rest, line)
	if err != nil {
		return nil, err
	}

	if !ok || !strings.HasPrefix(after, ":") {
		return nil, &ParseError{Line: line, Msg: `assert requires a name: assert "name": condition`}
	}

	if name == "" {
		return nil, &ParseError{Line: line, Msg: "assert name is empty"}
	}

	body := strings.TrimSpace(after[1:])
	if body == "" {
		return nil, &ParseError{Line: line, Msg: "assert condition is empty"}
	}

	if findTopLevelComma(body) >= 0 {
		return nil, &ParseError{Line: line, Msg: `assert does not take a message: assert "name": condition`}
	}

	cond, err := parseCond(body, line)
	if err != nil {
		return nil, err
	}

	return &Assert{Name: name, Cond: cond, Line: line}, nil
}

func splitLeadingStringLiteral(text string, line int) (value, rest string, ok bool, err error) {
	if text == "" || (text[0] != '"' && text[0] != '\'') {
		return "", "", false, nil
	}

	quote := text[0]

	for i := 1; i < len(text); i++ {
		if text[i] == '\\' {
			i++

			continue
		}

		if text[i] == quote {
			literal, litErr := parseStringLiteral(text[:i+1], line)
			if litErr != nil {
				return "", "", false, litErr
			}

			return literal, strings.TrimSpace(text[i+1:]), true, nil
		}
	}

	return "", "", false, nil
}

func parseStringLiteral(text string, line int) (string, error) {
	l := newLexer(text, line)

	tok, err := l.next()
	if err != nil {
		return "", err
	}

	if tok.kind != tokString {
		return "", &ParseError{Line: line, Msg: fmt.Sprintf("expected string literal, got %q", text)}
	}

	end, err := l.next()
	if err != nil {
		return "", err
	}

	if end.kind != tokEOF {
		return "", &ParseError{Line: line, Msg: fmt.Sprintf("unexpected token after string literal: %q", end.text)}
	}

	return tok.text, nil
}

func findTopLevelComma(s string) int {
	var (
		quote  byte
		depth  int
		escape bool
	)

	for i := range len(s) {
		ch := s[i]

		if escape {
			escape = false

			continue
		}

		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escape = true

				continue
			}

			if ch == quote {
				quote = 0
			}

			continue
		}

		switch ch {
		case '"', '\'':
			quote = ch
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}

	return -1
}

func parseIf(text string, line, depth int) (Stmt, error) {
	rest := strings.TrimSpace(text[len("if"):])

	open := findBraceOutsideQuotes(rest, braceOpen)
	if open < 0 {
		return nil, &ParseError{Line: line, Msg: "if requires '{'"}
	}

	condText := strings.TrimSpace(rest[:open])
	if condText == "" {
		return nil, &ParseError{Line: line, Msg: "if condition is empty"}
	}

	cond, err := parseCond(condText, line)
	if err != nil {
		return nil, err
	}

	closeIdx, err := matchingBrace(rest, open, line)
	if err != nil {
		return nil, err
	}

	thenStmts, err := parseInlineStatements(rest[open+1:closeIdx], line, depth)
	if err != nil {
		return nil, err
	}

	stmt := &If{Cond: cond, Then: thenStmts, Line: line}

	after := strings.TrimSpace(rest[closeIdx+1:])
	if after == "" {
		return stmt, nil
	}

	if !hasKeyword(after, elseKeyword) {
		return nil, &ParseError{Line: line, Msg: fmt.Sprintf("unexpected trailing text after if: %q", after)}
	}

	elseRest := strings.TrimSpace(after[len(elseKeyword):])
	if !strings.HasPrefix(elseRest, "{") {
		return nil, &ParseError{Line: line, Msg: "else requires '{'"}
	}

	elseClose, err := matchingBrace(elseRest, 0, line)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(elseRest[elseClose+1:]) != "" {
		return nil, &ParseError{Line: line, Msg: "unexpected trailing text after else block"}
	}

	elseStmts, err := parseInlineStatements(elseRest[1:elseClose], line, depth)
	if err != nil {
		return nil, err
	}

	stmt.Else = elseStmts

	return stmt, nil
}

func findBraceOutsideQuotes(s string, target byte) int {
	var (
		quote  byte
		escape bool
	)

	for i := range len(s) {
		ch := s[i]

		if escape {
			escape = false

			continue
		}

		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escape = true

				continue
			}

			if ch == quote {
				quote = 0
			}

			continue
		}

		if ch == '"' || ch == '\'' {
			quote = ch

			continue
		}

		if ch == target {
			return i
		}
	}

	return -1
}

func matchingBrace(s string, open int, line int) (int, error) {
	var (
		quote  byte
		depth  int
		escape bool
	)

	for i := open; i < len(s); i++ {
		ch := s[i]

		if escape {
			escape = false

			continue
		}

		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escape = true

				continue
			}

			if ch == quote {
				quote = 0
			}

			continue
		}

		if ch == '"' || ch == '\'' {
			quote = ch

			continue
		}

		switch ch {
		case braceOpen:
			depth++
		case braceClose:
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}

	return 0, &ParseError{Line: line, Msg: "unclosed '{' in if statement"}
}

func parseInlineStatements(inner string, line, depth int) ([]Stmt, error) {
	parts, err := splitTopLevel(inner, ';', line)
	if err != nil {
		return nil, err
	}

	stmts := make([]Stmt, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}

		stmt, err := parseStatement(trimmed, line, depth+1)
		if err != nil {
			return nil, err
		}

		if _, isCmd := stmt.(*Command); isCmd {
			return nil, &ParseError{Line: line, Msg: "commands are not allowed inside inline if blocks"}
		}

		stmts = append(stmts, stmt)
	}

	if len(stmts) == 0 {
		return nil, &ParseError{Line: line, Msg: "empty inline block"}
	}

	return stmts, nil
}

func splitTopLevel(s string, sep byte, line int) ([]string, error) {
	var (
		quote  byte
		depth  int
		paren  int
		parts  []string
		start  int
		escape bool
	)

	for i := range len(s) {
		ch := s[i]

		if escape {
			escape = false

			continue
		}

		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escape = true

				continue
			}

			if ch == quote {
				quote = 0
			}

			continue
		}

		switch ch {
		case '"', '\'':
			quote = ch
		case braceOpen:
			depth++
		case braceClose:
			depth--
			if depth < 0 {
				return nil, &ParseError{Line: line, Msg: "unexpected '}'"}
			}
		case '(':
			paren++
		case ')':
			paren--
			if paren < 0 {
				return nil, &ParseError{Line: line, Msg: "unexpected ')'"}
			}
		case sep:
			if depth == 0 && paren == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}

	if quote != 0 {
		return nil, &ParseError{Line: line, Msg: "unterminated string literal"}
	}

	if paren != 0 {
		return nil, &ParseError{Line: line, Msg: "unbalanced parentheses"}
	}

	parts = append(parts, s[start:])

	return parts, nil
}

func parseCommand(text string, line int) (Stmt, error) {
	cmdText := strings.TrimSpace(text)

	substs, err := parseSubstitutions(cmdText, line)
	if err != nil {
		return nil, err
	}

	cmd := &Command{
		Text:   cmdText,
		IsCurl: firstWord(cmdText) == "curl",
		Line:   line,
		Substs: substs,
	}

	return cmd, nil
}

func firstWord(s string) string {
	s = strings.TrimSpace(s)

	for i := range len(s) {
		if isSpace(s[i]) || s[i] == '\n' {
			return s[:i]
		}
	}

	return s
}

func parseSubstitutions(text string, startLine int) ([]Subst, error) {
	var (
		substs []Subst
		line   = startLine
		col    = 1
	)

	for i := 0; i < len(text); {
		ch := text[i]

		if ch == '\n' {
			line++
			col = 1
			i++

			continue
		}

		if ch == '$' && i+1 < len(text) && text[i+1] == '{' {
			endRel, err := scanSubstEnd(text[i+substPrefixLen:], line)
			if err != nil {
				return nil, err
			}

			content := text[i+substPrefixLen : i+substPrefixLen+endRel]

			subst, err := parseSubstContent(content, line, col)
			if err != nil {
				return nil, err
			}

			consumed := substPrefixLen + endRel + 1
			subst.Start = i
			subst.End = i + consumed

			substs = append(substs, subst)
			col += consumed
			i += consumed

			continue
		}

		col++
		i++
	}

	return substs, nil
}

func scanSubstEnd(s string, line int) (int, error) {
	var (
		quote  byte
		paren  int
		escape bool
	)

	for i := range len(s) {
		ch := s[i]

		if escape {
			escape = false

			continue
		}

		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escape = true

				continue
			}

			if ch == quote {
				quote = 0
			}

			continue
		}

		switch ch {
		case '\n':
			return 0, &ParseError{Line: line, Msg: "unclosed substitution '${'"}
		case '"', '\'':
			quote = ch
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '}':
			if paren == 0 {
				return i, nil
			}
		}
	}

	return 0, &ParseError{Line: line, Msg: "unclosed substitution '${'"}
}

func parseSubstContent(content string, line, col int) (Subst, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return Subst{}, &ParseError{Line: line, Msg: "empty substitution '${}'"}
	}

	if IsValidIdent(trimmed) {
		return Subst{Kind: SubstVar, Name: trimmed, Line: line, Col: col}, nil
	}

	if idx := strings.IndexByte(trimmed, '('); idx > 0 && strings.HasSuffix(trimmed, ")") {
		name := strings.TrimSpace(trimmed[:idx])
		if !IsValidIdent(name) {
			return Subst{}, &ParseError{Line: line, Msg: fmt.Sprintf("invalid function name in substitution: %q", name)}
		}

		args, err := parseSubstArgs(trimmed[idx+1:len(trimmed)-1], line)
		if err != nil {
			return Subst{}, err
		}

		return Subst{Kind: SubstCall, Name: name, Args: args, Line: line, Col: col}, nil
	}

	return Subst{}, &ParseError{Line: line, Msg: fmt.Sprintf("unsupported substitution '${%s}'", trimmed)}
}

func parseSubstArgs(inner string, line int) ([]string, error) {
	if strings.TrimSpace(inner) == "" {
		return nil, nil
	}

	parts, err := splitTopLevel(inner, ',', line)
	if err != nil {
		return nil, err
	}

	args := make([]string, 0, len(parts))
	for _, part := range parts {
		arg := strings.TrimSpace(part)
		if arg == "" {
			return nil, &ParseError{Line: line, Msg: "empty function argument in substitution"}
		}

		if arg[0] == '"' || arg[0] == '\'' {
			unquoted, err := parseStringLiteral(arg, line)
			if err != nil {
				return nil, err
			}

			args = append(args, unquoted)

			continue
		}

		args = append(args, arg)
	}

	return args, nil
}

type tokenParser struct {
	lex   *lexer
	tok   token
	line  int
	depth int
}

func newTokenParser(text string, line int) (*tokenParser, error) {
	p := &tokenParser{lex: newLexer(text, line), line: line}
	if err := p.advance(); err != nil {
		return nil, err
	}

	return p, nil
}

func (p *tokenParser) advance() error {
	tok, err := p.lex.next()
	if err != nil {
		return err
	}

	p.tok = tok

	return nil
}

func (p *tokenParser) parseExpr() (Expr, error) {
	tok := p.tok

	switch tok.kind {
	case tokString:
		if err := p.advance(); err != nil {
			return nil, err
		}

		return &Literal{Kind: LiteralString, Value: tok.text, Line: p.line}, nil
	case tokNumber:
		if err := p.advance(); err != nil {
			return nil, err
		}

		return &Literal{Kind: LiteralNumber, Value: tok.text, Line: p.line}, nil
	case tokIdent:
		if tok.text == "true" || tok.text == "false" {
			if err := p.advance(); err != nil {
				return nil, err
			}

			return &Literal{Kind: LiteralBool, Value: tok.text, Line: p.line}, nil
		}

		if err := p.advance(); err != nil {
			return nil, err
		}

		if p.tok.kind == tokLParen {
			return p.parseCall(tok.text)
		}

		return &VarRef{Name: tok.text, Line: p.line}, nil
	default:
		return nil, &ParseError{Line: p.line, Msg: fmt.Sprintf("unexpected token %q in expression", tok.text)}
	}
}

func (p *tokenParser) parseCall(name string) (Expr, error) {
	if err := p.advance(); err != nil {
		return nil, err
	}

	args := make([]string, 0)

	if p.tok.kind == tokRParen {
		if err := p.advance(); err != nil {
			return nil, err
		}

		return &Call{Name: name, Args: args, Line: p.line}, nil
	}

	for {
		arg, err := p.parseCallArg()
		if err != nil {
			return nil, err
		}

		args = append(args, arg)

		if p.tok.kind == tokComma {
			if err := p.advance(); err != nil {
				return nil, err
			}

			continue
		}

		if p.tok.kind == tokRParen {
			break
		}

		return nil, &ParseError{Line: p.line, Msg: fmt.Sprintf("expected ',' or ')' in call %s, got %q", name, p.tok.text)}
	}

	if err := p.advance(); err != nil {
		return nil, err
	}

	return &Call{Name: name, Args: args, Line: p.line}, nil
}

func (p *tokenParser) parseCallArg() (string, error) {
	tok := p.tok

	switch tok.kind {
	case tokString, tokNumber:
		if err := p.advance(); err != nil {
			return "", err
		}

		return tok.text, nil
	case tokIdent:
		if tok.text != "true" && tok.text != "false" {
			return "", &ParseError{Line: p.line, Msg: fmt.Sprintf("function argument must be a literal, got %q", tok.text)}
		}

		if err := p.advance(); err != nil {
			return "", err
		}

		return tok.text, nil
	default:
		return "", &ParseError{Line: p.line, Msg: fmt.Sprintf("unexpected token %q in function arguments", tok.text)}
	}
}

func parseCond(text string, line int) (Cond, error) {
	p, err := newTokenParser(text, line)
	if err != nil {
		return nil, err
	}

	cond, err := p.parseCondOr()
	if err != nil {
		return nil, err
	}

	if p.tok.kind != tokEOF {
		return nil, &ParseError{Line: line, Msg: fmt.Sprintf("unexpected token %q in condition", p.tok.text)}
	}

	return cond, nil
}

func (p *tokenParser) parseCondOr() (Cond, error) {
	left, err := p.parseCondAnd()
	if err != nil {
		return nil, err
	}

	for p.tok.kind == tokOp && p.tok.text == "||" {
		if err := p.advance(); err != nil {
			return nil, err
		}

		right, err := p.parseCondAnd()
		if err != nil {
			return nil, err
		}

		left = &Or{Left: left, Right: right, Line: p.line}
	}

	return left, nil
}

func (p *tokenParser) parseCondAnd() (Cond, error) {
	left, err := p.parseCondUnary()
	if err != nil {
		return nil, err
	}

	for p.tok.kind == tokOp && p.tok.text == "&&" {
		if err := p.advance(); err != nil {
			return nil, err
		}

		right, err := p.parseCondUnary()
		if err != nil {
			return nil, err
		}

		left = &And{Left: left, Right: right, Line: p.line}
	}

	return left, nil
}

func (p *tokenParser) parseCondUnary() (Cond, error) {
	if p.tok.kind == tokOp && p.tok.text == "!" {
		if p.depth >= maxNestingDepth {
			return nil, &ParseError{Line: p.line, Msg: "condition nesting depth limit exceeded"}
		}

		p.depth++

		if err := p.advance(); err != nil {
			return nil, err
		}

		inner, err := p.parseCondUnary()
		if err != nil {
			return nil, err
		}

		p.depth--

		return &Not{Inner: inner, Line: p.line}, nil
	}

	if p.tok.kind == tokIdent && p.tok.text == "exists" {
		if err := p.advance(); err != nil {
			return nil, err
		}

		if p.tok.kind != tokIdent {
			return nil, &ParseError{Line: p.line, Msg: "exists requires a variable name"}
		}

		name := p.tok.text
		if err := p.advance(); err != nil {
			return nil, err
		}

		return &Exists{Name: name, Line: p.line}, nil
	}

	return p.parseCompare()
}

func (p *tokenParser) parseCompare() (Cond, error) {
	left, err := p.parseExpr()
	if err != nil {
		return nil, err
	}

	op, ok := p.comparisonOp()
	if !ok {
		return nil, &ParseError{Line: p.line, Msg: "expected comparison operator"}
	}

	if advErr := p.advance(); advErr != nil {
		return nil, advErr
	}

	right, err := p.parseExpr()
	if err != nil {
		return nil, err
	}

	return &Compare{Op: op, Left: left, Right: right, Line: p.line}, nil
}

func (p *tokenParser) comparisonOp() (string, bool) {
	if p.tok.kind == tokOp {
		switch p.tok.text {
		case "==", "!=", "<", "<=", ">", ">=":
			return p.tok.text, true
		}
	}

	if p.tok.kind == tokIdent && (p.tok.text == "contains" || p.tok.text == "matches") {
		return p.tok.text, true
	}

	return "", false
}
