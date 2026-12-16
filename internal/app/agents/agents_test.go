package agents_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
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

func newTestApplier(t *testing.T, r *rig) (*configapply.Applier, string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "servercfg", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	applier := configapply.New(t.Context(), r.sup, configapply.Options{
		Dir:  dir,
		Skin: func(model string) string { return model + "_skin" },
	})
	t.Cleanup(applier.Wait)
	return applier, dir
}

func matchFromApplier(t *testing.T, applier *configapply.Applier) servercfg.Match {
	t.Helper()
	match, err := applier.Current()
	if err != nil {
		t.Fatal(err)
	}
	match.Track = "monza"
	return match
}

func readConfigFiles(t *testing.T, dir string) ([][]byte, error) {
	t.Helper()
	files := make([][]byte, 0, 2)
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		files = append(files, data)
	}
	return files, nil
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

// dial asks for the channel and returns the status and the open stream.
func dial(t *testing.T, url, bearer string) (int, io.ReadWriteCloser) {
	t.Helper()
	return dialWith(t, url, bearer, nil)
}

// dialWith is dial with extra request headers.
func dialWith(t *testing.T, url, bearer string, headers map[string]string) (int, io.ReadWriteCloser) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+agent.Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", agent.Protocol)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	rw, _ := resp.Body.(io.ReadWriteCloser)
	return resp.StatusCode, rw
}

// upgrade is dial for tests that only read.
func upgrade(t *testing.T, url, bearer string) (int, io.Reader) {
	t.Helper()
	status, rw := dial(t, url, bearer)
	return status, rw
}

