package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

var pairedCred = strings.Repeat("ab", 8) + "." + strings.Repeat("cd", 22)

func pairingArgs(stateDir string, extra ...string) []string {
	args := []string{"-server-path", "/srv/ac/acServer", "-agent", "https://appd.example.com"}
	if stateDir != "" {
		args = append(args, "-agent-state-dir", stateDir)
	}
	return append(args, extra...)
}

func TestAgentWithoutACredentialFileStartsPairing(t *testing.T) {
	state := t.TempDir()
	c, err := parseConfig(pairingArgs(state), io.Discard)
	if err != nil || !c.agentPairing || c.agentCredential != "" {
		t.Fatalf("config = %+v, %v; want pairing", c, err)
	}
	if c.agentStatePath != filepath.Join(state, "agent-credential") {
		t.Fatalf("state path = %q", c.agentStatePath)
	}
}

func TestAStoredCredentialMeansNoPairing(t *testing.T) {
	state := t.TempDir()
	if err := storeCredential(filepath.Join(state, "agent-credential"), pairedCred); err != nil {
		t.Fatal(err)
	}
	c, err := parseConfig(pairingArgs(state), io.Discard)
	if err != nil || c.agentPairing || c.agentCredential != pairedCred {
		t.Fatalf("config = %+v, %v; want the stored credential", c, err)
	}
}

func TestAnEmptyStateFileStartsPairing(t *testing.T) {
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "agent-credential"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := parseConfig(pairingArgs(state), io.Discard)
	if err != nil || !c.agentPairing {
		t.Fatalf("config = %+v, %v; want pairing", c, err)
	}
}

func TestAnExplicitCredentialFileBypassesPairingAndExcludesTheStateDir(t *testing.T) {
	cred := writeCredentialFile(t, pairedCred, 0o600)
	c, err := parseConfig(pairingArgs("", "-agent-credential-file", cred), io.Discard)
	if err != nil || c.agentPairing || c.agentCredential != pairedCred {
		t.Fatalf("config = %+v, %v", c, err)
	}
	if _, err = parseConfig(pairingArgs(t.TempDir(), "-agent-credential-file", cred), io.Discard); err == nil {
		t.Fatal("-agent-state-dir with -agent-credential-file accepted")
	}
	if _, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-agent-state-dir", t.TempDir()}, io.Discard); err == nil {
		t.Fatal("-agent-state-dir without -agent accepted")
	}
}

func TestPairingStateDirDefaults(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", "")
	// systemd's StateDirectory= wins; its value may list several directories.
	sys := t.TempDir()
	t.Setenv("STATE_DIRECTORY", sys+":/ignored")
	c, err := parseConfig(pairingArgs(""), io.Discard)
	if err != nil || c.agentStatePath != filepath.Join(sys, "agent-credential") {
		t.Fatalf("path = %q, %v", c.agentStatePath, err)
	}
	// Otherwise it sits in the server directory.
	t.Setenv("STATE_DIRECTORY", "")
	srv := t.TempDir()
	c, err = parseConfig([]string{"-server-path", filepath.Join(srv, "acServer"), "-agent", "https://appd.example.com"}, io.Discard)
	if err != nil || c.agentStatePath != filepath.Join(srv, ".hostd", "agent-credential") {
		t.Fatalf("path = %q, %v", c.agentStatePath, err)
	}
}

func TestPairingRefusesAStateDirItCannotWrite(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Better to fail now than to pair and lose the credential.
	if _, err := parseConfig(pairingArgs(filepath.Join(blocker, "state")), io.Discard); err == nil {
		t.Fatal("an unwritable state dir was accepted")
	}
}

func TestPairingStillEnforcesTheTransportRules(t *testing.T) {
	_, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-agent", "http://appd.example.com", "-agent-state-dir", t.TempDir()}, io.Discard)
	if err == nil {
		t.Fatal("plain http to a public host accepted for pairing")
	}
}

func TestStoreCredentialWritesPrivatelyAndReplacesAtomically(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "agent-credential")
	if err := storeCredential(path, pairedCred); err != nil {
		t.Fatal(err)
	}
	if got, err := readAgentCredential(path); err != nil || got != pairedCred {
		t.Fatalf("read back %q, %v", got, err)
	}
	if err := storeCredential(path, "other.credential"); err != nil {
		t.Fatal(err)
	}
	if got, _ := readAgentCredential(path); got != "other.credential" {
		t.Fatalf("not replaced: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftovers in state dir: %v", entries)
	}
	assertPrivate(t, dir, path)
}

func TestPairingPromptSaysWhatToDo(t *testing.T) {
	var out bytes.Buffer
	announcePairing(&out, slog.New(slog.DiscardHandler))("ABCD-EFGH", 10*time.Minute)
	if got := out.String(); !strings.Contains(got, "Pair this server: enter code ABCD-EFGH in the portal, valid 10 minutes") {
		t.Fatalf("prompt = %q", got)
	}
	out.Reset()
	announcePairing(&out, slog.New(slog.DiscardHandler))("ABCD-EFGH", 90*time.Second)
	if !strings.Contains(out.String(), "valid 90 seconds") {
		t.Fatalf("prompt = %q", out.String())
	}
}

