package agents_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

var codeFormat = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}$`)

// pairRig is a Service on a test server with a tenant to claim into.
type pairRig struct {
	svc      *agents.Service
	srv      *httptest.Server
	st       *store.Store
	now      *fakeClock
	tenantID int64
}

func newPairRig(t *testing.T, opt agents.Options) *pairRig {
	t.Helper()
	r := &pairRig{st: openStore(t), now: &fakeClock{t: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}}
	opt.AllowInsecure, opt.Now = true, r.now.Now
	r.svc = agents.New(r.st, opt)
	t.Cleanup(r.svc.Close)
	r.srv = httptest.NewServer(r.svc.Handler())
	t.Cleanup(r.srv.Close)
	u, err := r.st.ResolveUser(t.Context(), "https://idp", "owner", "o@example.com", "Owner", r.now.Now())
	if err != nil {
		t.Fatal(err)
	}
	team, err := r.st.CreateTeam(t.Context(), "Team", u.ID, r.now.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.tenantID = team.ID
	return r
}

// rawPair is a hand-written hostd: it upgrades and reads frames.
type rawPair struct {
	conn net.Conn
	rd   *bufio.Reader
}

func (r *pairRig) dial(t *testing.T, hostname string) (*rawPair, int) {
	t.Helper()
	return r.dialWith(t, hostname, "")
}

// dialWith adds raw header lines (each ending in CRLF) to the request.
func (r *pairRig) dialWith(t *testing.T, hostname, extra string) (*rawPair, int) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(r.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	req := "GET " + agent.PairPath + " HTTP/1.1\r\nHost: appd\r\nConnection: Upgrade\r\nUpgrade: " + agent.PairProtocol + "\r\n"
	if hostname != "" {
		req += agent.HostnameHeader + ": " + hostname + "\r\n"
	}
	_, _ = conn.Write([]byte(req + extra + "\r\n"))
	rd := bufio.NewReader(conn)
	resp, err := http.ReadResponse(rd, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return &rawPair{conn: conn, rd: rd}, resp.StatusCode
}

func (p *rawPair) frame(t *testing.T) agent.PairFrame {
	t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := p.rd.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	var f agent.PairFrame
	if err := json.Unmarshal(line, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func (r *pairRig) open(t *testing.T, hostname string) (*rawPair, string) {
	t.Helper()
	p, status := r.dial(t, hostname)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", status)
	}
	f := p.frame(t)
	if f.Type != agent.PairTypeCode {
		t.Fatalf("first frame = %+v, want a code", f)
	}
	return p, f.Code
}

func TestPairingCodeFormatAndUniqueness(t *testing.T) {
	r := newPairRig(t, agents.Options{PairPerIP: 100, PairGlobal: 100})
	seen := map[string]bool{}
	for range 60 {
		p, status := r.dial(t, "")
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("status = %d", status)
		}
		f := p.frame(t)
		if !codeFormat.MatchString(f.Code) || f.ExpiresIn != 600 || seen[f.Code] {
			t.Fatalf("frame %+v: bad format, validity or a repeated code", f)
		}
		seen[f.Code] = true
	}
}

func TestPairingLookupReportsWhatHostdSaidAndNeverListsCodes(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	_, code := r.open(t, "  gamebox\u202e-01\t<b>x</b> ")
	for _, in := range []string{code, strings.ToLower(code), strings.ReplaceAll(code, "-", ""), " " + code + " "} {
		info, ok := r.svc.LookupPair(in)
		if !ok {
			t.Fatalf("lookup %q failed", in)
		}
		if info.Hostname != "gamebox-01<b>x</b>" || info.SourceIP != "127.0.0.1" || !info.DialledAt.Equal(r.now.Now()) {
			t.Fatalf("info = %+v", info)
		}
	}
	for _, in := range []string{"", "AAAA-AAAA", "ABCD", code + "0", "!!!!-!!!!"} {
		if _, ok := r.svc.LookupPair(in); ok {
			t.Errorf("lookup %q succeeded", in)
		}
	}
}

func TestPairingNormalizesCrockfordAliases(t *testing.T) {
	r := newPairRig(t, agents.Options{PairPerIP: 1000, PairGlobal: 1000})
	// Find a code containing 0 or 1 and look it up spelled with O, I and L.
	for range 400 {
		_, code := r.open(t, "")
		if !strings.ContainsAny(code, "01") {
			continue
		}
		alias := strings.NewReplacer("0", "o", "1", "l").Replace(code)
		if _, ok := r.svc.LookupPair(alias); !ok {
			t.Fatalf("alias %q of %q not accepted", alias, code)
		}
		return
	}
	t.Fatal("no code with 0 or 1 in 400 tries")
}

func TestPairingExpiresAfterTTLAndHostdIsTold(t *testing.T) {
	r := newPairRig(t, agents.Options{PairTTL: 150 * time.Millisecond})
	p, code := r.open(t, "")
	if f := p.frame(t); f.Type != agent.PairTypeExpired {
		t.Fatalf("frame = %+v, want expired", f)
	}
	// The expired frame comes from the real timer, but expiry checks use the
	// injected clock; move it past the TTL the code was issued under.
	r.now.Advance(150 * time.Millisecond)
	if _, ok := r.svc.LookupPair(code); ok {
		t.Fatal("an expired code still looks up")
	}
	if _, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "x"); !errors.Is(err, agents.ErrInvalidCode) {
		t.Fatalf("claim of expired code = %v, want ErrInvalidCode", err)
	}
}

func TestPairingCodeIsRefusedOnceTheClockPassesTheTTL(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	_, code := r.open(t, "")
	r.now.Advance(10*time.Minute + time.Second)
	if _, ok := r.svc.LookupPair(code); ok {
		t.Fatal("lookup after TTL succeeded")
	}
	if _, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "x"); !errors.Is(err, agents.ErrInvalidCode) {
		t.Fatalf("claim = %v, want ErrInvalidCode", err)
	}
}

func TestPairingClaimDeliversTheCredentialExactlyOnce(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	p, code := r.open(t, "gamebox")
	id, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "Race box")
	if err != nil || id == "" {
		t.Fatalf("claim = %q, %v", id, err)
	}
	f := p.frame(t)
	if f.Type != agent.PairTypeCredential || !strings.HasPrefix(f.Credential, id+".") {
		t.Fatalf("frame = %+v, want the credential of agent %s", f, id)
	}
	if _, rerr := p.rd.ReadByte(); rerr == nil {
		t.Fatal("connection stayed open after delivery")
	}
	a, err := r.st.AgentByID(t.Context(), id)
	if err != nil || a.TenantID != r.tenantID || a.Name != "Race box" || a.Revoked {
		t.Fatalf("agent = %+v, %v", a, err)
	}
	if strings.Contains(string(a.SecretHash), f.Credential) {
		t.Fatal("secret stored in the clear")
	}
	// Single use: the second claim, and a lookup, fail the same generic way.
	if _, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "again"); !errors.Is(err, agents.ErrInvalidCode) {
		t.Fatalf("second claim = %v, want ErrInvalidCode", err)
	}
	if _, ok := r.svc.LookupPair(code); ok {
		t.Fatal("a used code still looks up")
	}
	if rows, _ := r.st.AgentsForTenant(t.Context(), r.tenantID); len(rows) != 1 {
		t.Fatalf("%d agents minted, want exactly 1", len(rows))
	}
}

func TestPairingConcurrentClaimsMintOnce(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	p, code := r.open(t, "")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Go(func() {
			if _, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "x"); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("%d claims succeeded, want 1", won)
	}
	if f := p.frame(t); f.Type != agent.PairTypeCredential {
		t.Fatalf("frame = %+v", f)
	}
	if rows, _ := r.st.AgentsForTenant(t.Context(), r.tenantID); len(rows) != 1 {
		t.Fatalf("%d agents minted, want 1", len(rows))
	}
}

func TestPairingClaimedCredentialConnectsTheAgentChannel(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	p, code := r.open(t, "")
	if _, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "x"); err != nil {
		t.Fatal(err)
	}
	cred := p.frame(t).Credential
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, r.srv.URL+agent.Path, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", agent.Protocol)
	req.Header.Set("Authorization", "Bearer "+cred)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", resp.StatusCode)
	}
}

func TestPairingClaimAfterHostdLeftFailsAndMintsNothing(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	p, code := r.open(t, "")
	_ = p.conn.Close()
	eventually(t, "the pending pair to disappear", func() bool { _, ok := r.svc.LookupPair(code); return !ok })
	if _, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "x"); !errors.Is(err, agents.ErrInvalidCode) {
		t.Fatalf("claim = %v, want ErrInvalidCode", err)
	}
	if rows, _ := r.st.AgentsForTenant(t.Context(), r.tenantID); len(rows) != 0 {
		t.Fatalf("%d agents minted for a gone server", len(rows))
	}
}

func TestPairingCapsPerSourceAndGlobal(t *testing.T) {
	t.Run("per source", func(t *testing.T) {
		r := newPairRig(t, agents.Options{PairPerIP: 2, PairGlobal: 50})
		r.open(t, "")
		r.open(t, "")
		if _, status := r.dial(t, ""); status != http.StatusTooManyRequests {
			t.Fatalf("third from one address: status = %d, want 429", status)
		}
	})
	t.Run("global", func(t *testing.T) {
		r := newPairRig(t, agents.Options{PairPerIP: 50, PairGlobal: 2})
		r.open(t, "")
		r.open(t, "")
		if _, status := r.dial(t, ""); status != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", status)
		}
	})
	t.Run("a freed slot is reusable", func(t *testing.T) {
		r := newPairRig(t, agents.Options{PairPerIP: 1})
		p, _ := r.open(t, "")
		_ = p.conn.Close()
		eventually(t, "a free slot", func() bool {
			q, status := r.dial(t, "")
			if status == http.StatusSwitchingProtocols {
				_ = q.conn.Close()
			}
			return status == http.StatusSwitchingProtocols
		})
	})
}

func TestPairingCapIgnoresForwardedForFromAnUntrustedPeer(t *testing.T) {
	r := newPairRig(t, agents.Options{PairPerIP: 1})
	if _, status := r.dialWith(t, "", "X-Forwarded-For: 198.51.100.1\r\n"); status != http.StatusSwitchingProtocols {
		t.Fatalf("first: status = %d", status)
	}
	if _, status := r.dialWith(t, "", "X-Forwarded-For: 198.51.100.2\r\n"); status != http.StatusTooManyRequests {
		t.Fatalf("same peer, different spoofed header: status = %d, want 429", status)
	}
}

func TestPairingBehindATrustedProxyUsesTheProxysClientAddress(t *testing.T) {
	r := newPairRig(t, agents.Options{PairPerIP: 1, TrustedProxies: parsePrefixes("127.0.0.0/8")})
	hdr := func(xff string) string { return "X-Forwarded-Proto: https\r\nX-Forwarded-For: " + xff + "\r\n" }
	// The proxy appends the real client last; anything before it is the client's own claim.
	p, status := r.dialWith(t, "", hdr("1.2.3.4, 198.51.100.1"))
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", status)
	}
	info, ok := r.svc.LookupPair(p.frame(t).Code)
	if !ok || info.SourceIP != "198.51.100.1" {
		t.Fatalf("info = %+v, %v; want the proxy-appended client address", info, ok)
	}
	if _, status = r.dialWith(t, "", hdr("9.9.9.9, 198.51.100.1")); status != http.StatusTooManyRequests {
		t.Fatalf("same client behind the proxy: status = %d, want 429", status)
	}
	if _, status = r.dialWith(t, "", hdr("198.51.100.77")); status != http.StatusSwitchingProtocols {
		t.Fatalf("another client behind the proxy: status = %d, want 101", status)
	}
}

func TestPairingEndpointTransportRules(t *testing.T) {
	// The credential crosses this connection, so the agent channel's rules apply.
	st := openStore(t)
	svc := agents.New(st, agents.Options{})
	t.Cleanup(svc.Close)
	for name, tc := range map[string]struct {
		remote string
		hdr    map[string]string
		want   int
	}{
		"plain http from the internet": {"203.0.113.9:5000", nil, http.StatusForbidden},
		"spoofed forwarded proto":      {"203.0.113.9:5000", map[string]string{"X-Forwarded-Proto": "https"}, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, agent.PairPath, nil)
			req.RemoteAddr = tc.remote
			for k, v := range tc.hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			svc.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
	proxied := agents.New(st, agents.Options{TrustedProxies: parsePrefixes("10.0.0.0/24")})
	t.Cleanup(proxied.Close)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, agent.PairPath, nil)
	req.RemoteAddr = "10.0.0.7:5000"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	proxied.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest { // past the transport check, short of the Upgrade
		t.Fatalf("trusted proxy: status = %d, want 400", rec.Code)
	}
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, agent.PairPath, nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("Upgrade", "something-else")
	rec = httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("loopback plain http without AllowInsecure: status = %d, want 403", rec.Code)
	}
}

func TestPairingRejectsWrongUpgradeAndServiceCloseEndsWaiters(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, r.srv.URL+agent.PairPath, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	p, _ := r.open(t, "")
	r.svc.Close()
	_ = p.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := p.rd.ReadByte(); err == nil {
		t.Fatal("a waiting pairing survived Service.Close")
	}
}

// failingStore refuses to create credentials.
type failingStore struct{ agents.Store }

func (failingStore) CreateAgent(context.Context, store.Agent) error { return errors.New("disk full") }

func TestPairingMintFailureGivesNoCredentialAndConsumesTheCode(t *testing.T) {
	st := openStore(t)
	svc := agents.New(failingStore{st}, agents.Options{AllowInsecure: true})
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	r := &pairRig{svc: svc, srv: srv, st: st, now: &fakeClock{t: time.Now()}}
	p, code := r.open(t, "")
	if _, err := svc.ClaimPair(t.Context(), code, 1, "x"); err == nil || errors.Is(err, agents.ErrInvalidCode) {
		t.Fatalf("claim = %v, want a mint failure", err)
	}
	_ = p.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if line, _ := p.rd.ReadBytes('\n'); strings.Contains(string(line), "credential") {
		t.Fatalf("a credential was sent: %s", line)
	}
}
