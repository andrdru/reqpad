package functions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
)

// ErrUnknownFunction signals a call to a function that is not registered.
var ErrUnknownFunction = errors.New("unknown function")

// ErrInvalidName signals a function name that does not match the allowed pattern.
var ErrInvalidName = errors.New("invalid function name")

// ErrDuplicateFunction signals registration of two functions with the same name.
var ErrDuplicateFunction = errors.New("duplicate function")

var namePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// Registry holds functions callable from DSL scripts.
type Registry struct {
	mu   sync.RWMutex
	sigs map[string]*signature
}

// NewRegistry creates an empty function registry.
func NewRegistry() *Registry {
	return &Registry{sigs: make(map[string]*signature)}
}

// Register adds a function under the given name; the signature is validated by reflection.
func (r *Registry) Register(name string, fn any) error {
	if err := validateName(name); err != nil {
		return fmt.Errorf("functions.Register: %w", err)
	}

	sig, err := compileSignature(fn)
	if err != nil {
		return fmt.Errorf("functions.Register: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.sigs[name]; exists {
		return fmt.Errorf("functions.Register: %w: %q", ErrDuplicateFunction, name)
	}

	if r.sigs == nil {
		r.sigs = make(map[string]*signature)
	}

	r.sigs[name] = sig

	return nil
}

// RegisterMap atomically registers all functions from the map; on any validation error nothing is added.
func (r *Registry) RegisterMap(m Map) error {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}

	sort.Strings(names)

	pending := make(map[string]*signature, len(names))
	for _, name := range names {
		if err := validateName(name); err != nil {
			return fmt.Errorf("functions.RegisterMap: %w", err)
		}

		sig, err := compileSignature(m[name])
		if err != nil {
			return fmt.Errorf("functions.RegisterMap: %w", err)
		}

		pending[name] = sig
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, name := range names {
		if _, exists := r.sigs[name]; exists {
			return fmt.Errorf("functions.RegisterMap: %w: %q", ErrDuplicateFunction, name)
		}
	}

	if r.sigs == nil {
		r.sigs = make(map[string]*signature)
	}

	for name, sig := range pending {
		r.sigs[name] = sig
	}

	return nil
}

// Invoke calls the named function with string arguments and stdin payload.
func (r *Registry) Invoke(ctx context.Context, name string, args []string, stdin string) (string, error) {
	r.mu.RLock()
	sig, ok := r.sigs[name]
	r.mu.RUnlock()

	if !ok {
		return "", fmt.Errorf("functions.Invoke: %w: %q", ErrUnknownFunction, name)
	}

	out, err := invokeSignature(ctx, sig, args, stdin)
	if err != nil {
		return "", fmt.Errorf("functions.Invoke: %w", err)
	}

	return out, nil
}

// AcceptsStdin reports whether the named function declares a Stdin parameter.
func (r *Registry) AcceptsStdin(name string) bool {
	r.mu.RLock()
	sig, ok := r.sigs[name]
	r.mu.RUnlock()

	return ok && sig.acceptsStdin()
}

// Names returns registered function names in sorted order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.sigs))
	for name := range r.sigs {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

// List returns the arity of every registered function.
func (r *Registry) List() map[string]Arity {
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make(map[string]Arity, len(r.sigs))
	for name, sig := range r.sigs {
		out[name] = Arity{Min: sig.minArgs, Max: sig.maxArgs}
	}

	return out
}

// Has reports whether a function with the given name is registered.
func (r *Registry) Has(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	_, ok := r.sigs[name]

	return ok
}

func validateName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}

	return nil
}
