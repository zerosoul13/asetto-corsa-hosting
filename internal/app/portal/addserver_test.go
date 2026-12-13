package portal_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const waitingCode = "ABCD-EFGH"

// fakePairs is the servers waiting behind a code. A claim stores a real agent,
// as agents.Service does, so a test can see whose it became.
type fakePairs struct {
	mu      sync.Mutex
	db      *store.Store
	pending map[string]agents.PendingPair
	failure error
}

func (f *fakePairs) LookupPair(code string) (agents.PendingPair, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pending[code]
	return p, ok
}

func (f *fakePairs) ClaimPair(ctx context.Context, code string, tenantID int64, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.pending[code]; !ok {
		return "", agents.ErrInvalidCode
	}
	if f.failure != nil {
		return "", f.failure
	}
	delete(f.pending, code)
	err := f.db.CreateAgent(ctx, store.Agent{
		ID: "agent-1", Name: name, SecretHash: []byte{1}, TenantID: tenantID, CreatedAt: time.Now(),
	})
	return "agent-1", err
}

// pairEnv is the portal with pairing wired and one server waiting.
type pairEnv struct {
	*env
	pairs *fakePairs
}

var dialledAt = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

func newPairEnv(t *testing.T, member bool, edits ...configure) *pairEnv {
	t.Helper()
	pairs := &fakePairs{pending: map[string]agents.PendingPair{
		waitingCode: {Hostname: "gamebox", SourceIP: "203.0.113.5", DialledAt: dialledAt},
	}}
	wire := func(c *auth.Config, _ *authtest.Provider) { c.Pairing = pairs }
	e := newEnv(t, member, append([]configure{wire}, edits...)...)
	pairs.db = e.db
	return &pairEnv{env: e, pairs: pairs}
}

