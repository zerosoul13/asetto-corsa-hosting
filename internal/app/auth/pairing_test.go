package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// fakePairing is the waiting servers a test controls.
type fakePairing struct {
	mu      sync.Mutex
	pending map[string]agents.PendingPair
	claims  []fakeClaim
	failure error
}

type fakeClaim struct {
	code     string
	tenantID int64
	name     string
}

func newFakePairing() *fakePairing { return &fakePairing{pending: map[string]agents.PendingPair{}} }

func (f *fakePairing) LookupPair(code string) (agents.PendingPair, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pending[code]
	return p, ok
}

func (f *fakePairing) ClaimPair(_ context.Context, code string, tenantID int64, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.pending[code]; !ok {
		return "", agents.ErrInvalidCode
	}
	if f.failure != nil {
		return "", f.failure
	}
	delete(f.pending, code)
	f.claims = append(f.claims, fakeClaim{code, tenantID, name})
	return "agent-42", nil
}

func (f *fakePairing) claimed() []fakeClaim {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeClaim(nil), f.claims...)
}

type pairEnv struct {
	*teamEnv
	pairing  *fakePairing
	root     string // platform admin, not a member of the team
	team     int64  // alice owns it; bob is a member; carol is outside
	adminTok string // dave: admin role in the team
	dialled  time.Time
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	h := newTeamEnv(t)
	e := &pairEnv{teamEnv: h, pairing: newFakePairing(), dialled: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
	h.svc.cfg.Pairing = e.pairing
	e.root = h.tokenFor("root")
	h.svc.cfg.PlatformAdmins = map[string]struct{}{h.idp.Issuer + "|root": {}}
	e.team = h.createTeam(h.alice, "Pit crew").ID
	h.join(h.bob, h.alice, e.team)
	e.adminTok = h.tokenFor("dave")
	daveID := h.userID(e.adminTok)
	h.join(e.adminTok, h.alice, e.team)
	if err := h.db.SetMemberRole(t.Context(), e.team, daveID, "admin"); err != nil {
		t.Fatal(err)
	}
	e.pairing.pending["ABCD-EFGH"] = agents.PendingPair{Hostname: "gamebox", SourceIP: "203.0.113.5", DialledAt: e.dialled}
	return e
}

func (e *pairEnv) claim(token string, tenantID int64, body string) (int, string) {
	e.t.Helper()
	rec := e.do(token, http.MethodPost, "/api/tenants/"+itoa(tenantID)+"/servers/claim", body)
	return rec.Code, rec.Body.String()
}

func (e *pairEnv) lookup(token string, tenantID int64, body string) (int, string) {
	e.t.Helper()
	rec := e.do(token, http.MethodPost, "/api/tenants/"+itoa(tenantID)+"/servers/claim/lookup", body)
	return rec.Code, rec.Body.String()
}

const goodClaim = `{"code":"ABCD-EFGH","name":"  Race box "}`

func TestOwnerLooksUpThenClaimsIntoTheirTenant(t *testing.T) {
	e := newPairEnv(t)
	code, body := e.lookup(e.alice, e.team, `{"code":"ABCD-EFGH"}`)
	if code != http.StatusOK {
		t.Fatalf("lookup = %d %q", code, body)
	}
	var info struct {
		Hostname  string `json:"hostname"`
		SourceIP  string `json:"source_ip"`
		DialledAt string `json:"dialled_at"`
	}
	if err := json.Unmarshal([]byte(body), &info); err != nil {
		t.Fatal(err)
	}
	if info.Hostname != "gamebox" || info.SourceIP != "203.0.113.5" || info.DialledAt != "2026-12-12T09:00:00Z" {
		t.Fatalf("info = %+v", info)
	}
	if len(e.pairing.claimed()) != 0 {
		t.Fatal("lookup consumed the code")
	}
	rec := e.do(e.alice, http.MethodPost, "/api/tenants/"+itoa(e.team)+"/servers/claim", goodClaim)
	if rec.Code != http.StatusCreated || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("claim = %d %q, cache %q", rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"))
	}
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["id"] != "agent-42" || out["name"] != "Race box" || len(out) != 2 {
		t.Fatalf("claim body = %v, %v; the credential must never be in it", out, err)
	}
	if got := e.pairing.claimed(); len(got) != 1 || got[0] != (fakeClaim{"ABCD-EFGH", e.team, "Race box"}) {
		t.Fatalf("claims = %+v", got)
	}
}

func TestClaimAuthorization(t *testing.T) {
	for name, tc := range map[string]struct {
		token func(*pairEnv) string
		want  int
	}{
		"owner":                   {func(e *pairEnv) string { return e.alice }, http.StatusCreated},
		"platform admin, outside": {func(e *pairEnv) string { return e.root }, http.StatusCreated},
		"team admin role":         {func(e *pairEnv) string { return e.adminTok }, http.StatusForbidden},
		"plain member":            {func(e *pairEnv) string { return e.bob }, http.StatusForbidden},
		"non-member":              {func(e *pairEnv) string { return e.carol }, http.StatusNotFound},
		"anonymous":               {func(*pairEnv) string { return "" }, http.StatusUnauthorized},
	} {
		for _, step := range []string{"lookup", "claim"} {
			t.Run(name+"/"+step, func(t *testing.T) {
				e := newPairEnv(t)
				var code int
				want := tc.want
				if step == "claim" {
					code, _ = e.claim(tc.token(e), e.team, goodClaim)
				} else {
					code, _ = e.lookup(tc.token(e), e.team, `{"code":"ABCD-EFGH"}`)
					if want == http.StatusCreated {
						want = http.StatusOK
					}
				}
				if code != want {
					t.Fatalf("status = %d, want %d", code, want)
				}
				if want >= 400 && len(e.pairing.claimed()) != 0 {
					t.Fatal("a refused caller still claimed")
				}
			})
		}
	}
}

func TestClaimRefusesUnknownTenantsAndBadIDs(t *testing.T) {
	e := newPairEnv(t)
	for _, path := range []string{"/api/tenants/99999/servers/claim", "/api/tenants/0/servers/claim", "/api/tenants/abc/servers/claim", "/api/tenants/-3/servers/claim"} {
		for _, tok := range []string{e.root, e.alice} {
			if rec := e.do(tok, http.MethodPost, path, goodClaim); rec.Code != http.StatusNotFound {
				t.Errorf("%s: status = %d, want 404", path, rec.Code)
			}
		}
	}
	if len(e.pairing.claimed()) != 0 {
		t.Fatal("claimed into a tenant that does not exist")
	}
}

func TestWrongExpiredAndUsedCodesGiveOneGenericAnswer(t *testing.T) {
	e := newPairEnv(t)
	if code, _ := e.claim(e.alice, e.team, goodClaim); code != http.StatusCreated {
		t.Fatal("setup claim failed")
	}
	var statuses, bodies []string
	for _, c := range []string{"ZZZZ-ZZZZ", "ABCD-EFGH" /* used */, "", "x"} {
		code, body := e.claim(e.alice, e.team, `{"code":"`+c+`","name":"n"}`)
		statuses = append(statuses, itoa(int64(code)))
		bodies = append(bodies, body)
		lcode, lbody := e.lookup(e.alice, e.team, `{"code":"`+c+`"}`)
		if lcode != code || lbody != body {
			t.Fatalf("lookup answers differ from claim for %q: %d %q vs %d %q", c, lcode, lbody, code, body)
		}
	}
	for i := range bodies {
		if statuses[i] != "404" || bodies[i] != bodies[0] || !strings.Contains(bodies[i], "invalid or expired code") {
			t.Fatalf("answers differ: %v %q", statuses, bodies)
		}
	}
}

func TestClaimValidatesBeforeSpendingTheCode(t *testing.T) {
	e := newPairEnv(t)
	for name, body := range map[string]string{
		"no name":       `{"code":"ABCD-EFGH"}`,
		"blank name":    `{"code":"ABCD-EFGH","name":"   "}`,
		"long name":     `{"code":"ABCD-EFGH","name":"` + strings.Repeat("n", 65) + `"}`,
		"unknown field": `{"code":"ABCD-EFGH","name":"n","tenant":1}`,
		"not json":      `code=ABCD-EFGH`,
		"two objects":   goodClaim + goodClaim,
	} {
		if code, _ := e.claim(e.alice, e.team, body); code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, code)
		}
	}
	if _, ok := e.pairing.LookupPair("ABCD-EFGH"); !ok {
		t.Fatal("a rejected request spent the code")
	}
}

