package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// fakeChannel is the live agent state a test controls, so the servers API can
// be exercised without a real hostd.
type fakeChannel struct {
	mu        sync.Mutex
	views     map[string]agents.View
	connected map[string]bool
}

func newFakeChannel() *fakeChannel {
	return &fakeChannel{views: map[string]agents.View{}, connected: map[string]bool{}}
}

func (f *fakeChannel) View(id string) agents.View {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.views[id]; ok {
		return v
	}
	return agents.View{State: agents.Unknown}
}

func (f *fakeChannel) Connected(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected[id]
}

// set makes a server report state as connected.
func (f *fakeChannel) set(id, state string, seen time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views[id] = agents.View{State: state, LastSeen: seen}
	f.connected[id] = true
}

type serversEnv struct {
	*hostingEnv
	channel *fakeChannel
}

func newServersEnv(t *testing.T) *serversEnv {
	t.Helper()
	h := newHostingEnv(t)
	ch := newFakeChannel()
	h.svc.cfg.Servers = ch
	return &serversEnv{hostingEnv: h, channel: ch}
}

func (e *serversEnv) enroll(token string, tenantID int64, body string) enrolledServer {
	e.t.Helper()
	rec := e.call(token, http.MethodPost, e.enrollPath(tenantID), body)
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("enroll = %d %q", rec.Code, rec.Body.String())
	}
	var out enrolledServer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *serversEnv) list(token string, tenantID int64) ([]tenantServer, int) {
	e.t.Helper()
	rec := e.call(token, http.MethodGet, "/api/tenants/"+itoa(tenantID)+"/servers", "")
	var out []tenantServer
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			e.t.Fatalf("list body %q: %v", rec.Body.String(), err)
		}
	}
	return out, rec.Code
}

func (e *serversEnv) enrollPath(tenantID int64) string {
	return "/api/admin/tenants/" + itoa(tenantID) + "/servers"
}

