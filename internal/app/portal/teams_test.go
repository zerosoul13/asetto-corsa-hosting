package portal_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// syncBuf is a mutex-guarded log sink: a background provider goroutine may
// still be writing while a test reads it.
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

// signInAs signs in as another test user in this env's database and returns
// their session cookie. The env's own session stays as it was.
func (e *env) signInAs(subject, name string) *http.Cookie {
	e.t.Helper()
	saved := e.cookie
	e.idp.Subject, e.idp.Name = subject, name
	e.signIn()
	cookie := e.cookie
	e.cookie = saved
	return cookie
}

// doAs sends a request as the user holding cookie.
func (e *env) doAs(cookie *http.Cookie, method, target string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var body string
	if form != nil {
		body = form.Encode()
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, strings.NewReader(body))
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", publicURL)
	}
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// pageAs is a signed-in GET for the user holding cookie.
func (e *env) pageAs(cookie *http.Cookie, target string) (int, string) {
	e.t.Helper()
	rec := e.doAs(cookie, http.MethodGet, target, nil, nil)
	return rec.Code, rec.Body.String()
}

// postAs is a signed-in POST for the user holding cookie.
func (e *env) postAs(cookie *http.Cookie, target string, form url.Values) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.doAs(cookie, http.MethodPost, target, form, nil)
}

// teamPage is the Team page of a team.
func teamPage(id int64) string { return "/portal/team?tenant=" + strconv.FormatInt(id, 10) }

// newTeamAs creates a team and returns its id, failing unless the write
// redirects to the new team's page.
func (e *env) newTeamAs(cookie *http.Cookie, name string) int64 {
	e.t.Helper()
	rec := e.postAs(cookie, "/portal/teams", url.Values{"name": {name}})
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("create team = %d %q, want 303", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/portal/team?tenant=") {
		e.t.Fatalf("create team redirected to %q", loc)
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(loc, "/portal/team?tenant="), 10, 64)
	if err != nil {
		e.t.Fatalf("create team location %q: %v", loc, err)
	}
	return id
}

var inviteLinkRE = regexp.MustCompile(`/portal/invites/accept\?token=([A-Za-z0-9_-]+)`)

// inviteAs mints an invite link and returns its token and the response body
// that showed it.
func (e *env) inviteAs(cookie *http.Cookie, tenantID int64) (string, string) {
	e.t.Helper()
	rec := e.postAs(cookie, "/portal/team/invites?tenant="+strconv.FormatInt(tenantID, 10), url.Values{})
	if rec.Code != http.StatusOK {
		e.t.Fatalf("create invite = %d %q, want 200", rec.Code, rec.Body.String())
	}
	m := inviteLinkRE.FindStringSubmatch(rec.Body.String())
	if m == nil {
		e.t.Fatalf("no invite link on the response: %q", rec.Body.String())
	}
	return m[1], rec.Body.String()
}

// joinAs joins a team through a token the way the page does: the GET never
// accepts, the POST does.
func (e *env) joinAs(cookie *http.Cookie, token string) int {
	e.t.Helper()
	if code, body := e.pageAs(cookie, "/portal/invites/accept?token="+token); code != http.StatusOK {
		e.t.Fatalf("invite page = %d %q, want 200", code, body)
	}
	return e.postAs(cookie, "/portal/invites/accept", url.Values{"token": {token}}).Code
}

// membersWith adds names as members of the team through invitations and
// returns their cookies.
func (e *env) membersWith(teamID int64, names ...string) []*http.Cookie {
	e.t.Helper()
	cookies := make([]*http.Cookie, 0, len(names))
	for i, name := range names {
		subject := "user-" + strings.ToLower(strings.ReplaceAll(name, " ", "-")) + strconv.Itoa(i)
		c := e.signInAs(subject, name)
		token, _ := e.inviteAs(e.cookie, teamID)
		if code := e.joinAs(c, token); code != http.StatusSeeOther {
			e.t.Fatalf("join %s = %d, want 303", name, code)
		}
		cookies = append(cookies, c)
	}
	return cookies
}

