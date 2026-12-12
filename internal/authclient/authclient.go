// Package authclient is the client side of appd sign-in for programs that
// have no browser of their own, such as hostd on a player's PC. It runs the
// OAuth 2.0 device authorization grant (RFC 8628) against the OIDC provider
// and keeps the resulting access token in the user's config directory.
package authclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/secureurl"
)

const httpTimeout = 15 * time.Second

// Config says who to sign in with and where to confirm it.
type Config struct {
	// Issuer is the OIDC provider; ClientID is this program's client there
	// (a public client with the device_code grant enabled).
	Issuer   string
	ClientID string
	// AppdURL is appd's base URL, used to confirm the token with /api/me.
	AppdURL string
}

// Validate refuses missing fields and any URL that is not https (loopback
// excepted): the token this produces must not cross a network in the clear.
func (c Config) Validate() error {
	if c.ClientID == "" {
		return errors.New("client ID is required")
	}
	if err := secureurl.Check("issuer", c.Issuer, false); err != nil {
		return err
	}
	return secureurl.Check("appd URL", c.AppdURL, false)
}

// httpClient carries tokens, so it hands back a redirect instead of following
// it and forwarding them.
func httpClient() *http.Client {
	return &http.Client{
		Timeout:       httpTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Login runs the device flow: it prints where to authorize and the user code
// to out, then polls until the user approves, the code expires or ctx ends.
func Login(ctx context.Context, cfg Config, out io.Writer) (*oauth2.Token, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	ctx = oidc.ClientContext(ctx, httpClient())
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("reach the sign-in service: %w", err)
	}
	oc := oauth2.Config{
		ClientID: cfg.ClientID, Endpoint: provider.Endpoint(),
		Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
	}
	if oc.Endpoint.DeviceAuthURL == "" {
		return nil, errors.New("the sign-in service does not offer the device flow")
	}
	da, err := oc.DeviceAuth(ctx)
	if err != nil {
		return nil, fmt.Errorf("start the device flow: %w", err)
	}
	if _, err = fmt.Fprint(out, prompt(da)); err != nil {
		return nil, err
	}
	tok, err := waitForToken(ctx, &oc, da)
	if err != nil {
		return nil, fmt.Errorf("wait for approval: %w", err)
	}
	return tok, nil
}

const defaultPollInterval = 5 * time.Second

// waitForToken polls until the user approves. oauth2 gives up on the first
// error that is not part of the protocol, such as a dropped connection or a
// provider restart, so those are retried here until the device code expires.
// A real answer from the provider, such as access_denied, ends the wait.
func waitForToken(ctx context.Context, oc *oauth2.Config, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	interval := defaultPollInterval
	if da.Interval > 0 {
		interval = time.Duration(da.Interval) * time.Second
	}
	for {
		tok, err := oc.DeviceAccessToken(ctx, da)
		if err == nil {
			return tok, nil
		}
		if !transient(err) || (!da.Expiry.IsZero() && !time.Now().Before(da.Expiry)) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// transient reports whether a polling error is worth retrying: the provider
// could not be reached or failed, as opposed to answering "no".
func transient(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		return re.ErrorCode == "" && re.Response != nil && re.Response.StatusCode >= http.StatusInternalServerError
	}
	return true
}

func prompt(da *oauth2.DeviceAuthResponse) string {
	code := printable(da.UserCode)
	if da.VerificationURIComplete != "" {
		return fmt.Sprintf("Open %s to sign in.\nIf asked for a code, enter %s.\nWaiting for approval...\n", printable(da.VerificationURIComplete), code)
	}
	return fmt.Sprintf("Open %s and enter the code %s.\nWaiting for approval...\n", printable(da.VerificationURI), code)
}

// printable drops control and formatting characters from text the provider
// supplied, so it cannot rewrite the terminal it is printed to.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}

// Who is what appd's /api/me says about the signed-in user.
type Who struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Me asks appd who accessToken belongs to. appd accepting the token is the
// proof that the sign-in worked end to end.
func Me(ctx context.Context, cfg Config, accessToken string) (Who, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.AppdURL, "/")+"/api/me", nil)
	if err != nil {
		return Who{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := httpClient().Do(req)
	if err != nil {
		return Who{}, fmt.Errorf("reach appd: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Who{}, fmt.Errorf("appd refused the token: HTTP %d", resp.StatusCode)
	}
	var w Who
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&w); err != nil {
		return Who{}, fmt.Errorf("read appd's answer: %w", err)
	}
	return w, nil
}

// DefaultTokenPath is where the token lives unless told otherwise.
func DefaultTokenPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "asetto-corsa-hosting", "token.json"), nil
}

type tokenFile struct {
	AccessToken string `json:"access_token"`
}

// SaveToken writes the access token to path, readable by its owner only, and
// replaces any earlier file atomically.
func SaveToken(path, accessToken string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body, err := json.Marshal(tokenFile{AccessToken: accessToken}) //nolint:gosec // G117: this file is the 0600 token store
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".token-*") // created 0600
	if err != nil {
		return err
	}
	_, werr := tmp.Write(body)
	cerr := tmp.Close()
	if err = errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// LoadToken reads the access token SaveToken wrote.
func LoadToken(path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the user's own token file
	if err != nil {
		return "", err
	}
	var f tokenFile
	if err = json.Unmarshal(b, &f); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if f.AccessToken == "" {
		return "", fmt.Errorf("%s holds no access token", path)
	}
	return f.AccessToken, nil
}
