package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/andrdru/reqpad/app"
	"github.com/andrdru/reqpad/functions"
)

func main() {
	opts := app.DefaultOptions()
	flag.StringVar(&opts.Listen, "listen", opts.Listen, "listen address of the web server")
	flag.StringVar(&opts.ScenariosDir, "scenarios", opts.ScenariosDir, "scenarios directory")
	flag.StringVar(&opts.LogsDir, "logs", opts.LogsDir, "run logs directory")
	flag.BoolVar(&opts.OpenBrowser, "open", false, "open the web UI in the browser")
	flag.Parse()

	opts.Args = flag.Args()

	if err := run(opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(opts app.Options) error {
	a := app.New(opts)
	if err := a.Funcs(functions.Map{
		"SLUGIFY": slugify,
		"UPPER":   strings.ToUpper,
	}); err != nil {
		return err
	}

	return a.Run()
}

func slugify(value string) string {
	var b strings.Builder

	prevDash := false

	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)

			prevDash = false
		case !prevDash && b.Len() > 0:
			b.WriteByte('-')

			prevDash = true
		}
	}

	return strings.TrimRight(b.String(), "-")
}
