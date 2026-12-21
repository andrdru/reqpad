package compiler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/scenario"
	"github.com/andrdru/reqpad/internal/script"
)

const (
	curlFlags          = ` -sS -D "$REQ_HEADERS" -o "$REQ_BODY" -w '%{http_code}'`
	entrypointTimeout  = 5 * time.Second
	subcommandFnList   = "__fn-list"
	executableMaskBits = 0o111
	execRetries        = 3
	execRetryDelay     = 10 * time.Millisecond
)

// ErrEntrypoint signals an invalid scenario entrypoint (missing, not executable or broken).
var ErrEntrypoint = errors.New("invalid entrypoint")

// Entrypoint is the resolved function provider of a scenario.
type Entrypoint struct {
	Path    string
	Arities map[string]functions.Arity
}

type entrypointCacheEntry struct {
	modTime time.Time
	arities map[string]functions.Arity
}

// EntrypointResolver resolves scenario entrypoints and caches __fn-list arities by mtime.
type EntrypointResolver struct {
	mu    sync.Mutex
	cache map[string]entrypointCacheEntry
}

// NewEntrypointResolver creates an entrypoint resolver with an empty cache.
func NewEntrypointResolver() *EntrypointResolver {
	return &EntrypointResolver{cache: make(map[string]entrypointCacheEntry)}
}

// Resolve resolves the scenario entrypoint relative to the scenario directory,
// verifies it is executable and queries its function arities via __fn-list.
func (r *EntrypointResolver) Resolve(
	ctx context.Context,
	sc *scenario.Scenario,
	reg *functions.Registry,
) (Entrypoint, error) {
	if sc == nil {
		return Entrypoint{}, fmt.Errorf("compiler.Resolve: %w", ErrEntrypoint)
	}

	entry := sc.Entrypoint
	if entry == "" {
		return Entrypoint{}, nil
	}

	path := entry
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(sc.Path), entry)
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return Entrypoint{}, fmt.Errorf("compiler.Resolve: %w", err)
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return Entrypoint{}, fmt.Errorf("compiler.Resolve: %w: %s: %w", ErrEntrypoint, entry, err)
	}

	if info.Mode()&executableMaskBits == 0 {
		return Entrypoint{}, fmt.Errorf("compiler.Resolve: %w: %s is not executable", ErrEntrypoint, entry)
	}

	r.mu.Lock()
	cached, ok := r.cache[absPath]
	r.mu.Unlock()

	if ok && cached.modTime.Equal(info.ModTime()) {
		conflictErr := checkEntrypointConflicts(absPath, cached.arities, reg)
		if conflictErr != nil {
			return Entrypoint{}, conflictErr
		}

		return Entrypoint{Path: absPath, Arities: cached.arities}, nil
	}

	arities, err := queryFnList(ctx, absPath)
	if err != nil {
		return Entrypoint{}, fmt.Errorf("compiler.Resolve: %w: %w", ErrEntrypoint, err)
	}

	conflictErr := checkEntrypointConflicts(absPath, arities, reg)
	if conflictErr != nil {
		return Entrypoint{}, conflictErr
	}

	r.mu.Lock()
	r.cache[absPath] = entrypointCacheEntry{modTime: info.ModTime(), arities: arities}
	r.mu.Unlock()

	return Entrypoint{Path: absPath, Arities: arities}, nil
}

func checkEntrypointConflicts(path string, arities map[string]functions.Arity, reg *functions.Registry) error {
	if reg == nil {
		return nil
	}

	names := make([]string, 0, len(arities))
	for name := range arities {
		names = append(names, name)
	}

	sort.Strings(names)

	for _, name := range names {
		if reg.Has(name) {
			return fmt.Errorf("compiler.Resolve: %w: %s declares already registered function %q", ErrEntrypoint, path, name)
		}
	}

	return nil
}

func queryFnList(ctx context.Context, path string) (map[string]functions.Arity, error) {
	ctx, cancel := context.WithTimeout(ctx, entrypointTimeout)
	defer cancel()

	var out []byte

	var err error

	for range execRetries {
		cmd := exec.CommandContext(ctx, path, subcommandFnList)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		cmd.WaitDelay = entrypointTimeout

		out, err = cmd.Output()
		if err == nil || !errors.Is(err, syscall.ETXTBSY) {
			break
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("compiler.queryFnList: %w", ctx.Err())
		case <-time.After(execRetryDelay):
		}
	}

	if err != nil {
		return nil, fmt.Errorf("compiler.queryFnList: %s %s: %w", path, subcommandFnList, err)
	}

	var arities map[string]functions.Arity
	if err := json.Unmarshal(out, &arities); err != nil {
		return nil, fmt.Errorf("compiler.queryFnList: %s: %w", path, err)
	}

	for name, ar := range arities {
		if !script.IsValidIdent(name) {
			return nil, fmt.Errorf("compiler.queryFnList: %w: %s: invalid function name %q", ErrCompile, path, name)
		}

		if ar.Min < 0 || ar.Max < -1 || (ar.Max >= 0 && ar.Min > ar.Max) {
			return nil, fmt.Errorf("compiler.queryFnList: %w: %s: invalid arity for %q", ErrCompile, path, name)
		}
	}

	return arities, nil
}

func injectCurlFlags(literal string) string {
	const curlWord = "curl"

	if !strings.HasPrefix(literal, curlWord) {
		return literal
	}

	return curlWord + curlFlags + literal[len(curlWord):]
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
