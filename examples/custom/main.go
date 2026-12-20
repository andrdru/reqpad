package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"

	"github.com/andrdru/reqpad/app"
	"github.com/andrdru/reqpad/functions"
)

func main() {
	opts := app.DefaultOptions()
	flag.StringVar(&opts.Listen, "listen", opts.Listen, "listen address of the web server")
	flag.Parse()

	opts.Args = flag.Args()

	if err := run(opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(opts app.Options) error {
	a := app.New(opts)
	if err := a.Funcs(functions.Map{"HMAC_SHA256": hmacSHA256}); err != nil {
		return err
	}

	return a.Run()
}

func hmacSHA256(key, msg string) (string, error) {
	mac := hmac.New(sha256.New, []byte(key))
	if _, err := mac.Write([]byte(msg)); err != nil {
		return "", err
	}

	return hex.EncodeToString(mac.Sum(nil)), nil
}