// memberID is the stored user id of a team member by name, read from the
// database so a test never has to guess one.
func (e *env) memberID(t *testing.T, teamID int64, name string) int64 {
	t.Helper()
	members, err := e.db.TeamMembers(t.Context(), teamID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	for _, m := range members {
		if m.Name == name {
			return m.UserID
		}
	}
	t.Fatalf("no member named %q", name)
	return 0
}

// promoteAs has the owner set a member's role.
func (e *env) promoteAs(teamID, userID int64, role string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.postAs(e.cookie, "/portal/team/members/role?tenant="+strconv.FormatInt(teamID, 10),
		url.Values{"user_id": {strconv.FormatInt(userID, 10)}, "role": {role}})
}

func TestPersonalTeamPageExplainsItAndOffersCreate(t *testing.T) {
	e := newEnv(t, false)
	code, body := e.get("/portal/team", nil)
	if code != http.StatusOK {
		t.Fatalf("/portal/team = %d", code)
	}
	for _, want := range []string{"personal workspace", `action="/portal/teams"`, `name="name"`, "Create a team"} {
		if !strings.Contains(body, want) {
			t.Errorf("personal team page lacks %q", want)
		}
	}
	for _, bad := range []string{`action="/portal/team/rename"`, `action="/portal/team/invites"`, "members-title"} {
		if strings.Contains(body, bad) {
			t.Errorf("personal team page has %q", bad)
		}
	}
}

func TestCreatingATeamLandsOnItsTeamPage(t *testing.T) {
	e := newEnv(t, false)
	id := e.newTeamAs(e.cookie, "Weekend Racers")
	code, body := e.get(teamPage(id), nil)
	if code != http.StatusOK {
		t.Fatalf("new team page = %d", code)
	}
	for _, want := range []string{"Weekend Racers", "members-title", "Owner", `href="/portal/team?tenant=` + strconv.FormatInt(id, 10) + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("team page lacks %q", want)
		}
	}
	if strings.Contains(body, `action="/portal/teams"`) {
		t.Error("a team page still offers the create-team form")
	}
	if !strings.Contains(body, "Personal") {
		t.Error("the workspace switcher does not list the personal workspace")
	}
}

func TestOwnerAdminAndMemberSeeOnlyTheirControls(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Control Checkers")
	people := e.membersWith(team, "Allie Admin", "Mikel Member")
	admin, member := people[0], people[1]
	if rec := e.promoteAs(team, e.memberID(t, team, "Allie Admin"), "admin"); rec.Code != http.StatusSeeOther {
		t.Fatalf("promote admin = %d %q", rec.Code, rec.Body.String())
	}

	_, ownerBody := e.pageAs(e.cookie, teamPage(team))
	for _, want := range []string{`action="/portal/team/rename`, `action="/portal/team/invites`, `action="/portal/team/members/role`, `action="/portal/team/members/remove`, `action="/portal/team/transfer`, `action="/portal/team/delete`, "Make another member the owner", "Delete team"} {
		if !strings.Contains(ownerBody, want) {
			t.Errorf("owner team page lacks %q", want)
		}
	}

	_, adminBody := e.pageAs(admin, teamPage(team))
	for _, want := range []string{"Admin", `action="/portal/team/rename`, `action="/portal/team/invites`, `action="/portal/team/members/remove`, "Leave team", "Create invite link"} {
		if !strings.Contains(adminBody, want) {
			t.Errorf("admin team page lacks %q", want)
		}
	}
	for _, bad := range []string{`action="/portal/team/transfer`, `action="/portal/team/delete`, `action="/portal/team/members/role`, "Make another member the owner", "Delete team", "Save role"} {
		if strings.Contains(adminBody, bad) {
			t.Errorf("admin team page has owner-only %q", bad)
		}
	}

	_, memberBody := e.pageAs(member, teamPage(team))
	if !strings.Contains(memberBody, "Leave team") || !strings.Contains(memberBody, "members-title") {
		t.Error("member team page lacks the member list or Leave team")
	}
	for _, bad := range []string{`action="/portal/team/rename`, `action="/portal/team/invites`, `action="/portal/team/members/remove`, `action="/portal/team/members/role`, `action="/portal/team/transfer`, `action="/portal/team/delete`, "Create invite link", "Delete team", "Save role"} {
		if strings.Contains(memberBody, bad) {
			t.Errorf("member team page has a control they cannot use: %q", bad)
		}
	}
}

