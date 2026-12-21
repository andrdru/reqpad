package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/api"
	"github.com/andrdru/reqpad/internal/engine"
	"github.com/andrdru/reqpad/internal/scenario"
)

const (
	subcommandFn     = "__fn"
	subcommandFnList = "__fn-list"

	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
	scenarioExt       = ".yaml"
)

var scenarioNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type scenarioCacheEntry struct {
	modTime time.Time
	text    string
}

// ErrAlreadyStarted signals a registration attempt after Run has started.
var ErrAlreadyStarted = errors.New("app already started")

// ErrMissingTool signals a missing external utility required for script execution.
var ErrMissingTool = errors.New("missing required tool")

// ErrUsage signals a malformed hidden subcommand invocation.
var ErrUsage = errors.New("usage error")

// App is the reqpad application: function registry, CLI subcommands and the web server.
type App struct {
	opts    Options
	runner  *engine.Runner
	api     *api.API
	handler http.Handler

	mu       sync.Mutex
	registry *functions.Registry
	initErr  error
	started  bool

	scenariosMu sync.Mutex
	scenarios   map[string]scenarioCacheEntry
}

// New creates an App with the builtin function registry.
func New(opts Options) *App {
	opts = opts.withDefaults()
	registry := functions.NewRegistry()
	initErr := registry.RegisterMap(functions.NewBuiltins(opts.builtinOptions()))

	runner := engine.NewRunner(registry, engine.Options{
		ReqBin:  opts.ReqBin,
		LogsDir: opts.LogsDir,
		Now:     opts.Now,
	})

	a := &App{
		opts:      opts,
		runner:    runner,
		registry:  registry,
		initErr:   initErr,
		scenarios: make(map[string]scenarioCacheEntry),
	}

	a.api = api.New(api.Deps{
		ScenariosDir: opts.ScenariosDir,
		LogsDir:      opts.LogsDir,
		Registry:     registry,
		RunScenario: func(
			ctx context.Context,
			name string,
			vars map[string]string,
			runOpts engine.RunOptions,
			onEvent func(engine.Event),
		) (engine.Result, error) {
			return a.RunScenarioWithOptions(ctx, name, vars, onEvent, runOpts)
		},
	})
	a.handler = a.api.Handler()

	return a
}

