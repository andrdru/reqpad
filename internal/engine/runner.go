package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/andrdru/reqpad/functions"
	"github.com/andrdru/reqpad/internal/compiler"
	"github.com/andrdru/reqpad/internal/scenario"
)

const (
	defaultLogsDir      = "logs"
	readBufferSize      = 64 * 1024
	eventChanCap        = 128
	maxLogCollision     = 1000
	logDirPerm          = 0o700
	logFilePerm         = 0o600
	canceledMessage     = "canceled"
	maxStderrBytes      = 64 * 1024
	drainTimeout        = 500 * time.Millisecond
	entrypointWaitDelay = 5 * time.Second
)

// ErrLog signals a run log creation error.
var ErrLog = errors.New("log error")

var (
	sensitiveHeaderRe = regexp.MustCompile(`(?i)(authorization|proxy-authorization|cookie|set-cookie|x-api-key)(\s*:\s*)([^"'\r\n\\]*)`)
	curlUserRe        = regexp.MustCompile(`(-u|--user)(\s+|=)(\S+)`)
)

// Options configures a Runner.
type Options struct {
	ReqBin  string
	LogsDir string
	Now     func() time.Time
}

// RunOptions configures a single run.
type RunOptions struct {
	// OnLogCreated is called synchronously once before the process starts and must not block.
	OnLogCreated func(logPath string)
	// StartStep is the scenario step to start from; empty runs from the first step.
	StartStep string
	// PauseBetweenSteps pauses after each step and waits for a signal on StepProceed.
	PauseBetweenSteps bool
	// StepProceed resumes a paused run; required when PauseBetweenSteps is set.
	StepProceed <-chan struct{}
}

// Runner compiles and runs scenarios with real bash, curl and jq.
type Runner struct {
	reg      *functions.Registry
	opts     Options
	resolver *compiler.EntrypointResolver
}

// Result is the outcome of a single run.
type Result struct {
	Status          string
	Error           string
	LogPath         string
	VarsSaveSkipped bool
}

// NewRunner creates a runner backed by the given function registry.
func NewRunner(reg *functions.Registry, opts Options) *Runner {
	if opts.LogsDir == "" {
		opts.LogsDir = defaultLogsDir
	}

	if opts.Now == nil {
		opts.Now = time.Now
	}

	return &Runner{
		reg:      reg,
		opts:     opts,
		resolver: compiler.NewEntrypointResolver(),
	}
}

// Run validates, compiles and executes a scenario, streaming events to the log and onEvent.
// onEvent is called sequentially from the event loop and must not block.
func (r *Runner) Run(
	ctx context.Context,
	sc *scenario.Scenario,
	formVars map[string]string,
	onEvent func(Event),
) (Result, error) {
	return r.RunWithOptions(ctx, sc, formVars, onEvent, RunOptions{})
}

// RunWithOptions is Run with additional hooks such as OnLogCreated.
func (r *Runner) RunWithOptions(
	ctx context.Context,
	sc *scenario.Scenario,
	formVars map[string]string,
	onEvent func(Event),
	runOpts RunOptions,
) (Result, error) {
	if sc == nil {
		return Result{}, fmt.Errorf("engine.Run: %w: nil scenario", ErrInvalidScenario)
	}

	sc = cloneScenario(sc)

	ep, err := r.resolver.Resolve(ctx, sc, r.reg)
	if err != nil {
		return Result{}, fmt.Errorf("engine.Run: %w", err)
	}

	if errs := scenario.ValidateWithExtra(sc, r.reg, ep.Arities); len(errs) > 0 {
		return Result{}, fmt.Errorf("engine.Run: %w: %w", ErrInvalidScenario, errors.Join(errs...))
	}

	if runOpts.StartStep != "" {
		if _, ok := sc.Step(runOpts.StartStep); !ok {
			return Result{}, fmt.Errorf("engine.Run: %w: unknown start step %q", ErrInvalidScenario, runOpts.StartStep)
		}
	}

	if runOpts.PauseBetweenSteps && runOpts.StepProceed == nil {
		return Result{}, fmt.Errorf("engine.Run: %w: step-by-step mode requires a proceed channel", ErrInvalidScenario)
	}

	scriptText, err := compiler.Compile(sc, compiler.Options{
		EntrypointFuncs:   entrypointFuncs(ep),
		StartStep:         runOpts.StartStep,
		PauseBetweenSteps: runOpts.PauseBetweenSteps,
	})
	if err != nil {
		return Result{}, fmt.Errorf("engine.Run: %w", err)
	}

	vars, err := initialVars(ctx, sc, r.reg, ep.Path, formVars)
	if err != nil {
		return Result{}, fmt.Errorf("engine.Run: %w", err)
	}

	reqBin := r.opts.ReqBin
	if reqBin == "" {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			return Result{}, fmt.Errorf("engine.Run: %w", exeErr)
		}

		reqBin = exe
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return Result{}, fmt.Errorf("engine.Run: %w", ctxErr)
	}

	logFile, logPath, err := r.createLog(sc.Path)
	if err != nil {
		return Result{}, fmt.Errorf("engine.Run: %w", err)
	}

	runTmpDir, err := os.MkdirTemp("", "reqpad-run-*")
	if err != nil {
		if closeErr := logFile.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}

		if removeErr := os.Remove(logPath); removeErr != nil {
			err = errors.Join(err, removeErr)
		}

		return Result{}, fmt.Errorf("engine.Run: %w", err)
	}

	if runOpts.OnLogCreated != nil {
		runOpts.OnLogCreated(logPath)
	}

	res, err := r.exec(ctx, sc, scriptText, reqBin, ep.Path, vars, runTmpDir, logFile, onEvent, runOpts)

	if removeErr := os.RemoveAll(runTmpDir); removeErr != nil {
		if err == nil {
			err = fmt.Errorf("engine.Run: %w", removeErr)
		} else {
			err = errors.Join(err, removeErr)
		}
	}

	if closeErr := logFile.Close(); closeErr != nil {
		if err == nil {
			err = fmt.Errorf("engine.Run: %w", closeErr)
		} else {
			err = errors.Join(err, closeErr)
		}
	}

	res.LogPath = logPath

	return res, err
}

