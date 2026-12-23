package functions

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/itchyny/gojq"
)

// ErrInvalidLength signals a negative or otherwise invalid length argument.
var ErrInvalidLength = errors.New("invalid length")

// ErrInvalidRange signals an invalid random range.
var ErrInvalidRange = errors.New("invalid range")

// ErrInvalidFormat signals an invalid argument to a formatting function.
var ErrInvalidFormat = errors.New("invalid format")

// ErrEnvNotSet signals a missing environment variable.
var ErrEnvNotSet = errors.New("environment variable not set")

// ErrJQFailed signals a failed jq query or a non-JSON input.
var ErrJQFailed = errors.New("jq failed")

const (
	stringAlphabet  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	uuidLen         = 16
	hexLenOfByte    = 2
	msBytes         = 6
	byteLenOfUint64 = 8
	maxRandLen      = 1 << 16
)

// BuiltinOptions customizes random and time sources of builtin functions.
type BuiltinOptions struct {
	Now    func() time.Time
	Rand   io.Reader
	Getenv func(string) (string, bool)
}

// DefaultBuiltinOptions returns options backed by system time and crypto/rand.
func DefaultBuiltinOptions() BuiltinOptions {
	return BuiltinOptions{
		Now:    time.Now,
		Rand:   rand.Reader,
		Getenv: os.LookupEnv,
	}
}

