package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	custom := functions.Map{"HMAC_SHA256": hmacSHA256}

	if len(opts.Args) > 0 && opts.Args[0] == "__fn-list" && os.Getenv("REQPAD_ENTRYPOINT_ONLY") == "1" {
		return printCustomFnList(custom)
	}

	a := app.New(opts)
	if err := a.Funcs(custom); err != nil {
		return err
	}

	return a.Run()
}

func printCustomFnList(custom functions.Map) error {
	reg := functions.NewRegistry()
	if err := reg.RegisterMap(custom); err != nil {
		return err
	}

	data, err := json.Marshal(reg.List())
	if err != nil {
		return err
	}

	fmt.Println(string(data))

	return nil
}

func hmacSHA256(key, msg string) (string, error) {
	mac := hmac.New(sha256.New, []byte(key))
	if _, err := mac.Write([]byte(msg)); err != nil {
		return "", err
	}

	return hex.EncodeToString(mac.Sum(nil)), nil
}
