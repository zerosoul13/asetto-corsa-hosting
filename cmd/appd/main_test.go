package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestLogger(w io.Writer) (*slog.Logger, *slog.LevelVar) {
	level := new(slog.LevelVar)
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})), level
}

func TestParseConfigValidation(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "appd.db")
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"missing db", nil, "-db is required"},
		{"empty db", []string{"-db", ""}, "-db is required"},
		{"bad log level", []string{"-db", db, "-log-level", "loud"}, "-log-level"},
		{"missing parent dir", []string{"-db", filepath.Join(dir, "nope", "appd.db")}, "parent directory"},
		{"parent is a file", []string{"-db", filepath.Join(db, "appd.db")}, "parent directory"},
		{"bad listen", []string{"-db", db, "-listen", "not-an-address"}, "-listen"},
		{"stray argument", []string{"-db", db, "extra"}, "unexpected argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseConfig(tt.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseConfigDefaultsAndLevels(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	c, err := parseConfig([]string{"-db", db}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.listen != "127.0.0.1:8090" || c.db != db || c.level != slog.LevelInfo {
		t.Fatalf("defaults = %+v", c)
	}
	for in, want := range map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError,
	} {
		c, err := parseConfig([]string{"-db", db, "-log-level", in}, io.Discard)
		if err != nil || c.level != want {
			t.Errorf("-log-level %s: level = %v, err = %v", in, c.level, err)
		}
	}
}

func TestParseConfigHelp(t *testing.T) {
	_, err := parseConfig([]string{"-h"}, io.Discard)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("error = %v, want flag.ErrHelp", err)
	}
}

func TestRunRejectsInvalidFlags(t *testing.T) {
	log, level := newTestLogger(io.Discard)
	if err := run(context.Background(), log, level, []string{"-log-level", "loud"}, io.Discard); err == nil {
		t.Fatal("expected an error")
	}
}

func TestRunPrintsVersionWithoutRequiredDatabase(t *testing.T) {
	log, level := newTestLogger(io.Discard)
	var out strings.Builder
	if err := run(context.Background(), log, level, []string{"-version"}, &out); err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}
	if got, want := out.String(), "dev\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func openMigrated(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "appd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func getHealth(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))
	return rec
}

func TestHealthzReportsOKWhenDatabaseAnswers(t *testing.T) {
	rec := getHealth(t, newHandler(openMigrated(t), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	assertStatusBody(t, rec, "ok")
}

func TestHealthzReportsUnavailableWhenDatabaseIsClosed(t *testing.T) {
	s := openMigrated(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	rec := getHealth(t, newHandler(s, nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	assertStatusBody(t, rec, "unavailable")
}

func assertStatusBody(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if len(body) != 1 || body["status"] != want {
		t.Fatalf("body = %v, want status %q", body, want)
	}
}

func TestHealthzRejectsOtherMethods(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler(openMigrated(t), nil).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func httpGet(ctx context.Context, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, nil
}

// listenAddr waits for run to log where it listens.
func listenAddr(t *testing.T, logs *syncBuffer) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		sc := bufio.NewScanner(strings.NewReader(logs.String()))
		for sc.Scan() {
			var rec struct {
				Msg  string `json:"msg"`
				Addr string `json:"addr"`
			}
			if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Msg == "appd listening" {
				return rec.Addr
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("appd never logged its address; logs:\n%s", logs.String())
	return ""
}

func TestRunServesHealthzAndStopsCleanlyWhenContextIsCancelled(t *testing.T) {
	logs := &syncBuffer{}
	log, level := newTestLogger(logs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db := filepath.Join(t.TempDir(), "appd.db")
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, log, level, []string{"-listen", "127.0.0.1:0", "-db", db, "-log-level", "debug"}, io.Discard)
	}()

	addr := listenAddr(t, logs)
	status, err := httpGet(ctx, "http://"+addr+"/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if level.Level() != slog.LevelDebug {
		t.Errorf("log level = %v, want debug from -log-level", level.Level())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after its context was cancelled")
	}
	if _, err := httpGet(context.Background(), "http://"+addr+"/healthz"); err == nil {
		t.Error("server still accepting connections after run returned")
	}
}

func TestRunMigratesTheDatabaseOnStart(t *testing.T) {
	logs := &syncBuffer{}
	log, level := newTestLogger(logs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db := filepath.Join(t.TempDir(), "appd.db")
	done := make(chan error, 1)
	go func() { done <- run(ctx, log, level, []string{"-listen", "127.0.0.1:0", "-db", db}, io.Discard) }()
	listenAddr(t, logs)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("re-migrate: %v", err)
	}
}

func TestRunFailsWhenListenAddressIsTaken(t *testing.T) {
	logs := &syncBuffer{}
	log, level := newTestLogger(logs)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() {
		first <- run(ctx, log, level, []string{"-listen", "127.0.0.1:0", "-db", filepath.Join(t.TempDir(), "a.db")}, io.Discard)
	}()
	addr := listenAddr(t, logs)

	log2, level2 := newTestLogger(io.Discard)
	err := run(context.Background(), log2, level2, []string{"-listen", addr, "-db", filepath.Join(t.TempDir(), "b.db")}, io.Discard)
	if err == nil {
		t.Fatal("expected an error for a taken address")
	}
	cancel()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}
