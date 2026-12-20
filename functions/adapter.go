package functions

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
)

const (
	minReturnCount = 1
	maxReturnCount = 2
)

// ErrInvalidSignature signals an unsupported function signature passed to Register.
var ErrInvalidSignature = errors.New("invalid function signature")

// ErrArgumentType signals an argument that cannot be converted to the declared parameter type.
var ErrArgumentType = errors.New("invalid argument type")

// ErrArity signals a wrong argument count for a function call.
var ErrArity = errors.New("invalid argument count")

var (
	ctxTypeValue   = reflect.TypeOf((*context.Context)(nil)).Elem()
	errorTypeValue = reflect.TypeOf((*error)(nil)).Elem()
	stdinTypeValue = reflect.TypeOf(Stdin(""))
	stringType     = reflect.TypeOf("")
	intType        = reflect.TypeOf(int(0))
	int64Type      = reflect.TypeOf(int64(0))
	float64Type    = reflect.TypeOf(float64(0))
	boolType       = reflect.TypeOf(false)
	stringsType    = reflect.TypeOf([]string(nil))
)

// Stdin is an injectable function parameter that receives the stdin payload of the invocation.
type Stdin string

// Arity describes the accepted argument count of a registered function.
// Max is -1 for variable-length arguments (variadic or []string rest).
type Arity struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

type paramKind int

const (
	kindUnknown paramKind = 0
	kindString  paramKind = 1
	kindInt     paramKind = 2
	kindInt64   paramKind = 3
	kindFloat64 paramKind = 4
	kindBool    paramKind = 5
	kindStrings paramKind = 6
)

type signature struct {
	fn         reflect.Value
	paramKinds []paramKind
	minArgs    int
	maxArgs    int
	hasCtx     bool
	hasStdin   bool
	variadic   bool
	retKind    paramKind
	returnsErr bool
}

func (s *signature) sliceRest() bool {
	return !s.variadic && len(s.paramKinds) > 0 && s.paramKinds[len(s.paramKinds)-1] == kindStrings
}

func (s *signature) hasRest() bool {
	return s.variadic || s.sliceRest()
}

func (s *signature) fixedCount() int {
	if s.sliceRest() {
		return len(s.paramKinds) - 1
	}

	return len(s.paramKinds)
}

func (s *signature) acceptsStdin() bool {
	return s.hasStdin
}

func compileSignature(fn any) (*signature, error) {
	val := reflect.ValueOf(fn)
	if !val.IsValid() || val.Kind() != reflect.Func {
		return nil, fmt.Errorf("functions.compileSignature: %w: not a func", ErrInvalidSignature)
	}

	if val.IsNil() {
		return nil, fmt.Errorf("functions.compileSignature: %w: nil func", ErrInvalidSignature)
	}

	fnType := val.Type()
	sig := &signature{fn: val}

	params := make([]reflect.Type, 0, fnType.NumIn())
	for i := range fnType.NumIn() {
		params = append(params, fnType.In(i))
	}

	if len(params) > 0 && params[0] == ctxTypeValue {
		sig.hasCtx = true
		params = params[1:]
	}

	if len(params) > 0 && params[0] == stdinTypeValue {
		sig.hasStdin = true
		params = params[1:]
	}

	if fnType.IsVariadic() {
		last := params[len(params)-1]
		if last.Kind() != reflect.Slice || last.Elem() != stringType {
			return nil, fmt.Errorf("functions.compileSignature: %w: variadic parameter must be ...string", ErrInvalidSignature)
		}

		sig.variadic = true
		params = params[:len(params)-1]
	}

	for i, p := range params {
		kind, ok := toParamKind(p)
		if !ok {
			return nil, fmt.Errorf("functions.compileSignature: %w: unsupported parameter type %s", ErrInvalidSignature, p)
		}

		if kind == kindStrings && (sig.variadic || i != len(params)-1) {
			return nil, fmt.Errorf("functions.compileSignature: %w: []string parameter must be the last non-variadic one", ErrInvalidSignature)
		}

		sig.paramKinds = append(sig.paramKinds, kind)
	}

	if sig.hasRest() {
		sig.minArgs = sig.fixedCount()
		sig.maxArgs = -1
	} else {
		sig.minArgs = len(sig.paramKinds)
		sig.maxArgs = len(sig.paramKinds)
	}

	if err := compileReturns(sig, fnType); err != nil {
		return nil, err
	}

	return sig, nil
}

