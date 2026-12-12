package portal

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// errConfirmRequired is a form that asks for an irreversible team change
// without the caller ticking the confirmation box.
var errConfirmRequired = errors.New("portal: confirmation required")

// nameErrorText says what a valid team name looks like, next to the field.
const nameErrorText = "Use a team name of 1 to 64 characters."

// memberView is one row of the member list, with the controls the caller may
// use on it. The flags are decided here from the database-backed role, so the
// template never decides who may do what.
type memberView struct {
	UserID     int64
	Name       string
	Role       string
	IsSelf     bool
	IsOwner    bool
	CanRemove  bool
	CanSetRole bool
}

// teamView is the Team page panel: a personal workspace with the create-team
// form, or a team's members and the controls the caller's role allows.
type teamView struct {
	TenantID        int64
	Name            string
	Role            string
	IsPersonal      bool
	IsOwner         bool
	CanManage       bool
	CanTransfer     bool
	CanLeave        bool
	Members         []memberView
	TransferTargets []memberView
	NewInvite       string
	Notice          string
	NoticeTone      string
	NameValue       string
	NameErr         string
}

// inviteView is the invitation page: a confirm form holding the token, or one
// message when the token cannot be used.
type inviteView struct {
	Token   string
	Message string
}

// HasConfirm reports whether the page has a token to confirm.
func (v inviteView) HasConfirm() bool { return v.Token != "" && v.Message == "" }

// newTeamView is the panel for the current tenant before its members load.
func newTeamView(c request) teamView {
	v := teamView{
		TenantID:   c.tenant.ID,
		Name:       c.tenant.Name,
		Role:       roleLabel(c.tenant.Role),
		IsPersonal: c.tenant.Kind != tenant.Team,
		IsOwner:    c.tenant.Role == tenant.Owner,
		CanLeave:   c.tenant.Role != tenant.Owner,
	}
	if !v.IsPersonal {
		v.NameValue = c.tenant.Name
	}
	v.CanManage = v.IsOwner || c.tenant.Role == tenant.Admin
	v.CanTransfer = v.IsOwner
	return v
}

// teamView loads the Team page for the current tenant. Only a team has a
// member list; a personal workspace never calls the team API.
func (p *Portal) teamView(r *http.Request, c request) (teamView, error) {
	v := newTeamView(c)
	if v.IsPersonal {
		return v, nil
	}
	members, err := p.tenants.Members(r.Context(), c.user, c.tenant.ID)
	if err != nil {
		return teamView{}, err
	}
	v.setMembers(c, members)
	return v, nil
}

// setMembers fills the member list and the per-row controls.
func (v *teamView) setMembers(c request, members []store.TeamMember) {
	v.Members = make([]memberView, 0, len(members))
	for _, m := range members {
		role := tenant.Role(m.Role)
		mv := memberView{
			UserID:  m.UserID,
			Name:    m.Name,
			Role:    roleLabel(role),
			IsSelf:  m.UserID == c.user.ID,
			IsOwner: role == tenant.Owner,
		}
		mv.CanRemove = canRemoveMember(c.tenant.Role, role, mv.IsSelf)
		mv.CanSetRole = c.tenant.Role == tenant.Owner && !mv.IsOwner
		v.Members = append(v.Members, mv)
		if c.tenant.Role == tenant.Owner && !mv.IsOwner {
			v.TransferTargets = append(v.TransferTargets, mv)
		}
	}
}

// canRemoveMember mirrors the tenant service's rule so the panel never offers
// a removal the service would refuse: the owner may remove anyone but
// themselves, an admin only plain members. Leaving has its own button.
func canRemoveMember(caller, target tenant.Role, self bool) bool {
	if self {
		return false
	}
	if caller == tenant.Owner {
		return true
	}
	return caller == tenant.Admin && target == tenant.Member
}

// teamPage serves the Team page.
func (p *Portal) teamPage() http.Handler {
	return p.protected(func(w http.ResponseWriter, r *http.Request, c request) {
		v, err := p.teamView(r, c)
		if err != nil {
			p.fail(w, "load team", err)
			return
		}
		view := newPageView(c, "team", "Team")
		view.Team = v
		p.render(w, http.StatusOK, "team", view)
	})
}

// teamFragment is the panel alone, for htmx to swap in. It is built from the
// same role checks as the page, so it never carries a control the page would
// not.
func (p *Portal) teamFragment(w http.ResponseWriter, r *http.Request, c request) {
	v, err := p.teamView(r, c)
	if err != nil {
		p.fail(w, "load team", err)
		return
	}
	p.renderTeamFragment(w, http.StatusOK, v)
}

func (p *Portal) renderTeamFragment(w http.ResponseWriter, status int, v teamView) {
	var buf bytes.Buffer
	if err := teamFragmentTemplate.ExecuteTemplate(&buf, "team-panel", v); err != nil {
		p.fail(w, "render team", err)
		return
	}
	writeHTML(w, status, buf.Bytes())
}

