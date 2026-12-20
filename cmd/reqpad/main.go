package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/andrdru/reqpad/app"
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
	return app.New(opts).Run()
}