func TestEnrollServerReturnsTheCredentialOnceAndStoresOnlyItsHash(t *testing.T) {
	e := newServersEnv(t)
	rec := e.call(e.adminToken, http.MethodPost, e.enrollPath(e.adminTenant), `{"name":"  vm-1  "}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("enroll = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var out enrolledServer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.ID == "" || out.Credential == "" {
		t.Fatalf("response = %+v", out)
	}
	if !strings.HasPrefix(out.Credential, out.ID+".") {
		t.Fatalf("credential %q does not carry id %q", out.Credential, out.ID)
	}
	if !strings.Contains(out.Install, "--agent-url https://appd.example") ||
		!strings.Contains(out.Install, "--agent-credential-file") {
		t.Errorf("install = %q", out.Install)
	}

	a, err := e.db.AgentByID(context.Background(), out.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "vm-1" {
		t.Errorf("stored name = %q, want the trimmed vm-1", a.Name)
	}
	if a.TenantID != e.adminTenant {
		t.Errorf("stored tenant = %d, want %d", a.TenantID, e.adminTenant)
	}
	_, secret, _ := strings.Cut(out.Credential, ".")
	if bytes.Contains(a.SecretHash, []byte(secret)) || len(a.SecretHash) != 32 {
		t.Fatal("store must hold a 32-byte hash, not the secret")
	}

	// The credential is shown in the enroll response only; the list never
	// carries it, and the raw secret is not stored anywhere it could leak.
	servers, code := e.list(e.adminToken, e.adminTenant)
	if code != http.StatusOK || len(servers) != 1 {
		t.Fatalf("list = %d %+v", code, servers)
	}
	raw, _ := json.Marshal(servers)
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatal("the list response leaks the secret")
	}
	if strings.Contains(e.logs.String(), secret) {
		t.Fatal("the secret reached the logs")
	}
}

func TestEnrollServerRejectsNonAdmins(t *testing.T) {
	e := newServersEnv(t)
	rec := e.call(e.bobToken, http.MethodPost, e.enrollPath(e.bobTenant), `{"name":"vm"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin enroll = %d %q, want 403", rec.Code, rec.Body.String())
	}
}

func TestEnrollServerUnknownTenantIs404(t *testing.T) {
	e := newServersEnv(t)
	for _, id := range []string{"99999", "0", "-1", "abc"} {
		path := "/api/admin/tenants/" + id + "/servers"
		if rec := e.call(e.adminToken, http.MethodPost, path, `{"name":"vm"}`); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestEnrollServerFormIsStrict(t *testing.T) {
	e := newServersEnv(t)
	long := strings.Repeat("a", 65)
	for name, body := range map[string]string{
		"unknown field": `{"name":"vm","tenant_id":1}`,
		"empty name":    `{"name":"   "}`,
		"long name":     `{"name":"` + long + `"}`,
		"missing name":  `{}`,
		"not an object": `[]`,
		"wrong type":    `{"name":5}`,
	} {
		if rec := e.call(e.adminToken, http.MethodPost, e.enrollPath(e.adminTenant), body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	// A 64-character name is accepted.
	ok := `{"name":"` + strings.Repeat("é", 64) + `"}`
	if rec := e.call(e.adminToken, http.MethodPost, e.enrollPath(e.adminTenant), ok); rec.Code != http.StatusCreated {
		t.Fatalf("64-character name = %d %q", rec.Code, rec.Body.String())
	}
}

func TestRevokeServerRemovesItFromTheList(t *testing.T) {
	e := newServersEnv(t)
	srv := e.enroll(e.adminToken, e.adminTenant, `{"name":"vm-1"}`)
	e.channel.set(srv.ID, "Running", time.Now())

	servers, code := e.list(e.adminToken, e.adminTenant)
	if code != http.StatusOK || len(servers) != 1 || !servers[0].Connected || servers[0].State != "Running" {
		t.Fatalf("before revoke = %d %+v", code, servers)
	}

	rec := e.call(e.adminToken, http.MethodDelete, "/api/admin/servers/"+srv.ID, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d %q, want 204", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("revoke Cache-Control = %q, want no-store", got)
	}
	if servers, code = e.list(e.adminToken, e.adminTenant); code != http.StatusOK || len(servers) != 0 {
		t.Fatalf("after revoke = %d %+v, want none", code, servers)
	}
	// Revoking again is idempotent, and an unknown id is 404.
	if rec = e.call(e.adminToken, http.MethodDelete, "/api/admin/servers/"+srv.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoking twice = %d, want 204", rec.Code)
	}
	if rec = e.call(e.adminToken, http.MethodDelete, "/api/admin/servers/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("revoking an unknown id = %d, want 404", rec.Code)
	}
}

func TestRevokeServerRejectsNonAdmins(t *testing.T) {
	e := newServersEnv(t)
	srv := e.enroll(e.adminToken, e.adminTenant, `{"name":"vm-1"}`)
	rec := e.call(e.bobToken, http.MethodDelete, "/api/admin/servers/"+srv.ID, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin revoke = %d %q, want 403", rec.Code, rec.Body.String())
	}
	if a, err := e.db.AgentByID(context.Background(), srv.ID); err != nil || a.Revoked {
		t.Fatalf("agent = %+v, %v; want it still live", a, err)
	}
}

func TestTenantServersRejectsNonMembersAndAnonymous(t *testing.T) {
	e := newServersEnv(t)
	// bob is a member of his own tenant, not the admin's.
	if _, code := e.list(e.bobToken, e.adminTenant); code != http.StatusNotFound {
		t.Fatalf("other tenant = %d, want 404", code)
	}
	if rec := e.call("", http.MethodGet, "/api/tenants/"+itoa(e.adminTenant)+"/servers", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	if _, code := e.list(e.adminToken, 99999); code != http.StatusNotFound {
		t.Fatalf("unknown tenant = %d, want 404", code)
	}
}

func TestTenantServersListsStateAndEnrollmentChecks(t *testing.T) {
	e := newServersEnv(t)
	running := e.enroll(e.adminToken, e.adminTenant, `{"name":"vm-running"}`)
	idle := e.enroll(e.adminToken, e.adminTenant, `{"name":"vm-idle"}`)
	seen := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	e.channel.set(running.ID, "Running", seen)
	// idle never reported: disconnected and Unknown.

	servers, code := e.list(e.adminToken, e.adminTenant)
	if code != http.StatusOK || len(servers) != 2 {
		t.Fatalf("list = %d %+v", code, servers)
	}
	byID := map[string]tenantServer{}
	for _, s := range servers {
		byID[s.ID] = s
	}

	got := byID[running.ID]
	if !got.Connected || got.State != "Running" {
		t.Fatalf("running server = %+v", got)
	}
	if got.LastSeen == nil || *got.LastSeen != seen.Format(time.RFC3339) {
		t.Errorf("last_seen = %v, want %q", got.LastSeen, seen.Format(time.RFC3339))
	}
	assertChecks(t, got.Checks, map[string]string{"connected": "pass", "ready": "pass", "reachable": "retry"})

	if got = byID[idle.ID]; got.Connected || got.State != agents.Unknown {
		t.Fatalf("idle server = %+v, want disconnected Unknown", got)
	}
	if got.LastSeen != nil {
		t.Errorf("idle last_seen = %v, want none", *got.LastSeen)
	}
	assertChecks(t, got.Checks, map[string]string{"connected": "fail", "ready": "retry", "reachable": "retry"})
}

// assertChecks checks the three checks are present, in order, with the given
// statuses, and that a retry or fail always carries a reason.
func assertChecks(t *testing.T, checks []serverCheck, want map[string]string) {
	t.Helper()
	if len(checks) != 3 {
		t.Fatalf("checks = %+v, want 3", checks)
	}
	order := []string{"connected", "ready", "reachable"}
	for i, name := range order {
		if checks[i].Name != name || checks[i].Status != want[name] {
			t.Errorf("check %d = %+v, want %s=%s", i, checks[i], name, want[name])
		}
		if checks[i].Status != checkPass && checks[i].Reason == "" {
			t.Errorf("%s needs a reason", name)
		}
	}
	// The reachable check is never invented as a pass.
	if checks[2].Status == checkPass {
		t.Error("reachable must not be reported as pass")
	}
}

// Without a wired channel, servers still list, as disconnected and Unknown,
// never failing the request.
func TestTenantServersWithoutAChannel(t *testing.T) {
	e := newServersEnv(t)
	e.svc.cfg.Servers = nil
	srv := e.enroll(e.adminToken, e.adminTenant, `{"name":"vm-1"}`)
	servers, code := e.list(e.adminToken, e.adminTenant)
	if code != http.StatusOK || len(servers) != 1 || servers[0].ID != srv.ID {
		t.Fatalf("list = %d %+v", code, servers)
	}
	if servers[0].Connected || servers[0].State != agents.Unknown {
		t.Fatalf("server = %+v, want disconnected Unknown", servers[0])
	}
}

// A stored agent bound to another tenant is not listed for this one.
func TestTenantServersScopesToTheTenant(t *testing.T) {
	e := newServersEnv(t)
	if err := e.db.CreateAgent(context.Background(), store.Agent{
		ID: "foreign", Name: "vm-other", SecretHash: []byte{1}, TenantID: e.bobTenant, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	servers, code := e.list(e.adminToken, e.adminTenant)
	if code != http.StatusOK || len(servers) != 0 {
		t.Fatalf("admin tenant = %d %+v, want none", code, servers)
	}
}