// answerTeam shows the panel again: alone for htmx, which swaps it in, and
// inside the shell for a plain form post.
func (p *Portal) answerTeam(w http.ResponseWriter, r *http.Request, c request, v teamView, status int) {
	if isHTMX(r) {
		p.renderTeamFragment(w, status, v)
		return
	}
	view := newPageView(c, "team", "Team")
	view.Team = v
	p.render(w, status, "team", view)
}

// showTeam answers a team write with the refreshed panel and a notice, for a
// result that must be shown on this response (an invite link is shown once).
func (p *Portal) showTeam(w http.ResponseWriter, r *http.Request, c request, notice string, mutate func(*teamView)) {
	v, err := p.teamView(r, c)
	if err != nil {
		p.fail(w, "load team", err)
		return
	}
	if mutate != nil {
		mutate(&v)
	}
	v.Notice, v.NoticeTone = notice, "ok"
	p.answerTeam(w, r, c, v, http.StatusOK)
}

// teamRedo answers a team write that failed: the panel with a message when the
// form is at fault, or the refusal when the caller may not touch the team.
func (p *Portal) teamRedo(w http.ResponseWriter, r *http.Request, c request, err error, mutate func(*teamView)) {
	if !shownInPanel(err) {
		p.refuse(w, r, err)
		return
	}
	v, verr := p.teamView(r, c)
	if verr != nil {
		p.fail(w, "load team", verr)
		return
	}
	if mutate != nil {
		mutate(&v)
	}
	v.Notice, v.NoticeTone = teamErrorText(err), "bad"
	p.answerTeam(w, r, c, v, teamStatus(err))
}

// shownInPanel reports whether err is about the form itself, which the panel
// explains in place, rather than about the caller's right to be there.
func shownInPanel(err error) bool {
	return errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrLastOwner) ||
		errors.Is(err, store.ErrAlreadyMember) || errors.Is(err, errConfirmRequired)
}

// teamStatus is the status for a panel that explains err.
func teamStatus(err error) int {
	switch {
	case errors.Is(err, store.ErrLastOwner), errors.Is(err, store.ErrAlreadyMember):
		return http.StatusConflict
	default:
		return http.StatusUnprocessableEntity
	}
}

// teamErrorText says what went wrong in words a person can act on.
func teamErrorText(err error) string {
	switch {
	case errors.Is(err, store.ErrInvalid):
		return "That change was not valid. Check the form and try again."
	case errors.Is(err, store.ErrLastOwner):
		return "The team must keep an owner. Transfer ownership first."
	case errors.Is(err, store.ErrAlreadyMember):
		return "That person is already in this team."
	case errors.Is(err, errConfirmRequired):
		return "Tick the confirmation box to continue."
	}
	return "That did not work. Try again."
}

// parsePortalForm bounds and reads a submitted form, answering 400 itself when
// it cannot.
func parsePortalForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

