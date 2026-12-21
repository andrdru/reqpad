package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/engine"
	"github.com/andrdru/reqpad/internal/scenario"
)

const (
	eventStreamType   = "text/event-stream"
	logExt            = ".log"
	logContentType    = "application/x-ndjson"
	logReadBufferSize = 64 * 1024
	initialTailRead   = 4096
	logFilePerm       = 0o600
)

var logTimestampRe = regexp.MustCompile(`^\d{8}-\d{6}(-\d+)?$`)

type runManager struct {
	mu   sync.Mutex
	runs map[string]*runRecord
}

func newRunManager() *runManager {
	return &runManager{runs: make(map[string]*runRecord)}
}

func (m *runManager) add(rec *runRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.runs[rec.id] = rec
}

func (m *runManager) get(id string) (*runRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.runs[id]

	return rec, ok
}

func (m *runManager) remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.runs, id)
}

func (m *runManager) cancelAll() {
	m.mu.Lock()

	recs := make([]*runRecord, 0, len(m.runs))
	for _, rec := range m.runs {
		recs = append(recs, rec)
	}
	m.mu.Unlock()

	for _, rec := range recs {
		rec.cancel()
	}
}

type runRecord struct {
	id      string
	logPath string
	cancel  context.CancelFunc
	proceed chan struct{}

	mu     sync.Mutex
	events []engine.Event
	done   bool
	paused bool
	notify chan struct{}
}

func newRunRecord(id, logPath string, cancel context.CancelFunc, proceed chan struct{}) *runRecord {
	return &runRecord{
		id:      id,
		logPath: logPath,
		cancel:  cancel,
		proceed: proceed,
		notify:  make(chan struct{}),
	}
}

func (r *runRecord) append(ev engine.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.events = append(r.events, ev)

	switch ev.Type() {
	case "step_paused":
		r.paused = true
	case "step_started":
		r.paused = false
	case "run_done":
		r.done = true
		r.paused = false
	}

	close(r.notify)
	r.notify = make(chan struct{})
}

func (r *runRecord) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.done = true
	r.paused = false

	close(r.notify)
	r.notify = make(chan struct{})
}

func (r *runRecord) requestNext() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.done || !r.paused || r.proceed == nil {
		return false
	}

	select {
	case r.proceed <- struct{}{}:
		r.paused = false

		return true
	default:
		return false
	}
}

func (r *runRecord) isDone() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.done
}

func (r *runRecord) snapshot(from int) (events []engine.Event, done bool, notify <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if from < len(r.events) {
		events = append([]engine.Event(nil), r.events[from:]...)
	}

	return events, r.done, r.notify
}

type runCreateRequest struct {
	Scenario   string            `json:"scenario"`
	Vars       map[string]string `json:"vars"`
	StartStep  string            `json:"start_step"`
	StepByStep bool              `json:"step_by_step"`
}

func (a *API) handleRunCreate(w http.ResponseWriter, r *http.Request) {
	var req runCreateRequest

	if err := decodeJSON(w, r, &req); err != nil {
		writeRequestError(w, err)

		return
	}

	if !scenarioNameRe.MatchString(req.Scenario) {
		writeError(w, http.StatusBadRequest, "invalid scenario name")

		return
	}

	if a.deps.RunScenario == nil {
		writeError(w, http.StatusInternalServerError, "run service is not configured")

		return
	}

	if !a.startRun() {
		writeError(w, http.StatusServiceUnavailable, "server is shutting down")

		return
	}

	ctx, cancel := context.WithCancel(a.baseCtx)
	startedCh := make(chan string, 1)
	errCh := make(chan error, 1)

	var proceed chan struct{}
	if req.StepByStep {
		proceed = make(chan struct{}, 1)
	}

	var rec *runRecord

	runOpts := engine.RunOptions{
		StartStep:         req.StartStep,
		PauseBetweenSteps: req.StepByStep,
		StepProceed:       proceed,
		OnLogCreated: func(logPath string) {
			id := strings.TrimSuffix(filepath.Base(logPath), logExt)
			rec = newRunRecord(id, logPath, cancel, proceed)
			a.runs.add(rec)

			startedCh <- id
		},
	}

	go func() {
		defer a.runWG.Done()

		_, err := a.deps.RunScenario(ctx, req.Scenario, req.Vars, runOpts, func(ev engine.Event) {
			if rec != nil {
				rec.append(ev)
			}
		})

		if rec == nil {
			if err == nil {
				err = fmt.Errorf("api.handleRunCreate: %w: run finished without log", ErrInvalidRequest)
			}

			errCh <- err

			cancel()

			return
		}

		if err != nil && !rec.isDone() {
			slog.Error("api.handleRunCreate: run error", "error", err)

			ev := engine.Event{
				"type":   "run_done",
				"status": engine.StatusFailed,
				"error":  err.Error(),
				"time":   time.Now().UTC().Format(time.RFC3339Nano),
			}

			rec.append(ev)
			appendLogLine(rec.logPath, ev)
		}

		rec.finish()
		a.runs.remove(rec.id)
		cancel()
	}()

	select {
	case id := <-startedCh:
		writeJSON(w, http.StatusOK, map[string]string{"run_id": id})
	case err := <-errCh:
		writeRunError(w, err)
	case <-r.Context().Done():
		cancel()
	}
}

