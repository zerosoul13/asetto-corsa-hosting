package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const sessionCookie = "__Host-session"

type ctxKey struct{}

// UserFrom returns the user Require authenticated for r.
func UserFrom(ctx context.Context) (store.User, bool) {
	u, ok := ctx.Value(ctxKey{}).(store.User)
	return u, ok
}

var (
	errUnauthorized = errors.New("unauthorized")
	errForbidden    = errors.New("forbidden")
	errInternal     = errors.New("internal error")
)

// sessionHash is the only form of a session id the database holds.
func sessionHash(id string) []byte {
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}

// startSession creates a session for u and sets its cookie.
func (s *Service) startSession(ctx context.Context, w http.ResponseWriter, u store.User) error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now()
	if err := s.store.CreateSession(ctx, sessionHash(id), u.ID, now, now.Add(sessionTTL)); err != nil {
		return err
	}
	http.SetCookie(w, sessionCookieFor(id, int(sessionTTL.Seconds())))
	return nil
}

func sessionCookieFor(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	}
}

// sameOrigin reports whether the request came from a page served by appd.
// Browsers always send Origin on a cross-origin or POST request; a missing or
// different one is refused.
func (s *Service) sameOrigin(r *http.Request) bool {
	got, ok := canonicalOrigin(r.Header.Get("Origin"))
	return ok && got == s.origin
}

// dropHeldSession ends the session the browser presented, if any, once a new
// one replaces it, so signing in again leaves no stale session behind.
func (s *Service) dropHeldSession(r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return
	}
	if err = s.store.DeleteSession(r.Context(), sessionHash(c.Value)); err != nil {
		s.log.Warn("could not end the replaced session", "error", err)
	}
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err = s.store.DeleteSession(r.Context(), sessionHash(c.Value)); err != nil {
			s.log.Warn("sign-out failed to delete the session", "error", err)
			http.Error(w, "could not sign out, try again", http.StatusInternalServerError)
			return
		}
	}
	http.SetCookie(w, sessionCookieFor("", -1))
	renderPage(w, http.StatusOK, signedOutPage)
}

// Require runs next only for an authenticated request: a valid session cookie
// or an `Authorization: Bearer` access token. A cookie is ambient credential,
// so a state-changing request authenticated by one must also be same-origin;
// a bearer token is sent deliberately and needs no such check.
func (s *Service) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := s.requestUser(r)
		if err != nil {
			s.writeAuthFailure(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
	})
}

func (s *Service) writeAuthFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errLocalNoTokens):
		writeError(w, http.StatusUnauthorized, "local accounts do not issue API access tokens; use an OIDC provider")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, errProviderUnavailable):
		writeError(w, http.StatusServiceUnavailable, "identity provider unavailable")
	case errors.Is(err, errInternal):
		writeError(w, http.StatusInternalServerError, "internal server error")
	default:
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, "unauthorized")
	}
}

// RequirePage is Require for browser pages: it accepts only a session cookie,
// never a bearer token, and sends a visitor without a valid session to the
// sign-in page instead of answering with JSON. Like Require, it refuses
// cross-origin writes made with the cookie.
func (s *Service) RequirePage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, err := s.cookieUser(r)
		switch {
		case err == nil:
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
		case errors.Is(err, errForbidden):
			http.Error(w, "forbidden", http.StatusForbidden)
		case errors.Is(err, errUnauthorized):
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		default:
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
	})
}

func (s *Service) requestUser(r *http.Request) (store.User, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		// Local accounts issue no access tokens, so no bearer token can be
		// valid. Saying so beats a bare 401 that looks like a bad token.
		if s.cfg.Local {
			return store.User{}, errLocalNoTokens
		}
		scheme, token, ok := strings.Cut(h, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			return store.User{}, errUnauthorized
		}
		return s.bearerUser(r.Context(), token)
	}
	return s.cookieUser(r)
}

// cookieUser authenticates the browser session cookie.
func (s *Service) cookieUser(r *http.Request) (store.User, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return store.User{}, errUnauthorized
	}
	u, err := s.store.SessionUser(r.Context(), sessionHash(c.Value), s.now())
	if err != nil {
		return store.User{}, errUnauthorized
	}
	return s.sessionUser(r, u)
}

