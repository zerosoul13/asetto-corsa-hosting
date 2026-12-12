package agents_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

const wait = 5 * time.Second

func openStore(t *testing.T) *store.Store {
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

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// rig is appd's agent service on a test server, a supervisor with the fake
// adapter, and an agent client wired to both.
type rig struct {
	st       *store.Store
	svc      *agents.Service
	srv      *httptest.Server
	adapter  *lifecycletest.Adapter
	sup      *lifecycle.Supervisor
	id       string
	cred     string
	now      *fakeClock
	connects atomic.Int32
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newRig(t *testing.T, opt agents.Options) *rig {
	t.Helper()
	r := &rig{st: openStore(t), now: &fakeClock{t: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)}}
	opt.AllowInsecure = true
	opt.Now = r.now.Now
	r.svc = agents.New(r.st, opt)
	t.Cleanup(r.svc.Close)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.connects.Add(1)
		r.svc.Handler().ServeHTTP(w, req)
	}))
	t.Cleanup(r.srv.Close)

	var err error
	if r.id, r.cred, err = agents.Mint(context.Background(), r.st, "vm-1", r.now.Now()); err != nil {
		t.Fatal(err)
	}
	r.adapter = lifecycletest.NewAdapter(t)
	r.sup = lifecycle.New(r.adapter, slogDiscard(), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.sup.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func (r *rig) connect(t *testing.T, mutate func(*agent.Client)) {
	t.Helper()
	c := &agent.Client{
		URL: r.srv.URL, Credential: r.cred, Controller: r.sup,
		Heartbeat: 20 * time.Millisecond, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond,
	}
	if mutate != nil {
		mutate(c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (r *rig) viewIs(state string) func() bool {
	return func() bool { return r.svc.View(r.id).State == state }
}

func TestMintStoresOnlyAHashAndShowsTheSecretOnce(t *testing.T) {
	st := openStore(t)
	id, cred, err := agents.Mint(context.Background(), st, "vm", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, secret, _ := strings.Cut(cred, ".")
	if len(secret) < 43 { // 32 bytes, base64url
		t.Fatalf("secret %d chars, want at least 43", len(secret))
	}
	a, err := st.AgentByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(a.SecretHash, []byte(secret)) || len(a.SecretHash) != 32 {
		t.Fatal("store must hold a 32-byte hash, not the secret")
	}
	_, cred2, _ := agents.Mint(context.Background(), st, "vm", time.Now())
	if cred == cred2 {
		t.Fatal("credentials must be unique")
	}
}

// upgrade asks for the channel and returns the status and the open stream.
func upgrade(t *testing.T, url, bearer string) (int, io.Reader) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+agent.Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", agent.Protocol)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp.StatusCode, resp.Body
}

func TestBadCredentialsAreRefused(t *testing.T) {
	r := newRig(t, agents.Options{})
	id, secret, _ := strings.Cut(r.cred, ".")
	for name, cred := range map[string]string{
		"none":            "",
		"wrong secret":    id + "." + strings.Repeat("a", len(secret)),
		"unknown id":      strings.Repeat("0", len(id)) + "." + secret,
		"no separator":    id,
		"empty secret":    id + ".",
		"secret as id":    secret,
		"hash comparison": id + "." + secret + "x",
	} {
		if got := statusOf(upgrade(t, r.srv.URL, cred)); got != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, got)
		}
	}
	if got := statusOf(upgrade(t, r.srv.URL, r.cred)); got != http.StatusSwitchingProtocols {
		t.Errorf("valid credential: status = %d, want 101", got)
	}
}

func TestRevokedCredentialIsRefusedOnNextConnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	if err := r.st.RevokeAgent(context.Background(), r.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(upgrade(t, r.srv.URL, r.cred)); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got)
	}
}

func TestRevokingCutsOffALiveConnection(t *testing.T) {
	r := newRig(t, agents.Options{Revalidate: 10 * time.Millisecond})
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))
	if err := r.st.RevokeAgent(context.Background(), r.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Unknown after revoke", r.viewIs(agents.Unknown))
}

func TestPlainHTTPIsRefusedUnlessAllowed(t *testing.T) {
	st := openStore(t)
	srv := httptest.NewServer(agents.New(st, agents.Options{}).Handler())
	t.Cleanup(srv.Close)
	_, cred, _ := agents.Mint(context.Background(), st, "vm", time.Now())
	if got := statusOf(upgrade(t, srv.URL, cred)); got != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", got)
	}
}

