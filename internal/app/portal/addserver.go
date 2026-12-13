package portal

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

// The Add server flow claims a waiting server by its pairing code: a form for
// the code, a confirm screen that shows what the server said about itself, and
// the claim. Authorization, the attempt limit and the generic wrong-code answer
// are auth.Service's LookupPair and ClaimPair, the same calls the API makes.

// maxServerNameRunes is the longest server name; the API enforces it too.
const maxServerNameRunes = 64

// retryAfterSeconds is what a rate-limited caller is told to wait.
const retryAfterSeconds = "60"

// addServerView is what the Add server page's template receives. A code that
// failed is never echoed back; the confirm step carries a good one in a hidden
// field.
type addServerView struct {
	TenantID  int64
	Confirm   bool
	Code      string
	CodeErr   string
	NameErr   string
	Name      string
	Hostname  string
	SourceIP  string
	DialledAt string
}

// canAddServer is whether the caller may claim a server into the current
// tenant: its owner, or a platform admin. The service decides again on every
// call; this only decides what the page offers.
func canAddServer(c request) bool {
	return c.admin || c.tenant.Role == tenant.Owner
}

func (p *Portal) renderAddServer(w http.ResponseWriter, status int, c request, v addServerView) {
	v.TenantID = c.tenant.ID
	view := newPageView(c, "servers", "Add a server")
	view.AddServer = v
	p.render(w, status, "add-server", view)
}

// addServerPage shows the code form to those who may claim.
func (p *Portal) addServerPage(w http.ResponseWriter, r *http.Request, c request) {
	if !canAddServer(c) {
		p.refuse(w, r, tenant.ErrForbidden)
		return
	}
	p.renderAddServer(w, http.StatusOK, c, addServerView{})
}

// lookupServer shows what the waiting server said about itself. It does not
// spend the code.
func (p *Portal) lookupServer(w http.ResponseWriter, r *http.Request, c request) {
	code, _, ok := p.claimFields(w, r)
	if !ok {
		return
	}
	p.confirmServer(w, r, c, code, "", "")
}

// confirmServer looks the code up and renders the confirm screen, with nameErr
// when a claim was refused for its name.
func (p *Portal) confirmServer(w http.ResponseWriter, r *http.Request, c request, code, name, nameErr string) {
	info, err := p.service.LookupPair(r.Context(), c.user, c.tenant.ID, code)
	if err != nil {
		p.answerAddError(w, r, c, err)
		return
	}
	if name == "" {
		name = defaultServerName(info.Hostname)
	}
	p.renderAddServer(w, http.StatusOK, c, addServerView{
		Confirm: true, Code: code, Name: name, NameErr: nameErr,
		Hostname: info.Hostname, SourceIP: info.SourceIP, DialledAt: info.DialledAt.UTC().Format(time.RFC3339),
	})
}

// claimServer binds the waiting server to the tenant and goes back to the
// Servers page. A reload cannot claim twice: the redirect is a GET.
func (p *Portal) claimServer(w http.ResponseWriter, r *http.Request, c request) {
	code, name, ok := p.claimFields(w, r)
	if !ok {
		return
	}
	_, err := p.service.ClaimPair(r.Context(), c.user, c.tenant.ID, code, name)
	switch {
	case errors.Is(err, auth.ErrInvalidServerName):
		p.confirmServer(w, r, c, code, name, "Name must contain 1 to 64 characters.")
	case err != nil:
		p.answerAddError(w, r, c, err)
	default:
		http.Redirect(w, r, "/portal/servers"+tenantQuery(c.tenant.ID)+"&added=1", http.StatusSeeOther)
	}
}

// claimFields reads the code and the name from a form post.
func (p *Portal) claimFields(w http.ResponseWriter, r *http.Request) (code, name string, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return "", "", false
	}
	return strings.TrimSpace(r.PostForm.Get("code")), r.PostForm.Get("name"), true
}

// answerAddError turns a refusal from the service into a page. A wrong,
// expired or used code is one generic message.
func (p *Portal) answerAddError(w http.ResponseWriter, r *http.Request, c request, err error) {
	switch {
	case errors.Is(err, agents.ErrInvalidCode):
		p.renderAddServer(w, http.StatusUnprocessableEntity, c, addServerView{CodeErr: "That code is invalid or expired."})
	case errors.Is(err, auth.ErrPairRateLimited):
		w.Header().Set("Retry-After", retryAfterSeconds)
		p.renderAddServer(w, http.StatusTooManyRequests, c, addServerView{CodeErr: "Too many attempts. Wait a minute and try again."})
	case errors.Is(err, agents.ErrPairDelivery):
		p.renderAddServer(w, http.StatusBadGateway, c,
			addServerView{CodeErr: "The server did not receive its credential. Ask it for a new code."})
	case errors.Is(err, auth.ErrPairingOff):
		http.NotFound(w, r)
	case errors.Is(err, store.ErrNotFound), errors.Is(err, tenant.ErrForbidden):
		p.refuse(w, r, err)
	default:
		p.fail(w, "add server", err)
	}
}

// defaultServerName suggests a name from the server's own hostname, cut to the
// longest name allowed.
func defaultServerName(hostname string) string {
	name := []rune(strings.TrimSpace(hostname))
	if len(name) > maxServerNameRunes {
		name = name[:maxServerNameRunes]
	}
	return string(name)
}
