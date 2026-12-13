package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

type fakeApprovalEvents struct {
	requests []store.HostingRequest
	err      error
}

func (f *fakeApprovalEvents) HostingApproved(_ context.Context, request store.HostingRequest) error {
	f.requests = append(f.requests, request)
	return f.err
}

// memberOnly downgrades every stored role to member, as a tenant whose user
// was invited without admin rights would be.
type memberOnly struct{ tenant.Store }

func (m memberOnly) TenantRole(ctx context.Context, userID, tenantID int64) (string, error) {
	if _, err := m.Store.TenantRole(ctx, userID, tenantID); err != nil {
		return "", err
	}
	return string(tenant.Member), nil
}

func bearerRequest(t *testing.T, h http.Handler, token, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type hostingEnv struct {
	*env
	events      *fakeApprovalEvents
	adminToken  string // platform admin, owner of adminTenant
	bobToken    string // ordinary user with a personal tenant of their own
	adminTenant int64
	bobTenant   int64
}

func (e *env) tenantOf(token string) int64 {
	e.t.Helper()
	rec := bearerRequest(e.t, e.h, token, http.MethodGet, "/api/tenants", "")
	var tenants []tenantJSON
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &tenants) != nil || len(tenants) != 1 {
		e.t.Fatalf("tenants = %d %q", rec.Code, rec.Body.String())
	}
	return tenants[0].ID
}

func newHostingEnv(t *testing.T) *hostingEnv {
	t.Helper()
	e := newEnv(t)
	h := &hostingEnv{env: e, events: &fakeApprovalEvents{}}
	e.svc.cfg.Events = h.events
	e.svc.cfg.PlatformAdmins = map[string]struct{}{e.idp.Issuer + "|" + e.idp.Subject: {}}
	h.adminToken = e.idp.AccessToken()
	h.bobToken = e.idp.Sign(authtest.TokenSpec{
		Audience: authtest.AccessAudience, Subject: "bob", Email: "bob@example.com", Name: "Bob",
		// A token cannot make its holder a platform admin.
		Extra: map[string]any{"admin": true, "platform_admin": true, "roles": []string{"platform-admin"}},
	})
	h.adminTenant = e.tenantOf(h.adminToken)
	h.bobTenant = e.tenantOf(h.bobToken)
	return h
}

func (h *hostingEnv) call(token, method, target, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	return bearerRequest(h.t, h.h, token, method, target, body)
}

func (h *hostingEnv) create(token string, tenantID int64, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.call(token, http.MethodPost, "/api/tenants/"+itoa(tenantID)+"/hosting-requests", body)
}

func (h *hostingEnv) mustCreate(token string, tenantID int64) store.HostingRequest {
	h.t.Helper()
	rec := h.create(token, tenantID, `{"purpose":"Friday club racing","region":"us-east"}`)
	if rec.Code != http.StatusCreated {
		h.t.Fatalf("create = %d %q", rec.Code, rec.Body.String())
	}
	var r store.HostingRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		h.t.Fatal(err)
	}
	return r
}

