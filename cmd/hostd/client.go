package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/authclient"
)

// dispatch picks hostd's mode: `-client` runs the player-side client, anything
// else the server host. It keeps run, the server path, unaware of client mode.
func dispatch(ctx context.Context, log *slog.Logger, args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "-client" {
		return runClient(ctx, args[1:], stdout)
	}
	return run(ctx, log, args, stdout)
}

// runClient handles `hostd -client <command>`. Only "login" exists so far.
func runClient(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "login" {
		return clientLogin(ctx, args[1:], stdout)
	}
	return errors.New("usage: hostd -client login -appd URL -oidc-issuer URL -oidc-client-id ID [-token-file PATH]")
}

// clientLogin signs the user in with the OIDC device flow, stores the token
// and asks appd who it is to prove appd accepts it.
func clientLogin(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hostd -client login", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var cfg authclient.Config
	var tokenFile string
	fs.StringVar(&cfg.AppdURL, "appd", "", "appd's base URL (https)")
	fs.StringVar(&cfg.Issuer, "oidc-issuer", "", "OIDC provider issuer URL (https)")
	fs.StringVar(&cfg.ClientID, "oidc-client-id", "", "OIDC client ID with the device_code grant enabled")
	fs.StringVar(&tokenFile, "token-file", "", "where to store the token (default: your user config directory)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if tokenFile == "" {
		var err error
		if tokenFile, err = authclient.DefaultTokenPath(); err != nil {
			return fmt.Errorf("no user config directory; pass -token-file: %w", err)
		}
	}

	tok, err := authclient.Login(ctx, cfg, stdout)
	if err != nil {
		return err
	}
	if err = authclient.SaveToken(tokenFile, tok.AccessToken); err != nil {
		return fmt.Errorf("store token: %w", err)
	}
	who, err := authclient.Me(ctx, cfg, tok.AccessToken)
	if err != nil {
		return fmt.Errorf("token stored in %s, but %w", tokenFile, err)
	}
	_, err = fmt.Fprintf(stdout, "Signed in as %s. Token stored in %s.\n", who.Name, tokenFile)
	return err
}
