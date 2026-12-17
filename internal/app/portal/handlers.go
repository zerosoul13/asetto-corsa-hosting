package portal

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

const maxFormBytes = 8 << 10

// navItem is one link in the primary navigation.
type navItem struct {
	Label   string
	Href    string
	Current bool
}

// navPages lists the shell's pages in order with the least role that may open
// each. The navigation shows a page only to roles that may open it.
var navPages = []struct {
	key, label, path string
	min              tenant.Role
}{
	{"overview", "Overview", "/portal/", tenant.Member},
	{"servers", "Servers", "/portal/servers", tenant.Member},
	{"team", "Team", "/portal/team", tenant.Member},
	{"settings", "Settings", "/portal/settings", tenant.Admin},
}

// adminNav is the platform-admin page. It belongs to no tenant, so it is
// offered only because of who the caller is to the platform, which the server
// decides from configuration: a non-admin never receives the link.
var adminNav = struct{ key, label, path string }{"requests", "Requests", "/portal/admin/requests"}

func atLeast(role, min tenant.Role) bool {
	rank := map[tenant.Role]int{tenant.Member: 1, tenant.Admin: 2, tenant.Owner: 3}
	return rank[role] >= rank[min]
}

func tenantQuery(id int64) string { return "?tenant=" + strconv.FormatInt(id, 10) }

func navFor(c request, current string) []navItem {
	var items []navItem
	for _, n := range navPages {
		if atLeast(c.tenant.Role, n.min) {
			items = append(items, navItem{Label: n.label, Href: n.path + tenantQuery(c.tenant.ID), Current: n.key == current})
		}
	}
	if c.admin && c.hosting {
		items = append(items, navItem{Label: adminNav.label, Href: adminNav.path, Current: adminNav.key == current})
	}
	return items
}

func roleLabel(r tenant.Role) string {
	switch r {
	case tenant.Owner:
		return "Owner"
	case tenant.Admin:
		return "Admin"
	default:
		return "Member"
	}
}

// pageView is what every page template receives.
type pageView struct {
	Title      string
	Account    string
	Tenant     tenant.Tenant
	Role       string
	Nav        []navItem
	Workspaces []navItem
	// HostingRequests is whether the request step is on; the Hosting card and
	// the Requests page exist only then.
	HostingRequests bool
	Hosting         hostingView
	Requests        requestsView
	Team            teamView
	Invite          inviteView
	Servers         serversView
	Bootstrap       bootstrapView
	AddServer       addServerView
	Content         contentView
	Config          configView
}

func newPageView(c request, key, title string) pageView {
	return pageView{
		Title:           title,
		Account:         c.user.Name,
		Tenant:          c.tenant,
		Role:            roleLabel(c.tenant.Role),
		Nav:             navFor(c, key),
		Workspaces:      workspacesFor(c),
		HostingRequests: c.hosting,
	}
}

// workspacesFor lists every workspace the caller belongs to, for the
// navigation's switcher. It comes from the tenant service, so a visitor sees
// only their own teams.
func workspacesFor(c request) []navItem {
	items := make([]navItem, 0, len(c.all))
	for _, t := range c.all {
		items = append(items, navItem{
			Label:   t.Name,
			Href:    "/portal/team" + tenantQuery(t.ID),
			Current: t.ID == c.tenant.ID,
		})
	}
	return items
}

// page serves one full page to roles of at least min.
func (p *Portal) page(key string, min tenant.Role) http.Handler {
	return p.protected(func(w http.ResponseWriter, r *http.Request, c request) {
		if !atLeast(c.tenant.Role, min) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		view := newPageView(c, key, titleFor(key))
		if err := p.loadPageData(r, c, key, &view); err != nil {
			p.fail(w, "load page data for "+key, err)
			return
		}
		p.render(w, http.StatusOK, key, view)
	})
}

// loadPageData fills the parts of a page that come from the database or the
// agent channel. A page without any needs its view as it is.
func (p *Portal) loadPageData(r *http.Request, c request, key string, view *pageView) error {
	switch key {
	case "overview":
		if !c.hosting {
			return nil
		}
		v, err := p.hostingView(r, c)
		if err != nil {
			return err
		}
		view.Hosting = v
	case "servers":
		v, err := p.serversView(r, c, true)
		if err != nil {
			return err
		}
		view.Servers = v
	}
	return nil
}

func titleFor(key string) string {
	for _, n := range navPages {
		if n.key == key {
			return n.label
		}
	}
	if key == adminNav.key {
		return adminNav.label
	}
	return "Portal"
}

func (p *Portal) render(w http.ResponseWriter, status int, key string, view pageView) {
	var buf bytes.Buffer
	if err := pageTemplates[key].Execute(&buf, view); err != nil {
		p.fail(w, "render "+key, err)
		return
	}
	writeHTML(w, status, buf.Bytes())
}