// Funcs registers a set of custom functions; it must be called before Run.
func (a *App) Funcs(m functions.Map) error {
	if err := a.initError(); err != nil {
		return fmt.Errorf("app.Funcs: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.started {
		return fmt.Errorf("app.Funcs: %w", ErrAlreadyStarted)
	}

	if err := a.registry.RegisterMap(m); err != nil {
		return fmt.Errorf("app.Funcs: %w", err)
	}

	return nil
}

// Func registers a single custom function; it must be called before Run.
func (a *App) Func(name string, fn any) error {
	if err := a.initError(); err != nil {
		return fmt.Errorf("app.Func: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.started {
		return fmt.Errorf("app.Func: %w", ErrAlreadyStarted)
	}

	if err := a.registry.Register(name, fn); err != nil {
		return fmt.Errorf("app.Func: %w", err)
	}

	return nil
}

// InvokeFn calls a registered function using the __fn protocol.
func (a *App) InvokeFn(ctx context.Context, name string, args []string, stdin string) (string, error) {
	if err := a.initError(); err != nil {
		return "", err
	}

	out, err := a.registry.Invoke(ctx, name, args, stdin)
	if err != nil {
		return "", fmt.Errorf("app.InvokeFn: %w", err)
	}

	return out, nil
}

// FnListJSON returns the JSON description of the registry used by the __fn-list protocol.
func (a *App) FnListJSON() ([]byte, error) {
	if err := a.initError(); err != nil {
		return nil, err
	}

	data, err := json.Marshal(a.registry.List())
	if err != nil {
		return nil, fmt.Errorf("app.FnListJSON: %w", err)
	}

	return data, nil
}

// CheckDeps verifies that bash, curl and jq are available in PATH.
func (a *App) CheckDeps() error {
	tools := []string{"bash", "curl", "jq"}

	missing := make([]string, 0, len(tools))
	for _, tool := range tools {
		if _, err := a.opts.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}

	if len(missing) > 0 {
		return fmt.Errorf("app.CheckDeps: %w: %s", ErrMissingTool, strings.Join(missing, ", "))
	}

	return nil
}

// Handler returns the HTTP handler of the web UI and API.
func (a *App) Handler() http.Handler {
	return a.handler
}

// RunScenario loads the named scenario from the scenarios directory (reloading by mtime) and runs it.
func (a *App) RunScenario(
	ctx context.Context,
	name string,
	vars map[string]string,
	onEvent func(engine.Event),
) (engine.Result, error) {
	return a.RunScenarioWithLog(ctx, name, vars, onEvent, nil)
}

// RunScenarioWithLog is RunScenario with an onLogCreated hook called when the run log file is created.
func (a *App) RunScenarioWithLog(
	ctx context.Context,
	name string,
	vars map[string]string,
	onEvent func(engine.Event),
	onLogCreated func(string),
) (engine.Result, error) {
	return a.RunScenarioWithOptions(ctx, name, vars, onEvent, engine.RunOptions{OnLogCreated: onLogCreated})
}

// RunScenarioWithOptions is RunScenario with run options such as start step and step-by-step mode.
func (a *App) RunScenarioWithOptions(
	ctx context.Context,
	name string,
	vars map[string]string,
	onEvent func(engine.Event),
	runOpts engine.RunOptions,
) (engine.Result, error) {
	if err := a.initError(); err != nil {
		return engine.Result{}, err
	}

	if !scenarioNameRe.MatchString(name) {
		return engine.Result{}, fmt.Errorf("app.RunScenario: %w: invalid scenario name %q", ErrUsage, name)
	}

	path := filepath.Join(a.opts.ScenariosDir, name+scenarioExt)

	sc, err := a.loadScenario(path)
	if err != nil {
		return engine.Result{}, fmt.Errorf("app.RunScenario: %w", err)
	}

	res, err := a.runner.RunWithOptions(ctx, sc, vars, onEvent, runOpts)
	if err != nil {
		return res, fmt.Errorf("app.RunScenario: %w", err)
	}

	return res, nil
}

func (a *App) loadScenario(path string) (*scenario.Scenario, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("app.loadScenario: %w", err)
	}

	a.scenariosMu.Lock()
	entry, ok := a.scenarios[path]
	a.scenariosMu.Unlock()

	if ok && entry.modTime.Equal(info.ModTime()) {
		return parseScenarioText(entry.text, path)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("app.loadScenario: %w", err)
	}

	text := string(data)

	sc, err := parseScenarioText(text, path)
	if err != nil {
		return nil, fmt.Errorf("app.loadScenario: %w", err)
	}

	a.scenariosMu.Lock()
	a.scenarios[path] = scenarioCacheEntry{modTime: info.ModTime(), text: text}
	a.scenariosMu.Unlock()

	return sc, nil
}

func parseScenarioText(text, path string) (*scenario.Scenario, error) {
	sc, err := scenario.Parse(text, path)
	if err != nil {
		return nil, fmt.Errorf("app.loadScenario: %w", err)
	}

	return sc, nil
}

// Run dispatches hidden subcommands or starts the web server until interrupted.
func (a *App) Run() error {
	if err := a.initError(); err != nil {
		return fmt.Errorf("app.Run: %w", err)
	}

	if err := a.markStarted(); err != nil {
		return err
	}

	args := a.opts.Args
	if args == nil {
		args = os.Args[1:]
	}

	if len(args) > 0 {
		switch args[0] {
		case subcommandFn:
			return a.runFnCLI(args[1:])
		case subcommandFnList:
			return a.runFnListCLI(args[1:])
		}
	}

	return a.runServer()
}

func (a *App) markStarted() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.started {
		return fmt.Errorf("app.Run: %w", ErrAlreadyStarted)
	}

	a.started = true

	return nil
}

