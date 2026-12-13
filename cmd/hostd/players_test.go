package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

type snapshotOnly struct{ state lifecycle.State }

func (s snapshotOnly) Status() lifecycle.Snapshot { return lifecycle.Snapshot{State: s.state} }

func TestPlayersPollerUsesTheConfiguredHTTPPortOnlyWhileRunning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	if _, err := strconv.Atoi(port); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "server_cfg.ini")
	if err := os.WriteFile(cfg, []byte("[SERVER]\nHTTP_PORT="+port+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	running := newPlayersPoller(cfg, snapshotOnly{lifecycle.Running})
	if url, ok := running.URL(); !ok || url != "http://127.0.0.1:"+port+"/INFO" {
		t.Fatalf("URL = %q, %v", url, ok)
	}
	if _, ok := newPlayersPoller(cfg, snapshotOnly{lifecycle.Stopped}).URL(); ok {
		t.Fatal("a stopped server is polled")
	}
	if _, ok := newPlayersPoller(filepath.Join(t.TempDir(), "missing.ini"), snapshotOnly{lifecycle.Running}).URL(); ok {
		t.Fatal("an unreadable config is polled")
	}
	if newPlayersPoller("", snapshotOnly{lifecycle.Running}) != nil || playersSource(nil) != nil {
		t.Fatal("no server config should mean no counts")
	}
}
