package portal

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// requestFilter is one state link on the Requests page.
type requestFilter struct {
	Value   string
	Label   string
	Current bool
}

// requestRow is one row of the requests table: a request, its state in words,
// and an optional message about the decision just made.
type requestRow struct {
	store.HostingRequestView
	StateLabel string
	Tone       string
	Notice     string
}

// requestsView is what the Requests page and its table template receive.
type requestsView struct {
	Label    string
	Filters  []requestFilter
	Requests []requestRow
	Notice   string
}

var requestStates = []struct{ value, label string }{
	{store.StatePending, "Pending"},
	{store.StateApproved, "Approved"},
	{store.StateDenied, "Denied"},
}

// filterState reads the ?state= value the way the API does: empty means
// pending. It reports false for anything that is not one of the three states.
func filterState(raw string) (string, bool) {
	if raw == "" {
		return store.StatePending, true
	}
	if !store.ValidHostingState(raw) {
		return "", false
	}
	return raw, true
}

func filtersFor(state string) []requestFilter {
	out := make([]requestFilter, 0, len(requestStates))
	for _, s := range requestStates {
		out = append(out, requestFilter{Value: s.value, Label: s.label, Current: s.value == state})
	}
	return out
}

// newRequestRow fills in the words a row shows for a request's state.
func newRequestRow(view store.HostingRequestView) requestRow {
	label, tone := stateLabel(view.State)
	return requestRow{HostingRequestView: view, StateLabel: label, Tone: tone}
}

// requestsPage is the platform-admin list of hosting requests. Only a platform
// admin may open it; the decision is made here from configuration, so a
// non-admin gets the portal's 403 page and never the navigation link.
func (p *Portal) requestsPage(w http.ResponseWriter, r *http.Request, c request) {
	if !c.admin {
		p.forbidden(w, c)
		return
	}
	state, ok := filterState(r.URL.Query().Get("state"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	v, err := p.requestsView(r, state, "")
	if err != nil {
		p.fail(w, "load hosting requests", err)
		return
	}
	p.renderRequests(w, c, http.StatusOK, v)
}

func (p *Portal) requestsView(r *http.Request, state, notice string) (requestsView, error) {
	views, err := p.store.ListHostingRequestViews(r.Context(), state)
	if err != nil {
		return requestsView{}, err
	}
	label, _ := stateLabel(state)
	rows := make([]requestRow, 0, len(views))
	for _, view := range views {
		rows = append(rows, newRequestRow(view))
	}
	return requestsView{Label: label, Filters: filtersFor(state), Requests: rows, Notice: notice}, nil
}

func (p *Portal) renderRequests(w http.ResponseWriter, c request, status int, v requestsView) {
	view := newPageView(c, adminNav.key, adminNav.label)
	view.Requests = v
	p.render(w, status, adminNav.key, view)
}

// decideRequest approves or denies a pending request. It calls the same
// service method as the API, so the approval event is emitted exactly once, by
// one implementation. The platform-admin check is repeated against
// configuration here, not taken from the page.
func (p *Portal) decideRequest(w http.ResponseWriter, r *http.Request, c request) {
	if !c.admin {
		p.forbidden(w, c)
		return
	}
	state, ok := decisionState(r.PathValue("decision"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	id, ok := pathID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	p.settleDecision(w, r, c, id, state)
}

// settleDecision decides one request and answers with the matching page, row
// or error.
func (p *Portal) settleDecision(w http.ResponseWriter, r *http.Request, c request, id int64, state string) {
	_, err := p.service.DecideHostingRequest(r.Context(), c.user, id, state)
	switch {
	case errors.Is(err, auth.ErrNotPlatformAdmin):
		p.forbidden(w, c)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrConflict):
		p.decisionConflict(w, r, c, id)
	case err != nil:
		p.fail(w, "decide hosting request", err)
	default:
		p.decisionDone(w, r, id)
	}
}

// pathID parses a positive integer path value.
func pathID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// decisionState maps the path segment to the state it moves a request to.
func decisionState(action string) (string, bool) {
	switch action {
	case "approve":
		return store.StateApproved, true
	case "deny":
		return store.StateDenied, true
	}
	return "", false
}

// decisionDone answers a committed decision: the refreshed row for htmx, or a
// redirect back to the list so a reload does not resubmit the form.
func (p *Portal) decisionDone(w http.ResponseWriter, r *http.Request, id int64) {
	if !isHTMX(r) {
		http.Redirect(w, r, adminNav.path, http.StatusSeeOther)
		return
	}
	row, ok := p.loadRow(w, r, id, "")
	if ok {
		p.renderRow(w, http.StatusOK, row)
	}
}

// decisionConflict answers a request that was already decided: the row, with
// its current state, for htmx to swap in; the page, with the same message, for
// a plain form post. The page keeps the 409 that means "already decided"; the
// htmx response is 200 because the shell's htmx config does not swap 4xx, and
// the row has to arrive for the message to be seen.
func (p *Portal) decisionConflict(w http.ResponseWriter, r *http.Request, c request, id int64) {
	row, ok := p.loadRow(w, r, id, "Already decided: ")
	if !ok {
		return
	}
	if isHTMX(r) {
		p.renderRow(w, http.StatusOK, row)
		return
	}
	v, err := p.requestsView(r, store.StatePending, row.Notice)
	if err != nil {
		p.fail(w, "load hosting requests", err)
		return
	}
	p.renderRequests(w, c, http.StatusConflict, v)
}

// loadRow reads one request for its row. A noticePrefix is completed with the
// request's current state, as in "Already decided: approved"; an empty prefix
// leaves the row without a notice.
func (p *Portal) loadRow(w http.ResponseWriter, r *http.Request, id int64, noticePrefix string) (requestRow, bool) {
	view, err := p.store.HostingRequestViewByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return requestRow{}, false
	}
	if err != nil {
		p.fail(w, "load hosting request", err)
		return requestRow{}, false
	}
	row := newRequestRow(view)
	if noticePrefix != "" {
		row.Notice = noticePrefix + view.State
	}
	return row, true
}

func (p *Portal) renderRow(w http.ResponseWriter, status int, row requestRow) {
	var buf bytes.Buffer
	if err := requestsTemplate.ExecuteTemplate(&buf, "request-row", row); err != nil {
		p.fail(w, "render request row", err)
		return
	}
	writeHTML(w, status, buf.Bytes())
}

// forbidden shows the portal's 403 page inside the shell, so a refused caller
// still has the navigation and a way onward.
func (p *Portal) forbidden(w http.ResponseWriter, c request) {
	p.render(w, http.StatusForbidden, "forbidden", newPageView(c, "", "Forbidden"))
}