func (a *App) initError() error {
	if a.initErr != nil {
		return fmt.Errorf("app.New: %w", a.initErr)
	}

	return nil
}

func (a *App) runFnCLI(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("app.runFnCLI: %w: __fn requires a function name", ErrUsage)
	}

	name := args[0]

	stdin := ""

	if a.registry.AcceptsStdin(name) {
		data, err := io.ReadAll(a.opts.Stdin)
		if err != nil {
			return fmt.Errorf("app.runFnCLI: %w", err)
		}

		stdin = string(data)
	}

	out, err := a.InvokeFn(context.Background(), name, args[1:], stdin)
	if err != nil {
		return fmt.Errorf("app.runFnCLI: %w", err)
	}

	if _, err := io.WriteString(a.opts.Stdout, out); err != nil {
		return fmt.Errorf("app.runFnCLI: %w", err)
	}

	return nil
}

func (a *App) runFnListCLI(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("app.runFnListCLI: %w: __fn-list takes no arguments", ErrUsage)
	}

	data, err := a.FnListJSON()
	if err != nil {
		return fmt.Errorf("app.runFnListCLI: %w", err)
	}

	if _, err := fmt.Fprintln(a.opts.Stdout, string(data)); err != nil {
		return fmt.Errorf("app.runFnListCLI: %w", err)
	}

	return nil
}

func browserURL(addr net.Addr) string {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return "http://" + addr.String()
	}

	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	return "http://" + net.JoinHostPort(host, port)
}

func openInBrowser(url string) error {
	var (
		name string
		args []string
	)

	switch runtime.GOOS {
	case "darwin":
		name = "open"
		args = []string{url}
	case "windows":
		name = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", url}
	default:
		name = "xdg-open"
		args = []string{url}
	}

	cmd := exec.CommandContext(context.Background(), name, args...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("app.openInBrowser: %w", err)
	}

	go func() {
		if waitErr := cmd.Wait(); waitErr != nil {
			slog.Warn("app.openInBrowser: wait", "error", waitErr)
		}
	}()

	return nil
}

func (a *App) runServer() error {
	if err := a.CheckDeps(); err != nil {
		return fmt.Errorf("app.runServer: %w", err)
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(context.Background(), "tcp", a.opts.Listen)
	if err != nil {
		return fmt.Errorf("app.runServer: %w", err)
	}

	srv := &http.Server{
		Handler:           a.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	url := browserURL(ln.Addr())

	slog.Info(
		"app.runServer: listening",
		"url", url,
		"addr", ln.Addr().String(),
		"scenarios", a.opts.ScenariosDir,
		"logs", a.opts.LogsDir,
	)

	if _, err = fmt.Fprintf(a.opts.Stdout, "reqpad UI: %s\n", url); err != nil {
		slog.Warn("app.runServer: write UI url", "error", err)
	}

	if a.opts.OpenBrowser {
		openFn := a.opts.OpenURL
		if openFn == nil {
			openFn = openInBrowser
		}

		if err = openFn(url); err != nil {
			slog.Warn("app.runServer: open browser", "url", url, "error", err)
		}
	}

	select {
	case err = <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("app.runServer: %w", err)
		}

		return nil
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	if err = a.api.Close(shutdownCtx); err != nil {
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
			return fmt.Errorf("app.runServer: %w", errors.Join(err, shutdownErr))
		}

		return fmt.Errorf("app.runServer: %w", err)
	}

	if err = srv.Shutdown(shutdownCtx); err != nil {
		if closeErr := srv.Close(); closeErr != nil {
			return fmt.Errorf("app.runServer: %w", errors.Join(err, closeErr))
		}

		return fmt.Errorf("app.runServer: %w", err)
	}

	return nil
}
