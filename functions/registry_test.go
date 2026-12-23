package functions_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/andrdru/reqpad/functions"
)

var (
	uuidV4Re = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	uuidV7Re = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

type cycleReader struct {
	pattern []byte
	pos     int
}

func (c *cycleReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = c.pattern[c.pos%len(c.pattern)]
		c.pos++
	}

	return len(p), nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)

	return len(p), nil
}

func newTestRegistry(t *testing.T, now time.Time) *functions.Registry {
	t.Helper()

	reg := functions.NewRegistry()
	opts := functions.BuiltinOptions{
		Now:  func() time.Time { return now },
		Rand: zeroReader{},
	}
	if err := reg.RegisterMap(functions.NewBuiltins(opts)); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	return reg
}

func TestBuiltinUUID(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
	reg := newTestRegistry(t, now)

	v4, err := reg.Invoke(context.Background(), "RAND_UUID", nil, "")
	if err != nil {
		t.Fatalf("RAND_UUID: %v", err)
	}

	if !uuidV4Re.MatchString(v4) {
		t.Fatalf("RAND_UUID = %q, want v4 format", v4)
	}

	v7, err := reg.Invoke(context.Background(), "RAND_UUID7", nil, "")
	if err != nil {
		t.Fatalf("RAND_UUID7: %v", err)
	}

	if !uuidV7Re.MatchString(v7) {
		t.Fatalf("RAND_UUID7 = %q, want v7 format", v7)
	}

	wantPrefix := fmt.Sprintf("%012x", now.UnixMilli())
	if !strings.HasPrefix(v7, wantPrefix[:8]+"-"+wantPrefix[8:12]) {
		t.Fatalf("RAND_UUID7 = %q, want timestamp prefix %s", v7, wantPrefix)
	}
}

func TestBuiltinRandHexAndString(t *testing.T) {
	t.Parallel()

	reg := newTestRegistry(t, time.Now())

	tests := []struct {
		name    string
		fn      string
		args    []string
		wantLen int
		wantErr error
	}{
		{name: "hex 0", fn: "RAND_HEX", args: []string{"0"}, wantLen: 0},
		{name: "hex odd", fn: "RAND_HEX", args: []string{"5"}, wantLen: 5},
		{name: "hex even", fn: "RAND_HEX", args: []string{"16"}, wantLen: 16},
		{name: "hex negative", fn: "RAND_HEX", args: []string{"-1"}, wantErr: functions.ErrInvalidLength},
		{name: "hex overflow", fn: "RAND_HEX", args: []string{"9223372036854775807"}, wantErr: functions.ErrInvalidLength},
		{name: "string 0", fn: "RAND_STRING", args: []string{"0"}, wantLen: 0},
		{name: "string 10", fn: "RAND_STRING", args: []string{"10"}, wantLen: 10},
		{name: "string negative", fn: "RAND_STRING", args: []string{"-1"}, wantErr: functions.ErrInvalidLength},
		{name: "string overflow", fn: "RAND_STRING", args: []string{"9223372036854775807"}, wantErr: functions.ErrInvalidLength},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := reg.Invoke(context.Background(), tt.fn, tt.args, "")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}

			if len(got) != tt.wantLen {
				t.Fatalf("len = %d, want %d", len(got), tt.wantLen)
			}
		})
	}
}

func TestRandHexUsesAlphabet(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	opts := functions.DefaultBuiltinOptions()
	opts.Rand = io.LimitReader(&cycleReader{pattern: []byte{0xab, 0xcd, 0xef}}, 3)
	if err := reg.RegisterMap(functions.NewBuiltins(opts)); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	got, err := reg.Invoke(context.Background(), "RAND_HEX", []string{"5"}, "")
	if err != nil {
		t.Fatalf("RAND_HEX: %v", err)
	}

	if got != "abcde" {
		t.Fatalf("RAND_HEX = %q, want abcde", got)
	}
}

func TestRandStringUsesAlphabet(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	opts := functions.DefaultBuiltinOptions()
	opts.Rand = &cycleReader{pattern: []byte{0, 1, 2}}
	if err := reg.RegisterMap(functions.NewBuiltins(opts)); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	got, err := reg.Invoke(context.Background(), "RAND_STRING", []string{"3"}, "")
	if err != nil {
		t.Fatalf("RAND_STRING: %v", err)
	}

	alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for _, ch := range got {
		if !strings.ContainsRune(alphabet, ch) {
			t.Fatalf("RAND_STRING = %q contains char outside alphabet: %q", got, ch)
		}
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errRandFailure
}

var errRandFailure = errors.New("rand failure")

func TestBuiltinsRandReadError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		fn   string
		args []string
	}{
		{name: "RAND_UUID", fn: "RAND_UUID"},
		{name: "RAND_UUID7", fn: "RAND_UUID7"},
		{name: "RAND_HEX", fn: "RAND_HEX", args: []string{"8"}},
		{name: "RAND_STRING", fn: "RAND_STRING", args: []string{"4"}},
		{name: "RAND_INT", fn: "RAND_INT", args: []string{"1", "10"}},
	}

	reg := functions.NewRegistry()
	opts := functions.DefaultBuiltinOptions()
	opts.Rand = failingReader{}
	if err := reg.RegisterMap(functions.NewBuiltins(opts)); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, err := reg.Invoke(context.Background(), tt.fn, tt.args, ""); !errors.Is(err, errRandFailure) {
				t.Fatalf("err = %v, want rand failure", err)
			}
		})
	}
}

