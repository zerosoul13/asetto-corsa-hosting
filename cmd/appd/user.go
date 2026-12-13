package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// runUser manages local accounts: "add", "reset-password" and "list". It edits
// the database directly, so appd need not be running. Passwords are never
// arguments: one is generated and printed once, or read from stdin.
func runUser(ctx context.Context, log *slog.Logger, now func() time.Time, args []string, stdout io.Writer, stdin io.Reader) error {
	u, err := parseUserArgs(args)
	if err != nil {
		return err
	}
	// Like appd admin: a change to a database that does not exist is a mistake,
	// not a file to create.
	if _, statErr := os.Stat(u.db); statErr != nil {
		return fmt.Errorf("-db: %w", statErr)
	}
	st, err := store.Open(ctx, u.db)
	if err != nil {
		return err
	}
	if err = st.Migrate(ctx); err == nil {
		err = userAction(ctx, log, st, now, u, stdout, stdin)
	}
	return errors.Join(err, st.Close())
}

// userArgs is a parsed "appd user" command line.
type userArgs struct {
	cmd, db, username string
	passwordStdin     bool
}

func parseUserArgs(args []string) (userArgs, error) {
	if len(args) == 0 {
		return userArgs{}, errors.New("user: want a subcommand: add, reset-password or list")
	}
	u := userArgs{cmd: args[0]}
	fs := flag.NewFlagSet("appd user "+u.cmd, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&u.db, "db", "", "path of the SQLite database file (required)")
	switch u.cmd {
	case "add", "reset-password":
		fs.StringVar(&u.username, "username", "", "the account's username (required)")
		fs.BoolVar(&u.passwordStdin, "password-stdin", false, "read the password from stdin instead of generating one")
		if err := parseFlags(fs, args[1:]); err != nil {
			return userArgs{}, err
		}
		return u, requireFlags(fs, "db", "username")
	case "list":
		if err := parseFlags(fs, args[1:]); err != nil {
			return userArgs{}, err
		}
		return u, requireFlags(fs, "db")
	}
	return userArgs{}, fmt.Errorf("user: unknown subcommand %q (want add, reset-password or list)", u.cmd)
}

func userAction(ctx context.Context, log *slog.Logger, st *store.Store, now func() time.Time, u userArgs, stdout io.Writer, stdin io.Reader) error {
	switch u.cmd {
	case "add":
		return addLocalUser(ctx, log, st, now, u, stdout, stdin)
	case "reset-password":
		return resetLocalPassword(ctx, log, st, now, u, stdout, stdin)
	}
	return listLocalUsers(ctx, st, stdout)
}

// addLocalUser creates a username with a password: the one on stdin, or a
// generated one printed exactly once.
func addLocalUser(ctx context.Context, log *slog.Logger, st *store.Store, now func() time.Time, u userArgs, stdout io.Writer, stdin io.Reader) error {
	name, err := auth.NormalizeUsername(u.username)
	if err != nil {
		return err
	}
	password, generated, err := userPassword(u, stdin)
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	user, err := st.CreateLocalUser(ctx, name, hash, now())
	if errors.Is(err, store.ErrConflict) {
		return fmt.Errorf("-username %q is already taken", name)
	}
	if err != nil {
		return err
	}
	log.Info("local account created", "user", user.ID, "username", name)
	return reportPassword(stdout, name, password, generated)
}

// resetLocalPassword replaces an existing account's password.
func resetLocalPassword(ctx context.Context, log *slog.Logger, st *store.Store, now func() time.Time, u userArgs, stdout io.Writer, stdin io.Reader) error {
	name, err := auth.NormalizeUsername(u.username)
	if err != nil {
		return err
	}
	user, _, err := st.LocalCredential(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("-username %q: no such local account", name)
	}
	if err != nil {
		return err
	}
	password, generated, err := userPassword(u, stdin)
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if err = st.SetLocalPassword(ctx, user.ID, hash, now()); err != nil {
		return err
	}
	log.Info("local password reset", "user", user.ID, "username", name)
	return reportPassword(stdout, name, password, generated)
}

// userPassword returns the password to store: generated, or read from stdin.
// generated tells the caller whether it must be printed, because a password
// the operator typed is already theirs.
func userPassword(u userArgs, stdin io.Reader) (string, bool, error) {
	if !u.passwordStdin {
		password, err := auth.GeneratePassword()
		return password, true, err
	}
	password, err := readPasswordLine(stdin)
	if err != nil {
		return "", false, err
	}
	return password, false, auth.ValidatePassword(password)
}

// readPasswordLine reads one line from stdin and drops the line ending. A
// trailing newline is an artifact of how the password was piped in, not part of
// it, and a typo would otherwise fail every later sign-in.
func readPasswordLine(stdin io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(stdin, maxSecretFileSize)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password from stdin: %w", err)
	}
	password := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if password == "" {
		return "", errors.New("-password-stdin: stdin held no password")
	}
	return password, nil
}

// reportPassword prints a generated password exactly once. appd stores only its
// argon2id hash, so nobody can recover it later.
func reportPassword(stdout io.Writer, username, password string, generated bool) error {
	if !generated {
		_, err := fmt.Fprintf(stdout, "Password updated for %s.\n", username)
		return err
	}
	_, err := fmt.Fprintf(stdout, "Password for %s (shown once, cannot be recovered): %s\n", username, password)
	return err
}

// listLocalUsers prints one local account per line: id, username and when the
// password last changed.
func listLocalUsers(ctx context.Context, st *store.Store, stdout io.Writer) error {
	users, err := st.ListLocalUsers(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "ID\tUSERNAME\tPASSWORD UPDATED"); err != nil {
		return err
	}
	for _, u := range users {
		if _, err := fmt.Fprintf(tw, "%d\t%s\t%s\n",
			u.UserID, u.Username, u.UpdatedAt.UTC().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return tw.Flush()
}