func TestMemberWritesAreRefusedServerSide(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Refusals")
	member := e.membersWith(team, "Mikel Member")[0]
	query := "?tenant=" + strconv.FormatInt(team, 10)

	form := url.Values{"name": {"Hijacked"}, "role": {"admin"}, "user_id": {"1"}, "confirm": {"yes"}}
	for _, target := range []string{"/portal/team/rename", "/portal/team/invites", "/portal/team/delete", "/portal/team/members/role", "/portal/team/transfer"} {
		if rec := e.postAs(member, target+query, form); rec.Code != http.StatusForbidden {
			t.Errorf("member POST %s = %d, want 403", target, rec.Code)
		}
	}
	if _, body := e.pageAs(e.cookie, teamPage(team)); !strings.Contains(body, "Refusals") || strings.Contains(body, "Hijacked") {
		t.Error("a refused rename changed the team name")
	}
}

func TestAdminCannotRemoveOwnerOrAnotherAdmin(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Removal Rules")
	people := e.membersWith(team, "Allie Admin", "Bram Admin", "Mikel Member")
	admin, member := people[0], people[2]
	query := "?tenant=" + strconv.FormatInt(team, 10)
	for _, name := range []string{"Allie Admin", "Bram Admin"} {
		if rec := e.promoteAs(team, e.memberID(t, team, name), "admin"); rec.Code != http.StatusSeeOther {
			t.Fatalf("promote %s = %d %q", name, rec.Code, rec.Body.String())
		}
	}

	ownerID := e.memberID(t, team, "Test Driver")
	if rec := e.postAs(admin, "/portal/team/members/remove"+query, url.Values{"user_id": {strconv.FormatInt(ownerID, 10)}}); rec.Code != http.StatusForbidden {
		t.Errorf("admin removed the owner = %d, want 403", rec.Code)
	}
	otherID := e.memberID(t, team, "Bram Admin")
	if rec := e.postAs(admin, "/portal/team/members/remove"+query, url.Values{"user_id": {strconv.FormatInt(otherID, 10)}}); rec.Code != http.StatusForbidden {
		t.Errorf("admin removed another admin = %d, want 403", rec.Code)
	}
	if rec := e.postAs(admin, "/portal/team/members/role"+query, url.Values{"user_id": {strconv.FormatInt(otherID, 10)}, "role": {"member"}}); rec.Code != http.StatusForbidden {
		t.Errorf("admin demoted another admin = %d, want 403", rec.Code)
	}
	memberTargetID := e.memberID(t, team, "Mikel Member")
	if rec := e.postAs(admin, "/portal/team/members/remove"+query, url.Values{"user_id": {strconv.FormatInt(memberTargetID, 10)}}); rec.Code != http.StatusSeeOther {
		t.Errorf("admin removed a member = %d, want 303", rec.Code)
	}
	if code, _ := e.pageAs(member, teamPage(team)); code != http.StatusNotFound {
		t.Errorf("the removed member still opens the team: %d", code)
	}
}

func TestOwnerCannotLeave(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Stay Put")
	rec := e.postAs(e.cookie, "/portal/team/leave?tenant="+strconv.FormatInt(team, 10), url.Values{})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "must keep an owner") {
		t.Fatalf("owner leave = %d %q, want 409 explaining the owner", rec.Code, rec.Body.String())
	}
	if code, _ := e.get(teamPage(team), nil); code != http.StatusOK {
		t.Errorf("the team is gone after a refused leave: %d", code)
	}
}