func (r *Runner) createLog(scenarioPath string) (*os.File, string, error) {
	if err := os.MkdirAll(r.opts.LogsDir, logDirPerm); err != nil {
		return nil, "", fmt.Errorf("engine.createLog: %w", err)
	}

	base := logFilename(scenarioName(scenarioPath), r.opts.Now())

	for i := 1; i <= maxLogCollision; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d.log", strings.TrimSuffix(base, ".log"), i)
		}

		path := filepath.Join(r.opts.LogsDir, name)

		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, logFilePerm)
		if err == nil {
			return file, path, nil
		}

		if !errors.Is(err, os.ErrExist) {
			return nil, "", fmt.Errorf("engine.createLog: %w", err)
		}
	}

	return nil, "", fmt.Errorf("engine.createLog: %w: too many collisions for %s", ErrLog, base)
}

type sink struct {
	logFile *os.File
	now     func() time.Time
	onEvent func(Event)
	logErr  error
}

func (s *sink) emit(ev Event) {
	if _, ok := ev["time"]; !ok {
		ev["time"] = s.now().Format(time.RFC3339Nano)
	}

	if _, werr := s.logFile.WriteString(FormatLogEvent(ev)); werr != nil && s.logErr == nil {
		s.logErr = werr
	}

	if s.onEvent != nil {
		s.onEvent(ev)
	}
}

