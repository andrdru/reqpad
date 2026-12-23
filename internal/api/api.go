package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/engine"
)

const (
	scenarioExt    = ".yaml"
	maxBodyBytes   = 2 << 20
	defaultTimeout = 5 * time.Second
)

var (
	scenarioNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	runIDRe        = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// ErrInvalidRequest signals a malformed API request or internal validation failure.
var ErrInvalidRequest = errors.New("invalid request")

// ErrTooLarge signals a request body exceeding the allowed size.
var ErrTooLarge = errors.New("request body too large")

// Deps are the dependencies of the HTTP API.
type Deps struct {
	ScenariosDir string
	LogsDir      string
	Registry     *functions.Registry
	RunScenario  func(
		ctx context.Context,
		name string,
		vars map[string]string,
		runOpts engine.RunOptions,
		onEvent func(engine.Event),
	) (engine.Result, error)
}

// API serves the reqpad HTTP API and static UI.
type API struct {
	deps     Deps
	resolver *compiler.EntrypointResolver
	runs     *runManager
	mux      *http.ServeMux
	handler  http.Handler
	baseCtx  context.Context
	cancel   context.CancelFunc
	runMu    sync.Mutex
	closing  bool
	runWG    sync.WaitGroup
}

// New creates the API handler with all routes registered.
func New(deps Deps) *API {
	if deps.Registry == nil {
		deps.Registry = functions.NewRegistry()
	}

	baseCtx, cancel := context.WithCancel(context.Background())

	a := &API{
		deps:     deps,
		resolver: compiler.NewEntrypointResolver(),
		runs:     newRunManager(),
		mux:      http.NewServeMux(),
		baseCtx:  baseCtx,
		cancel:   cancel,
	}

	a.routes()

	inner := http.Handler(a.mux)
	a.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authorizeRequest(w, r) {
			return
		}

		inner.ServeHTTP(w, r)
	})

	return a
}

func (a *API) startRun() bool {
	a.runMu.Lock()
	defer a.runMu.Unlock()

	if a.closing {
		return false
	}

	a.runWG.Add(1)

	return true
}

// Close cancels active runs and waits for them to finish until ctx is done.
func (a *API) Close(ctx context.Context) error {
	a.runMu.Lock()
	a.closing = true
	a.runMu.Unlock()

	a.cancel()
	a.runs.cancelAll()

	done := make(chan struct{})

	go func() {
		a.runWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("api.Close: %w", ctx.Err())
	}
}

func authorizeRequest(w http.ResponseWriter, r *http.Request) bool {
	reqHost := requestHost(r.Host)
	if !isLoopbackHost(reqHost) {
		writeError(w, http.StatusForbidden, "forbidden host")

		return false
	}

	if origin := r.Header.Get("Origin"); origin != "" && !sameOrigin(origin, r) {
		writeError(w, http.StatusForbidden, "cross-origin request forbidden")

		return false
	}

	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		writeError(w, http.StatusForbidden, "cross-origin request forbidden")

		return false
	}

	if referer := r.Header.Get("Referer"); referer != "" && !sameOrigin(referer, r) {
		writeError(w, http.StatusForbidden, "cross-origin request forbidden")

		return false
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions &&
		r.ContentLength != 0 {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")

			return false
		}
	}

	return true
}

func requestHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}

	return strings.Trim(host, "[]")
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

func sameOrigin(raw string, r *http.Request) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "http" {
		return false
	}

	if !isLoopbackHost(requestHost(u.Host)) {
		return false
	}

	return strings.EqualFold(normalizeHostPort(u.Host, u.Scheme), normalizeHostPort(r.Host, "http"))
}

func normalizeHostPort(hostPort, scheme string) string {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		host = strings.Trim(hostPort, "[]")

		switch scheme {
		case "https":
			port = "443"
		default:
			port = "80"
		}
	}

	return strings.ToLower(host) + ":" + port
}

// Handler returns the HTTP handler of the API and static UI.
func (a *API) Handler() http.Handler {
	return a.handler
}

func (a *API) routes() {
	a.mux.HandleFunc("GET /api/scenarios", a.handleScenarioList)
	a.mux.HandleFunc("POST /api/scenarios", a.handleScenarioSave)
	a.mux.HandleFunc("GET /api/scenarios/{name}", a.handleScenarioGet)
	a.mux.HandleFunc("POST /api/scenarios/{name}/vars", a.handleScenarioVarsSave)
	a.mux.HandleFunc("POST /api/scenarios/{name}/edit", a.handleScenarioEdit)
	a.mux.HandleFunc("GET /api/scenarios/{name}/logs", a.handleLogList)
	a.mux.HandleFunc("GET /api/scenarios/{name}/logs/{file}", a.handleLogGet)
	a.mux.HandleFunc("GET /api/scenarios/{name}/logs/{file}/events", a.handleLogEvents)
	a.mux.HandleFunc("POST /api/import/curl", a.handleCurlImport)
	a.mux.HandleFunc("POST /api/runs", a.handleRunCreate)
	a.mux.HandleFunc("GET /api/runs/{id}/events", a.handleRunEvents)
	a.mux.HandleFunc("POST /api/runs/{id}/cancel", a.handleRunCancel)
	a.mux.HandleFunc("POST /api/runs/{id}/next", a.handleRunNext)
	a.mux.HandleFunc("GET /api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	a.mux.Handle("GET /", staticHandler())
}

func isRegularFile(path string) bool {
	info, err := os.Lstat(path) //nolint:gosec // path validated by caller

	return err == nil && info.Mode()&os.ModeSymlink == 0 && !info.IsDir()
}

func (a *API) scenarioPath(name string) (string, bool) {
	if !scenarioNameRe.MatchString(name) {
		return "", false
	}

	return joinPath(a.deps.ScenariosDir, name+scenarioExt), true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")

	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)

		return
	}

	w.WriteHeader(status)

	if _, werr := w.Write(append(data, '\n')); werr != nil {
		slog.Error("api.writeJSON: write response", "error", werr)
	}
}

func writeRequestError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())

		return
	}

	writeError(w, http.StatusBadRequest, err.Error())
}

func writeError(w http.ResponseWriter, status int, msg string) {
	if status >= http.StatusInternalServerError {
		slog.Error("api handler error", "status", status, "error", msg)
	}

	writeJSON(w, status, map[string]string{"error": msg})
}

func writeErrors(w http.ResponseWriter, msg string, errs []string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg, "errors": errs})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	body := http.MaxBytesReader(w, r.Body, maxBodyBytes)

	data, err := io.ReadAll(body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return fmt.Errorf("api.decodeJSON: %w", ErrTooLarge)
		}

		return fmt.Errorf("api.decodeJSON: %w", err)
	}

	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("api.decodeJSON: %w", err)
	}

	return nil
}
