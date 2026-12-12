package portal

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// The bootstrap page lets the first platform admin redeem the one-time token
// appd printed at startup. It exists only while nobody is a platform admin:
// once a grant exists, from any source, the page answers 404.

const (
	// bootstrapAttempts is how many redemptions one user may try per window.
	bootstrapAttempts = 5
	// bootstrapWindow is the fixed window the attempts are counted over.
	bootstrapWindow = 10 * time.Minute
	// maxBootstrapTracked bounds the limiter's table.
	maxBootstrapTracked = 10000
)

// bootstrapView is what the bootstrap page's template receives. A submitted
// token is never echoed back into the page.
type bootstrapView struct {
	TokenErr string
	Done     bool
}

// bootstrap renders the bootstrap page inside the portal shell.
func (p *Portal) renderBootstrap(w http.ResponseWriter, status int, c request, v bootstrapView) {
	view := newPageView(c, "", "Become a platform admin")
	view.Bootstrap = v
	p.render(w, status, "bootstrap", view)
}

// bootstrapPage shows the redemption form. Once any platform admin exists it is
// a 404, so the page cannot be used to guess tokens after bootstrap.
func (p *Portal) bootstrapPage(w http.ResponseWriter, r *http.Request, c request) {
	open, err := p.bootstrapOpen(r)
	if err != nil {
		p.fail(w, "check bootstrap state", err)
		return
	}
	if !open {
		http.NotFound(w, r)
		return
	}
	p.renderBootstrap(w, http.StatusOK, c, bootstrapView{})
}

// redeemBootstrap spends the token and grants the signed-in user platform
// admin. Expired, used and wrong tokens all answer the same generic message.
func (p *Portal) redeemBootstrap(w http.ResponseWriter, r *http.Request, c request) {
	open, err := p.bootstrapOpen(r)
	if err != nil {
		p.fail(w, "check bootstrap state", err)
		return
	}
	if !open {
		http.NotFound(w, r)
		return
	}
	if !p.bootstrapLimiter.allow(c.user.ID, time.Now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(bootstrapWindow.Seconds())))
		v := bootstrapView{TokenErr: "Too many attempts. Wait a few minutes and try again."}
		p.renderBootstrap(w, http.StatusTooManyRequests, c, v)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err = r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(r.PostForm.Get("token"))
	err = p.store.ConsumeBootstrapToken(r.Context(), bootstrapHash(token), c.user.ID, time.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		p.log.Info("bootstrap token refused", "user", c.user.ID)
		v := bootstrapView{TokenErr: "That token is not valid. It may have expired, or already have been used."}
		p.renderBootstrap(w, http.StatusUnprocessableEntity, c, v)
	case err != nil:
		p.fail(w, "consume bootstrap token", err)
	default:
		p.log.Info("bootstrap token redeemed", "user", c.user.ID)
		p.renderBootstrap(w, http.StatusOK, c, bootstrapView{Done: true})
	}
}

// bootstrapOpen reports whether the bootstrap page may be used. It is open only
// while nobody is a platform admin, from the table or the legacy file.
func (p *Portal) bootstrapOpen(r *http.Request) (bool, error) {
	any, err := p.service.AnyPlatformAdmin(r.Context())
	if err != nil {
		return false, err
	}
	return !any, nil
}

// bootstrapHash is the only form of a bootstrap token the store compares: the
// raw token is never stored or logged.
func bootstrapHash(token string) []byte { return store.BootstrapTokenHash(token) }

// userLimiter counts attempts per user in a fixed window. It bounds how fast one
// person can try tokens, not a distributed flood; the token's 256 bits make
// guessing hopeless anyway.
type userLimiter struct {
	mu      sync.Mutex
	max     int
	limit   int
	windows map[int64]userWindow
}

type userWindow struct {
	start time.Time
	count int
}

func newUserLimiter(limit int) *userLimiter {
	return &userLimiter{max: maxBootstrapTracked, limit: limit, windows: map[int64]userWindow{}}
}

// allow counts one attempt by user at now and reports whether it is within the
// limit.
func (l *userLimiter) allow(user int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows[user]
	if !ok || now.Sub(w.start) >= bootstrapWindow {
		if len(l.windows) >= l.max {
			l.sweep(now)
		}
		w = userWindow{start: now}
	}
	w.count++
	l.windows[user] = w
	return w.count <= l.limit
}

// sweep drops finished windows, and everything if that is not enough, so the
// table cannot grow without bound.
func (l *userLimiter) sweep(now time.Time) {
	for k, w := range l.windows {
		if now.Sub(w.start) >= bootstrapWindow {
			delete(l.windows, k)
		}
	}
	if len(l.windows) >= l.max {
		clear(l.windows)
	}
}
