package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const loginCookie = "__Secure-login"

// signInError is a failed sign-in step. stage and err go to the log; the user
// sees only the retry page.
type signInError struct {
	status int
	stage  string
	err    error
}

func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.limiter.allow(clientKey(r), s.now()) {
		w.Header().Set("Retry-After", strconv.Itoa(int(loginWindow.Seconds())))
		s.log.Debug("sign-in rate limited", "client", clientKey(r))
		renderPage(w, http.StatusTooManyRequests, retryPage)
		return
	}
	d, err := s.provider(r.Context())
	if err != nil {
		s.retry(w, &signInError{http.StatusServiceUnavailable, "discovery", err})
		return
	}
	p := pending{state: randomToken(), nonce: randomToken(), verifier: oauth2.GenerateVerifier()}
	handle := s.logins.add(p, s.now())
	http.SetCookie(w, &http.Cookie{
		Name: loginCookie, Value: handle, Path: "/auth/callback", MaxAge: int(loginTTL.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, d.oauth.AuthCodeURL(p.state,
		oauth2.S256ChallengeOption(p.verifier), oauth2.SetAuthURLParam("nonce", p.nonce)), http.StatusFound)
}

func (s *Service) handleCallback(w http.ResponseWriter, r *http.Request) {
	user, failed := s.completeSignIn(w, r)
	if failed != nil {
		s.retry(w, failed)
		return
	}
	if err := s.startSession(r.Context(), w, user); err != nil {
		s.retry(w, &signInError{http.StatusInternalServerError, "session", err})
		return
	}
	s.dropHeldSession(r)
	renderPage(w, http.StatusOK, signedInPage(user.Name))
}

// completeSignIn checks the callback against the stored login and returns the
// verified user.
func (s *Service) completeSignIn(w http.ResponseWriter, r *http.Request) (store.User, *signInError) {
	p, err := s.takeLogin(w, r)
	if err != nil {
		return store.User{}, &signInError{http.StatusBadRequest, "state", err}
	}
	code, err := checkCallback(r.URL.Query(), p)
	if err != nil {
		return store.User{}, &signInError{http.StatusBadRequest, "callback", err}
	}
	d, err := s.provider(r.Context())
	if err != nil {
		return store.User{}, &signInError{http.StatusServiceUnavailable, "discovery", err}
	}
	ctx := s.httpCtx(r.Context())
	claims, err := exchange(ctx, d, code, p)
	if err != nil {
		return store.User{}, &signInError{http.StatusBadGateway, "token", err}
	}
	return s.resolveSignInUser(ctx, claims)
}

func (s *Service) resolveSignInUser(ctx context.Context, claims idClaims) (store.User, *signInError) {
	user, err := s.store.ResolveUser(ctx, s.cfg.Issuer, claims.Subject, claims.Email, claims.displayName(), s.now())
	if err != nil {
		return store.User{}, &signInError{http.StatusInternalServerError, "user", err}
	}
	if err = s.ensurePersonal(ctx, user); err != nil {
		return store.User{}, &signInError{http.StatusInternalServerError, "tenant", err}
	}
	return user, nil
}

// takeLogin consumes the login the browser's cookie points at, whatever the
// callback turns out to say, so a login can be answered only once.
func (s *Service) takeLogin(w http.ResponseWriter, r *http.Request) (pending, error) {
	c, err := r.Cookie(loginCookie)
	if err != nil {
		return pending{}, errors.New("no login cookie")
	}
	http.SetCookie(w, &http.Cookie{
		Name: loginCookie, Path: "/auth/callback", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	p, ok := s.logins.take(c.Value, s.now())
	if !ok {
		return pending{}, errors.New("unknown or expired login")
	}
	return p, nil
}

func checkCallback(q url.Values, p pending) (string, error) {
	if e := q.Get("error"); e != "" {
		return "", fmt.Errorf("provider returned error %q", truncate(e, 64))
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(p.state)) != 1 {
		return "", errors.New("state mismatch")
	}
	if q.Get("code") == "" {
		return "", errors.New("no authorization code")
	}
	return q.Get("code"), nil
}

type idClaims struct {
	Subject           string `json:"-"`
	Nonce             string `json:"nonce"`
	Email             string `json:"email"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
}

// displayName is a hint for the UI, never an identity.
func (c idClaims) displayName() string {
	for _, v := range []string{c.Name, c.PreferredUsername, c.Email} {
		if v != "" {
			return v
		}
	}
	return ""
}

// exchange trades the code (with the PKCE verifier) for tokens and verifies
// the ID token's signature, issuer, audience, expiry and nonce.
func exchange(ctx context.Context, d *discovered, code string, p pending) (idClaims, error) {
	tok, err := d.oauth.Exchange(ctx, code, oauth2.VerifierOption(p.verifier))
	if err != nil {
		return idClaims{}, fmt.Errorf("exchange code: %s", describe(err))
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return idClaims{}, errors.New("token response has no id_token")
	}
	idt, err := d.id.Verify(ctx, raw)
	if err != nil {
		return idClaims{}, fmt.Errorf("verify id_token: %w", err)
	}
	return claimsOf(idt, p.nonce)
}

func claimsOf(idt *oidc.IDToken, nonce string) (idClaims, error) {
	var c idClaims
	if err := idt.Claims(&c); err != nil {
		return c, fmt.Errorf("read claims: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(nonce)) != 1 {
		return c, errors.New("nonce mismatch")
	}
	c.Subject = idt.Subject
	return c, nil
}

// describe renders an error for the log without echoing a provider response
// body, which could carry token material.
func describe(err error) string {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		return fmt.Sprintf("token endpoint status %d error %q", re.Response.StatusCode, truncate(re.ErrorCode, 64))
	}
	return err.Error()
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
