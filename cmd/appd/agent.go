package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// runAgent manages per-VM credentials: "mint" and "revoke". They work on the
// database directly, so appd need not be running; a running appd drops a
// revoked VM's connection within its revalidation interval.
func runAgent(ctx context.Context, log *slog.Logger, now func() time.Time, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("agent: want a subcommand: mint or revoke")
	}
	cmd, rest := args[0], args[1:] //nolint:gosec // G602 false positive: len(args) > 0 is checked above
	fs := flag.NewFlagSet("appd agent "+cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var db, name, id string
	fs.StringVar(&db, "db", "", "path of the SQLite database file (required)")
	switch cmd {
	case "mint":
		fs.StringVar(&name, "name", "", "a label for the VM, e.g. its hostname (required)")
	case "revoke":
		fs.StringVar(&id, "id", "", "the id before the dot in the credential, printed to stderr by mint (required)")
	default:
		return fmt.Errorf("agent: unknown subcommand %q (want mint or revoke)", cmd)
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case db == "":
		return errors.New("-db is required")
	case cmd == "mint" && name == "":
		return errors.New("-name is required")
	case cmd == "revoke" && id == "":
		return errors.New("-id is required")
	}
	if _, err := os.Stat(db); err != nil && cmd == "revoke" {
		return fmt.Errorf("-db: %w", err)
	}
	st, err := store.Open(ctx, db)
	if err != nil {
		return err
	}
	if err = st.Migrate(ctx); err == nil {
		err = agentAction(ctx, log, st, now, cmd, name, id, stdout)
	}
	return errors.Join(err, st.Close())
}

func agentAction(ctx context.Context, log *slog.Logger, st *store.Store, now func() time.Time, cmd, name, id string, stdout io.Writer) error {
	if cmd == "revoke" {
		if err := st.RevokeAgent(ctx, id, now()); err != nil {
			return fmt.Errorf("revoke %q: %w", id, err)
		}
		log.Info("agent credential revoked", "agent", id)
		return nil
	}
	id, credential, err := agents.Mint(ctx, st, name, now())
	if err != nil {
		return err
	}
	log.Info("agent credential minted; it is shown once and cannot be recovered", "agent", id, "name", name)
	_, err = fmt.Fprintln(stdout, credential)
	return err
}