// createTenant makes a real tenant through the exported store API and returns
// its id, so an agent can be bound to it under the foreign key.
func createTenant(t *testing.T, st *store.Store) int64 {
	t.Helper()
	u, err := st.ResolveUser(context.Background(), "https://idp.test", "owner", "", "Owner", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = st.EnsurePersonalTenant(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListTenants(context.Background(), u.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("tenants = %+v, %v", list, err)
	}
	return list[0].Tenant.ID
}

// A credential minted through the shared generator authenticates, and the two
// halves it returns (id, hash) are consistent with the credential string, so
// the API can store the hash and hand out the credential.
func TestGenerateCredentialAuthenticates(t *testing.T) {
	id, hash, credential, err := agents.GenerateCredential()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(credential, id+".") {
		t.Fatalf("credential %q does not start with %q.", credential, id)
	}
	st := openStore(t)
	if err = st.CreateAgent(context.Background(),
		store.Agent{ID: id, Name: "vm", SecretHash: hash, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	svc := agents.New(st, agents.Options{AllowInsecure: true})
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	if got := statusOf(upgrade(t, srv.URL, credential)); got != http.StatusSwitchingProtocols {
		t.Fatalf("generated credential: status = %d, want 101", got)
	}
}

// A credential minted for a tenant stores that tenant and authenticates the
// same way; the tenant binding does not change who the identity is.
func TestMintForTenantAuthenticates(t *testing.T) {
	st := openStore(t)
	tenantID := createTenant(t, st)
	id, credential, err := agents.MintForTenant(context.Background(), st, tenantID, "vm", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.AgentByID(context.Background(), id)
	if err != nil || a.TenantID != tenantID {
		t.Fatalf("agent = %+v, %v; want tenant %d", a, err, tenantID)
	}
	svc := agents.New(st, agents.Options{AllowInsecure: true})
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	if got := statusOf(upgrade(t, srv.URL, credential)); got != http.StatusSwitchingProtocols {
		t.Fatalf("tenant credential: status = %d, want 101", got)
	}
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

func TestApplyOverChannelSavesThroughConfigApplier(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, dir := newTestApplier(t, r)
	r.connect(t, func(c *agent.Client) { c.Applier = applier })
	eventually(t, "Stopped", r.viewIs("Stopped"))

	res, err := r.svc.Apply(t.Context(), r.id, matchFromApplier(t, applier))
	if err != nil || !res.OK || len(res.Problems) != 0 {
		t.Fatalf("apply = %+v, %v; want a successful apply", res, err)
	}
	server, err := servercfg.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := server.Config().Track; got != "monza" {
		t.Fatalf("TRACK = %q, want monza", got)
	}
	if got := server.Entries(); len(got) != server.Config().MaxClients || got[0].Model != "bmw_m3_e30" || got[len(got)-1].Model != "bmw_m3_e30" {
		t.Fatalf("entries = %+v; want the updated entry list from the match", got)
	}
	if report := applier.Report(); report.Phase != configapply.Saved {
		t.Fatalf("report = %+v, want Saved", report)
	}
}

func TestApplyReturnsValidationProblemsWithoutWriting(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, dir := newTestApplier(t, r)
	before, err := readConfigFiles(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	r.connect(t, func(c *agent.Client) { c.Applier = applier })
	eventually(t, "Stopped", r.viewIs("Stopped"))

	match := matchFromApplier(t, applier)
	match.Cars = nil
	res, err := r.svc.Apply(t.Context(), r.id, match)
	if err != nil || res.OK || len(res.Problems) == 0 {
		t.Fatalf("apply = %+v, %v; want validation problems", res, err)
	}
	after, err := readConfigFiles(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before[0], after[0]) || !bytes.Equal(before[1], after[1]) {
		t.Fatal("invalid apply changed config files")
	}
	if _, err := os.Stat(filepath.Join(dir, "server_cfg.ini.bak")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup stat error = %v; want no backup", err)
	}
}

func TestApplyWhileRestartIsInFlightReturnsBusy(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, _ := newTestApplier(t, r)
	r.connect(t, func(c *agent.Client) { c.Applier = applier })
	eventually(t, "Stopped", r.viewIs("Stopped"))

	if _, err := r.sup.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := r.adapter.NextLaunch(t).Succeed()
	old.ReportReady()
	eventually(t, "Running", r.viewIs("Running"))

	res, err := r.svc.Apply(t.Context(), r.id, matchFromApplier(t, applier))
	if err != nil || !res.OK || !applier.Busy() {
		t.Fatalf("first apply = %+v, %v; busy = %t", res, err, applier.Busy())
	}
	second, err := r.svc.Apply(t.Context(), r.id, matchFromApplier(t, applier))
	if err != nil || !strings.Contains(second.Error, "in progress") {
		t.Fatalf("second apply = %+v, %v; want busy error", second, err)
	}

	select {
	case <-old.Terminated():
	case <-time.After(wait):
		t.Fatal("server was not stopped for the apply")
	}
	old.Exit(lifecycle.ExitInfo{})
	restarted := r.adapter.NextLaunch(t).Succeed()
	restarted.ReportReady()
	eventually(t, "restart completed", func() bool { return !applier.Busy() })
}

func TestApplyRefusesRevokedVMAndClosesChannel(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, dir := newTestApplier(t, r)
	before, err := readConfigFiles(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	r.connect(t, func(c *agent.Client) { c.Applier = applier })
	eventually(t, "Stopped", r.viewIs("Stopped"))
	if revokeErr := r.st.RevokeAgent(context.Background(), r.id, time.Now()); revokeErr != nil {
		t.Fatal(revokeErr)
	}

	_, applyErr := r.svc.Apply(t.Context(), r.id, matchFromApplier(t, applier))
	if !errors.Is(applyErr, agents.ErrRevoked) {
		t.Fatalf("apply after revoke: err = %v, want ErrRevoked", applyErr)
	}
	if r.svc.Connected(r.id) {
		t.Fatal("revoked VM still has a channel")
	}
	after, err := readConfigFiles(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before[0], after[0]) || !bytes.Equal(before[1], after[1]) {
		t.Fatal("revoked apply changed config files")
	}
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

func TestSendReturnsOutcomeUnknownWhenConnectionDropsAfterWrite(t *testing.T) {
	r := newRig(t, agents.Options{})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
	// appd answers 101 before it registers the session; a Send in that gap
	// gets ErrNotConnected and this test would block on Read.
	eventually(t, "connected", func() bool { return r.svc.Connected(r.id) })

	done := make(chan error, 1)
	go func() {
		_, err := r.svc.Send(t.Context(), r.id, agent.ActionStart)
		done <- err
	}()
	frame, err := agent.NewCodec(rw, nil).Read()
	if err != nil {
		t.Fatalf("read command frame: %v", err)
	}
	if frame.Type != agent.TypeCommand {
		t.Fatalf("frame type = %q, want command", frame.Type)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("close hostd connection: %v", err)
	}
	if err := <-done; !errors.Is(err, agents.ErrOutcomeUnknown) {
		t.Fatalf("send error = %v, want outcome unknown", err)
	}
}

func TestSendReturnsOutcomeUnknownWhenContextExpiresAfterWrite(t *testing.T) {
	r := newRig(t, agents.Options{})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
	// appd answers 101 before it registers the session; a Send in that gap
	// gets ErrNotConnected and this test would block on Read.
	eventually(t, "connected", func() bool { return r.svc.Connected(r.id) })

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.svc.Send(ctx, r.id, agent.ActionStart)
		done <- err
	}()
	frame, err := agent.NewCodec(rw, nil).Read()
	if err != nil {
		t.Fatalf("read command frame: %v", err)
	}
	if frame.Type != agent.TypeCommand {
		t.Fatalf("frame type = %q, want command", frame.Type)
	}
	if err := <-done; !errors.Is(err, agents.ErrOutcomeUnknown) {
		t.Fatalf("send error = %v, want outcome unknown", err)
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

// syncBuf is a log sink safe for the service's goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestSupersededConnectionIsLoggedWithoutTheCredential(t *testing.T) {
	logs := &syncBuf{}
	r := newRig(t, agents.Options{Log: slog.New(slog.NewTextHandler(logs, nil))})
	upgrade(t, r.srv.URL, r.cred)
	upgrade(t, r.srv.URL, r.cred)
	eventually(t, "superseded warning", func() bool { return strings.Contains(logs.String(), "agent connection superseded") })
	if out := logs.String(); !strings.Contains(out, r.id) || strings.Contains(out, r.cred) {
		t.Fatalf("log must name the agent and never the credential:\n%s", out)
	}
}

// flaky wraps the store so a test can make lookups fail or miss.
type flaky struct {
	*store.Store
	armed    atomic.Bool
	failures atomic.Int32 // lookups left to fail with a transient error
	missing  atomic.Bool
}

var errTransient = errors.New("database busy")

func (f *flaky) AgentByID(ctx context.Context, id string) (store.Agent, error) {
	if f.armed.Load() {
		if f.missing.Load() {
			return store.Agent{}, store.ErrNotFound
		}
		if f.failures.Add(-1) >= 0 {
			return store.Agent{}, errTransient
		}
	}
	return f.Store.AgentByID(ctx, id)
}

func flakyRig(t *testing.T) (*flaky, *agents.Service, string, string) {
	t.Helper()
	f := &flaky{Store: openStore(t)}
	svc := agents.New(f, agents.Options{AllowInsecure: true, Revalidate: 10 * time.Millisecond})
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	id, cred, err := agents.Mint(context.Background(), f.Store, "vm", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := upgrade(t, srv.URL, cred); status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", status)
	}
	return f, svc, id, cred
}

func TestRevalidationClosesWhenTheRowIsGone(t *testing.T) {
	f, svc, id, _ := flakyRig(t)
	f.missing.Store(true)
	f.armed.Store(true)
	eventually(t, "closed", func() bool { return !svc.Connected(id) })
}

func TestRevalidationClosesAfterThreeConsecutiveErrorsButNotTwo(t *testing.T) {
	f, svc, id, _ := flakyRig(t)
	f.failures.Store(2)
	f.armed.Store(true)
	time.Sleep(150 * time.Millisecond) // many revalidation ticks: two failures, then success
	if !svc.Connected(id) {
		t.Fatal("two errors must not drop the connection")
	}
	f.failures.Store(1 << 20)
	eventually(t, "closed after persistent errors", func() bool { return !svc.Connected(id) })
}

func TestUnknownFrameTypeDropsTheConnection(t *testing.T) {
	r := newRig(t, agents.Options{})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", status)
	}
	if err := agent.NewCodec(nil, rw).Write(agent.Frame{Type: "bogus"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "connection dropped", func() bool {
		_, err := rw.Read(make([]byte, 1))
		return err != nil
	})
}

// Revoking takes effect on the next command, not on the next 30 s recheck:
// appd must never drive a VM whose credential is revoked (statechart rule
// NoCommandAfterRevoke).
func TestSendRefusesARevokedVMAndClosesItsChannel(t *testing.T) {
	r := newRig(t, agents.Options{}) // default Revalidate: the recheck must not be what saves us
	r.connect(t, nil)
	eventually(t, "Stopped", r.viewIs("Stopped"))
	if err := r.st.RevokeAgent(context.Background(), r.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Send(t.Context(), r.id, agent.ActionStart); !errors.Is(err, agents.ErrRevoked) {
		t.Fatalf("send after revoke: err = %v, want ErrRevoked", err)
	}
	if r.svc.Connected(r.id) {
		t.Fatal("a refused revoked VM must lose its channel at once")
	}
	if got := r.svc.View(r.id).State; got != agents.Unknown {
		t.Fatalf("view after refused send = %q, want Unknown", got)
	}
	time.Sleep(50 * time.Millisecond)
	if got := r.sup.Status().State; got != lifecycle.Stopped {
		t.Fatalf("supervisor state after refused send = %v, want Stopped", got)
	}
}

// A lookup error must refuse the command (fail closed) without dropping a
// channel that the revalidation policy would keep.
func TestSendFailsClosedOnACredentialLookupError(t *testing.T) {
	f := &flaky{Store: openStore(t)}
	// An hour between rechecks: only Send consults the store here.
	svc := agents.New(f, agents.Options{AllowInsecure: true, Revalidate: time.Hour})
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	id, cred, err := agents.Mint(context.Background(), f.Store, "vm", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := upgrade(t, srv.URL, cred); status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", status)
	}
	// 101 is written before serveSession registers the session; wait for it.
	eventually(t, "connected", func() bool { return svc.Connected(id) })
	f.failures.Store(1)
	f.armed.Store(true)
	if _, err := svc.Send(t.Context(), id, agent.ActionStart); err == nil || errors.Is(err, agents.ErrNotConnected) {
		t.Fatalf("send with lookup error: err = %v, want the lookup error", err)
	}
	if !svc.Connected(id) {
		t.Fatal("one lookup error must not drop the channel")
	}
}

// appd refuses a match hostd would fail to decode, before sending it: an
// undecodable frame would otherwise end the VM's channel.
func TestApplyRefusesAnOversizedMatchAndKeepsTheChannel(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, _ := newTestApplier(t, r)
	r.connect(t, func(c *agent.Client) { c.Applier = applier })
	eventually(t, "Stopped", r.viewIs("Stopped"))
	m := matchFromApplier(t, applier)
	m.Name = strings.Repeat("x", agent.MaxMatchStringBytes+1)
	if _, err := r.svc.Apply(t.Context(), r.id, m); !errors.Is(err, agents.ErrBadMatch) {
		t.Fatalf("err = %v, want ErrBadMatch", err)
	}
	if !r.svc.Connected(r.id) {
		t.Fatal("refused apply ended the channel")
	}
}
