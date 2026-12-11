package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, _, _ io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected subcommand: report or update")
	}
	return fmt.Errorf("unknown subcommand %q: expected report or update", args[0])
}