func TestInviteLinkIsShownOnceAndJoinsTheTeam(t *testing.T) {
	e := newEnvWith(t, false, publicURL, nil)
	team := e.newTeamAs(e.cookie, "Invite Flow")
	token, shown := e.inviteAs(e.cookie, team)
	link := publicURL + "/portal/invites/accept?token=" + token
	if !strings.Contains(shown, `value="`+link+`"`) || !strings.Contains(shown, `readonly`) {
		t.Errorf("the invite response does not show the absolute, readonly link %q", link)
	}

	joiner := e.signInAs("user-joiner", "Joiner Person")
	if code, page := e.pageAs(joiner, "/portal/invites/accept?token="+token); code != http.StatusOK || !strings.Contains(page, `name="token"`) {
		t.Fatalf("invite page = %d %q, want the confirm form", code, page)
	}
	if code, _ := e.pageAs(joiner, teamPage(team)); code != http.StatusNotFound {
		t.Errorf("a GET of the invite already joined the team: %d", code)
	}
	rec := e.postAs(joiner, "/portal/invites/accept", url.Values{"token": {token}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != teamPage(team) {
		t.Fatalf("accept = %d to %q, want 303 to %q", rec.Code, rec.Header().Get("Location"), teamPage(team))
	}
	code, body := e.pageAs(joiner, teamPage(team))
	if code != http.StatusOK || !strings.Contains(body, "Joiner Person") {
		t.Fatalf("joined team page = %d %q", code, body)
	}
	if _, later := e.pageAs(e.cookie, teamPage(team)); strings.Contains(later, token) {
		t.Error("the invite token is shown again on a later page")
	}
}

func TestInvalidInviteTokenSaysSoOnce(t *testing.T) {
	e := newEnv(t, false)
	const message = "This invite link is not valid. Ask for a new one."
	joiner := e.signInAs("user-lost", "Lost Person")

	// A link with no token at all is refused on the page itself.
	code, body := e.pageAs(joiner, "/portal/invites/accept")
	if code != http.StatusNotFound || !strings.Contains(body, message) {
		t.Errorf("tokenless GET = %d %q", code, body)
	}

	// Any token gets a confirm form; only accepting a bad one is refused, with
	// the one message and no echo of what was sent.
	code, page := e.pageAs(joiner, "/portal/invites/accept?token=not-a-real-token")
	if code != http.StatusOK || !strings.Contains(page, `name="token"`) {
		t.Fatalf("bogus-token GET = %d %q, want the confirm form", code, page)
	}
	for _, token := range []string{"not-a-real-token", ""} {
		rec := e.postAs(joiner, "/portal/invites/accept", url.Values{"token": {token}})
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), message) {
			t.Errorf("POST token %q = %d %q", token, rec.Code, rec.Body.String())
		}
		if token != "" && strings.Contains(rec.Body.String(), token) {
			t.Errorf("the refused response echoes the token %q", token)
		}
	}
}

