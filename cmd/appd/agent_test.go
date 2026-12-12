package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

func runAgentCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	log, _ := newTestLogger(io.Discard)
	var out bytes.Buffer
	err := runAgent(context.Background(), log, time.Now, args, &out)
	return out.String(), err
}

func TestAgentMintPrintsTheCredentialOnceAndRevokeRefusesIt(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	out, err := runAgentCmd(t, "mint", "-db", db, "-name", "vm-1")
	if err != nil {
		t.Fatal(err)
	}
	cred := strings.TrimSpace(out)
	id, _, ok := strings.Cut(cred, ".")
	if !ok || strings.Contains(cred, " ") {
		t.Fatalf("stdout must be the bare credential, got %q", out)
	}

	s, err := store.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	svc := agents.New(s, agents.Options{AllowInsecure: true})
	srv := httptest.NewServer(svc.Handler())
	defer srv.Close()
	connect := func() int {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+agent.Path, nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", agent.Protocol)
		req.Header.Set("Authorization", "Bearer "+cred)
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	if got := connect(); got != http.StatusSwitchingProtocols {
		t.Fatalf("minted credential: status %d", got)
	}
	if _, err = runAgentCmd(t, "revoke", "-db", db, "-id", id); err != nil {
		t.Fatal(err)
	}
	if got := connect(); got != http.StatusUnauthorized {
		t.Fatalf("revoked credential: status %d, want 401", got)
	}
	if _, err = runAgentCmd(t, "revoke", "-db", db, "-id", "nope"); err == nil {
		t.Fatal("revoking an unknown id must fail")
	}
}

func TestAgentCommandValidation(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	for name, args := range map[string][]string{
		"no subcommand": nil,
		"unknown":       {"explode"},
		"mint no db":    {"mint", "-name", "x"},
		"mint no name":  {"mint", "-db", db},
		"revoke no id":  {"revoke", "-db", db},
		"revoke no db":  {"revoke", "-db", db, "-id", "x"}, // the file does not exist
	} {
		if _, err := runAgentCmd(t, args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseConfigTLSFlags(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	for name, args := range map[string][]string{
		"cert without key": {"-db", db, "-tls-cert", "c.pem"},
		"key without cert": {"-db", db, "-tls-key", "k.pem"},
	} {
		if _, err := parseConfig(args, io.Discard); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c, err := parseConfig([]string{"-db", db, "-agent-insecure-http"}, io.Discard)
	if err != nil || !c.agentInsecure {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestHandlerMountsTheAgentEndpoint(t *testing.T) {
	s := openMigrated(t)
	svc := agents.New(s, agents.Options{})
	rec := httptest.NewRecorder()
	newHandler(s, svc.Handler()).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, agent.Path, nil))
	if rec.Code != http.StatusForbidden { // plain http, so refused, but the route exists
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestParseConfigTrustedProxy(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	c, err := parseConfig([]string{"-db", db, "-trusted-proxy", "10.0.0.0/24,fd00::/64", "-trusted-proxy", " 127.0.0.1/32 "}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range c.trustedProxies {
		got = append(got, p.String())
	}
	if want := "10.0.0.0/24 fd00::/64 127.0.0.1/32"; strings.Join(got, " ") != want {
		t.Fatalf("trustedProxies = %v, want %s", got, want)
	}
	for name, v := range map[string]string{
		"bare address":    "10.0.0.1",
		"garbage":         "nope",
		"empty":           "",
		"empty element":   "10.0.0.0/24,",
		"trust everyone":  "0.0.0.0/0",
		"trust everyone6": "::/0",
		"bad mask":        "10.0.0.0/33",
	} {
		if _, err := parseConfig([]string{"-db", db, "-trusted-proxy", v}, io.Discard); err == nil {
			t.Errorf("%s: %q accepted", name, v)
		}
	}
}
