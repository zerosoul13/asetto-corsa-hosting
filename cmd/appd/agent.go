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
	a, err := parseAgentArgs(args)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(a.db); statErr != nil && a.cmd == "revoke" {
		return fmt.Errorf("-db: %w", statErr)
	}
	st, err := store.Open(ctx, a.db)
	if err != nil {
		return err
	}
	if err = st.Migrate(ctx); err == nil {
		err = agentAction(ctx, log, st, now, a.cmd, a.name, a.id, stdout)
	}
	return errors.Join(err, st.Close())
}

// agentArgs is a parsed "appd agent" command line.
type agentArgs struct{ cmd, db, name, id string }

func parseAgentArgs(args []string) (agentArgs, error) {
	if len(args) == 0 {
		return agentArgs{}, errors.New("agent: want a subcommand: mint or revoke")
	}
	a := agentArgs{cmd: args[0]}
	fs := flag.NewFlagSet("appd agent "+a.cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&a.db, "db", "", "path of the SQLite database file (required)")
	var need string // the subcommand's own required flag
	switch a.cmd {
	case "mint":
		need = "name"
		fs.StringVar(&a.name, need, "", "a label for the VM, e.g. its hostname (required)")
	case "revoke":
		need = "id"
		fs.StringVar(&a.id, need, "", "the id before the dot in the credential, printed to stderr by mint (required)")
	default:
		return agentArgs{}, fmt.Errorf("agent: unknown subcommand %q (want mint or revoke)", a.cmd)
	}
	if err := parseFlags(fs, args[1:]); err != nil {
		return agentArgs{}, err
	}
	return a, requireFlags(fs, "db", need)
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