func (r *Runner) exec(
	ctx context.Context,
	sc *scenario.Scenario,
	scriptText string,
	reqBin string,
	entrypoint string,
	vars map[string]string,
	runTmpDir string,
	logFile *os.File,
	onEvent func(Event),
	runOpts RunOptions,
) (Result, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return Result{}, fmt.Errorf("engine.exec: %w", err)
	}

	errR, errW, err := os.Pipe()
	if err != nil {
		if closeErr := pr.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}

		if closeErr := pw.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}

		return Result{}, fmt.Errorf("engine.exec: %w", err)
	}

	var controlR, controlW *os.File
	if runOpts.PauseBetweenSteps {
		controlR, controlW, err = os.Pipe()
		if err != nil {
			return Result{}, fmt.Errorf("engine.exec: %w", closePipes(err, pr, pw, errR, errW))
		}
	}

	extraFiles := []*os.File{pw}
	if controlR != nil {
		extraFiles = append(extraFiles, controlR)
	}

	cmd := exec.CommandContext(ctx, "bash", "-c", scriptText)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.ExtraFiles = extraFiles
	cmd.Stderr = errW

	overrides := make(map[string]string, len(vars)+2)

	for k, v := range vars {
		overrides[k] = v
	}

	overrides["REQ_BIN"] = reqBin
	overrides["REQ_ENTRYPOINT"] = entrypoint
	overrides["TMPDIR"] = runTmpDir

	cmd.Env = mergeEnv(os.Environ(), overrides)

	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("engine.exec: %w", closePipes(err, pr, pw, errR, errW, controlR, controlW))
	}

	if controlR != nil {
		if closeErr := controlR.Close(); closeErr != nil {
			return Result{}, fmt.Errorf("engine.exec: %w", abortStarted(cmd, closeErr, pr, errR, errW, controlW))
		}
	}

	if closeErr := pw.Close(); closeErr != nil {
		return Result{}, fmt.Errorf("engine.exec: %w", abortStarted(cmd, closeErr, pr, errR, errW, controlW))
	}

	if closeErr := errW.Close(); closeErr != nil {
		return Result{}, fmt.Errorf("engine.exec: %w", abortStarted(cmd, closeErr, pr, errR, nil, controlW))
	}

	stderrBuf := &limitedBuffer{limit: maxStderrBytes}

	stderrDone := make(chan error, 1)

	go func() {
		_, copyErr := io.Copy(stderrBuf, errR)
		stderrDone <- copyErr
	}()

	linesCh := make(chan []byte, eventChanCap)

	go readEventLines(pr, linesCh)

	procCh := make(chan error, 1)

	go func() {
		procCh <- cmd.Wait()
	}()

	run := &runState{
		runner:  r,
		sc:      sc,
		sink:    &sink{logFile: logFile, now: r.opts.Now, onEvent: onEvent},
		pending: make(map[string]string),
	}

	var (
		procDone      bool
		readerDone    bool
		prClosed      bool
		procErr       error
		cancelKillErr error
	)

	closePR := func() {
		if prClosed {
			return
		}

		prClosed = true

		if closeErr := pr.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) && run.sink.logErr == nil {
			run.sink.logErr = closeErr
		}
	}

	ctxDone := ctx.Done()

	var proceedCh <-chan struct{}
	if controlW != nil {
		proceedCh = runOpts.StepProceed
	}

	var drainTimer <-chan time.Time

	for !procDone || !readerDone {
		select {
		case <-proceedCh:
			if _, werr := controlW.WriteString("\n"); werr != nil && run.sink.logErr == nil {
				run.sink.logErr = werr
			}
		case data, ok := <-linesCh:
			if !ok {
				readerDone = true
				linesCh = nil

				continue
			}

			if procDone && !readerDone {
				drainTimer = time.After(drainTimeout)
			}

			ev, parseErr := parseEvent(data, r.opts.Now())
			if parseErr != nil {
				if run.sink.logErr == nil {
					run.sink.logErr = parseErr
				}

				continue
			}

			run.handle(ev)
		case procErr = <-procCh:
			procDone = true
			drainTimer = time.After(drainTimeout)
		case <-ctxDone:
			if !run.canceled {
				run.canceled = true

				if !procDone {
					if kerr := killGroup(cmd.Process.Pid); kerr != nil {
						cancelKillErr = kerr
					}
				}
			}

			ctxDone = nil
		case <-drainTimer:
			drainTimer = nil

			if !readerDone {
				closePR()
			}
		}
	}

	closePR()

	if controlW != nil {
		if closeErr := controlW.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) && run.sink.logErr == nil {
			run.sink.logErr = closeErr
		}
	}

	if closeErr := errR.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) && run.sink.logErr == nil {
		run.sink.logErr = closeErr
	}

	stderrCopyErr := <-stderrDone
	if stderrCopyErr != nil && !errors.Is(stderrCopyErr, os.ErrClosed) && !errors.Is(stderrCopyErr, io.ErrClosedPipe) {
		if run.sink.logErr == nil {
			run.sink.logErr = stderrCopyErr
		}
	}

	if run.canceled && !run.runDoneSeen {
		run.sink.emit(newEvent(r.opts.Now(), map[string]any{
			"type":   "run_done",
			"status": StatusCanceled,
			"error":  canceledMessage,
		}))
		run.runDoneSeen = true
		run.runStatus = StatusCanceled
		run.runErr = canceledMessage
	}

	if !run.runDoneSeen {
		errText := processErrorText(procErr, stderrBuf.String(), cancelKillErr)
		run.sink.emit(newEvent(r.opts.Now(), map[string]any{
			"type":   "run_done",
			"status": StatusFailed,
			"error":  errText,
		}))
		run.runStatus = StatusFailed
		run.runErr = errText
	}

	if run.runStatus == StatusFailed && run.runErr == "" {
		run.runErr = processErrorText(procErr, stderrBuf.String(), cancelKillErr)
	}

	status := run.runStatus
	if status != StatusSuccess && status != StatusCanceled {
		status = StatusFailed
	}

	res := Result{
		Status:          status,
		Error:           run.runErr,
		VarsSaveSkipped: run.varsSaveSkipped,
	}

	if run.sink.logErr != nil {
		return res, fmt.Errorf("engine.exec: %w", run.sink.logErr)
	}

	return res, nil
}

func closePipes(cause error, files ...*os.File) error {
	err := cause

	for _, f := range files {
		if f == nil {
			continue
		}

		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}

	return err
}

