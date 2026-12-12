package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// teamEnv is an env with three signed-in users: alice, bob and carol, none of
// whom has formed or joined a team yet.
type teamEnv struct {
	*env

	alice         string // bearer tokens
	bob           string
	carol         string
	aliceID       int64
	bobID         int64
	carolID       int64
	alicePersonal int64
}

// tokenFor signs a long-lived access token for subject, so a test may move the
// clock across an invitation's seven-day life without expiring the token.
func (e *env) tokenFor(subject string) string {
	e.t.Helper()
	return e.idp.Sign(authtest.TokenSpec{
		Audience: authtest.AccessAudience, Subject: subject,
		Email: subject + "@example.com", Name: subject,
		Expires: time.Now().Add(30 * 24 * time.Hour),
	})
}

// userID returns the signed-in user's id, creating their personal tenant.
func (e *env) userID(token string) int64 {
	e.t.Helper()
	rec := bearerRequest(e.t, e.h, token, http.MethodGet, "/api/me", "")
	var m me
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &m) != nil || m.ID == 0 {
		e.t.Fatalf("me = %d %q", rec.Code, rec.Body.String())
	}
	return m.ID
}

func newTeamEnv(t *testing.T) *teamEnv {
	t.Helper()
	e := newEnv(t)
	h := &teamEnv{env: e}
	h.alice, h.bob, h.carol = e.tokenFor("alice"), e.tokenFor("bob"), e.tokenFor("carol")
	h.aliceID, h.bobID, h.carolID = e.userID(h.alice), e.userID(h.bob), e.userID(h.carol)
	// Captured before any team exists: each user has exactly their personal
	// tenant at this point.
	h.alicePersonal = e.tenantOf(h.alice)
	return h
}

func teamURL(id int64) string { return "/api/teams/" + itoa(id) }

func memberURL(teamID, userID int64) string {
	return teamURL(teamID) + "/members/" + itoa(userID)
}

func (h *teamEnv) do(token, method, target, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	return bearerRequest(h.t, h.h, token, method, target, body)
}

func (h *teamEnv) createTeam(token, name string) tenant.Tenant {
	h.t.Helper()
	rec := h.do(token, http.MethodPost, "/api/teams", `{"name":`+strconv.Quote(name)+`}`)
	if rec.Code != http.StatusCreated {
		h.t.Fatalf("create team = %d %q", rec.Code, rec.Body.String())
	}
	var team tenant.Tenant
	if err := json.Unmarshal(rec.Body.Bytes(), &team); err != nil {
		h.t.Fatal(err)
	}
	return team
}

func (h *teamEnv) invite(token string, teamID int64) tenant.Invite {
	h.t.Helper()
	rec := h.do(token, http.MethodPost, teamURL(teamID)+"/invites", "")
	if rec.Code != http.StatusCreated {
		h.t.Fatalf("create invite = %d %q", rec.Code, rec.Body.String())
	}
	var invite tenant.Invite
	if err := json.Unmarshal(rec.Body.Bytes(), &invite); err != nil {
		h.t.Fatal(err)
	}
	return invite
}

func (h *teamEnv) accept(token, inviteToken string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.do(token, http.MethodPost, "/api/invites/accept", `{"token":`+strconv.Quote(inviteToken)+`}`)
}

// join adds invitee to the team through a real invitation.
func (h *teamEnv) join(invitee, owner string, teamID int64) {
	h.t.Helper()
	if rec := h.accept(invitee, h.invite(owner, teamID).Token); rec.Code != http.StatusOK {
		h.t.Fatalf("accept invite = %d %q", rec.Code, rec.Body.String())
	}
}

