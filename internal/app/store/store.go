// Package store is appd's SQLite persistence layer: opening the database and
// applying versioned migrations.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver
)

// Store is a handle on appd's SQLite database.
type Store struct {
	db *sql.DB
}

// Open opens the SQLite database at path, creating the file if needed. The
// parent directory must already exist. It does not apply migrations; call
// Migrate.
//
// Every connection uses WAL, foreign keys and a busy timeout. The pool is
// capped at one connection: SQLite allows a single writer at a time, so one
// connection serializes all access in-process and removes SQLITE_BUSY between
// our own goroutines. appd is a single instance with modest write volume, and
// a request never holds the connection across network I/O.
func Open(ctx context.Context, path string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	dsn := (&url.URL{Scheme: "file", Opaque: escapePath(path), RawQuery: q.Encode()}).String()

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	// sql.Open is lazy; force the connection so a bad path fails here.
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open database %q: %w", path, err)
	}
	return &Store{db: db}, nil
}

// escapePath percent-encodes the characters that would end the path part of a
// file: URI.
func escapePath(p string) string {
	u := url.URL{Path: p}
	return u.EscapedPath()
}

// Ping reports whether the database answers.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// Close releases the database.
func (s *Store) Close() error {
	return s.db.Close()
}