func TestAddServerButtonIsOfferedToOwnersOnly(t *testing.T) {
	tests := []struct {
		name   string
		member bool
		edits  []configure
		want   bool
	}{
		{"owner", false, nil, true},
		{"platform admin who is only a member", true, []configure{asPlatformAdmin(nil)}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newPairEnv(t, tt.member, tt.edits...)
			_, body := e.get("/portal/servers", nil)
			if got := strings.Contains(body, `href="/portal/servers/add?tenant=1"`); got != tt.want {
				t.Errorf("Add server link shown = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAddServerPageExplainsAndAsksForTheCode(t *testing.T) {
	e := newPairEnv(t, false)
	code, body := e.get("/portal/servers/add", nil)
	if code != http.StatusOK {
		t.Fatalf("GET add = %d", code)
	}
	for _, want := range []string{"-agent", `for="code"`, `autocomplete="off"`, `inputmode="text"`, "autofocus",
		`action="/portal/servers/add?tenant=1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestLookupShowsWhatTheServerSaidAndDoesNotSpendTheCode(t *testing.T) {
	e := newPairEnv(t, false)
	rec := e.post("/portal/servers/add?tenant=1", url.Values{"code": {waitingCode}}, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("lookup = %d %q", rec.Code, body)
	}
	for _, want := range []string{"gamebox", "203.0.113.5", dialledAt.Format(time.RFC3339), "Only claim if you recognise this address",
		`name="code" value="` + waitingCode + `"`, `name="name" type="text" value="gamebox"`, "Claim", "not verified"} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm page lacks %q", want)
		}
	}
	if _, ok := e.pairs.LookupPair(waitingCode); !ok {
		t.Error("lookup spent the code")
	}
}

func TestBadCodeGetsOneGenericError(t *testing.T) {
	e := newPairEnv(t, false)
	for _, code := range []string{"ZZZZ-ZZZZ", "", "  "} {
		rec := e.post("/portal/servers/add?tenant=1", url.Values{"code": {code}}, nil)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "That code is invalid or expired.") {
			t.Errorf("code %q = %d %q", code, rec.Code, rec.Body.String())
		}
	}
	rec := e.post("/portal/servers/claim?tenant=1", url.Values{"code": {"ZZZZ-ZZZZ"}, "name": {"x"}}, nil)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "That code is invalid or expired.") {
		t.Errorf("claim with a bad code = %d", rec.Code)
	}
}

func TestClaimBindsTheServerToTheTenantAndRedirects(t *testing.T) {
	e := newPairEnv(t, false)
	rec := e.post("/portal/servers/claim?tenant=1", url.Values{"code": {waitingCode}, "name": {"  Race box "}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers?tenant=1&added=1" {
		t.Fatalf("claim = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	a, err := e.db.AgentByID(t.Context(), "agent-1")
	if err != nil || a.TenantID != 1 || a.Name != "Race box" {
		t.Fatalf("agent = %+v, %v", a, err)
	}
	_, body := e.get(rec.Header().Get("Location"), nil)
	if !strings.Contains(body, "Server claimed") || !strings.Contains(body, "Race box") {
		t.Errorf("Servers page after the claim = %q", body)
	}
	if _, ok := e.pairs.LookupPair(waitingCode); ok {
		t.Error("the code is still good after the claim")
	}
}

func TestClaimWithABadNameShowsTheConfirmPageAgain(t *testing.T) {
	e := newPairEnv(t, false)
	rec := e.post("/portal/servers/claim?tenant=1", url.Values{"code": {waitingCode}, "name": {"   "}}, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Name must contain 1 to 64 characters.") || !strings.Contains(body, "gamebox") {
		t.Fatalf("bad name = %d %q", rec.Code, body)
	}
	if _, ok := e.pairs.LookupPair(waitingCode); !ok {
		t.Error("a refused name spent the code")
	}
}

func TestRealMemberDoesNotSeeTheButtonAndCannotAdd(t *testing.T) {
	e := newPairEnv(t, false)
	team := e.newTeamAs(e.cookie, "Pit crew")
	q := "?tenant=" + strconv.FormatInt(team, 10)
	bob := e.membersWith(team, "Bob")[0]

	if code, body := e.pageAs(bob, "/portal/servers"+q); code != http.StatusOK || strings.Contains(body, "/portal/servers/add") {
		t.Errorf("member Servers page = %d, offers Add server: %v", code, strings.Contains(body, "/portal/servers/add"))
	}
	if code, _ := e.pageAs(bob, "/portal/servers/add"+q); code != http.StatusForbidden {
		t.Errorf("GET add as member = %d", code)
	}
	for _, path := range []string{"/portal/servers/add", "/portal/servers/claim"} {
		rec := e.postAs(bob, path+q, url.Values{"code": {waitingCode}, "name": {"x"}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s as member = %d", path, rec.Code)
		}
	}
	if _, ok := e.pairs.LookupPair(waitingCode); !ok {
		t.Error("a member spent the code")
	}
	// The owner of that team can.
	if rec := e.post("/portal/servers/claim"+q, url.Values{"code": {waitingCode}, "name": {"x"}}, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("owner claim into the team = %d", rec.Code)
	}
	if a, err := e.db.AgentByID(t.Context(), "agent-1"); err != nil || a.TenantID != team {
		t.Errorf("agent = %+v, %v; want tenant %d", a, err, team)
	}
}

func TestNonMemberGetsNotFound(t *testing.T) {
	e := newPairEnv(t, false)
	team := e.newTeamAs(e.cookie, "Pit crew")
	q := "?tenant=" + strconv.FormatInt(team, 10)
	carol := e.signInAs("carol", "Carol")

	if code, _ := e.pageAs(carol, "/portal/servers/add"+q); code != http.StatusNotFound {
		t.Errorf("GET add for a stranger = %d", code)
	}
	for _, path := range []string{"/portal/servers/add", "/portal/servers/claim"} {
		rec := e.postAs(carol, path+q, url.Values{"code": {waitingCode}, "name": {"x"}})
		if rec.Code != http.StatusNotFound {
			t.Errorf("POST %s for a stranger = %d", path, rec.Code)
		}
	}
	if _, ok := e.pairs.LookupPair(waitingCode); !ok {
		t.Error("a stranger spent the code")
	}
}

func TestAddServerPostWithoutSameOriginIsRejected(t *testing.T) {
	e := newPairEnv(t, false)
	for _, path := range []string{"/portal/servers/add?tenant=1", "/portal/servers/claim?tenant=1"} {
		for _, origin := range []string{"", "https://evil.example"} {
			rec := e.post(path, url.Values{"code": {waitingCode}, "name": {"x"}}, map[string]string{"Origin": origin})
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST %s with origin %q = %d", path, origin, rec.Code)
			}
		}
	}
	if _, ok := e.pairs.LookupPair(waitingCode); !ok {
		t.Error("a cross-origin post spent the code")
	}
}

func TestAddServerAttemptsShareTheAPILimit(t *testing.T) {
	e := newPairEnv(t, false)
	var last *http.Response
	for range 25 {
		rec := e.post("/portal/servers/add?tenant=1", url.Values{"code": {"ZZZZ-ZZZZ"}}, nil)
		last = rec.Result()
		if rec.Code == http.StatusTooManyRequests {
			break
		}
	}
	if last.StatusCode != http.StatusTooManyRequests || last.Header.Get("Retry-After") == "" {
		t.Fatalf("after many attempts = %d", last.StatusCode)
	}
}

func TestClaimDeliveryFailureIsReported(t *testing.T) {
	e := newPairEnv(t, false)
	e.pairs.failure = agents.ErrPairDelivery
	rec := e.post("/portal/servers/claim?tenant=1", url.Values{"code": {waitingCode}, "name": {"box"}}, nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "did not receive its credential") {
		t.Errorf("delivery failure = %d %q", rec.Code, rec.Body.String())
	}
}