func compileReturns(sig *signature, fnType reflect.Type) error {
	switch fnType.NumOut() {
	case minReturnCount:
		kind, ok := toParamKind(fnType.Out(0))
		if !ok || kind == kindStrings {
			return fmt.Errorf("functions.compileSignature: %w: unsupported return type %s", ErrInvalidSignature, fnType.Out(0))
		}

		sig.retKind = kind

		return nil
	case maxReturnCount:
		errType := fnType.Out(1)
		if errType.Kind() != reflect.Interface || !errType.Implements(errorTypeValue) {
			return fmt.Errorf("functions.compileSignature: %w: second return value must be an error interface", ErrInvalidSignature)
		}

		kind, ok := toParamKind(fnType.Out(0))
		if !ok || kind == kindStrings {
			return fmt.Errorf("functions.compileSignature: %w: unsupported return type %s", ErrInvalidSignature, fnType.Out(0))
		}

		sig.retKind = kind
		sig.returnsErr = true

		return nil
	default:
		return fmt.Errorf("functions.compileSignature: %w: unsupported return count %d", ErrInvalidSignature, fnType.NumOut())
	}
}

func toParamKind(t reflect.Type) (paramKind, bool) {
	switch t {
	case stringType:
		return kindString, true
	case intType:
		return kindInt, true
	case int64Type:
		return kindInt64, true
	case float64Type:
		return kindFloat64, true
	case boolType:
		return kindBool, true
	case stringsType:
		return kindStrings, true
	default:
		return 0, false
	}
}

func convertArg(raw string, kind paramKind) (reflect.Value, error) {
	switch kind {
	case kindString:
		return reflect.ValueOf(raw), nil
	case kindInt:
		v, err := strconv.ParseInt(raw, 10, strconv.IntSize)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("%w: %q is not int", ErrArgumentType, raw)
		}

		return reflect.ValueOf(int(v)), nil
	case kindInt64:
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("%w: %q is not int64", ErrArgumentType, raw)
		}

		return reflect.ValueOf(v), nil
	case kindFloat64:
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("%w: %q is not float", ErrArgumentType, raw)
		}

		return reflect.ValueOf(v), nil
	case kindBool:
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("%w: %q is not bool", ErrArgumentType, raw)
		}

		return reflect.ValueOf(v), nil
	case kindStrings:
		return reflect.Value{}, fmt.Errorf("%w: slice handled separately", ErrArgumentType)
	default:
		return reflect.Value{}, fmt.Errorf("%w: unknown kind", ErrArgumentType)
	}
}

func invokeSignature(ctx context.Context, sig *signature, args []string, stdin string) (string, error) {
	if len(args) < sig.minArgs {
		return "", fmt.Errorf("functions.invokeSignature: %w: got %d, want at least %d", ErrArity, len(args), sig.minArgs)
	}

	if sig.maxArgs >= 0 && len(args) > sig.maxArgs {
		return "", fmt.Errorf("functions.invokeSignature: %w: got %d, want at most %d", ErrArity, len(args), sig.maxArgs)
	}

	if ctx == nil {
		ctx = context.Background()
	}

	fixedCount := sig.fixedCount()

	callArgs := make([]reflect.Value, 0, len(args)+2)
	if sig.hasCtx {
		callArgs = append(callArgs, reflect.ValueOf(ctx))
	}

	if sig.hasStdin {
		callArgs = append(callArgs, reflect.ValueOf(Stdin(stdin)))
	}

	for i := range fixedCount {
		v, err := convertArg(args[i], sig.paramKinds[i])
		if err != nil {
			return "", fmt.Errorf("functions.invokeSignature: %w", err)
		}

		callArgs = append(callArgs, v)
	}

	if sig.hasRest() {
		rest := args[fixedCount:]
		if sig.variadic {
			for _, raw := range rest {
				callArgs = append(callArgs, reflect.ValueOf(raw))
			}
		} else {
			callArgs = append(callArgs, reflect.ValueOf(rest))
		}
	}

	results := sig.fn.Call(callArgs)
	if sig.returnsErr {
		errVal := results[1]
		if !errVal.IsNil() {
			err, ok := errVal.Interface().(error)
			if !ok {
				return "", fmt.Errorf("functions.invokeSignature: %w: error value", ErrInvalidSignature)
			}

			return "", fmt.Errorf("functions.invokeSignature: %w", err)
		}
	}

	return formatResult(results[0], sig.retKind)
}

func formatResult(v reflect.Value, kind paramKind) (string, error) {
	switch kind {
	case kindString:
		return v.String(), nil
	case kindInt:
		return strconv.FormatInt(v.Int(), 10), nil
	case kindInt64:
		return strconv.FormatInt(v.Int(), 10), nil
	case kindFloat64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), nil
	case kindBool:
		return strconv.FormatBool(v.Bool()), nil
	default:
		return "", fmt.Errorf("%w: unsupported result kind", ErrInvalidSignature)
	}
}
