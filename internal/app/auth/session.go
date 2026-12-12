package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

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
		switch {
		case err == nil:
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
		case errors.Is(err, errForbidden):
			writeError(w, http.StatusForbidden, "forbidden")
		case errors.Is(err, errProviderUnavailable):
			writeError(w, http.StatusServiceUnavailable, "identity provider unavailable")
		default:
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "unauthorized")
		}
	})
}

func (s *Service) requestUser(r *http.Request) (store.User, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, token, ok := strings.Cut(h, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			return store.User{}, errUnauthorized
		}
		return s.bearerUser(r.Context(), token)
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return store.User{}, errUnauthorized
	}
	u, err := s.store.SessionUser(r.Context(), sessionHash(c.Value), s.now())
	if err != nil {
		return store.User{}, errUnauthorized
	}
	if !safeMethod(r.Method) && !s.sameOrigin(r) {
		return store.User{}, errForbidden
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
	s.seenMu.Lock()
	if e, ok := s.seen[subject]; ok && now.Sub(e.at) < lastSeenInterval {
		s.seenMu.Unlock()
		return e.user, nil
	}
	s.seenMu.Unlock()
	u, err := s.store.ResolveUser(ctx, s.cfg.Issuer, subject, c.Email, c.displayName(), now)
	if err != nil {
		s.log.Warn("resolve user for bearer token", "error", err)
		return store.User{}, errUnauthorized
	}
	s.seenMu.Lock()
	if len(s.seen) >= maxSeenUsers {
		clear(s.seen)
	}
	s.seen[subject] = seenUser{user: u, at: now}
	s.seenMu.Unlock()
	return u, nil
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