func TestHostingRequestFlow(t *testing.T) {
	h := newHostingEnv(t)
	created := h.mustCreate(h.adminToken, h.adminTenant)
	if created.State != "pending" || created.TenantID != h.adminTenant {
		t.Fatalf("created = %+v", created)
	}

	if rec := h.create(h.adminToken, h.adminTenant, `{"purpose":"another","region":"us-west"}`); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate = %d %q", rec.Code, rec.Body.String())
	}
	// A member of another tenant can neither see nor create requests.
	other := "/api/tenants/" + itoa(h.adminTenant) + "/hosting-requests"
	if rec := h.call(h.bobToken, http.MethodGet, other, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("other tenant read = %d %q", rec.Code, rec.Body.String())
	}
	if rec := h.create(h.bobToken, h.adminTenant, `{"purpose":"Bob","region":"eu-west"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("other tenant create = %d %q", rec.Code, rec.Body.String())
	}
	if rec := h.call(h.bobToken, http.MethodGet, "/api/tenants/"+itoa(h.bobTenant)+"/hosting-requests", ""); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("own empty list = %d %q, want []", rec.Code, rec.Body.String())
	}

	approve := "/api/admin/hosting-requests/" + itoa(created.ID) + "/approve"
	if rec := h.call(h.bobToken, http.MethodPost, approve, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin approve = %d %q", rec.Code, rec.Body.String())
	}
	if len(h.events.requests) != 0 {
		t.Fatalf("event before approval: %+v", h.events.requests)
	}
	rec := h.call(h.adminToken, http.MethodPost, approve, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %q", rec.Code, rec.Body.String())
	}
	if len(h.events.requests) != 1 || h.events.requests[0].ID != created.ID || h.events.requests[0].State != "approved" {
		t.Fatalf("approval events = %+v", h.events.requests)
	}
	if rec = h.call(h.adminToken, http.MethodPost, approve, ""); rec.Code != http.StatusConflict {
		t.Fatalf("second approve = %d %q", rec.Code, rec.Body.String())
	}
	if rec = h.call(h.adminToken, http.MethodPost, "/api/admin/hosting-requests/"+itoa(created.ID)+"/deny", ""); rec.Code != http.StatusConflict {
		t.Fatalf("deny after approve = %d %q", rec.Code, rec.Body.String())
	}
	if len(h.events.requests) != 1 {
		t.Fatalf("events after repeated decisions = %d, want exactly 1", len(h.events.requests))
	}
	// State is read from the database on every request.
	rec = h.call(h.adminToken, http.MethodGet, "/api/tenants/"+itoa(h.adminTenant)+"/hosting-requests", "")
	var reads []store.HostingRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &reads); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("server read = %d %q, %v", rec.Code, rec.Body.String(), err)
	}
	if len(reads) != 1 || reads[0].State != "approved" || reads[0].DecidedBy == nil {
		t.Fatalf("server state = %+v", reads)
	}
}

func TestHostingRequestJSONShape(t *testing.T) {
	h := newHostingEnv(t)
	h.mustCreate(h.adminToken, h.adminTenant)
	rec := h.call(h.adminToken, http.MethodGet, "/api/tenants/"+itoa(h.adminTenant)+"/hosting-requests", "")
	var raw []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || len(raw) != 1 {
		t.Fatalf("body = %q, %v", rec.Body.String(), err)
	}
	for _, key := range []string{"id", "tenant_id", "requested_by", "purpose", "region", "state", "created_at"} {
		if _, ok := raw[0][key]; !ok {
			t.Errorf("missing %q in %v", key, raw[0])
		}
	}
	if _, ok := raw[0]["decided_by"]; ok {
		t.Errorf("undecided request exposes decided_by: %v", raw[0])
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestHostingRequestFormIsStrict(t *testing.T) {
	h := newHostingEnv(t)
	long := strings.Repeat("a", 501)
	for name, body := range map[string]string{
		"unknown field":   `{"purpose":"x","region":"us-east","tenant_id":1}`,
		"state smuggled":  `{"purpose":"x","region":"us-east","state":"approved"}`,
		"empty body":      ``,
		"not an object":   `[]`,
		"trailing object": `{"purpose":"x","region":"us-east"}{"purpose":"y","region":"us-east"}`,
		"missing purpose": `{"region":"us-east"}`,
		"blank purpose":   `{"purpose":"   ","region":"us-east"}`,
		"long purpose":    `{"purpose":"` + long + `","region":"us-east"}`,
		"missing region":  `{"purpose":"x"}`,
		"unknown region":  `{"purpose":"x","region":"mars"}`,
		"wrong type":      `{"purpose":5,"region":"us-east"}`,
	} {
		if rec := h.create(h.adminToken, h.adminTenant, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	// None of the rejected forms created anything.
	rec := h.call(h.adminToken, http.MethodGet, "/api/admin/hosting-requests", "")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("pending after rejected forms = %q", rec.Body.String())
	}
	edge := `{"purpose":"` + strings.Repeat("é", 500) + `","region":"ap-southeast"}`
	if rec := h.create(h.adminToken, h.adminTenant, edge); rec.Code != http.StatusCreated {
		t.Fatalf("500-character purpose = %d %q", rec.Code, rec.Body.String())
	}
}

func TestHostingRequestNeedsOwnerOrAdminRole(t *testing.T) {
	h := newHostingEnv(t)
	h.svc.tenants = tenant.New(memberOnly{h.db})
	if rec := h.create(h.adminToken, h.adminTenant, `{"purpose":"x","region":"us-east"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member create = %d %q, want 403", rec.Code, rec.Body.String())
	}
	if rec := h.call(h.adminToken, http.MethodGet, "/api/tenants/"+itoa(h.adminTenant)+"/hosting-requests", ""); rec.Code != http.StatusOK {
		t.Fatalf("member read = %d %q, want 200", rec.Code, rec.Body.String())
	}
}