func TestMalformedBodyDoesNotRevealTheTenantToStrangers(t *testing.T) {
	e := newPairEnv(t)
	if code, _ := e.claim(e.carol, e.team, `code=ABCD-EFGH`); code != http.StatusNotFound {
		t.Fatalf("stranger with a bad body: status = %d, want 404", code)
	}
	if code, _ := e.lookup(e.bob, e.team, `not json`); code != http.StatusForbidden {
		t.Fatalf("member with a bad body: status = %d, want 403", code)
	}
}

func TestDeliveryAndMintFailuresAreNotInvalidCodes(t *testing.T) {
	e := newPairEnv(t)
	e.pairing.failure = agents.ErrPairDelivery
	code, body := e.claim(e.alice, e.team, goodClaim)
	if code != http.StatusBadGateway || !strings.Contains(body, "new code") {
		t.Fatalf("delivery failure = %d %q", code, body)
	}
	e.pairing.failure = errors.New("pairing: disk full: /var/lib/appd/secret.db")
	code, body = e.claim(e.alice, e.team, goodClaim)
	if code != http.StatusInternalServerError || strings.Contains(body, "disk") || strings.Contains(body, "/var") {
		t.Fatalf("internal failure = %d %q; it must not leak the cause", code, body)
	}
}

func TestClaimAttemptsAreRateLimitedPerUser(t *testing.T) {
	e := newPairEnv(t)
	body := `{"code":"NOPE-NOPE","name":"n"}`
	limited := 0
	for range 40 {
		if code, _ := e.claim(e.alice, e.team, body); code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("40 guesses in a row were never limited")
	}
	// Lookups share the budget: guessing through them is no cheaper.
	if code, _ := e.lookup(e.alice, e.team, body); code != http.StatusTooManyRequests {
		t.Fatalf("lookup while limited = %d, want 429", code)
	}
	// And the limit is per user, not global.
	if code, _ := e.claim(e.root, e.team, goodClaim); code != http.StatusCreated {
		t.Fatalf("another user = %d, want 201", code)
	}
	// A non-member burning their own budget does not touch the owner's.
	for range 40 {
		e.claim(e.carol, e.team, body)
	}
	if code, _ := e.lookup(e.bob, e.team, `{"code":"ABCD-EFGH"}`); code == http.StatusTooManyRequests {
		t.Fatal("bob was limited by carol's attempts")
	}
}

