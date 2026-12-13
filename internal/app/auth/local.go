package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// Local accounts limit how fast one client address, and one username, may fail
// to sign in. The counters are on failures, so a working account is never
// locked out by its own successes.
const (
	localLoginAttempts = 10
	localLoginWindow   = 15 * time.Minute
	maxLocalFormBytes  = 4 << 10
)

var (
	// errBadCredentials covers a wrong username and a wrong password alike: the
	// caller shows one generic message either way, so a visitor cannot learn
	// which usernames exist.
	errBadCredentials = errors.New("bad credentials")
	errRateLimited    = errors.New("too many attempts")
	// errLocalNoTokens is what a bearer token or a device login would need:
	// local accounts issue no access tokens.
	errLocalNoTokens = errors.New("local accounts have no API access tokens")
)

// LocalAccounts reports whether appd uses built-in username and password
// accounts instead of an OIDC provider.
func (s *Service) LocalAccounts() bool { return s.cfg.Local }

// handleLocalLoginForm renders the username and password form.
func (s *Service) handleLocalLoginForm(w http.ResponseWriter, _ *http.Request) {
	renderPage(w, http.StatusOK, localLoginPage)
}

// handleLocalLoginSubmit checks a username and password and opens a session.
// A wrong username and a wrong password answer the same generic page with the
// same status, and an unknown username pays for a password hash anyway, so
// neither the page nor the timing says whether an account exists.
func (s *Service) handleLocalLoginSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ip := clientKey(r)
	if s.loginIPs.blocked(ip, s.now()) {
		s.refuseLocalLogin(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLocalFormBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	username, password := r.PostForm.Get("username"), r.PostForm.Get("password")
	user, err := s.authenticateLocal(r.Context(), username, password)
	switch {
	case err == nil:
		s.completeLocalLogin(w, r, user)
	case errors.Is(err, errRateLimited):
		s.refuseLocalLogin(w)
	case errors.Is(err, errBadCredentials):
		s.recordLocalFailure(ip, username)
		renderPage(w, http.StatusUnauthorized, localLoginFailedPage)
	default:
		s.retry(w, &signInError{http.StatusInternalServerError, "local-user", err})
	}
}

// recordLocalFailure counts one failed sign-in against the address and, when it
// is a valid name, against the username too.
func (s *Service) recordLocalFailure(ip, username string) {
	s.loginIPs.record(ip, s.now())
	if name, err := NormalizeUsername(username); err == nil {
		s.loginNames.record(name, s.now())
	}
}

// authenticateLocal resolves a local account and verifies its password. The
// store holds only a PHC argon2id string, so the raw password never persists.
func (s *Service) authenticateLocal(ctx context.Context, rawUser, password string) (store.User, error) {
	name, err := NormalizeUsername(rawUser)
	if err != nil {
		burnPasswordCheck(password)
		return store.User{}, errBadCredentials
	}
	if s.loginNames.blocked(name, s.now()) {
		return store.User{}, errRateLimited
	}
	user, hash, err := s.store.LocalCredential(ctx, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		burnPasswordCheck(password)
		return store.User{}, errBadCredentials
	case err != nil:
		return store.User{}, err
	}
	ok, err := VerifyPassword(password, hash)
	if err != nil {
		s.log.Warn("stored password hash is unreadable", "user", user.ID, "error", err)
		return store.User{}, errInternal
	}
	if !ok {
		return store.User{}, errBadCredentials
	}
	if err = s.ensurePersonal(ctx, user); err != nil {
		return store.User{}, err
	}
	return user, nil
}

// completeLocalLogin opens the session and sends the user to the portal. The
// session the browser already held is ended, so signing in leaves none behind.
func (s *Service) completeLocalLogin(w http.ResponseWriter, r *http.Request, user store.User) {
	if err := s.startSession(r.Context(), w, user); err != nil {
		s.retry(w, &signInError{http.StatusInternalServerError, "session", err})
		return
	}
	s.dropHeldSession(r)
	http.Redirect(w, r, "/portal/", http.StatusSeeOther)
}

// refuseLocalLogin answers a rate-limited attempt without touching the store,
// so a flood of guesses cannot turn into a flood of password hashes.
func (s *Service) refuseLocalLogin(w http.ResponseWriter) {
	s.log.Debug("local sign-in rate limited")
	w.Header().Set("Retry-After", strconv.Itoa(int(localLoginWindow.Seconds())))
	renderPage(w, http.StatusTooManyRequests, localRetryPage)
}

// checkFirstAccount validates the first-account form and checks the token
// before any password hash: a wrong token must not cost one, because anonymous
// visitors could otherwise use the form to burn memory.
func (s *Service) checkFirstAccount(ctx context.Context, token, username, password string) (string, error) {
	name, err := NormalizeUsername(username)
	if err != nil {
		return "", err
	}
	if err = ValidatePassword(password); err != nil {
		return "", err
	}
	live, err := s.store.BootstrapTokenLive(ctx, store.BootstrapTokenHash(token), s.now())
	if err != nil {
		return "", err
	}
	if !live {
		return "", store.ErrNotFound
	}
	return name, nil
}

// CreateFirstLocalAccount creates the first local account from the bootstrap
// token, makes it a platform admin and signs it in. The token is spent in the
// same transaction that creates the user, so a failure leaves no half-set-up
// account and does not cost the operator an attempt.
func (s *Service) CreateFirstLocalAccount(ctx context.Context, w http.ResponseWriter, token, username, password string) (store.User, error) {
	if !s.cfg.Local {
		return store.User{}, errors.New("appd is not using local accounts")
	}
	name, err := s.checkFirstAccount(ctx, token, username, password)
	if err != nil {
		return store.User{}, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return store.User{}, fmt.Errorf("hash password: %w", err)
	}
	user, err := s.store.CreateLocalUserFromBootstrap(ctx, name, hash, store.BootstrapTokenHash(token), s.now())
	if err != nil {
		return store.User{}, err
	}
	if err = s.ensurePersonal(ctx, user); err != nil {
		return store.User{}, err
	}
	if err = s.startSession(ctx, w, user); err != nil {
		return store.User{}, err
	}
	return user, nil
}
