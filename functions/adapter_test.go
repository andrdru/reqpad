package functions_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/andrdru/reqpad/functions"
)

func TestAdapterSupportedSignatures(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()

	funcs := functions.Map{
		"STR":     func(s string) string { return "s:" + s },
		"INT":     func(v int) int { return v * 2 },
		"INT64":   func(v int64) int64 { return v + 1 },
		"FLOAT":   func(v float64) float64 { return v / 2 },
		"BOOL":    func(v bool) bool { return !v },
		"STRINGS": func(items []string) string { return strings.Join(items, ",") },
		"VARIADIC": func(prefix string, rest ...string) string {
			return prefix + "|" + strings.Join(rest, ",")
		},
		"CTX_STDIN": func(ctx context.Context, out functions.Stdin, tag string) (string, error) {
			if ctx == nil {
				return "", errors.New("nil ctx")
			}

			return tag + ":" + string(out), nil
		},
		"ERR": func(fail bool) (string, error) {
			if fail {
				return "", errCustom
			}

			return "ok", nil
		},
	}

	if err := reg.RegisterMap(funcs); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	tests := []struct {
		name    string
		fn      string
		args    []string
		stdin   string
		want    string
		wantErr error
	}{
		{name: "string", fn: "STR", args: []string{"abc"}, want: "s:abc"},
		{name: "int", fn: "INT", args: []string{"21"}, want: "42"},
		{name: "int64", fn: "INT64", args: []string{"41"}, want: "42"},
		{name: "float", fn: "FLOAT", args: []string{"4"}, want: "2"},
		{name: "bool", fn: "BOOL", args: []string{"false"}, want: "true"},
		{name: "strings", fn: "STRINGS", args: []string{"a", "b", "c"}, want: "a,b,c"},
		{name: "strings empty", fn: "STRINGS", want: ""},
		{name: "variadic", fn: "VARIADIC", args: []string{"p", "a", "b"}, want: "p|a,b"},
		{name: "variadic no rest", fn: "VARIADIC", args: []string{"p"}, want: "p|"},
		{name: "ctx and stdin", fn: "CTX_STDIN", args: []string{"t"}, stdin: "payload", want: "t:payload"},
		{name: "err success", fn: "ERR", args: []string{"false"}, want: "ok"},
		{name: "err failure", fn: "ERR", args: []string{"true"}, wantErr: errCustom},
		{name: "bad int", fn: "INT", args: []string{"x"}, wantErr: functions.ErrArgumentType},
		{name: "bad int64", fn: "INT64", args: []string{"1.5"}, wantErr: functions.ErrArgumentType},
		{name: "bad float", fn: "FLOAT", args: []string{"q"}, wantErr: functions.ErrArgumentType},
		{name: "bad bool", fn: "BOOL", args: []string{"maybe"}, wantErr: functions.ErrArgumentType},
		{name: "too few", fn: "STR", wantErr: functions.ErrArity},
		{name: "too many", fn: "STR", args: []string{"a", "b"}, wantErr: functions.ErrArity},
		{name: "unknown", fn: "NOPE", wantErr: functions.ErrUnknownFunction},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := reg.Invoke(context.Background(), tt.fn, tt.args, tt.stdin)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}

				if !strings.Contains(err.Error(), "functions.Invoke:") {
					t.Fatalf("err = %q, want functions.Invoke prefix", err.Error())
				}

				return
			}

			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}

			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInvokeWithNilContext(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	if err := reg.Register("CTX_FN", func(ctx context.Context) string {
		if ctx == nil {
			return "nil"
		}

		return "ok"
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	var nilCtx context.Context

	got, err := reg.Invoke(nilCtx, "CTX_FN", nil, "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}

	if got != "ok" {
		t.Fatalf("got %q, want ok", got)
	}
}

func TestRegisterMapAtomic(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	err := reg.RegisterMap(functions.Map{
		"A": func() string { return "ok" },
		"B": 42,
	})
	if !errors.Is(err, functions.ErrInvalidSignature) {
		t.Fatalf("err = %v, want ErrInvalidSignature", err)
	}

	if reg.Has("A") {
		t.Fatalf("partial registration: A must not be registered")
	}

	if err := reg.RegisterMap(functions.Map{"A": func() string { return "ok" }}); err != nil {
		t.Fatalf("retry RegisterMap: %v", err)
	}
}

func TestInvokeAcceptsStdin(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Map{
		"WITH_STDIN":    func(out functions.Stdin) string { return string(out) },
		"WITHOUT_STDIN": func() string { return "x" },
	}); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	if !reg.AcceptsStdin("WITH_STDIN") || reg.AcceptsStdin("WITHOUT_STDIN") || reg.AcceptsStdin("NOPE") {
		t.Fatalf("AcceptsStdin mismatch")
	}
}

var errCustom = errors.New("custom failure")

type namedString string

type namedInt64 int64

type namedStrings []string

type concreteErr struct{}

func (concreteErr) Error() string { return "concrete" }

func TestRegisterInvalidSignatures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		fn   any
	}{
		{name: "not a func", fn: 42},
		{name: "nil", fn: nil},
		{name: "no returns", fn: func() {}},
		{name: "three returns", fn: func() (string, string, error) { return "", "", nil }},
		{name: "second not error", fn: func() (string, string) { return "", "" }},
		{name: "unsupported arg", fn: func(v []int) string { return "" }},
		{name: "unsupported return", fn: func() []string { return nil }},
		{name: "slice not last", fn: func(items []string, s string) string { return s }},
		{name: "variadic non-string", fn: func(v ...int) string { return "" }},
		{name: "slice and variadic", fn: func(items []string, rest ...string) string { return "" }},
		{name: "named string arg", fn: func(v namedString) string { return string(v) }},
		{name: "named int64 arg", fn: func(v namedInt64) string { return "" }},
		{name: "named string slice arg", fn: func(v namedStrings) string { return "" }},
		{name: "named variadic", fn: func(v ...namedString) string { return "" }},
		{name: "stdin not first", fn: func(tag string, out functions.Stdin) string { return tag }},
		{name: "concrete error return", fn: func() (string, concreteErr) { return "", concreteErr{} }},
		{name: "typed nil func", fn: (func() string)(nil)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reg := functions.NewRegistry()
			err := reg.Register("BAD", tt.fn)
			if !errors.Is(err, functions.ErrInvalidSignature) {
				t.Fatalf("err = %v, want ErrInvalidSignature", err)
			}
		})
	}
}