func TestPairingRoutesAreOffWithoutAChannelAndNeverLogTheCode(t *testing.T) {
	e := newPairEnv(t)
	e.claim(e.alice, e.team, goodClaim)
	e.lookup(e.alice, e.team, `{"code":"WXYZ-WXYZ"}`)
	if strings.Contains(e.logs.String(), "ABCD") || strings.Contains(e.logs.String(), "WXYZ") {
		t.Fatalf("a pairing code reached the logs: %s", e.logs.String())
	}
	e.svc.cfg.Pairing = nil
	if code, _ := e.claim(e.alice, e.team, goodClaim); code != http.StatusNotFound {
		t.Fatalf("claim without a channel = %d, want 404", code)
	}
	if code, _ := e.lookup(e.alice, e.team, goodClaim); code != http.StatusNotFound {
		t.Fatalf("lookup without a channel = %d, want 404", code)
	}
}

// LookupPair and ClaimPair are what the portal calls, so they carry the
// authorization, the attempt budget and the generic error themselves.
func TestPairMethodsAuthorizeAndAnswerGenerically(t *testing.T) {
	e := newPairEnv(t)
	user := func(subject string, id int64) store.User {
		return store.User{ID: id, Issuer: e.idp.Issuer, Subject: subject}
	}
	owner, member, stranger := user("alice", e.aliceID), user("bob", e.bobID), user("carol", e.carolID)
	root := user("root", e.userID(e.root))
	ctx := t.Context()

	tests := []struct {
		name string
		who  store.User
		team int64
		code string
		want error
	}{
		{"owner", owner, e.team, "ABCD-EFGH", nil},
		{"platform admin outside the team", root, e.team, "ABCD-EFGH", nil},
		{"member", member, e.team, "ABCD-EFGH", tenant.ErrForbidden},
		{"stranger", stranger, e.team, "ABCD-EFGH", store.ErrNotFound},
		{"admin on a missing tenant", root, 9999, "ABCD-EFGH", store.ErrNotFound},
		{"wrong code", owner, e.team, "NOPE-NOPE", agents.ErrInvalidCode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := e.svc.LookupPair(ctx, tt.who, tt.team, tt.code)
			if !errors.Is(err, tt.want) || (tt.want == nil && info.Hostname != "gamebox") {
				t.Errorf("LookupPair = %+v, %v; want %v", info, err, tt.want)
			}
			_, err = e.svc.ClaimPair(ctx, tt.who, tt.team, "WRONG-CODE", "box")
			if tt.want == nil || errors.Is(tt.want, agents.ErrInvalidCode) {
				tt.want = agents.ErrInvalidCode
			}
			if !errors.Is(err, tt.want) {
				t.Errorf("ClaimPair with a wrong code = %v, want %v", err, tt.want)
			}
		})
	}
	if len(e.pairing.claimed()) != 0 {
		t.Error("a refused call claimed a server")
	}
}

