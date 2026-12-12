package store

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// Backup writes a consistent copy of the database to dest while the store
// keeps serving. It uses VACUUM INTO, which reads a single snapshot and works
// with WAL. The copy is written to dest+".tmp" and renamed into place, so dest
// never holds a partial file; an existing dest is never overwritten.
func (s *Store) Backup(ctx context.Context, dest string) (err error) {
	_, statErr := os.Lstat(dest)
	switch {
	case statErr == nil:
		return fmt.Errorf("backup %q: destination already exists", dest)
	case !errors.Is(statErr, os.ErrNotExist):
		return fmt.Errorf("backup %q: %w", dest, statErr)
	}
	tmp := dest + ".tmp"
	if rmErr := os.Remove(tmp); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return fmt.Errorf("backup %q: remove stale temporary file: %w", dest, rmErr)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = s.db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return fmt.Errorf("backup %q: %w", dest, err)
	}
	// SQLite creates the file under the process umask; a backup holds the
	// same data as the live database, so only its owner may read it.
	if err = os.Chmod(tmp, 0o600); err != nil {
		return fmt.Errorf("backup %q: %w", dest, err)
	}
	if err = os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("backup %q: %w", dest, err)
	}
	return nil
}