func writeRunError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		writeError(w, http.StatusNotFound, "scenario not found")
	case errors.Is(err, engine.ErrInvalidScenario), errors.Is(err, compiler.ErrEntrypoint),
		errors.Is(err, scenario.ErrLoad):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func appendLogLine(path string, ev engine.Event) {
	data, err := ev.JSON()
	if err != nil {
		slog.Error("api.appendLogLine: marshal event", "error", err)

		return
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, logFilePerm)
	if err != nil {
		slog.Error("api.appendLogLine: open log", "error", err)

		return
	}

	if _, err := file.Write(append(data, '\n')); err != nil {
		slog.Error("api.appendLogLine: write log", "error", err)
	}

	if err := file.Close(); err != nil {
		slog.Error("api.appendLogLine: close log", "error", err)
	}
}

func (a *API) handleRunCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !runIDRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "run not found")

		return
	}

	rec, ok := a.runs.get(id)
	if ok {
		if rec.isDone() {
			writeError(w, http.StatusConflict, "run is not active")

			return
		}

		rec.cancel()

		writeJSON(w, http.StatusOK, map[string]string{"status": "canceling"})

		return
	}

	if a.logExists(id) {
		writeError(w, http.StatusConflict, "run is not active")

		return
	}

	writeError(w, http.StatusNotFound, "run not found")
}

func (a *API) handleRunNext(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !runIDRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "run not found")

		return
	}

	rec, ok := a.runs.get(id)
	if ok {
		if rec.isDone() {
			writeError(w, http.StatusConflict, "run is not active")

			return
		}

		if !rec.requestNext() {
			writeError(w, http.StatusConflict, "run is not paused")

			return
		}

		writeJSON(w, http.StatusOK, map[string]string{"status": "continued"})

		return
	}

	if a.logExists(id) {
		writeError(w, http.StatusConflict, "run is not active")

		return
	}

	writeError(w, http.StatusNotFound, "run not found")
}

func (a *API) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !runIDRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "run not found")

		return
	}

	rec, active := a.runs.get(id)

	var (
		logFile *os.File
		openErr error
	)

	if !active {
		path, pathErr := a.logPath(id + logExt)
		if pathErr != nil {
			writeError(w, http.StatusNotFound, "run not found")

			return
		}

		logFile, openErr = openRegularFile(path)
		if openErr != nil {
			writeError(w, http.StatusNotFound, "run not found")

			return
		}

		defer func() {
			if closeErr := logFile.Close(); closeErr != nil {
				slog.Error("api.handleRunEvents: close log file", "error", closeErr)
			}
		}()
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is not supported")

		return
	}

	w.Header().Set("Content-Type", eventStreamType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	if active {
		a.streamRunEvents(w, r, rec, flusher)

		return
	}

	startID := 0
	if lastID, hasLast := parseLastEventID(r); hasLast {
		startID = lastID + 1
	}

	streamLogReader(w, logFile, flusher, startID)
}