// parseTargetID reads the user_id field of a member form.
func parseTargetID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if !parsePortalForm(w, r) {
		return 0, false
	}
	id, err := strconv.ParseInt(r.PostForm.Get("user_id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// seeOther redirects to a Team page after a write; tenantID 0 means the
// current user's default workspace. It takes an id, never a URL, so no request
// value can ever choose the redirect target. htmx cannot follow a 303 to a
// changed workspace, so it is told where to go instead.
func (p *Portal) seeOther(w http.ResponseWriter, r *http.Request, tenantID int64) {
	target := "/portal/team"
	if tenantID != 0 {
		target = teamPath(tenantID)
	}
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Location", target) // built from an integer id above
	w.WriteHeader(http.StatusSeeOther)
}

// teamPath is the Team page of a tenant for links and redirects.
func teamPath(tenantID int64) string { return "/portal/team" + tenantQuery(tenantID) }

// createTeam creates a team for a signed-in user and sends them to its Team
// page.
func (p *Portal) createTeam(w http.ResponseWriter, r *http.Request, c request) {
	if !parsePortalForm(w, r) {
		return
	}
	name := r.PostForm.Get("name")
	team, err := p.tenants.CreateTeam(r.Context(), c.user, name)
	if err != nil {
		p.teamRedo(w, r, c, err, func(v *teamView) {
			v.NameValue, v.NameErr = name, nameErrorText
		})
		return
	}
	p.seeOther(w, r, team.ID)
}

// renameTeam renames the current team; owners and admins only, re-checked by
// the tenant service.
func (p *Portal) renameTeam(w http.ResponseWriter, r *http.Request, c request) {
	if !parsePortalForm(w, r) {
		return
	}
	name := r.PostForm.Get("name")
	if _, err := p.tenants.RenameTeam(r.Context(), c.user, c.tenant.ID, name); err != nil {
		p.teamRedo(w, r, c, err, func(v *teamView) {
			v.NameValue, v.NameErr = name, nameErrorText
		})
		return
	}
	p.seeOther(w, r, c.tenant.ID)
}

// inviteTeam mints a one-time invite link and shows it on this response only.
func (p *Portal) inviteTeam(w http.ResponseWriter, r *http.Request, c request) {
	invite, err := p.tenants.Invite(r.Context(), c.user, c.tenant.ID)
	if err != nil {
		p.teamRedo(w, r, c, err, nil)
		return
	}
	p.showTeam(w, r, c, "Invite link created. Copy it now: it is shown only once.", func(v *teamView) {
		v.NewInvite = p.inviteURL(invite.Token)
	})
}

// removeMember removes one member from the current team.
func (p *Portal) removeMember(w http.ResponseWriter, r *http.Request, c request) {
	target, ok := parseTargetID(w, r)
	if !ok {
		return
	}
	if err := p.tenants.RemoveMember(r.Context(), c.user, c.tenant.ID, target); err != nil {
		p.teamRedo(w, r, c, err, nil)
		return
	}
	p.seeOther(w, r, c.tenant.ID)
}

// setMemberRole changes a member's role between admin and member.
func (p *Portal) setMemberRole(w http.ResponseWriter, r *http.Request, c request) {
	target, ok := parseTargetID(w, r)
	if !ok {
		return
	}
	role := tenant.Role(r.PostForm.Get("role"))
	if err := p.tenants.SetRole(r.Context(), c.user, c.tenant.ID, target, role); err != nil {
		p.teamRedo(w, r, c, err, nil)
		return
	}
	p.seeOther(w, r, c.tenant.ID)
}

// transferTeam hands ownership to another member once the caller confirms it.
func (p *Portal) transferTeam(w http.ResponseWriter, r *http.Request, c request) {
	if c.tenant.Role != tenant.Owner {
		p.refuse(w, r, tenant.ErrForbidden)
		return
	}
	target, ok := parseTargetID(w, r)
	if !ok {
		return
	}
	if r.PostForm.Get("confirm") != "yes" {
		p.teamRedo(w, r, c, errConfirmRequired, nil)
		return
	}
	if err := p.tenants.Transfer(r.Context(), c.user, c.tenant.ID, target); err != nil {
		p.teamRedo(w, r, c, err, nil)
		return
	}
	p.seeOther(w, r, c.tenant.ID)
}

// deleteTeam deletes the current team once the caller confirms it. The owner
// check reads the database-backed role, and DeleteTeam checks it again.
func (p *Portal) deleteTeam(w http.ResponseWriter, r *http.Request, c request) {
	if c.tenant.Role != tenant.Owner {
		p.refuse(w, r, tenant.ErrForbidden)
		return
	}
	if !parsePortalForm(w, r) {
		return
	}
	if r.PostForm.Get("confirm") != "yes" {
		p.teamRedo(w, r, c, errConfirmRequired, nil)
		return
	}
	if err := p.tenants.DeleteTeam(r.Context(), c.user, c.tenant.ID); err != nil {
		p.refuse(w, r, err)
		return
	}
	p.seeOther(w, r, 0)
}

// leaveTeam removes the caller from the current team. The owner is refused by
// the tenant service until ownership is transferred.
func (p *Portal) leaveTeam(w http.ResponseWriter, r *http.Request, c request) {
	if err := p.tenants.RemoveMember(r.Context(), c.user, c.tenant.ID, c.user.ID); err != nil {
		p.teamRedo(w, r, c, err, nil)
		return
	}
	p.seeOther(w, r, 0)
}

// inviteURL is the absolute link a person opens to join a team.
func (p *Portal) inviteURL(token string) string {
	return p.publicURL + "/portal/invites/accept?token=" + token
}

// inviteAcceptPage shows the confirm form. A GET never accepts anything, so a
// mail scanner following the link cannot join the team.
func (p *Portal) inviteAcceptPage(w http.ResponseWriter, r *http.Request, c request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	v := inviteView{Token: r.URL.Query().Get("token")}
	if !v.HasConfirm() {
		v.Message = "This invite link is not valid. Ask for a new one."
		p.renderInvite(w, http.StatusNotFound, c, v)
		return
	}
	p.renderInvite(w, http.StatusOK, c, v)
}

// acceptInvite consumes the invitation. The token comes from the form, is
// never logged, and is not echoed back.
func (p *Portal) acceptInvite(w http.ResponseWriter, r *http.Request, c request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !parsePortalForm(w, r) {
		return
	}
	tenantID, err := p.tenants.Accept(r.Context(), c.user, r.PostForm.Get("token"))
	switch {
	case err == nil:
		p.seeOther(w, r, tenantID)
	case errors.Is(err, store.ErrAlreadyMember):
		p.renderInvite(w, http.StatusConflict, c, inviteView{Message: "You are already in this team."})
	case errors.Is(err, store.ErrInvalid), errors.Is(err, store.ErrNotFound):
		p.renderInvite(w, http.StatusNotFound, c, inviteView{Message: "This invite link is not valid. Ask for a new one."})
	default:
		p.fail(w, "accept invite", err)
	}
}

// renderInvite shows the invitation page inside the shell.
func (p *Portal) renderInvite(w http.ResponseWriter, status int, c request, v inviteView) {
	view := newPageView(c, "", "Join a team")
	view.Invite = v
	p.render(w, status, "invite", view)
}