func TestRegisterNameValidation(t *testing.T) {
	t.Parallel()

	valid := func() string { return "" }

	tests := []struct {
		name    string
		fnName  string
		wantErr error
	}{
		{name: "ok", fnName: "MY_FN1", wantErr: nil},
		{name: "lowercase", fnName: "myFn", wantErr: functions.ErrInvalidName},
		{name: "leading digit", fnName: "1FN", wantErr: functions.ErrInvalidName},
		{name: "empty", fnName: "", wantErr: functions.ErrInvalidName},
		{name: "dash", fnName: "MY-FN", wantErr: functions.ErrInvalidName},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reg := functions.NewRegistry()
			err := reg.Register(tt.fnName, valid)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRegisterDuplicate(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	fn := func() string { return "x" }

	if err := reg.Register("DUP", fn); err != nil {
		t.Fatalf("first Register: %v", err)
	}

	err := reg.Register("DUP", fn)
	if !errors.Is(err, functions.ErrDuplicateFunction) {
		t.Fatalf("err = %v, want ErrDuplicateFunction", err)
	}
}

func TestListAndHas(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Map{
		"FIXED":    func(a, b string) string { return a + b },
		"VARIADIC": func(rest ...string) string { return strings.Join(rest, "") },
	}); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	want := map[string]functions.Arity{
		"FIXED":    {Min: 2, Max: 2},
		"VARIADIC": {Min: 0, Max: -1},
	}

	if got := reg.List(); !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %v, want %v", got, want)
	}

	wantNames := []string{"FIXED", "VARIADIC"}
	if got := reg.Names(); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("Names = %v, want %v", got, wantNames)
	}

	if !reg.Has("FIXED") || reg.Has("NOPE") {
		t.Fatalf("Has mismatch")
	}
}