func (*API) streamRunEvents(w http.ResponseWriter, r *http.Request, rec *runRecord, flusher http.Flusher) {
	from := 0
	if lastID, ok := parseLastEventID(r); ok {
		from = lastID + 1
	}

	for {
		events, done, notify := rec.snapshot(from)

		for _, ev := range events {
			if err := writeSSEEvent(w, ev, from); err != nil {
				return
			}

			from++
		}

		if len(events) > 0 {
			flusher.Flush()
		}

		if done {
			return
		}

		select {
		case <-notify:
		case <-r.Context().Done():
			return
		}
	}
}

func parseLastEventID(r *http.Request) (int, bool) {
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		return 0, false
	}

	id, err := strconv.Atoi(raw)
	if err != nil || id < 0 {
		return 0, false
	}

	return id, true
}

func writeSSEEvent(w http.ResponseWriter, ev engine.Event, id int) error {
	data, err := ev.JSON()
	if err != nil {
		return fmt.Errorf("api.writeSSEEvent: %w", err)
	}

	//nolint:gosec // event type is a validated protocol type, data is JSON-encoded
	if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", id, ev.Type(), data); err != nil {
		return fmt.Errorf("api.writeSSEEvent: %w", err)
	}

	return nil
}

func streamLogReader(w http.ResponseWriter, file *os.File, flusher http.Flusher, startID int) {
	reader := bufio.NewReaderSize(file, logReadBufferSize)
	id := 0

	for {
		line, readErr := reader.ReadBytes('\n')

		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			if id >= startID {
				if !streamLogLine(w, trimmed, flusher, id) {
					return
				}
			}

			id++
		}

		if readErr != nil {
			return
		}
	}
}

func streamLogLine(w http.ResponseWriter, trimmed []byte, flusher http.Flusher, id int) bool {
	ev, parseErr := parseLogEvent(trimmed)
	if parseErr != nil {
		return true
	}

	if writeErr := writeSSEEvent(w, ev, id); writeErr != nil {
		return false
	}

	flusher.Flush()

	return true
}

func parseLogEvent(line []byte) (engine.Event, error) {
	var ev engine.Event
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil, fmt.Errorf("api.parseLogEvent: %w", err)
	}

	if ev == nil {
		return nil, fmt.Errorf("api.parseLogEvent: %w: invalid event", ErrInvalidRequest)
	}

	return ev, nil
}

func logMatchesScenario(file, scenarioName string) bool {
	if !strings.HasSuffix(file, logExt) {
		return false
	}

	trimmed := strings.TrimSuffix(file, logExt)

	prefix := scenarioName + "_"
	if !strings.HasPrefix(trimmed, prefix) {
		return false
	}

	return logTimestampRe.MatchString(strings.TrimPrefix(trimmed, prefix))
}

func (a *API) logPath(file string) (string, error) {
	if filepath.Base(file) != file || strings.ContainsAny(file, "/\\") || strings.Contains(file, "..") {
		return "", fmt.Errorf("api.logPath: %w: invalid file name", ErrInvalidRequest)
	}

	dir := filepath.Clean(a.deps.LogsDir)

	path := filepath.Join(dir, file)

	rel, err := filepath.Rel(dir, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("api.logPath: %w: path escapes logs dir", ErrInvalidRequest)
	}

	return path, nil
}

func (a *API) logExists(id string) bool {
	path, err := a.logPath(id + logExt)
	if err != nil {
		return false
	}

	info, statErr := os.Lstat(path)

	return statErr == nil && info.Mode()&os.ModeSymlink == 0
}

func openRegularFile(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("api.openRegularFile: %w", err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("api.openRegularFile: %w: symlink", ErrInvalidRequest)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("api.openRegularFile: %w", err)
	}

	return file, nil
}

type logListItem struct {
	File   string `json:"file"`
	Time   string `json:"time"`
	Status string `json:"status"`
}

type logListResponse struct {
	Logs []logListItem `json:"logs"`
}

