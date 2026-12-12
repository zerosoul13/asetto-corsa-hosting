package portal

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// With local accounts there is no provider to sign in at, so the first account
// cannot be created from a signed-in session. Instead the bootstrap page is
// open to an anonymous visitor while nobody is a platform admin, and one
// submission creates the account, spends the token and signs the person in.
//
// The page closes as soon as any platform admin exists, so it can never mint a
// second account behind an operator's back.

const (
	// localBootstrapAttempts is how many first-account attempts one address
	// may make per window.
	localBootstrapAttempts = 10
	// localBootstrapWindow is the fixed window those attempts are counted over.
	localBootstrapWindow = 15 * time.Minute
	// maxLocalBootstrapTracked bounds the limiter's table.
	maxLocalBootstrapTracked = 10000
)

// genericTokenError is one message for an expired, used or wrong token, so a
// visitor learns nothing about which it was.
const genericTokenError = "That setup token is not valid. It may have expired, or already have been used."

// LocalAccounts is the local-mode half of the portal's sign-in service.
// *auth.Service implements it.
type LocalAccounts interface {
	// LocalAccounts reports whether appd uses built-in accounts.
	LocalAccounts() bool
	// CreateFirstLocalAccount creates the account from the bootstrap token and
	// signs it in. It returns store.ErrNotFound for a wrong or spent token,
	// store.ErrConflict for a taken username, and auth.ErrBadUsername or
	// auth.ErrWeakPassword for input a person can fix.
	CreateFirstLocalAccount(ctx context.Context, w http.ResponseWriter, token, username, password string) (store.User, error)
}

// WithLocalAccounts wires the anonymous first-account flow. It is passed only
// when appd runs with -local-accounts; without it the bootstrap page keeps its
// signed-in, OIDC-only behaviour.
func WithLocalAccounts(svc LocalAccounts) Option {
	return func(p *Portal) {
		if svc != nil && svc.LocalAccounts() {
			p.localAccounts = svc
			p.localAttempts = newAttemptLimiter(localBootstrapAttempts)
		}
	}
}

// localBootstrapView is what the first-account template receives. A submitted
// token or password is never echoed back into the page.
type localBootstrapView struct {
	TokenErr    string
	UsernameErr string
	PasswordErr string
	Notice      string
}

// localBootstrapTemplate is a standalone page: there is no signed-in user, so
// there is no portal shell to render it in.
var localBootstrapTemplate = template.Must(template.ParseFS(assets, "templates/local_bootstrap.html"))

// registerLocalBootstrap mounts the anonymous first-account routes. They take
// no session, so in local mode they replace the signed-in bootstrap routes.
func (p *Portal) registerLocalBootstrap(mux *http.ServeMux) {
	mux.Handle("GET /portal/bootstrap", secure(http.HandlerFunc(p.localBootstrapPage)))
	mux.Handle("POST /portal/bootstrap", secure(http.HandlerFunc(p.createLocalBootstrap)))
}

// localBootstrapOpen reports whether the anonymous page may be used: only in
// local mode, and only while nobody is a platform admin.
func (p *Portal) localBootstrapOpen(r *http.Request) (bool, error) {
	if p.localAccounts == nil {
		return false, nil
	}
	any, err := p.service.AnyPlatformAdmin(r.Context())
	if err != nil {
		return false, err
	}
	return !any, nil
}

// localBootstrapGate answers the request itself when the page is closed or
// broken, and reports whether the handler may go on.
func (p *Portal) localBootstrapGate(w http.ResponseWriter, r *http.Request) bool {
	open, err := p.localBootstrapOpen(r)
	if err != nil {
		p.fail(w, "check local bootstrap state", err)
		return false
	}
	if !open {
		http.NotFound(w, r)
		return false
	}
	return true
}

func (p *Portal) localBootstrapPage(w http.ResponseWriter, r *http.Request) {
	if !p.localBootstrapGate(w, r) {
		return
	}
	p.renderLocalBootstrap(w, http.StatusOK, localBootstrapView{})
}

func (p *Portal) createLocalBootstrap(w http.ResponseWriter, r *http.Request) {
	if !p.localBootstrapGate(w, r) {
		return
	}
	if !p.localAttempts.allow(clientAddr(r), time.Now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(localBootstrapWindow.Seconds())))
		p.renderLocalBootstrap(w, http.StatusTooManyRequests,
			localBootstrapView{Notice: "Too many attempts. Wait a few minutes and try again."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	p.submitLocalBootstrap(w, r)
}

// submitLocalBootstrap creates the account and redirects into the portal, which
// the new session now opens.
func (p *Portal) submitLocalBootstrap(w http.ResponseWriter, r *http.Request) {
	_, err := p.localAccounts.CreateFirstLocalAccount(r.Context(), w,
		strings.TrimSpace(r.PostForm.Get("token")), r.PostForm.Get("username"), r.PostForm.Get("password"))
	if err == nil {
		p.log.Info("first local account created from the bootstrap token")
		http.Redirect(w, r, "/portal/", http.StatusSeeOther)
		return
	}
	if v, ok := localBootstrapError(err); ok {
		p.renderLocalBootstrap(w, http.StatusUnprocessableEntity, v)
		return
	}
	p.fail(w, "create first local account", err)
}

// localBootstrapError maps a refusal a person can act on to the form's message,
// and reports false for a failure only the log can explain.
func localBootstrapError(err error) (localBootstrapView, bool) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return localBootstrapView{TokenErr: genericTokenError}, true
	case errors.Is(err, store.ErrConflict):
		return localBootstrapView{UsernameErr: "That username is taken. Choose another."}, true
	case errors.Is(err, auth.ErrBadUsername):
		return localBootstrapView{UsernameErr: auth.ErrBadUsername.Error()}, true
	case errors.Is(err, auth.ErrWeakPassword):
		return localBootstrapView{PasswordErr: auth.ErrWeakPassword.Error()}, true
	}
	return localBootstrapView{}, false
}

func (p *Portal) renderLocalBootstrap(w http.ResponseWriter, status int, v localBootstrapView) {
	var buf strings.Builder
	if err := localBootstrapTemplate.Execute(&buf, v); err != nil {
		p.fail(w, "render local bootstrap", err)
		return
	}
	writeHTML(w, status, []byte(buf.String()))
}

// clientAddr is the connection's address, never a forwarded header, so a client
// cannot dodge the limit by claiming another address.
func clientAddr(r *http.Request) string { return r.RemoteAddr }

// attemptLimiter counts first-account attempts per client address in a fixed
// window. It is separate from userLimiter, which counts a signed-in user's
// token redemptions, because this one runs before any user exists.
type attemptLimiter struct {
	mu      sync.Mutex
	max     int
	limit   int
	windows map[string]attemptWindow
}

type attemptWindow struct {
	start time.Time
	count int
}

func newAttemptLimiter(limit int) *attemptLimiter {
	return &attemptLimiter{max: maxLocalBootstrapTracked, limit: limit, windows: map[string]attemptWindow{}}
}

// allow counts one attempt by key at now and reports whether it is within the
// limit.
func (l *attemptLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= localBootstrapWindow {
		if len(l.windows) >= l.max {
			l.sweep(now)
		}
		w = attemptWindow{start: now}
	}
	w.count++
	l.windows[key] = w
	return w.count <= l.limit
}

// sweep drops finished windows, and everything if that is still not enough, so
// the table cannot grow without bound.
func (l *attemptLimiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if now.Sub(w.start) >= localBootstrapWindow {
			delete(l.windows, k)
		}
	}
	if len(l.windows) >= l.max {
		clear(l.windows)
	}
}
