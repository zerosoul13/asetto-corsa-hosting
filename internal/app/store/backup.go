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
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("backup %q: destination already exists", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup %q: %w", dest, err)
	}
	tmp := dest + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup %q: remove stale temporary file: %w", dest, err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = s.db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return fmt.Errorf("backup %q: %w", dest, err)
	}
	if err = os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("backup %q: %w", dest, err)
	}
	return nil
}