func TestClaimPairValidatesTheNameAndSpendsOneBudget(t *testing.T) {
	e := newPairEnv(t)
	owner := store.User{ID: e.aliceID, Issuer: e.idp.Issuer, Subject: "alice"}
	if _, err := e.svc.ClaimPair(t.Context(), owner, e.team, "ABCD-EFGH", "  "); !errors.Is(err, ErrInvalidServerName) {
		t.Fatalf("blank name = %v", err)
	}
	id, err := e.svc.ClaimPair(t.Context(), owner, e.team, "ABCD-EFGH", "  Race box ")
	if err != nil || id != "agent-42" {
		t.Fatalf("claim = %q, %v", id, err)
	}
	if got := e.pairing.claimed(); len(got) != 1 || got[0].name != "Race box" || got[0].tenantID != e.team {
		t.Fatalf("claims = %+v", got)
	}
	var limited error
	for range 40 {
		if _, limited = e.svc.LookupPair(t.Context(), owner, e.team, "NOPE-NOPE"); errors.Is(limited, ErrPairRateLimited) {
			break
		}
	}
	if !errors.Is(limited, ErrPairRateLimited) {
		t.Fatalf("40 lookups were never limited: %v", limited)
	}
	if _, err = e.svc.ClaimPair(t.Context(), owner, e.team, "ABCD-EFGH", "x"); !errors.Is(err, ErrPairRateLimited) {
		t.Errorf("claim while limited = %v", err)
	}
}

func TestPairMethodsAreOffWithoutAChannel(t *testing.T) {
	e := newPairEnv(t)
	e.svc.cfg.Pairing = nil
	owner := store.User{ID: e.aliceID, Issuer: e.idp.Issuer, Subject: "alice"}
	if _, err := e.svc.LookupPair(t.Context(), owner, e.team, "ABCD-EFGH"); !errors.Is(err, ErrPairingOff) {
		t.Errorf("LookupPair = %v", err)
	}
}
