package app

import (
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/andrdru/reqpad/functions"
)

// Options configures an App instance.
type Options struct {
	Listen       string
	ScenariosDir string
	LogsDir      string
	ReqBin       string
	OpenBrowser  bool
	OpenURL      func(string) error
	Args         []string
	Stdin        io.Reader
	Stdout       io.Writer
	Now          func() time.Time
	Rand         io.Reader
	Getenv       func(string) (string, bool)
	LookPath     func(string) (string, error)
}

// DefaultOptions returns options with the default listen address and system sources.
func DefaultOptions() Options {
	return Options{
		Listen:       "127.0.0.1:8080",
		ScenariosDir: "scenarios",
		LogsDir:      "logs",
		Stdin:        os.Stdin,
		Stdout:       os.Stdout,
		Now:          time.Now,
		Getenv:       os.LookupEnv,
		LookPath:     exec.LookPath,
	}
}

func (o Options) withDefaults() Options {
	def := DefaultOptions()
	if o.Listen == "" {
		o.Listen = def.Listen
	}

	if o.ScenariosDir == "" {
		o.ScenariosDir = def.ScenariosDir
	}

	if o.LogsDir == "" {
		o.LogsDir = def.LogsDir
	}

	if o.Stdin == nil {
		o.Stdin = def.Stdin
	}

	if o.Stdout == nil {
		o.Stdout = def.Stdout
	}

	if o.Now == nil {
		o.Now = def.Now
	}

	if o.Getenv == nil {
		o.Getenv = def.Getenv
	}

	if o.LookPath == nil {
		o.LookPath = def.LookPath
	}

	return o
}

func (o Options) builtinOptions() functions.BuiltinOptions {
	return functions.BuiltinOptions{
		Now:    o.Now,
		Rand:   o.Rand,
		Getenv: o.Getenv,
	}
}
