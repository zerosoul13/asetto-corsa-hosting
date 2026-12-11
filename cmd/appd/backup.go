package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const (
	backupPrefix      = "appd-"
	backupSuffix      = ".db"
	backupTimeLayout  = "20060102T150405Z"
	defaultKeepCopies = 14
)

type backupConfig struct {
	db   string
	dir  string
	keep int
}

func parseBackupConfig(args []string, usage io.Writer) (backupConfig, error) {
	var c backupConfig
	fs := flag.NewFlagSet("appd backup", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.StringVar(&c.db, "db", "", "path of the SQLite database file to back up (required)")
	fs.StringVar(&c.dir, "dir", "", "existing directory to write backups to (required)")
	fs.IntVar(&c.keep, "keep", defaultKeepCopies, "number of newest backups to keep")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return c, c.validate()
}

func (c *backupConfig) validate() error {
	if c.db == "" {
		return errors.New("-db is required")
	}
	if c.dir == "" {
		return errors.New("-dir is required")
	}
	if info, err := os.Stat(c.dir); err != nil || !info.IsDir() {
		return fmt.Errorf("-dir %q must be an existing directory", c.dir)
	}
	if c.keep < 1 {
		return fmt.Errorf("-keep must be at least 1, got %d", c.keep)
	}
	return nil
}

// runBackup writes a timestamped online copy of the database into the backup
// directory, makes it durable, then prunes old copies.
func runBackup(ctx context.Context, log *slog.Logger, now func() time.Time, args []string) error {
	cfg, err := parseBackupConfig(args, os.Stderr)
	if err != nil {
		return err
	}
	// store.Open would create a missing database; a backup of nothing is a mistake.
	if _, statErr := os.Stat(cfg.db); statErr != nil {
		return fmt.Errorf("-db: %w", statErr)
	}
	db, err := store.Open(ctx, cfg.db)
	if err != nil {
		return err
	}
	dest := filepath.Join(cfg.dir, backupPrefix+now().UTC().Format(backupTimeLayout)+backupSuffix)
	err = db.Backup(ctx, dest)
	if cerr := db.Close(); cerr != nil {
		log.Warn("close database", "error", cerr)
	}
	if err != nil {
		return err
	}
	if err := syncPath(dest); err != nil {
		return err
	}
	if err := syncPath(cfg.dir); err != nil {
		return err
	}
	log.Info("backup written", "path", dest)
	return pruneBackups(log, cfg.dir, cfg.keep)
}

// syncPath fsyncs a file or directory so the backup survives a crash.
func syncPath(path string) error {
	//nolint:gosec // The path is an explicit CLI argument.
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	return errors.Join(err, f.Close())
}

// pruneBackups removes all but the keep newest appd-*.db files in dir. The
// timestamp in the name sorts chronologically. Other files are never touched.
func pruneBackups(log *slog.Logger, dir string, keep int) error {
	matches, err := filepath.Glob(filepath.Join(dir, backupPrefix+"*"+backupSuffix))
	if err != nil {
		return err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	if len(matches) <= keep {
		return nil
	}
	for _, old := range matches[keep:] {
		if err := os.Remove(old); err != nil {
			return fmt.Errorf("prune %q: %w", old, err)
		}
		log.Info("backup pruned", "path", old)
	}
	return nil
}

type restoreConfig struct {
	backup string
	db     string
}

func parseRestoreConfig(args []string, usage io.Writer) (restoreConfig, error) {
	var c restoreConfig
	fs := flag.NewFlagSet("appd restore", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.StringVar(&c.backup, "backup", "", "backup file to restore (required)")
	fs.StringVar(&c.db, "db", "", "path to restore the database to; must not exist (required)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	switch {
	case c.backup == "":
		return c, errors.New("-backup is required")
	case c.db == "":
		return c, errors.New("-db is required")
	}
	if info, err := os.Stat(filepath.Dir(c.db)); err != nil || !info.IsDir() {
		return c, fmt.Errorf("-db %q: parent directory must exist", c.db)
	}
	return c, nil
}

// runRestore puts a backup in place as the database. It never replaces an
// existing file: the copy is verified under a temporary name, then hard-linked
// to the target, which fails if the target exists.
func runRestore(ctx context.Context, log *slog.Logger, args []string) (err error) {
	cfg, err := parseRestoreConfig(args, os.Stderr)
	if err != nil {
		return err
	}
	if _, statErr := os.Lstat(cfg.db); statErr == nil {
		return fmt.Errorf("-db %q already exists: stop appd and move the old file away before restoring", cfg.db)
	}
	tmp := cfg.db + ".restoring"
	defer func() {
		for _, p := range []string{tmp, tmp + "-wal", tmp + "-shm"} {
			_ = os.Remove(p)
		}
	}()
	if err = copyFile(cfg.backup, tmp); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err = verifyDB(ctx, tmp); err != nil {
		return fmt.Errorf("restore: %q is not a valid appd database: %w", cfg.backup, err)
	}
	if err = os.Link(tmp, cfg.db); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	log.Info("database restored", "backup", cfg.backup, "db", cfg.db)
	return syncPath(filepath.Dir(cfg.db))
}

// verifyDB opens the database and runs migrations, which fails on anything that
// is not an appd SQLite file.
func verifyDB(ctx context.Context, path string) error {
	s, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	err = s.Migrate(ctx)
	return errors.Join(err, s.Close())
}

func copyFile(src, dst string) (err error) {
	//nolint:gosec // The path is an explicit CLI argument.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	//nolint:gosec // The path derives from an explicit CLI argument.
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err = io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}