func TestHostingRequestRoutesRejectBadTenantIDsAndAnonymous(t *testing.T) {
	h := newHostingEnv(t)
	for _, id := range []string{"0", "-1", "abc", "99999"} {
		path := "/api/tenants/" + id + "/hosting-requests"
		if rec := h.call(h.adminToken, http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
		if rec := h.call(h.adminToken, http.MethodPost, path, `{"purpose":"x","region":"us-east"}`); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/tenants/1/hosting-requests"},
		{http.MethodPost, "/api/tenants/1/hosting-requests"},
		{http.MethodGet, "/api/admin/hosting-requests"},
		{http.MethodPost, "/api/admin/hosting-requests/1/approve"},
		{http.MethodPost, "/api/admin/hosting-requests/1/deny"},
	} {
		if rec := h.call("", target.method, target.path, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", target.method, target.path, rec.Code)
		}
	}
}

func TestCookieWritesToHostingRequestsNeedSameOrigin(t *testing.T) {
	h := newHostingEnv(t)
	b := h.browser()
	if rec := b.signIn(); b.session() == nil {
		t.Fatalf("sign-in = %d, no session cookie", rec.Code)
	}
	path := "/api/tenants/" + itoa(h.adminTenant) + "/hosting-requests"
	for name, hdr := range map[string]map[string]string{
		"no origin":    nil,
		"other origin": {"Origin": "https://evil.example"},
	} {
		if rec := b.do(http.MethodPost, path, hdr); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d %q, want 403", name, rec.Code, rec.Body.String())
		}
	}
	if rec := b.do(http.MethodPost, "/api/admin/hosting-requests/1/approve", nil); rec.Code != http.StatusForbidden {
		t.Errorf("admin approve without origin = %d, want 403", rec.Code)
	}
}

func TestPlatformAdminsAreOnlyThoseConfigured(t *testing.T) {
	h := newHostingEnv(t)
	created := h.mustCreate(h.bobToken, h.bobTenant)
	approve := "/api/admin/hosting-requests/" + itoa(created.ID) + "/approve"
	// bob's token carries admin-looking claims; he is still not an admin.
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/admin/hosting-requests"},
		{http.MethodPost, approve},
		{http.MethodPost, "/api/admin/hosting-requests/" + itoa(created.ID) + "/deny"},
	} {
		if rec := h.call(h.bobToken, target.method, target.path, ""); rec.Code != http.StatusForbidden {
			t.Errorf("bob %s %s = %d, want 403", target.method, target.path, rec.Code)
		}
	}
	// Same subject under another issuer is a different identity.
	h.svc.cfg.PlatformAdmins = map[string]struct{}{"https://other.example|" + h.idp.Subject: {}}
	if rec := h.call(h.adminToken, http.MethodGet, "/api/admin/hosting-requests", ""); rec.Code != http.StatusForbidden {
		t.Errorf("same subject, other issuer = %d, want 403", rec.Code)
	}
	// With no configured admins nobody is one.
	h.svc.cfg.PlatformAdmins = nil
	if rec := h.call(h.adminToken, http.MethodGet, "/api/admin/hosting-requests", ""); rec.Code != http.StatusForbidden {
		t.Errorf("no admins configured = %d, want 403", rec.Code)
	}
	if len(h.events.requests) != 0 {
		t.Fatalf("events = %+v", h.events.requests)
	}
}

func TestAdminListFiltersByState(t *testing.T) {
	h := newHostingEnv(t)
	first := h.mustCreate(h.adminToken, h.adminTenant)
	h.mustCreate(h.bobToken, h.bobTenant)
	if rec := h.call(h.adminToken, http.MethodPost, "/api/admin/hosting-requests/"+itoa(first.ID)+"/deny", ""); rec.Code != http.StatusOK {
		t.Fatalf("deny = %d %q", rec.Code, rec.Body.String())
	}
	if len(h.events.requests) != 0 {
		t.Fatalf("deny emitted %+v", h.events.requests)
	}
	count := func(query string) int {
		t.Helper()
		rec := h.call(h.adminToken, http.MethodGet, "/api/admin/hosting-requests"+query, "")
		var out []store.HostingRequest
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("list %q = %d %q", query, rec.Code, rec.Body.String())
		}
		return len(out)
	}
	if got := count(""); got != 1 {
		t.Errorf("default list = %d, want the 1 pending", got)
	}
	if got := count("?state=pending"); got != 1 {
		t.Errorf("pending = %d, want 1", got)
	}
	if got := count("?state=denied"); got != 1 {
		t.Errorf("denied = %d, want 1", got)
	}
	if got := count("?state=approved"); got != 0 {
		t.Errorf("approved = %d, want 0", got)
	}
	if rec := h.call(h.adminToken, http.MethodGet, "/api/admin/hosting-requests?state=bogus", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bogus state = %d, want 400", rec.Code)
	}
	// A denied tenant may ask again.
	if rec := h.create(h.adminToken, h.adminTenant, `{"purpose":"again","region":"us-west"}`); rec.Code != http.StatusCreated {
		t.Errorf("new request after denial = %d %q", rec.Code, rec.Body.String())
	}
}