// BuiltinNames returns the sorted names of built-in functions.
func BuiltinNames() []string {
	builtins := NewBuiltins(DefaultBuiltinOptions())

	names := make([]string, 0, len(builtins))
	for name := range builtins {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

// Builtins returns the map of builtin functions with default sources.
func Builtins() Map {
	return NewBuiltins(DefaultBuiltinOptions())
}

// NewBuiltins returns the map of builtin functions with the given sources.
func NewBuiltins(opts BuiltinOptions) Map {
	if opts.Now == nil {
		opts.Now = time.Now
	}

	if opts.Rand == nil {
		opts.Rand = rand.Reader
	}

	if opts.Getenv == nil {
		opts.Getenv = os.LookupEnv
	}

	return newBuiltins(opts)
}

func newBuiltins(opts BuiltinOptions) Map {
	return Map{
		"RAND_UUID":   randUUID(opts),
		"RAND_UUID7":  randUUID7(opts),
		"RAND_HEX":    randHex(opts),
		"RAND_STRING": randString(opts),
		"RAND_INT":    randInt(opts),
		"NOW":         nowFunc(opts),
		"ENV":         envFunc(opts),
		"JQ":          jqFunc,
	}
}

func randUUID(opts BuiltinOptions) func() (string, error) {
	return func() (string, error) {
		return uuidV4(opts.Rand)
	}
}

func randUUID7(opts BuiltinOptions) func() (string, error) {
	return func() (string, error) {
		return uuidV7(opts.Rand, opts.Now())
	}
}

func randHex(opts BuiltinOptions) func(int) (string, error) {
	return func(n int) (string, error) {
		if n < 0 || n > maxRandLen {
			return "", fmt.Errorf("functions.RAND_HEX: %w: %d", ErrInvalidLength, n)
		}

		if n == 0 {
			return "", nil
		}

		raw := make([]byte, (n+1)/hexLenOfByte)
		if _, err := io.ReadFull(opts.Rand, raw); err != nil {
			return "", fmt.Errorf("functions.RAND_HEX: %w", err)
		}

		return hex.EncodeToString(raw)[:n], nil
	}
}

func randString(opts BuiltinOptions) func(int) (string, error) {
	return func(n int) (string, error) {
		if n < 0 || n > maxRandLen {
			return "", fmt.Errorf("functions.RAND_STRING: %w: %d", ErrInvalidLength, n)
		}

		out := make([]byte, n)
		for i := range n {
			b, err := randomIndex(opts.Rand, len(stringAlphabet))
			if err != nil {
				return "", fmt.Errorf("functions.RAND_STRING: %w", err)
			}

			out[i] = stringAlphabet[b]
		}

		return string(out), nil
	}
}

func randInt(opts BuiltinOptions) func(int64, int64) (int64, error) {
	return func(a, b int64) (int64, error) {
		if a > b {
			return 0, fmt.Errorf("functions.RAND_INT: %w: %d > %d", ErrInvalidRange, a, b)
		}

		span := new(big.Int).Sub(big.NewInt(b), big.NewInt(a))
		span.Add(span, big.NewInt(1))

		n, err := rand.Int(opts.Rand, span)
		if err != nil {
			return 0, fmt.Errorf("functions.RAND_INT: %w", err)
		}

		n.Add(n, big.NewInt(a))

		return n.Int64(), nil
	}
}

func nowFunc(opts BuiltinOptions) func(...string) (string, error) {
	return func(format ...string) (string, error) {
		if len(format) > 1 {
			return "", fmt.Errorf("functions.NOW: %w: too many arguments", ErrInvalidFormat)
		}

		layout := time.RFC3339
		if len(format) == 1 && format[0] != "" {
			layout = format[0]
		}

		return opts.Now().Format(layout), nil
	}
}

func envFunc(opts BuiltinOptions) func(string) (string, error) {
	return func(name string) (string, error) {
		value, ok := opts.Getenv(name)
		if !ok {
			return "", fmt.Errorf("functions.ENV: %w: %q", ErrEnvNotSet, name)
		}

		return value, nil
	}
}

func jqFunc(ctx context.Context, out Stdin, filter string) (string, error) {
	query, err := gojq.Parse(filter)
	if err != nil {
		return "", fmt.Errorf("functions.JQ: %w: %w", ErrJQFailed, err)
	}

	if strings.TrimSpace(string(out)) == "" {
		return "", nil
	}

	input, err := parseJQInput(string(out))
	if err != nil {
		return "", fmt.Errorf("functions.JQ: %w", err)
	}

	iter := query.RunWithContext(ctx, input)

	results := make([]string, 0)

	for {
		value, ok := iter.Next()
		if !ok {
			break
		}

		if iterErr, isErr := value.(error); isErr {
			return "", fmt.Errorf("functions.JQ: %w: %w", ErrJQFailed, iterErr)
		}

		if text, isString := value.(string); isString {
			results = append(results, text)

			continue
		}

		data, marshalErr := gojq.Marshal(value)
		if marshalErr != nil {
			return "", fmt.Errorf("functions.JQ: %w: %w", ErrJQFailed, marshalErr)
		}

		results = append(results, string(data))
	}

	return strings.Join(results, "\n"), nil
}

func parseJQInput(raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	if !json.Valid([]byte(trimmed)) {
		return nil, fmt.Errorf("%w: invalid JSON input", ErrJQFailed)
	}

	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()

	var input any
	if err := decoder.Decode(&input); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrJQFailed, err)
	}

	return input, nil
}

func uuidV4(r io.Reader) (string, error) {
	raw := make([]byte, uuidLen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return "", fmt.Errorf("functions.uuidV4: %w", err)
	}

	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80

	return formatUUID(raw), nil
}

func uuidV7(r io.Reader, now time.Time) (string, error) {
	raw := make([]byte, uuidLen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return "", fmt.Errorf("functions.uuidV7: %w", err)
	}

	var ts [byteLenOfUint64]byte
	binary.BigEndian.PutUint64(ts[:], uint64(now.UnixMilli()))
	copy(raw[:msBytes], ts[byteLenOfUint64-msBytes:])

	raw[6] = (raw[6] & 0x0f) | 0x70
	raw[8] = (raw[8] & 0x3f) | 0x80

	return formatUUID(raw), nil
}

func formatUUID(raw []byte) string {
	h := hex.EncodeToString(raw)

	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

func randomIndex(r io.Reader, n int) (int, error) {
	v, err := rand.Int(r, big.NewInt(int64(n)))
	if err != nil {
		return 0, fmt.Errorf("functions.randomIndex: %w", err)
	}

	return int(v.Int64()), nil
}