func TestAlreadyAMemberInviteSaysSo(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Twice Joined")
	joiner := e.signInAs("user-twice", "Twice Person")
	token, _ := e.inviteAs(e.cookie, team)
	if code := e.joinAs(joiner, token); code != http.StatusSeeOther {
		t.Fatalf("join = %d", code)
	}
	second, _ := e.inviteAs(e.cookie, team)
	rec := e.postAs(joiner, "/portal/invites/accept", url.Values{"token": {second}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "You are already in this team.") {
		t.Fatalf("second join = %d %q, want 409 with the message", rec.Code, rec.Body.String())
	}
}

func TestInviteTokenIsNeverLogged(t *testing.T) {
	var logs syncBuf
	e := newEnvWith(t, false, publicURL, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	team := e.newTeamAs(e.cookie, "Quiet Invites")
	token, _ := e.inviteAs(e.cookie, team)
	joiner := e.signInAs("user-quiet", "Quiet Person")
	if code := e.joinAs(joiner, token); code != http.StatusSeeOther {
		t.Fatalf("join = %d", code)
	}
	_ = e.postAs(joiner, "/portal/invites/accept", url.Values{"token": {token}}) // a second, refused attempt
	if strings.Contains(logs.String(), token) {
		t.Error("the invite token appears in the log output")
	}
}

func TestDeleteAndTransferRequireTheConfirmationBox(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Careful Changes")
	e.membersWith(team, "Mikel Member")
	query := "?tenant=" + strconv.FormatInt(team, 10)

	rec := e.postAs(e.cookie, "/portal/team/delete"+query, url.Values{})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "confirmation box") {
		t.Fatalf("delete without confirm = %d %q, want 422", rec.Code, rec.Body.String())
	}
	if code, _ := e.get(teamPage(team), nil); code != http.StatusOK {
		t.Fatalf("the team is gone without confirmation: %d", code)
	}
	target := e.memberID(t, team, "Mikel Member")
	rec = e.postAs(e.cookie, "/portal/team/transfer"+query, url.Values{"user_id": {strconv.FormatInt(target, 10)}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "confirmation box") {
		t.Fatalf("transfer without confirm = %d %q, want 422", rec.Code, rec.Body.String())
	}
	if code, body := e.pageAs(e.cookie, teamPage(team)); code != http.StatusOK || !strings.Contains(body, `action="/portal/team/delete`) {
		t.Fatal("a refused transfer changed who owns the team")
	}

	rec = e.postAs(e.cookie, "/portal/team/delete"+query, url.Values{"confirm": {"yes"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/team" {
		t.Fatalf("delete with confirm = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if code, _ := e.get(teamPage(team), nil); code != http.StatusNotFound {
		t.Errorf("the deleted team still opens: %d", code)
	}
}

func TestTransferWithConfirmationHandsOwnershipOver(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Handover")
	next := e.membersWith(team, "Nina Next")[0]
	nextID := e.memberID(t, team, "Nina Next")
	rec := e.postAs(e.cookie, "/portal/team/transfer?tenant="+strconv.FormatInt(team, 10),
		url.Values{"user_id": {strconv.FormatInt(nextID, 10)}, "confirm": {"yes"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("transfer = %d %q", rec.Code, rec.Body.String())
	}
	if _, body := e.pageAs(e.cookie, teamPage(team)); strings.Contains(body, `action="/portal/team/delete`) {
		t.Error("the old owner still gets the owner-only controls")
	}
	if _, body := e.pageAs(next, teamPage(team)); !strings.Contains(body, `action="/portal/team/delete`) {
		t.Error("the new owner does not get the owner-only controls")
	}
}

func TestNonMemberNeverSeesTheTeam(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Private Team")
	outsider := e.signInAs("user-outsider", "Out Sider")
	query := "?tenant=" + strconv.FormatInt(team, 10)
	if code, _ := e.pageAs(outsider, "/portal/team"+query); code != http.StatusNotFound {
		t.Errorf("outsider team page = %d, want 404", code)
	}
	if rec := e.postAs(outsider, "/portal/team/rename"+query, url.Values{"name": {"Hijack"}}); rec.Code != http.StatusNotFound {
		t.Errorf("outsider rename = %d, want 404", rec.Code)
	}
}

func TestTeamFragmentsCarrySecurityHeaders(t *testing.T) {
	e := newEnvWith(t, false, publicURL, nil)
	team := e.newTeamAs(e.cookie, "Fragment Check")
	rec := e.doAs(e.cookie, http.MethodGet, "/portal/fragments/team?tenant="+strconv.FormatInt(team, 10), nil,
		map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK {
		t.Fatalf("fragment = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<html") || !strings.Contains(body, `id="team-panel"`) {
		t.Fatalf("fragment is not the panel: %q", body)
	}
	h := rec.Header()
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(h.Get("Content-Security-Policy"), want) {
			t.Errorf("fragment CSP lacks %q", want)
		}
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "same-origin" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("fragment headers = nosniff %q, referrer %q, cache %q",
			h.Get("X-Content-Type-Options"), h.Get("Referrer-Policy"), h.Get("Cache-Control"))
	}
}

func TestTeamPageIsLabelledAndAnnouncesChanges(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Accessible Team")
	e.membersWith(team, "Mikel Member")
	_, body := e.pageAs(e.cookie, teamPage(team))
	for _, c := range regexp.MustCompile(`<(?:input|select|textarea)\b[^>]*\bid="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(body, `<label for="`+c[1]+`"`) {
			t.Errorf("control #%s has no label", c[1])
		}
	}
	for _, want := range []string{`id="team-notice" role="status" aria-live="polite"`, `name="confirm" type="checkbox" value="yes" required`} {
		if !strings.Contains(body, want) {
			t.Errorf("team page lacks %q", want)
		}
	}
	// A refusal and a success are announced the same way as the page's notice.
	rec := e.postAs(e.cookie, "/portal/team/delete?tenant="+strconv.FormatInt(team, 10), url.Values{})
	if !strings.Contains(rec.Body.String(), `role="status" aria-live="polite"`) {
		t.Error("the error panel does not announce its notice")
	}
	if rec = e.postAs(e.cookie, "/portal/team/invites?tenant="+strconv.FormatInt(team, 10), url.Values{}); !strings.Contains(rec.Body.String(), `role="status" aria-live="polite"`) {
		t.Error("the invite panel does not announce its notice")
	}
}

func TestInvitePageKeepsTheTokenInOnePlace(t *testing.T) {
	e := newEnvWith(t, false, publicURL, nil)
	team := e.newTeamAs(e.cookie, "Link Privacy")
	token, _ := e.inviteAs(e.cookie, team)
	joiner := e.signInAs("user-privacy", "Priya Privacy")
	rec := e.doAs(joiner, http.MethodGet, "/portal/invites/accept?token="+token, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("invite page = %d", rec.Code)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("invite page Referrer-Policy = %q, want no-referrer", got)
	}
	body := rec.Body.String()
	if n := strings.Count(body, token); n != 1 {
		t.Errorf("the token appears %d times in the page, want only the hidden field", n)
	}
	if !strings.Contains(body, `name="token" value="`+token+`"`) {
		t.Error("the confirm form does not carry the token")
	}
}

func TestAdminRenamesAndMemberLeaves(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "Before Rename")
	people := e.membersWith(team, "Allie Admin", "Mikel Member")
	admin, member := people[0], people[1]
	query := "?tenant=" + strconv.FormatInt(team, 10)
	if rec := e.promoteAs(team, e.memberID(t, team, "Allie Admin"), "admin"); rec.Code != http.StatusSeeOther {
		t.Fatalf("promote = %d %q", rec.Code, rec.Body.String())
	}

	if rec := e.postAs(admin, "/portal/team/rename"+query, url.Values{"name": {"After Rename"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("admin rename = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if _, body := e.pageAs(e.cookie, teamPage(team)); !strings.Contains(body, "After Rename") {
		t.Error("the admin's rename was not saved")
	}

	if rec := e.postAs(member, "/portal/team/leave"+query, url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("member leave = %d %q, want 303", rec.Code, rec.Body.String())
	}
	if code, _ := e.pageAs(member, teamPage(team)); code != http.StatusNotFound {
		t.Errorf("the member still opens the team after leaving: %d", code)
	}
}

func TestHTMXTeamWriteRedirectsThroughTheHeader(t *testing.T) {
	e := newEnv(t, false)
	team := e.newTeamAs(e.cookie, "HTMX Team")
	rec := e.doAs(e.cookie, http.MethodPost, "/portal/team/invites?tenant="+strconv.FormatInt(team, 10),
		url.Values{}, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<html") || !strings.Contains(rec.Body.String(), "invite-link") {
		t.Fatalf("htmx invite = %d %q", rec.Code, rec.Body.String())
	}
	rec = e.doAs(e.cookie, http.MethodPost, "/portal/teams", url.Values{"name": {"HTMX Created"}},
		map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusNoContent || !strings.HasPrefix(rec.Header().Get("HX-Redirect"), "/portal/team?tenant=") {
		t.Fatalf("htmx create team = %d, HX-Redirect %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
}