func TestDecisionOnUnknownRequestIs404(t *testing.T) {
	h := newHostingEnv(t)
	for _, id := range []string{"99999", "0", "-3", "abc"} {
		for _, verb := range []string{"approve", "deny"} {
			if rec := h.call(h.adminToken, http.MethodPost, "/api/admin/hosting-requests/"+id+"/"+verb, ""); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404", verb, id, rec.Code)
			}
		}
	}
}

func TestApprovalSurvivesAFailingEventConsumer(t *testing.T) {
	h := newHostingEnv(t)
	h.events.err = errors.New("provisioner is down")
	created := h.mustCreate(h.adminToken, h.adminTenant)
	rec := h.call(h.adminToken, http.MethodPost, "/api/admin/hosting-requests/"+itoa(created.ID)+"/approve", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %q, want 200 despite the event failure", rec.Code, rec.Body.String())
	}
	if !strings.Contains(h.logs.String(), "hosting approval event failed") || !strings.Contains(h.logs.String(), "provisioner is down") {
		t.Fatalf("failure not logged: %q", h.logs.String())
	}
	rec = h.call(h.adminToken, http.MethodGet, "/api/tenants/"+itoa(h.adminTenant)+"/hosting-requests", "")
	var reads []store.HostingRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &reads); err != nil || len(reads) != 1 || reads[0].State != "approved" {
		t.Fatalf("state after failed event = %q, %v", rec.Body.String(), err)
	}
}

func TestApprovalWithoutAnEventConsumerStillWorks(t *testing.T) {
	h := newHostingEnv(t)
	h.svc.cfg.Events = nil
	created := h.mustCreate(h.adminToken, h.adminTenant)
	if rec := h.call(h.adminToken, http.MethodPost, "/api/admin/hosting-requests/"+itoa(created.ID)+"/approve", ""); rec.Code != http.StatusOK {
		t.Fatalf("approve = %d %q", rec.Code, rec.Body.String())
	}
}

type tenantJSON struct {
	ID int64 `json:"id"`
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

// ctxEvents records the context error the consumer sees.
type ctxEvents struct{ err error }

func (c *ctxEvents) HostingApproved(ctx context.Context, _ store.HostingRequest) error {
	c.err = ctx.Err()
	return nil
}

// The approval is already committed when the event fires, so an admin's
// browser disconnecting at that moment must not cancel the event: the
// provisioner would never hear of a server it owes.
func TestApprovalEventOutlivesTheRequest(t *testing.T) {
	e := newEnv(t)
	got := &ctxEvents{}
	e.svc.cfg.Events = got
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.svc.emitApproved(ctx, store.HostingRequest{ID: 1})
	if got.err != nil {
		t.Fatalf("event context err = %v, want a live context", got.err)
	}
}

// The request step is off unless appd runs with -hosting-requests: none of its
// routes exist, while the rest of the API still answers.
func TestHostingRequestAPIIs404WhenTheFlagIsOff(t *testing.T) {
	e := newEnvHosting(t, false)
	token := e.idp.AccessToken()
	if rec := bearerRequest(t, e.h, token, http.MethodGet, "/api/me", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/me = %d, the rest of the API must keep working", rec.Code)
	}
	tenantID := itoa(e.tenantOf(token))
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/tenants/" + tenantID + "/hosting-requests"},
		{http.MethodGet, "/api/tenants/" + tenantID + "/hosting-requests"},
		{http.MethodGet, "/api/admin/hosting-requests"},
		{http.MethodPost, "/api/admin/hosting-requests/1/approve"},
		{http.MethodPost, "/api/admin/hosting-requests/1/deny"},
	} {
		if rec := bearerRequest(t, e.h, token, route.method, route.path, `{"purpose":"x","region":"us-east"}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", route.method, route.path, rec.Code)
		}
	}
}