func (s *Service) sessionUser(r *http.Request, u store.User) (store.User, error) {
	if !safeMethod(r.Method) && !s.sameOrigin(r) {
		// Say why: a page opened at another address than -public-url (say,
		// localhost instead of 127.0.0.1) is refused here with a bare 403.
		s.log.Warn("refused a cross-origin write; open the portal at the public URL",
			"origin", clipHeader(r.Header.Get("Origin")), "want", s.origin, "path", r.URL.Path)
		return store.User{}, errForbidden
	}
	if err := s.ensurePersonal(r.Context(), u); err != nil {
		return store.User{}, err
	}
	return u, nil
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// bearerUser verifies an access token as a JWT against the provider's keys:
// signature, issuer, audience and expiry, asymmetric algorithms only.
func (s *Service) bearerUser(ctx context.Context, raw string) (store.User, error) {
	d, err := s.provider(ctx)
	if err != nil {
		return store.User{}, err
	}
	ctx = s.httpCtx(ctx)
	tok, err := d.access.Verify(ctx, raw)
	if err != nil {
		s.log.Debug("bearer token refused", "error", err)
		return store.User{}, errUnauthorized
	}
	var all map[string]json.RawMessage
	if err = tok.Claims(&all); err != nil || isIDToken(all) {
		s.log.Debug("bearer token refused: it is an ID token or unreadable")
		return store.User{}, errUnauthorized
	}
	var c idClaims
	if err = tok.Claims(&c); err != nil {
		return store.User{}, errUnauthorized
	}
	return s.userFor(ctx, tok.Subject, c)
}

// isIDToken reports whether the claims include any that only an ID token
// carries. go-oidc verifies a token as an ID token and does not tell the two
// kinds apart, so an ID token, which is meant for appd's own sign-in and not
// for calling APIs, must be refused here. auth_time is not a marker: access
// tokens may carry it too (RFC 9068), and Autentico's always do.
func isIDToken(claims map[string]json.RawMessage) bool {
	for _, k := range []string{"nonce", "at_hash"} {
		if _, ok := claims[k]; ok {
			return true
		}
	}
	return false
}

// userFor resolves the bearer's user, writing to the database at most once per
// lastSeenInterval for each subject.
func (s *Service) userFor(ctx context.Context, subject string, c idClaims) (store.User, error) {
	now := s.now()
	if user, ok := s.cachedUser(subject, now); ok {
		if err := s.ensurePersonal(ctx, user); err != nil {
			return store.User{}, err
		}
		return user, nil
	}
	return s.resolveBearerUser(ctx, subject, c, now)
}

func (s *Service) cachedUser(subject string, now time.Time) (store.User, bool) {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	if e, ok := s.seen[subject]; ok && now.Sub(e.at) < lastSeenInterval {
		return e.user, true
	}
	return store.User{}, false
}

func (s *Service) resolveBearerUser(ctx context.Context, subject string, c idClaims, now time.Time) (store.User, error) {
	u, err := s.store.ResolveUser(ctx, s.cfg.Issuer, subject, c.Email, c.displayName(), now)
	if err != nil {
		s.log.Warn("resolve user for bearer token", "error", err)
		return store.User{}, errUnauthorized
	}
	if err = s.ensurePersonal(ctx, u); err != nil {
		return store.User{}, err
	}
	s.seenMu.Lock()
	if len(s.seen) >= maxSeenUsers {
		clear(s.seen)
	}
	s.seen[subject] = seenUser{user: u, at: now}
	s.seenMu.Unlock()
	return u, nil
}

func (s *Service) ensurePersonal(ctx context.Context, user store.User) error {
	if err := s.tenants.EnsurePersonal(ctx, user); err != nil {
		s.log.Warn("ensure personal tenant", "user", user.ID, "error", err)
		return errInternal
	}
	return nil
}

func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) {
	u, _ := UserFrom(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}{u.ID, u.Name})
}

func (s *Service) handleTenants(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	tenants, err := s.tenants.List(r.Context(), user)
	if err != nil {
		s.log.Warn("list user tenants", "user", user.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(tenants)
}

func (s *Service) handleTenant(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	item, err := s.tenants.Get(r.Context(), user, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Warn("get user tenant", "user", user.ID, "tenant", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(item)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// retry logs why a sign-in failed and shows the retry page. Nothing about the
// failure reaches the page, and no token is logged.
func (s *Service) retry(w http.ResponseWriter, e *signInError) {
	s.log.Warn("sign-in failed", "stage", e.stage, "reason", describe(e.err))
	renderPage(w, e.status, retryPage)
}

// clipHeader bounds a client-supplied header before it is logged.
func clipHeader(v string) string {
	const limit = 200
	if len(v) > limit {
		return v[:limit] + "…"
	}
	return v
}