func (a *API) handleLogList(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	scenarioPath, ok := a.scenarioPath(name)
	if !ok {
		writeError(w, http.StatusNotFound, "scenario not found")

		return
	}

	if !isRegularFile(scenarioPath) {
		writeError(w, http.StatusNotFound, "scenario not found")

		return
	}

	entries, err := os.ReadDir(a.deps.LogsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, err.Error())

		return
	}

	type sortableItem struct {
		item    logListItem
		modTime time.Time
	}

	sortable := make([]sortableItem, 0, len(entries))

	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !logMatchesScenario(entry.Name(), name) {
			continue
		}

		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}

		fullPath := filepath.Join(a.deps.LogsDir, entry.Name())

		status, eventTime := readLogSummary(fullPath)
		if eventTime == "" {
			eventTime = info.ModTime().Format(time.RFC3339)
		}

		sortable = append(sortable, sortableItem{
			item: logListItem{
				File:   entry.Name(),
				Time:   eventTime,
				Status: status,
			},
			modTime: info.ModTime(),
		})
	}

	sort.Slice(sortable, func(i, j int) bool {
		if !sortable[i].modTime.Equal(sortable[j].modTime) {
			return sortable[i].modTime.After(sortable[j].modTime)
		}

		return sortable[i].item.File > sortable[j].item.File
	})

	items := make([]logListItem, 0, len(sortable))
	for _, s := range sortable {
		items = append(items, s.item)
	}

	writeJSON(w, http.StatusOK, logListResponse{Logs: items})
}

func readLogSummary(path string) (status, eventTime string) {
	file, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			slog.Error("api.readLogSummary: close log file", "error", closeErr)
		}
	}()

	info, err := file.Stat()
	if err != nil {
		return "", ""
	}

	status = "running"

	reader := bufio.NewReaderSize(file, logReadBufferSize)
	if firstLine, readErr := reader.ReadBytes('\n'); readErr == nil || len(firstLine) > 0 {
		eventTime = parseEventTime(firstLine)
	}

	lastLine, lineErr := readLastLine(file, info.Size())
	if lineErr != nil {
		slog.Error("api.readLogSummary: read last line", "error", lineErr)
	}

	if statusFromLine := parseLastStatus(lastLine); statusFromLine != "" {
		status = statusFromLine
	}

	return status, eventTime
}

func readLastLine(file *os.File, size int64) ([]byte, error) {
	if size <= 0 {
		return nil, nil
	}

	chunk := int64(initialTailRead)

	for {
		if chunk > size {
			chunk = size
		}

		buf := make([]byte, chunk)
		offset := size - chunk

		if _, err := file.ReadAt(buf, offset); err != nil && offset > 0 {
			return nil, fmt.Errorf("api.readLastLine: %w", err)
		}

		trimmed := bytes.TrimRight(buf, "\r\n")
		if len(trimmed) == 0 && offset > 0 {
			chunk *= 2

			continue
		}

		if idx := bytes.LastIndexByte(trimmed, '\n'); idx >= 0 {
			return trimmed[idx+1:], nil
		}

		if offset == 0 {
			return trimmed, nil
		}

		chunk *= 2
	}
}

func parseLastStatus(line []byte) string {
	var ev struct {
		Type   string `json:"type"`
		Status string `json:"status"`
	}

	if len(line) == 0 || json.Unmarshal(line, &ev) != nil {
		return ""
	}

	if ev.Type == "run_done" {
		return ev.Status
	}

	return ""
}

func parseEventTime(line []byte) string {
	var ev struct {
		Time string `json:"time"`
	}

	if json.Unmarshal(bytes.TrimSpace(line), &ev) != nil {
		return ""
	}

	return ev.Time
}

func (a *API) handleLogGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	file := r.PathValue("file")

	scenarioPath, ok := a.scenarioPath(name)
	if !ok {
		writeError(w, http.StatusNotFound, "log not found")

		return
	}

	if !isRegularFile(scenarioPath) {
		writeError(w, http.StatusNotFound, "log not found")

		return
	}

	if !logMatchesScenario(file, name) {
		writeError(w, http.StatusNotFound, "log not found")

		return
	}

	path, err := a.logPath(file)
	if err != nil {
		writeError(w, http.StatusNotFound, "log not found")

		return
	}

	logFile, err := openRegularFile(path)
	if err != nil {
		writeError(w, http.StatusNotFound, "log not found")

		return
	}
	defer func() {
		if closeErr := logFile.Close(); closeErr != nil {
			slog.Error("api.handleLogGet: close log file", "error", closeErr)
		}
	}()

	info, err := logFile.Stat()
	if err != nil {
		writeError(w, http.StatusNotFound, "log not found")

		return
	}

	w.Header().Set("Content-Type", logContentType)

	http.ServeContent(w, r, file, info.ModTime(), logFile)
}