func TestTLSConnectionIsAccepted(t *testing.T) {
	st := openStore(t)
	svc := agents.New(st, agents.Options{})
	t.Cleanup(svc.Close)
	srv := httptest.NewTLSServer(svc.Handler())
	t.Cleanup(srv.Close)
	_, cred, _ := agents.Mint(context.Background(), st, "vm", time.Now())

	sup := lifecycle.New(lifecycletest.NewAdapter(t), slogDiscard(), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	go sup.Run(ctx)
	c := &agent.Client{URL: srv.URL, Credential: cred, Controller: sup, HTTPClient: srv.Client(), Heartbeat: 20 * time.Millisecond}
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	id, _, _ := strings.Cut(cred, ".")
	eventually(t, "Stopped over TLS", func() bool { return svc.View(id).State == "Stopped" })
}

func TestStatusFlowsUpAndStartStopCommandsGoThroughTheSupervisor(t *testing.T) {
	r := newRig(t, agents.Options{})
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))

	res, err := r.svc.Send(t.Context(), r.id, agent.ActionStart)
	if err != nil || !res.OK || res.Outcome != "Applied" {
		t.Fatalf("start = %+v, %v", res, err)
	}
	proc := r.adapter.NextLaunch(t).Succeed()
	eventually(t, "Starting", r.viewIs("Starting"))
	proc.ReportReady()
	eventually(t, "Running", r.viewIs("Running"))

	res, err = r.svc.Send(t.Context(), r.id, agent.ActionStop)
	if err != nil || !res.OK {
		t.Fatalf("stop = %+v, %v", res, err)
	}
	select {
	case <-proc.Terminated():
	case <-time.After(wait):
		t.Fatal("supervisor never terminated the process")
	}
	proc.Exit(lifecycle.ExitInfo{})
	eventually(t, "Stopped", r.viewIs("Stopped"))
}

func TestRemoteCommandIsSerializedWithALocalOne(t *testing.T) {
	r := newRig(t, agents.Options{})
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))

	local, err := r.sup.Start(t.Context())
	if err != nil || local.Kind != lifecycle.Applied {
		t.Fatalf("local start = %v, %v", local, err)
	}
	pending := r.adapter.NextLaunch(t)

	res, err := r.svc.Send(t.Context(), r.id, agent.ActionStart)
	if err != nil || !res.OK || res.Outcome != "NoOp" {
		t.Fatalf("remote start while a local one is in flight = %+v, %v; want NoOp", res, err)
	}
	pending.Succeed().ReportReady()
	eventually(t, "Running", r.viewIs("Running"))
}

func TestRejectedCommandReportsWhy(t *testing.T) {
	r := newRig(t, agents.Options{})
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))
	if _, err := r.sup.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.adapter.NextLaunch(t).Fail(errors.New("boom"))
	eventually(t, "Failed", r.viewIs("Failed"))

	res, err := r.svc.Send(t.Context(), r.id, agent.ActionStart)
	if err != nil || res.OK || res.Outcome != "Rejected" || res.Error == "" {
		t.Fatalf("start after failure = %+v, %v; want Rejected with a reason", res, err)
	}
}

func TestSendValidatesActionAndConnection(t *testing.T) {
	r := newRig(t, agents.Options{})
	if _, err := r.svc.Send(t.Context(), r.id, agent.ActionStart); !errors.Is(err, agents.ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))
	if _, err := r.svc.Send(t.Context(), r.id, "apply-config"); !errors.Is(err, agents.ErrBadAction) {
		t.Fatalf("err = %v, want ErrBadAction", err)
	}
}

func TestStaleHeartbeatsShowUnknownNeverTheLastState(t *testing.T) {
	r := newRig(t, agents.Options{Heartbeat: time.Minute}) // stale after 3 minutes of the fake clock
	r.connect(t, func(c *agent.Client) { c.Heartbeat = time.Hour })
	eventually(t, "Stopped", r.viewIs("Stopped"))

	r.now.Advance(2 * time.Minute)
	if got := r.svc.View(r.id).State; got != "Stopped" {
		t.Fatalf("within the window = %q, want Stopped", got)
	}
	r.now.Advance(2 * time.Minute)
	if got := r.svc.View(r.id).State; got != agents.Unknown {
		t.Fatalf("after the window = %q, want Unknown", got)
	}
}

func TestSilentPeerIsDroppedAndShowsUnknown(t *testing.T) {
	r := newRig(t, agents.Options{Heartbeat: 20 * time.Millisecond})
	upgrade(t, r.srv.URL, r.cred) // connects, then says nothing
	eventually(t, "silent session dropped", func() bool {
		_, err := r.svc.Send(t.Context(), r.id, agent.ActionStart)
		return errors.Is(err, agents.ErrNotConnected)
	})
	if got := r.svc.View(r.id).State; got != agents.Unknown {
		t.Fatalf("state = %q, want Unknown", got)
	}
}

func TestHostdReconnectsAfterADrop(t *testing.T) {
	r := newRig(t, agents.Options{})
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))
	for want := int32(2); want <= 3; want++ {
		r.svc.Close() // appd drops every connection
		eventually(t, "reconnected", func() bool { return r.connects.Load() >= want && r.svc.View(r.id).State == "Stopped" })
	}
}

func TestNewConnectionReplacesTheOldOne(t *testing.T) {
	r := newRig(t, agents.Options{})
	firstStatus, first := upgrade(t, r.srv.URL, r.cred)
	secondStatus, _ := upgrade(t, r.srv.URL, r.cred)
	if firstStatus != 101 || secondStatus != 101 {
		t.Fatal("both connects should be accepted")
	}
	buf := make([]byte, 1)
	eventually(t, "first connection closed", func() bool {
		_, err := first.Read(buf)
		return err != nil
	})
}

func statusOf(status int, _ io.Reader) int { return status }