func (h *teamEnv) members(token string, teamID int64) []store.TeamMember {
	h.t.Helper()
	rec := h.do(token, http.MethodGet, teamURL(teamID)+"/members", "")
	if rec.Code != http.StatusOK {
		h.t.Fatalf("members = %d %q", rec.Code, rec.Body.String())
	}
	var out []store.TeamMember
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// roleOf returns the stored role of userID in the members listing, or "" when
// they are not a member.
func (h *teamEnv) roleOf(token string, teamID, userID int64) string {
	h.t.Helper()
	for _, m := range h.members(token, teamID) {
		if m.UserID == userID {
			return m.Role
		}
	}
	return ""
}

// inviteHashes reads the stored invite token hashes directly, the way a
// database leak would show them.
func (h *teamEnv) inviteHashes() [][]byte {
	h.t.Helper()
	db, err := sql.Open("sqlite", h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(context.Background(), `SELECT token_hash FROM team_invites`)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out [][]byte
	for rows.Next() {
		var hash []byte
		if err = rows.Scan(&hash); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, hash)
	}
	if err = rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestCreateTeamMakesTheCallerOwner(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "  Friday Squad  ")
	if team.ID == 0 || team.Name != "Friday Squad" || team.Kind != "team" || team.Role != "owner" {
		t.Fatalf("team = %+v", team)
	}
	members := h.members(h.alice, team.ID)
	if len(members) != 1 || members[0].UserID != h.aliceID || members[0].Role != "owner" || members[0].Name != "alice" {
		t.Fatalf("members = %+v", members)
	}
	// The owner's tenant list now holds the personal tenant and the team.
	rec := h.do(h.alice, http.MethodGet, "/api/tenants", "")
	var tenants []tenant.Tenant
	if err := json.Unmarshal(rec.Body.Bytes(), &tenants); err != nil || len(tenants) != 2 {
		t.Fatalf("tenants = %q, %v", rec.Body.String(), err)
	}
}

func TestCreateTeamRejectsBadJSONAndNames(t *testing.T) {
	h := newTeamEnv(t)
	for name, body := range map[string]string{
		"unknown field": `{"name":"x","kind":"personal","role":"owner"}`,
		"empty body":    ``,
		"not an object": `[]`,
		"trailing":      `{"name":"x"}{"name":"y"}`,
		"missing name":  `{}`,
		"blank name":    `{"name":"   "}`,
		"too long":      `{"name":"` + strings.Repeat("a", 65) + `"}`,
		"wrong type":    `{"name":7}`,
	} {
		if rec := h.do(h.alice, http.MethodPost, "/api/teams", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if rec := h.do(h.alice, http.MethodPost, "/api/teams", `{"name":"`+strings.Repeat("é", 64)+`"}`); rec.Code != http.StatusCreated {
		t.Fatalf("64-character name = %d %q", rec.Code, rec.Body.String())
	}
	// Only the accepted form created a team.
	rec := h.do(h.alice, http.MethodGet, "/api/tenants", "")
	var tenants []tenant.Tenant
	if err := json.Unmarshal(rec.Body.Bytes(), &tenants); err != nil || len(tenants) != 2 {
		t.Fatalf("tenants after rejected forms = %q, %v", rec.Body.String(), err)
	}
}

func TestNonMemberGetsNotFoundOnEveryTeamEndpoint(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	h.join(h.bob, h.alice, team.ID)
	for _, target := range []struct{ method, path, body string }{
		{http.MethodPatch, teamURL(team.ID), `{"name":"Hijacked"}`},
		{http.MethodDelete, teamURL(team.ID), ""},
		{http.MethodPost, teamURL(team.ID) + "/invites", ""},
		{http.MethodGet, teamURL(team.ID) + "/members", ""},
		{http.MethodDelete, memberURL(team.ID, h.bobID), ""},
		{http.MethodPatch, memberURL(team.ID, h.bobID), `{"role":"admin"}`},
		{http.MethodPost, teamURL(team.ID) + "/transfer", `{"user_id":` + itoa(h.carolID) + `}`},
	} {
		if rec := h.do(h.carol, target.method, target.path, target.body); rec.Code != http.StatusNotFound {
			t.Errorf("non-member %s %s = %d %q, want 404", target.method, target.path, rec.Code, rec.Body.String())
		}
	}
	// Someone else's personal tenant is just as invisible.
	for _, target := range []struct{ method, path, body string }{
		{http.MethodPatch, teamURL(h.alicePersonal), `{"name":"Mine"}`},
		{http.MethodDelete, teamURL(h.alicePersonal), ""},
		{http.MethodPost, teamURL(h.alicePersonal) + "/invites", ""},
		{http.MethodGet, teamURL(h.alicePersonal) + "/members", ""},
	} {
		if rec := h.do(h.carol, target.method, target.path, target.body); rec.Code != http.StatusNotFound {
			t.Errorf("non-member %s %s = %d, want 404", target.method, target.path, rec.Code)
		}
	}
	if got := h.roleOf(h.alice, team.ID, h.bobID); got != "member" {
		t.Fatalf("bob's role = %q, want member", got)
	}
}

func TestMemberGetsForbiddenOnAdminActions(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	h.join(h.bob, h.alice, team.ID)
	h.join(h.carol, h.alice, team.ID)

	for _, target := range []struct{ method, path, body string }{
		{http.MethodPatch, teamURL(team.ID), `{"name":"Bob's"}`},
		{http.MethodDelete, teamURL(team.ID), ""},
		{http.MethodPost, teamURL(team.ID) + "/invites", ""},
		{http.MethodDelete, memberURL(team.ID, h.carolID), ""},
		{http.MethodPatch, memberURL(team.ID, h.carolID), `{"role":"admin"}`},
		{http.MethodPost, teamURL(team.ID) + "/transfer", `{"user_id":` + itoa(h.bobID) + `}`},
	} {
		if rec := h.do(h.bob, target.method, target.path, target.body); rec.Code != http.StatusForbidden {
			t.Errorf("member %s %s = %d %q, want 403", target.method, target.path, rec.Code, rec.Body.String())
		}
	}
	// A member may read the roster and leave.
	if got := h.members(h.bob, team.ID); len(got) != 3 {
		t.Fatalf("members = %+v", got)
	}
	if rec := h.do(h.bob, http.MethodDelete, memberURL(team.ID, h.bobID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("member leaving = %d %q", rec.Code, rec.Body.String())
	}
	if got := h.roleOf(h.alice, team.ID, h.bobID); got != "" {
		t.Fatalf("bob is still a member: %q", got)
	}
}

func TestAdminMayRenameButNotDeleteTheTeam(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	h.join(h.bob, h.alice, team.ID)
	if rec := h.do(h.alice, http.MethodPatch, memberURL(team.ID, h.bobID), `{"role":"admin"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("promote bob = %d %q", rec.Code, rec.Body.String())
	}
	rec := h.do(h.bob, http.MethodPatch, teamURL(team.ID), `{"name":"Renamed"}`)
	var renamed tenant.Tenant
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &renamed) != nil || renamed.Name != "Renamed" {
		t.Fatalf("admin rename = %d %q", rec.Code, rec.Body.String())
	}
	if renamed.Role != "admin" || renamed.Kind != "team" {
		t.Fatalf("renamed = %+v", renamed)
	}
	if rec = h.do(h.bob, http.MethodDelete, teamURL(team.ID), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("admin deleting = %d %q, want 403", rec.Code, rec.Body.String())
	}
}

func TestInviteAcceptIsSingleUseAndExpires(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")

	if rec := h.accept(h.carol, "not-a-real-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown token = %d %q, want 404", rec.Code, rec.Body.String())
	}
	invite := h.invite(h.alice, team.ID)
	rec := h.accept(h.bob, invite.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("first accept = %d %q", rec.Code, rec.Body.String())
	}
	var joined map[string]int64
	if err := json.Unmarshal(rec.Body.Bytes(), &joined); err != nil || joined["tenant_id"] != team.ID {
		t.Fatalf("accept body = %q, %v", rec.Body.String(), err)
	}
	if got := h.roleOf(h.alice, team.ID, h.bobID); got != "member" {
		t.Fatalf("joined role = %q, want member", got)
	}
	// Second use, by the same or another user, is the same 404.
	if rec = h.accept(h.bob, invite.Token); rec.Code != http.StatusNotFound {
		t.Fatalf("second use = %d %q, want 404", rec.Code, rec.Body.String())
	}
	if rec = h.accept(h.carol, invite.Token); rec.Code != http.StatusNotFound {
		t.Fatalf("used token for another user = %d %q, want 404", rec.Code, rec.Body.String())
	}
	// An existing member cannot join again: 409, and the invite is not spent.
	again := h.invite(h.alice, team.ID)
	if rec = h.accept(h.bob, again.Token); rec.Code != http.StatusConflict {
		t.Fatalf("existing member = %d %q, want 409", rec.Code, rec.Body.String())
	}
	if rec = h.accept(h.carol, again.Token); rec.Code != http.StatusOK {
		t.Fatalf("invite spent by a refused join = %d %q", rec.Code, rec.Body.String())
	}
	// Expired: seven days and a second later the invitation is dead.
	expiring := h.invite(h.alice, team.ID)
	h.clock.advance(tenant.InviteTTL + time.Second)
	if rec = h.accept(h.carol, expiring.Token); rec.Code != http.StatusNotFound {
		t.Fatalf("expired token = %d %q, want 404", rec.Code, rec.Body.String())
	}
}

func TestInviteStoresOnlyTheTokenHash(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	invite := h.invite(h.alice, team.ID)

	if len(invite.Token) != 43 {
		t.Fatalf("token %q is %d characters, want 43 for 32 random bytes", invite.Token, len(invite.Token))
	}
	if _, err := base64.RawURLEncoding.DecodeString(invite.Token); err != nil {
		t.Fatalf("token %q is not base64url: %v", invite.Token, err)
	}
	if got := invite.ExpiresAt.Sub(h.clock.Now()); got <= tenant.InviteTTL-time.Minute || got > tenant.InviteTTL {
		t.Fatalf("expiry is %v away, want about %v", got, tenant.InviteTTL)
	}
	want := sha256.Sum256([]byte(invite.Token))
	found := false
	for _, hash := range h.inviteHashes() {
		if string(hash) == invite.Token {
			t.Fatal("the raw token is stored in the invites table")
		}
		if string(hash) == string(want[:]) {
			found = true
		}
	}
	if !found {
		t.Fatal("no invite row holds the SHA-256 of the token")
	}
	// The token is shown once and never logged.
	if strings.Contains(h.logs.String(), invite.Token) {
		t.Fatalf("the invite token reached the log: %q", h.logs.String())
	}
}

func TestAdminCannotRemoveTheOwnerOrAnotherAdmin(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	h.join(h.bob, h.alice, team.ID)
	h.join(h.carol, h.alice, team.ID)
	for _, user := range []int64{h.bobID, h.carolID} {
		if rec := h.do(h.alice, http.MethodPatch, memberURL(team.ID, user), `{"role":"admin"}`); rec.Code != http.StatusNoContent {
			t.Fatalf("promote %d = %d %q", user, rec.Code, rec.Body.String())
		}
	}
	// An admin cannot remove the owner, nor another admin.
	for _, target := range []int64{h.aliceID, h.carolID} {
		if rec := h.do(h.bob, http.MethodDelete, memberURL(team.ID, target), ""); rec.Code != http.StatusForbidden {
			t.Errorf("admin removing %d = %d %q, want 403", target, rec.Code, rec.Body.String())
		}
	}
	// Demoted to member, carol is removable by an admin.
	if rec := h.do(h.alice, http.MethodPatch, memberURL(team.ID, h.carolID), `{"role":"member"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("demote carol = %d", rec.Code)
	}
	if rec := h.do(h.bob, http.MethodDelete, memberURL(team.ID, h.carolID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("admin removing a member = %d %q", rec.Code, rec.Body.String())
	}
	// An admin may still leave on their own.
	if rec := h.do(h.bob, http.MethodDelete, memberURL(team.ID, h.bobID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("admin leaving = %d %q", rec.Code, rec.Body.String())
	}
}

func TestOwnerCannotLeaveWithoutTransferring(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	h.join(h.bob, h.alice, team.ID)

	if rec := h.do(h.alice, http.MethodDelete, memberURL(team.ID, h.aliceID), ""); rec.Code != http.StatusConflict {
		t.Fatalf("owner leaving = %d %q, want 409", rec.Code, rec.Body.String())
	}
	// The target must already be a member.
	if rec := h.do(h.alice, http.MethodPost, teamURL(team.ID)+"/transfer", `{"user_id":`+itoa(h.carolID)+`}`); rec.Code != http.StatusNotFound {
		t.Fatalf("transfer to a non-member = %d %q, want 404", rec.Code, rec.Body.String())
	}
	if rec := h.do(h.alice, http.MethodPost, teamURL(team.ID)+"/transfer", `{"user_id":`+itoa(h.bobID)+`}`); rec.Code != http.StatusNoContent {
		t.Fatalf("transfer = %d %q", rec.Code, rec.Body.String())
	}
	// Roles swapped atomically: bob is the only owner, alice is an admin.
	if got := h.roleOf(h.bob, team.ID, h.bobID); got != "owner" {
		t.Errorf("new owner role = %q, want owner", got)
	}
	if got := h.roleOf(h.bob, team.ID, h.aliceID); got != "admin" {
		t.Errorf("old owner role = %q, want admin", got)
	}
	// The old owner can no longer delete the team, and may now leave.
	if rec := h.do(h.alice, http.MethodDelete, teamURL(team.ID), ""); rec.Code != http.StatusForbidden {
		t.Fatalf("old owner deleting = %d %q, want 403", rec.Code, rec.Body.String())
	}
	if rec := h.do(h.alice, http.MethodDelete, memberURL(team.ID, h.aliceID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("old owner leaving = %d %q", rec.Code, rec.Body.String())
	}
	if rec := h.do(h.bob, http.MethodDelete, teamURL(team.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("new owner deleting = %d %q", rec.Code, rec.Body.String())
	}
}

func TestPersonalTenantCannotBeDeletedRenamedOrInvitedInto(t *testing.T) {
	h := newTeamEnv(t)
	for _, target := range []struct{ method, path, body string }{
		{http.MethodPatch, teamURL(h.alicePersonal), `{"name":"Mine"}`},
		{http.MethodDelete, teamURL(h.alicePersonal), ""},
		{http.MethodPost, teamURL(h.alicePersonal) + "/invites", ""},
	} {
		if rec := h.do(h.alice, target.method, target.path, target.body); rec.Code != http.StatusNotFound {
			t.Errorf("owner %s %s = %d %q, want 404", target.method, target.path, rec.Code, rec.Body.String())
		}
	}
	rec := h.do(h.alice, http.MethodGet, "/api/tenants/"+itoa(h.alicePersonal), "")
	var personal tenantJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &personal); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("personal tenant = %d %q, %v", rec.Code, rec.Body.String(), err)
	}
	if personal.ID != h.alicePersonal {
		t.Fatalf("personal tenant changed: %+v", personal)
	}
}

func TestTeamFormsAreStrictAboutJSON(t *testing.T) {
	h := newTeamEnv(t)
	team := h.createTeam(h.alice, "Squad")
	h.join(h.bob, h.alice, team.ID)
	for name, body := range map[string]string{
		"unknown field":   `{"role":"admin","tenant_id":1}`,
		"missing role":    `{}`,
		"owner role":      `{"role":"owner"}`,
		"unknown role":    `{"role":"root"}`,
		"role wrong type": `{"role":1}`,
	} {
		if rec := h.do(h.alice, http.MethodPatch, memberURL(team.ID, h.bobID), body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	for name, body := range map[string]string{
		"unknown field":   `{"user_id":1,"role":"owner"}`,
		"missing user id": `{}`,
		"zero user id":    `{"user_id":0}`,
		"wrong type":      `{"user_id":"x"}`,
	} {
		if rec := h.do(h.alice, http.MethodPost, teamURL(team.ID)+"/transfer", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	for name, body := range map[string]string{
		"unknown field": `{"token":"x","team_id":1}`,
		"missing token": `{}`,
	} {
		if rec := h.do(h.bob, http.MethodPost, "/api/invites/accept", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if got := h.roleOf(h.alice, team.ID, h.bobID); got != "member" {
		t.Fatalf("a rejected form changed bob's role to %q", got)
	}
}

func TestTeamRoutesRejectBadIDsAndAnonymous(t *testing.T) {
	h := newTeamEnv(t)
	for _, id := range []string{"0", "-1", "abc", "99999"} {
		if rec := h.do(h.alice, http.MethodGet, "/api/teams/"+id+"/members", ""); rec.Code != http.StatusNotFound {
			t.Errorf("members %s = %d, want 404", id, rec.Code)
		}
		if rec := h.do(h.alice, http.MethodPost, "/api/teams/"+id+"/invites", ""); rec.Code != http.StatusNotFound {
			t.Errorf("invites %s = %d, want 404", id, rec.Code)
		}
		if rec := h.do(h.alice, http.MethodDelete, "/api/teams/"+id+"/members/"+id, ""); rec.Code != http.StatusNotFound {
			t.Errorf("remove member %s = %d, want 404", id, rec.Code)
		}
	}
	for _, target := range []struct{ method, path string }{
		{http.MethodPost, "/api/teams"},
		{http.MethodPatch, "/api/teams/1"},
		{http.MethodDelete, "/api/teams/1"},
		{http.MethodPost, "/api/teams/1/invites"},
		{http.MethodPost, "/api/invites/accept"},
		{http.MethodGet, "/api/teams/1/members"},
		{http.MethodDelete, "/api/teams/1/members/2"},
		{http.MethodPatch, "/api/teams/1/members/2"},
		{http.MethodPost, "/api/teams/1/transfer"},
	} {
		if rec := h.do("", target.method, target.path, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", target.method, target.path, rec.Code)
		}
	}
}

func TestCookieTeamWritesNeedSameOrigin(t *testing.T) {
	h := newTeamEnv(t)
	b := h.browser()
	if rec := b.signIn(); b.session() == nil {
		t.Fatalf("sign-in = %d, no session", rec.Code)
	}
	for name, hdr := range map[string]map[string]string{
		"no origin":    nil,
		"other origin": {"Origin": "https://evil.example"},
	} {
		if rec := b.do(http.MethodPost, "/api/teams", hdr); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d %q, want 403", name, rec.Code, rec.Body.String())
		}
	}
}