// syncBuffer is a bytes.Buffer safe for the agent goroutine and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

var promptCode = regexp.MustCompile(`enter code ([0-9A-Z]{4}-[0-9A-Z]{4}) in the portal`)

func (s *syncBuffer) codes() []string {
	var out []string
	for _, m := range promptCode.FindAllStringSubmatch(s.String(), -1) {
		out = append(out, m[1])
	}
	return out
}

type pairingAppd struct {
	svc    *agents.Service
	srv    *httptest.Server
	st     *store.Store
	tenant int64
}

func newPairingAppd(t *testing.T, opt agents.Options) *pairingAppd {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "appd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err = st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	u, err := st.ResolveUser(t.Context(), "https://idp", "owner", "o@example.com", "Owner", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	team, err := st.CreateTeam(t.Context(), "Team", u.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	opt.AllowInsecure = true
	svc := agents.New(st, opt)
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(http.HandlerFunc(svc.Handler().ServeHTTP))
	t.Cleanup(srv.Close)
	return &pairingAppd{svc: svc, srv: srv, st: st, tenant: team.ID}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func hostdSupervisor(t *testing.T) *lifecycle.Supervisor {
	t.Helper()
	return lifecycle.New(lifecycletest.NewAdapter(t), slog.New(slog.DiscardHandler), time.Now)
}

func TestPairingEndToEndThenRestartUsesTheStoredCredential(t *testing.T) {
	appd := newPairingAppd(t, agents.Options{})
	state := filepath.Join(t.TempDir(), "state") // created by hostd
	args := []string{"-server-path", "/srv/ac/acServer", "-agent", appd.srv.URL, "-agent-state-dir", state}
	cfg, err := parseConfig(args, io.Discard)
	if err != nil || !cfg.agentPairing {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
	out := &syncBuffer{}
	cfg.out = out
	stop := startAgent(t.Context(), cfg, hostdSupervisor(t), nil, nil, slog.New(slog.DiscardHandler))

	waitFor(t, "a pairing code on stdout", func() bool { return len(out.codes()) > 0 })
	code := out.codes()[0]
	if info, ok := appd.svc.LookupPair(code); !ok || info.Hostname == "" {
		t.Fatalf("appd does not know the code hostd printed: %+v %v", info, ok)
	}
	id, err := appd.svc.ClaimPair(t.Context(), code, appd.tenant, "Race box")
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(state, "agent-credential")
	waitFor(t, "the credential on disk", func() bool { _, e := os.Stat(path); return e == nil })
	got, err := readAgentCredential(path)
	if err != nil || !strings.HasPrefix(got, id+".") {
		t.Fatalf("stored %q, %v; want a credential for %s", got, err, id)
	}
	assertPrivate(t, state, path)
	waitFor(t, "hostd to connect as the new agent", func() bool { return appd.svc.Connected(id) })
	if strings.Contains(out.String(), got) {
		t.Fatal("the credential was printed")
	}
	if _, ok := appd.svc.LookupPair(code); ok {
		t.Fatal("the code is still claimable")
	}
	stop()

	// Restart: no pairing, the stored credential connects again.
	cfg, err = parseConfig(args, io.Discard)
	if err != nil || cfg.agentPairing || cfg.agentCredential != got {
		t.Fatalf("restart config = %+v, %v", cfg, err)
	}
	out2 := &syncBuffer{}
	cfg.out = out2
	stop = startAgent(t.Context(), cfg, hostdSupervisor(t), nil, nil, slog.New(slog.DiscardHandler))
	t.Cleanup(stop)
	waitFor(t, "hostd to reconnect with the stored credential", func() bool { return appd.svc.Connected(id) })
	if len(out2.codes()) != 0 {
		t.Fatalf("a restarted hostd asked for a new code: %v", out2.codes())
	}
}

func TestPairingAsksForANewCodeWhenTheFirstExpires(t *testing.T) {
	appd := newPairingAppd(t, agents.Options{PairTTL: 1 * time.Second})
	cfg, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-agent", appd.srv.URL, "-agent-state-dir", t.TempDir()}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	out := &syncBuffer{}
	cfg.out = out
	stop := startAgent(t.Context(), cfg, hostdSupervisor(t), nil, nil, slog.New(slog.DiscardHandler))
	t.Cleanup(stop)
	waitFor(t, "two different codes", func() bool { c := out.codes(); return len(c) >= 2 && c[0] != c[1] })
	first := out.codes()[0]
	if _, err := appd.svc.ClaimPair(t.Context(), first, appd.tenant, "x"); err == nil {
		t.Fatal("the expired code was still claimable")
	}
}