func TestBuiltinRandInt(t *testing.T) {
	t.Parallel()

	reg := newTestRegistry(t, time.Now())

	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr error
	}{
		{name: "min equals max", args: []string{"5", "5"}, want: "5"},
		{name: "range lower bound", args: []string{"-5", "5"}, want: "-5"},
		{name: "inverted range", args: []string{"5", "1"}, wantErr: functions.ErrInvalidRange},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := reg.Invoke(context.Background(), "RAND_INT", tt.args, "")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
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

func TestBuiltinNow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 21, 30, 45, 0, time.UTC)
	reg := newTestRegistry(t, now)

	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr error
	}{
		{name: "default rfc3339", want: "2026-12-20T21:30:45Z"},
		{name: "empty format", args: []string{""}, want: "2026-12-20T21:30:45Z"},
		{name: "custom format", args: []string{"2006-01-02 15:04"}, want: "2026-12-20 21:30"},
		{name: "too many args", args: []string{"a", "b"}, wantErr: functions.ErrInvalidFormat},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := reg.Invoke(context.Background(), "NOW", tt.args, "")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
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

func TestBuiltinEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr error
	}{
		{name: "set", args: []string{"REQPAD_TEST_ENV"}, want: "value-1"},
		{name: "unset", args: []string{"REQPAD_TEST_ENV_MISSING"}, wantErr: functions.ErrEnvNotSet},
	}

	reg := functions.NewRegistry()
	opts := functions.DefaultBuiltinOptions()
	opts.Getenv = func(name string) (string, bool) {
		if name == "REQPAD_TEST_ENV" {
			return "value-1", true
		}

		return "", false
	}
	if err := reg.RegisterMap(functions.NewBuiltins(opts)); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := reg.Invoke(context.Background(), "ENV", tt.args, "")
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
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

func TestBuiltinJQ(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Builtins()); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	tests := []struct {
		name    string
		args    []string
		stdin   string
		want    string
		wantErr error
	}{
		{name: "field", args: []string{".id"}, stdin: `{"id": "abc"}`, want: "abc"},
		{name: "nested number", args: []string{".a.b"}, stdin: `{"a":{"b":42}}`, want: "42"},
		{name: "multiple values", args: []string{".items[]"}, stdin: `{"items":[1,"two"]}`, want: "1\ntwo"},
		{name: "null output", args: []string{".missing"}, stdin: `{}`, want: "null"},
		{name: "empty input", args: []string{"."}, stdin: "", want: ""},
		{name: "not json", args: []string{".id"}, stdin: "plain text", wantErr: functions.ErrJQFailed},
		{name: "bad filter", args: []string{".["}, stdin: `{"id": 1}`, wantErr: functions.ErrJQFailed},
		{name: "flag-like filter", args: []string{"--version"}, stdin: `{}`, wantErr: functions.ErrJQFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := reg.Invoke(context.Background(), "JQ", tt.args, tt.stdin)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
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

func TestBuiltinsListContainsAll(t *testing.T) {
	t.Parallel()

	reg := newTestRegistry(t, time.Now())
	want := []string{"ENV", "JQ", "NOW", "RAND_HEX", "RAND_INT", "RAND_STRING", "RAND_UUID", "RAND_UUID7"}

	got := reg.Names()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Names = %v, want %v", got, want)
	}
}

func TestCustomFuncHMAC(t *testing.T) {
	t.Parallel()

	reg := functions.NewRegistry()
	if err := reg.RegisterMap(functions.Map{
		"HMAC_SHA256": func(key, msg string) string {
			mac := hmac.New(sha256.New, []byte(key))
			mac.Write([]byte(msg))

			return hex.EncodeToString(mac.Sum(nil))
		},
	}); err != nil {
		t.Fatalf("RegisterMap: %v", err)
	}

	got, err := reg.Invoke(context.Background(), "HMAC_SHA256", []string{"key", "msg"}, "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}

	mac := hmac.New(sha256.New, []byte("key"))
	mac.Write([]byte("msg"))

	if want := hex.EncodeToString(mac.Sum(nil)); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
