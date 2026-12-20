package script

import (
	"fmt"
	"strings"
)

type tokenKind int

const (
	tokUnknown tokenKind = 0
	tokEOF     tokenKind = 1
	tokIdent   tokenKind = 2
	tokNumber  tokenKind = 3
	tokString  tokenKind = 4
	tokLParen  tokenKind = 5
	tokRParen  tokenKind = 6
	tokComma   tokenKind = 7
	tokOp      tokenKind = 8
)

type token struct {
	kind tokenKind
	text string
	pos  int
}

type lexer struct {
	src  string
	pos  int
	line int
}

func newLexer(src string, line int) *lexer {
	return &lexer{src: src, line: line}
}

func (l *lexer) next() (token, error) {
	l.skipSpaces()

	if l.pos >= len(l.src) {
		return token{kind: tokEOF, pos: l.pos}, nil
	}

	start := l.pos
	ch := l.src[l.pos]

	switch {
	case ch == '(':
		l.pos++

		return token{kind: tokLParen, text: "(", pos: start}, nil
	case ch == ')':
		l.pos++

		return token{kind: tokRParen, text: ")", pos: start}, nil
	case ch == ',':
		l.pos++

		return token{kind: tokComma, text: ",", pos: start}, nil
	case ch == '"' || ch == '\'':
		return l.lexString(ch)
	case isIdentStart(ch):
		return l.lexIdent(), nil
	case isDigit(ch) || (ch == '-' && l.peekDigit()):
		return l.lexNumber(), nil
	default:
		return l.lexOp()
	}
}

func (l *lexer) skipSpaces() {
	for l.pos < len(l.src) && (l.src[l.pos] == ' ' || l.src[l.pos] == '\t') {
		l.pos++
	}
}

func (l *lexer) peekDigit() bool {
	return l.pos+1 < len(l.src) && isDigit(l.src[l.pos+1])
}

func (l *lexer) lexIdent() token {
	start := l.pos
	for l.pos < len(l.src) && isIdentPart(l.src[l.pos]) {
		l.pos++
	}

	return token{kind: tokIdent, text: l.src[start:l.pos], pos: start}
}

func (l *lexer) lexNumber() token {
	start := l.pos
	if l.src[l.pos] == '-' {
		l.pos++
	}

	for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
		l.pos++
	}

	if l.pos < len(l.src) && l.src[l.pos] == '.' {
		l.pos++
		for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
			l.pos++
		}
	}

	return token{kind: tokNumber, text: l.src[start:l.pos], pos: start}
}

func (l *lexer) lexString(quote byte) (token, error) {
	start := l.pos
	l.pos++

	var sb strings.Builder

	for l.pos < len(l.src) {
		ch := l.src[l.pos]
		if ch == quote {
			l.pos++

			return token{kind: tokString, text: sb.String(), pos: start}, nil
		}

		if ch == '\\' && quote == '"' && l.pos+1 < len(l.src) {
			l.pos++

			switch l.src[l.pos] {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case '"', '\\':
				sb.WriteByte(l.src[l.pos])
			default:
				sb.WriteByte('\\')
				sb.WriteByte(l.src[l.pos])
			}

			l.pos++

			continue
		}

		sb.WriteByte(ch)

		l.pos++
	}

	return token{}, &ParseError{Line: l.line, Msg: "unterminated string literal"}
}

func (l *lexer) lexOp() (token, error) {
	start := l.pos

	if l.pos+1 < len(l.src) {
		two := l.src[l.pos : l.pos+2]
		switch two {
		case "==", "!=", "<=", ">=", "&&", "||":
			l.pos += 2

			return token{kind: tokOp, text: two, pos: start}, nil
		}
	}

	ch := l.src[l.pos]
	if strings.ContainsRune("<>!", rune(ch)) {
		l.pos++

		return token{kind: tokOp, text: string(ch), pos: start}, nil
	}

	return token{}, &ParseError{Line: l.line, Msg: fmt.Sprintf("unexpected character %q", ch)}
}

func isIdentStart(ch byte) bool {
	return ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

func isIdentPart(ch byte) bool {
	return isIdentStart(ch) || isDigit(ch)
}

func isDigit(ch byte) bool {
	return ch >= '0' && ch <= '9'
}

// IsValidIdent reports whether s is a valid DSL/variable identifier.
func IsValidIdent(s string) bool {
	if s == "" || !isIdentStart(s[0]) {
		return false
	}

	for i := 1; i < len(s); i++ {
		if !isIdentPart(s[i]) {
			return false
		}
	}

	return true
}