func abortStarted(cmd *exec.Cmd, cause error, files ...*os.File) error {
	err := cause

	if kerr := killGroup(cmd.Process.Pid); kerr != nil {
		err = errors.Join(err, kerr)
	}

	if waitErr := cmd.Wait(); waitErr != nil {
		err = errors.Join(err, waitErr)
	}

	return closePipes(err, files...)
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	original := len(p)

	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true

		return original, nil
	}

	if len(p) > remaining {
		p = p[:remaining]
		b.truncated = true
	}

	if _, err := b.buf.Write(p); err != nil {
		return 0, fmt.Errorf("engine.limitedBuffer: %w", err)
	}

	return original, nil
}

func (b *limitedBuffer) String() string {
	if b.truncated {
		return b.buf.String() + " [truncated]"
	}

	return b.buf.String()
}

type runState struct {
	runner *Runner
	sc     *scenario.Scenario
	sink   *sink

	pending         map[string]string
	varsSaveSkipped bool

	canceled    bool
	runDoneSeen bool
	runStatus   string
	runErr      string
}

func (st *runState) handle(ev Event) {
	redactSensitive(ev)
	structureEvent(ev)

	switch ev.Type() {
	case "step_started":
		st.pending = make(map[string]string)
	case "var_set":
		st.trackVarSet(ev)
	case "step_done":
		status := ev.Status()
		if status == "done" || status == "stopped" {
			st.persistPending()
		}

		st.pending = make(map[string]string)
	case "run_done":
		st.runDoneSeen = true
		st.runStatus = ev.Status()
		st.runErr = ev.ErrorText()
	}

	st.sink.emit(ev)
}

func redactSensitive(ev Event) {
	switch ev.Type() {
	case "request":
		if cmd, ok := ev["command"].(string); ok {
			ev["command"] = redactCommand(cmd)
		}
	case "response":
		for _, field := range []string{"stderr", "headers"} {
			if text, ok := ev[field].(string); ok {
				ev[field] = redactCommand(text)
			}
		}
	}
}

func redactCommand(cmd string) string {
	cmd = sensitiveHeaderRe.ReplaceAllString(cmd, "${1}${2}***")

	return curlUserRe.ReplaceAllString(cmd, "${1}${2}***")
}

func (st *runState) trackVarSet(ev Event) {
	top, ok := ev["top"].(bool)
	if !ok || !top {
		return
	}

	name, _ := ev["name"].(string)
	if name == "" {
		return
	}

	value, _ := ev["value"].(string)
	st.pending[name] = value
}

func (st *runState) persistPending() {
	if len(st.pending) == 0 {
		return
	}

	changed := make(map[string]string, len(st.pending))
	for name, value := range st.pending {
		if v, ok := st.sc.Var(name); ok && v.Kind == scenario.VarLiteral && v.Literal == value {
			continue
		}

		changed[name] = value
	}

	if len(changed) == 0 {
		return
	}

	if err := scenario.SaveVars(st.sc, changed); err != nil {
		st.varsSaveSkipped = true

		savedNames := make([]string, 0, len(changed))
		for name := range changed {
			savedNames = append(savedNames, name)
		}

		sort.Strings(savedNames)

		fields := map[string]any{
			"type": "vars_save_skipped",
			"vars": savedNames,
		}
		if errors.Is(err, scenario.ErrVarsModified) {
			fields["reason"] = "modified"
		} else {
			fields["error"] = err.Error()
		}

		st.sink.emit(newEvent(st.runner.opts.Now(), fields))

		return
	}

	savedNames := make([]string, 0, len(changed))
	for name := range changed {
		savedNames = append(savedNames, name)
	}

	sort.Strings(savedNames)

	st.sink.emit(newEvent(st.runner.opts.Now(), map[string]any{
		"type": "persisted",
		"vars": savedNames,
	}))
}

func readEventLines(pr *os.File, out chan<- []byte) {
	defer close(out)

	reader := bufio.NewReaderSize(pr, readBufferSize)

	for {
		line, err := reader.ReadBytes('\n')

		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			cp := make([]byte, len(trimmed))
			copy(cp, trimmed)

			out <- cp
		}

		if err != nil {
			return
		}
	}
}

func killGroup(pid int) error {
	if pid <= 0 {
		return nil
	}

	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		if fallback := syscall.Kill(pid, syscall.SIGKILL); fallback != nil && !errors.Is(fallback, syscall.ESRCH) {
			return errors.Join(err, fallback)
		}
	}

	return nil
}

func processErrorText(procErr error, stderrText string, killErr error) string {
	trimmed := strings.TrimSpace(stderrText)

	parts := make([]string, 0, 3)
	if procErr != nil {
		parts = append(parts, procErr.Error())
	}

	if trimmed != "" {
		parts = append(parts, trimmed)
	}

	if killErr != nil {
		parts = append(parts, killErr.Error())
	}

	if len(parts) == 0 {
		return "process exited without run_done"
	}

	return strings.Join(parts, ": ")
}
