package script

import (
	"errors"
	"fmt"
)

// ErrParse signals a DSL syntax error.
var ErrParse = errors.New("script parse error")

// ErrValidation signals a DSL semantic error found during validation.
var ErrValidation = errors.New("script validation error")

// ParseError is a syntax error with a script line number.
type ParseError struct {
	Line int
	Msg  string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("script parse error at line %d: %s", e.Line, e.Msg)
}

// Unwrap returns ErrParse.
func (*ParseError) Unwrap() error {
	return ErrParse
}

// ValidationError is a semantic error with a script line number.
type ValidationError struct {
	Line int
	Msg  string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("script validation error at line %d: %s", e.Line, e.Msg)
}

// Unwrap returns ErrValidation.
func (*ValidationError) Unwrap() error {
	return ErrValidation
}

// Program is a parsed DSL script.
type Program struct {
	Stmts []Stmt
}

// Stmt is a single DSL statement.
type Stmt interface {
	StmtLine() int
}

// Command is a shell command line, optionally a curl request.
type Command struct {
	Text   string
	IsCurl bool
	Line   int
	Substs []Subst
}

// StmtLine returns the statement line number.
func (c *Command) StmtLine() int {
	return c.Line
}

// Assign is a variable assignment NAME = expr.
type Assign struct {
	Name  string
	Value Expr
	Line  int
}

// StmtLine returns the statement line number.
func (a *Assign) StmtLine() int {
	return a.Line
}

// Assert checks a condition and fails the run with a message on mismatch.
type Assert struct {
	Cond    Cond
	Message string
	Line    int
}

// StmtLine returns the statement line number.
func (a *Assert) StmtLine() int {
	return a.Line
}

// Break stops the current step successfully.
type Break struct {
	Line int
}

// StmtLine returns the statement line number.
func (b *Break) StmtLine() int {
	return b.Line
}

// Fail stops the run with a message.
type Fail struct {
	Message string
	Line    int
}

// StmtLine returns the statement line number.
func (f *Fail) StmtLine() int {
	return f.Line
}

// If is a conditional block.
type If struct {
	Cond Cond
	Then []Stmt
	Else []Stmt
	Line int
}

// StmtLine returns the statement line number.
func (i *If) StmtLine() int {
	return i.Line
}

// Subst is a ${...} substitution inside a command.
type Subst struct {
	Kind  SubstKind
	Name  string
	Args  []string
	Line  int
	Col   int
	Start int
	End   int
}

// SubstKind distinguishes variable and function substitutions.
type SubstKind int

const (
	SubstUnknown SubstKind = 0
	// SubstVar is a ${NAME} variable substitution.
	SubstVar SubstKind = 1
	// SubstCall is a ${FUNC(args)} function call substitution.
	SubstCall SubstKind = 2
)

// Expr is a value expression.
type Expr interface {
	ExprLine() int
}

// LiteralKind is the type of a literal expression.
type LiteralKind int

const (
	LiteralUnknown LiteralKind = 0
	// LiteralString is a string literal.
	LiteralString LiteralKind = 1
	// LiteralNumber is a numeric literal.
	LiteralNumber LiteralKind = 2
	// LiteralBool is a boolean literal.
	LiteralBool LiteralKind = 3
)

// Literal is a scalar constant.
type Literal struct {
	Kind  LiteralKind
	Value string
	Line  int
}

// ExprLine returns the expression line number.
func (l *Literal) ExprLine() int {
	return l.Line
}

// VarRef references a variable or a builtin value such as STATUS.
type VarRef struct {
	Name string
	Line int
}

// ExprLine returns the expression line number.
func (v *VarRef) ExprLine() int {
	return v.Line
}

// Call calls a function from the registry or a special function such as HEADER.
type Call struct {
	Name string
	Args []string
	Line int
}

// ExprLine returns the expression line number.
func (c *Call) ExprLine() int {
	return c.Line
}

// Cond is a boolean condition.
type Cond interface {
	CondLine() int
}

// Compare compares two operands with a comparison operator.
type Compare struct {
	Op    string
	Left  Expr
	Right Expr
	Line  int
}

// CondLine returns the condition line number.
func (c *Compare) CondLine() int {
	return c.Line
}

// And is a logical conjunction.
type And struct {
	Left  Cond
	Right Cond
	Line  int
}

// CondLine returns the condition line number.
func (a *And) CondLine() int {
	return a.Line
}

// Or is a logical disjunction.
type Or struct {
	Left  Cond
	Right Cond
	Line  int
}

// CondLine returns the condition line number.
func (o *Or) CondLine() int {
	return o.Line
}

// Not negates a condition.
type Not struct {
	Inner Cond
	Line  int
}

// CondLine returns the condition line number.
func (n *Not) CondLine() int {
	return n.Line
}

// Exists checks that a variable is declared.
type Exists struct {
	Name string
	Line int
}

// CondLine returns the condition line number.
func (e *Exists) CondLine() int {
	return e.Line
}
