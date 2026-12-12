package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// runAdmin manages platform administrators: "grant", "revoke" and "list". They
// work on the database directly, so appd need not be running. These commands
// replace editing the deprecated -platform-admins-file and restarting appd.
func runAdmin(ctx context.Context, log *slog.Logger, now func() time.Time, args []string, stdout io.Writer) error {
	a, err := parseAdminArgs(args)
	if err != nil {
		return err
	}
	// store.Open would create a missing database; an admin change to nothing is
	// a mistake, so the file must already exist.
	if _, statErr := os.Stat(a.db); statErr != nil {
		return fmt.Errorf("-db: %w", statErr)
	}
	st, err := store.Open(ctx, a.db)
	if err != nil {
		return err
	}
	if err = st.Migrate(ctx); err == nil {
		err = adminAction(ctx, log, st, now, a.cmd, a.userID, stdout)
	}
	return errors.Join(err, st.Close())
}

// adminArgs is a parsed "appd admin" command line. userID is zero for "list".
type adminArgs struct {
	cmd    string
	db     string
	userID int64
}

// adminUserHelp is each subcommand's -user help; list takes no -user.
var adminUserHelp = map[string]string{
	"grant":  "the user id to make a platform admin (required)",
	"revoke": "the user id to remove from the platform admins (required)",
	"list":   "",
}

func parseAdminArgs(args []string) (adminArgs, error) {
	if len(args) == 0 {
		return adminArgs{}, errors.New("admin: want a subcommand: grant, revoke or list")
	}
	a := adminArgs{cmd: args[0]}
	fs := flag.NewFlagSet("appd admin "+a.cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&a.db, "db", "", "path of the SQLite database file (required)")
	help, known := adminUserHelp[a.cmd]
	if !known {
		return adminArgs{}, fmt.Errorf("admin: unknown subcommand %q (want grant, revoke or list)", a.cmd)
	}
	var rawUser string
	if help != "" {
		fs.StringVar(&rawUser, "user", "", help)
	}
	if err := parseFlags(fs, args[1:]); err != nil {
		return adminArgs{}, err
	}
	if a.cmd == "list" {
		return a, requireFlags(fs, "db")
	}
	if err := requireFlags(fs, "db", "user"); err != nil {
		return a, err
	}
	id, err := parseUserID(rawUser)
	a.userID = id
	return a, err
}

// parseUserID reads a -user value, which must be a positive integer.
func parseUserID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("-user must be a positive integer, got %q", raw)
	}
	return id, nil
}

func adminAction(ctx context.Context, log *slog.Logger, st *store.Store, now func() time.Time, cmd string, userID int64, stdout io.Writer) error {
	switch cmd {
	case "grant":
		if err := st.GrantPlatformAdmin(ctx, userID, store.GrantedByCLI, now()); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("-user %d: no such user", userID)
			}
			return fmt.Errorf("grant %d: %w", userID, err)
		}
		log.Info("platform admin granted", "user", userID)
		return nil
	case "revoke":
		if err := st.RevokePlatformAdmin(ctx, userID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("-user %d is not a platform admin", userID)
			}
			return fmt.Errorf("revoke %d: %w", userID, err)
		}
		log.Info("platform admin revoked", "user", userID)
		return nil
	}
	return listAdmins(ctx, st, stdout)
}

// listAdmins prints one platform admin per line: id, name, granted_at and
// granted_by, aligned into columns.
func listAdmins(ctx context.Context, st *store.Store, stdout io.Writer) error {
	admins, err := st.ListPlatformAdmins(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "ID\tNAME\tGRANTED AT\tGRANTED BY"); err != nil {
		return err
	}
	for _, a := range admins {
		if _, err := fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n",
			a.UserID, a.Name, a.GrantedAt.UTC().Format(time.RFC3339), a.GrantedBy); err != nil {
			return err
		}
	}
	return tw.Flush()
}