func writeHTML(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (p *Portal) fail(w http.ResponseWriter, what string, err error) {
	p.log.Warn("portal: "+what, "error", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// hostingView is the Hosting access card. The request form is offered only to
// roles that may submit one, and only when no request is pending.
type hostingView struct {
	TenantID   int64
	CanRequest bool
	Latest     *store.HostingRequest
	State      string
	Tone       string
	Regions    []string
	Purpose    string
	Region     string
	PurposeErr string
	RegionErr  string
	Notice     string
}

func (h hostingView) ShowForm() bool {
	return h.CanRequest && (h.Latest == nil || h.Latest.State != store.StatePending)
}

func (h hostingView) HasError() bool {
	return h.PurposeErr != "" || h.RegionErr != "" || h.Notice != ""
}

func (p *Portal) hostingView(r *http.Request, c request) (hostingView, error) {
	requests, err := p.store.ListTenantHostingRequests(r.Context(), c.tenant.ID)
	if err != nil {
		return hostingView{}, err
	}
	v := hostingView{
		TenantID: c.tenant.ID, CanRequest: atLeast(c.tenant.Role, tenant.Admin),
		Regions: store.AllowedRegions, State: "Not requested", Tone: "idle",
	}
	if len(requests) > 0 {
		v.Latest = &requests[0]
		v.State, v.Tone = stateLabel(requests[0].State)
	}
	return v, nil
}

func stateLabel(state string) (label, tone string) {
	switch state {
	case store.StatePending:
		return "Pending", "busy"
	case store.StateApproved:
		return "Approved", "ok"
	case store.StateDenied:
		return "Denied", "bad"
	}
	return "Unknown", "unknown"
}

// hostingFragment is the card alone, for htmx to swap in. It reads like the
// overview does: any member may see it, and only admins get the form.
func (p *Portal) hostingFragment(w http.ResponseWriter, r *http.Request, c request) {
	v, err := p.hostingView(r, c)
	if err != nil {
		p.fail(w, "load hosting access", err)
		return
	}
	p.renderFragment(w, http.StatusOK, v)
}

func (p *Portal) renderFragment(w http.ResponseWriter, status int, v hostingView) {
	var buf bytes.Buffer
	if err := fragmentTemplate.ExecuteTemplate(&buf, "hosting", v); err != nil {
		p.fail(w, "render hosting access", err)
		return
	}
	writeHTML(w, status, buf.Bytes())
}

// requestHosting records a hosting request. Only owners and admins may; the
// role is checked again against the database, not taken from the page.
func (p *Portal) requestHosting(w http.ResponseWriter, r *http.Request, c request) {
	if _, err := p.tenants.Authorize(r.Context(), c.user, c.tenant.ID, tenant.Admin); err != nil {
		p.refuse(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	purpose, region := r.PostForm.Get("purpose"), r.PostForm.Get("region")
	v, err := p.hostingView(r, c)
	if err != nil {
		p.fail(w, "load hosting access", err)
		return
	}
	v.Purpose, v.Region = purpose, region
	if v.PurposeErr, v.RegionErr = fieldErrors(purpose, region); v.HasError() {
		p.answerForm(w, r, c, v, http.StatusUnprocessableEntity)
		return
	}
	_, err = p.store.CreateHostingRequest(r.Context(), c.tenant.ID, c.user.ID, purpose, region)
	switch {
	case errors.Is(err, store.ErrConflict):
		v.Notice = "This workspace already has a pending hosting request."
		p.answerForm(w, r, c, v, http.StatusUnprocessableEntity)
	case err != nil:
		p.fail(w, "create hosting request", err)
	default:
		p.created(w, r, c)
	}
}

func (p *Portal) refuse(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, tenant.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		p.fail(w, "authorize", err)
	}
}

// fieldErrors describes what is wrong with a submission in words a person can
// act on. Both are empty when the submission is valid.
func fieldErrors(purpose, region string) (purposeErr, regionErr string) {
	if store.ValidateHostingRequest(purpose, store.AllowedRegions[0]) != nil {
		purposeErr = "Describe what the server is for, in 1 to 500 characters."
	}
	if store.ValidateHostingRequest("x", region) != nil {
		regionErr = "Choose one of the listed regions."
	}
	return purposeErr, regionErr
}

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// answerForm shows the card again with its errors: alone for htmx, which swaps
// it in, and inside the overview page for a plain form post.
func (p *Portal) answerForm(w http.ResponseWriter, r *http.Request, c request, v hostingView, status int) {
	if isHTMX(r) {
		p.renderFragment(w, status, v)
		return
	}
	view := newPageView(c, "overview", "Overview")
	view.Hosting = v
	p.render(w, status, "overview", view)
}

// created answers a successful request: the refreshed card for htmx, or a
// redirect back to the card so a reload does not resubmit the form.
func (p *Portal) created(w http.ResponseWriter, r *http.Request, c request) {
	if !isHTMX(r) {
		http.Redirect(w, r, "/portal/"+tenantQuery(c.tenant.ID)+"#hosting-access", http.StatusSeeOther)
		return
	}
	v, err := p.hostingView(r, c)
	if err != nil {
		p.fail(w, "load hosting access", err)
		return
	}
	p.renderFragment(w, http.StatusOK, v)
}
