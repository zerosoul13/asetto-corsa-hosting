package agents

import (
	"bufio"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// Pairing: a server that has no credential dials agent.PairPath, appd issues
// it a short code and keeps the connection open, and a signed-in tenant owner
// (or platform admin) claims the code in the portal. Claiming mints a
// tenant-bound credential and writes it to that one connection. Pending pairs
// live only in memory: they are ephemeral, and a restart simply makes hostd
// ask again. appd never lists them; a code must be typed to be found.
const (
	defaultPairTTL    = 10 * time.Minute
	defaultPairPerIP  = 4
	defaultPairGlobal = 64
	maxHostnameRunes  = 64

	// crockford is Crockford's base32: no I, L, O or U, so a code read off a
	// screen cannot be mistyped into another valid one by those letters.
	crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	codeChars = 8 // 40 bits
)

var (
	// ErrInvalidCode is the one answer for a code that is wrong, expired, used
	// or whose server left; it never says which.
	ErrInvalidCode = errors.New("agents: invalid or expired pairing code")
	// ErrPairDelivery means the credential could not be written to the server;
	// it was revoked again and nothing is left enrolled.
	ErrPairDelivery = errors.New("agents: pairing credential was not delivered")
	// errPairBusy means a pairing cap is reached.
	errPairBusy = errors.New("agents: too many pending pairings")
)

// PendingPair is what a claimer sees before confirming. Hostname is whatever
// hostd said about itself, so it is untrusted text; SourceIP and DialledAt are
// what appd observed.
type PendingPair struct {
	Hostname  string
	SourceIP  string
	DialledAt time.Time
}

// claimReq asks the waiting connection to mint and deliver a credential.
type claimReq struct {
	mint   func() (id, credential string, err error)
	revoke func(id string)
	reply  chan claimReply
}

type claimReply struct {
	id  string
	err error
}

// pair is one waiting hostd connection. It holds no copy of the code.
type pair struct {
	hash    [32]byte
	info    PendingPair
	addr    string // the per-source cap bucket
	expires time.Time
	claim   chan claimReq
	stop    chan struct{} // closed by Service.Close
	ended   chan struct{} // closed when the connection is done
	stopped sync.Once
	endOnce sync.Once
}

// pairRegistry tracks waiting pairs, keyed by an HMAC of the code under a
// per-process random key, so a memory dump cannot be brute-forced offline.
type pairRegistry struct {
	key    [32]byte
	perIP  int
	global int
	ttl    time.Duration

	mu      sync.Mutex
	byHash  map[[32]byte]*pair
	perAddr map[string]int
	live    map[*pair]struct{}
}

// newPairRegistry applies the pairing defaults to zero Options values.
func newPairRegistry(o Options) *pairRegistry {
	r := &pairRegistry{
		perIP:  cmp.Or(o.PairPerIP, defaultPairPerIP),
		global: cmp.Or(o.PairGlobal, defaultPairGlobal),
		ttl:    cmp.Or(o.PairTTL, defaultPairTTL),
		byHash: map[[32]byte]*pair{}, perAddr: map[string]int{}, live: map[*pair]struct{}{},
	}
	_, _ = rand.Read(r.key[:])
	return r
}

func (r *pairRegistry) hash(code string) [32]byte {
	m := hmac.New(sha256.New, r.key[:])
	m.Write([]byte(code))
	var out [32]byte
	copy(out[:], m.Sum(nil))
	return out
}

// newCode returns 8 random Crockford characters.
func newCode() (string, error) {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	v := uint64(b[0])<<32 | uint64(b[1])<<24 | uint64(b[2])<<16 | uint64(b[3])<<8 | uint64(b[4])
	out := make([]byte, codeChars)
	for i := range out {
		out[i] = crockford[(v>>(5*(codeChars-1-i)))&31]
	}
	return string(out), nil
}

// lookalikes maps what a person might type onto Crockford's alphabet, and
// drops the separators they might add.
var lookalikes = strings.NewReplacer("O", "0", "I", "1", "L", "1", "-", "", " ", "")

// normalizeCode accepts what a person types: any case, with spaces or a
// dash, and Crockford's look-alikes (O for 0, I and L for 1). It reports
// false for anything that is not exactly 8 alphabet characters.
func normalizeCode(in string) (string, bool) {
	code := lookalikes.Replace(strings.ToUpper(strings.TrimSpace(in)))
	return code, len(code) == codeChars && !strings.ContainsFunc(code, func(r rune) bool {
		return !strings.ContainsRune(crockford, r)
	})
}

func displayCode(code string) string { return code[:4] + "-" + code[4:] }

// add registers a pair under a fresh code and returns it with the code, which
// only the caller ever holds.
func (r *pairRegistry) add(info PendingPair, addr string, expires time.Time) (*pair, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.live) >= r.global || r.perAddr[addr] >= r.perIP {
		return nil, "", errPairBusy
	}
	for range 5 {
		code, err := newCode()
		if err != nil {
			return nil, "", err
		}
		h := r.hash(code)
		if _, taken := r.byHash[h]; taken {
			continue
		}
		p := &pair{
			hash: h, info: info, addr: addr, expires: expires,
			claim: make(chan claimReq), stop: make(chan struct{}), ended: make(chan struct{}),
		}
		r.byHash[h] = p
		r.live[p] = struct{}{}
		r.perAddr[addr]++
		return p, displayCode(code), nil
	}
	return nil, "", errors.New("agents: could not generate a unique pairing code")
}

// remove forgets p and frees its cap slots.
func (r *pairRegistry) remove(p *pair) {
	r.mu.Lock()
	if r.byHash[p.hash] == p {
		delete(r.byHash, p.hash)
	}
	if _, ok := r.live[p]; ok {
		delete(r.live, p)
		if r.perAddr[p.addr]--; r.perAddr[p.addr] <= 0 {
			delete(r.perAddr, p.addr)
		}
	}
	r.mu.Unlock()
	p.endOnce.Do(func() { close(p.ended) })
}

// find returns the unexpired pair for a typed code, removing it from the
// lookup table when take is set so that a code can be claimed once.
func (r *pairRegistry) find(code string, now time.Time, take bool) *pair {
	norm, ok := normalizeCode(code)
	if !ok {
		return nil
	}
	h := r.hash(norm)
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.byHash[h]
	if p == nil || !now.Before(p.expires) {
		return nil
	}
	if take {
		delete(r.byHash, h)
	}
	return p
}

func (r *pairRegistry) closeAll() {
	r.mu.Lock()
	live := make([]*pair, 0, len(r.live))
	for p := range r.live {
		live = append(live, p)
	}
	r.mu.Unlock()
	for _, p := range live {
		p.stopped.Do(func() { close(p.stop) })
	}
}

// LookupPair reports what is known about a pending code, for the claimer's
// confirmation screen. It does not consume the code.
func (s *Service) LookupPair(code string) (PendingPair, bool) {
	p := s.pairs.find(code, s.opt.Now(), false)
	if p == nil {
		return PendingPair{}, false
	}
	return p.info, true
}

// ClaimPair consumes the code, mints a credential bound to tenantID named
// name, and delivers it to the waiting server. It returns the new agent id.
// The code is spent as soon as it is found, so two claims cannot both win; a
// server that left in between gets nothing minted.
func (s *Service) ClaimPair(ctx context.Context, code string, tenantID int64, name string) (string, error) {
	p := s.pairs.find(code, s.opt.Now(), true)
	if p == nil {
		return "", ErrInvalidCode
	}
	req := claimReq{
		reply: make(chan claimReply, 1),
		mint: func() (string, string, error) {
			return MintForTenant(ctx, s.st, tenantID, name, s.opt.Now())
		},
		revoke: func(id string) {
			if err := s.st.RevokeAgent(context.WithoutCancel(ctx), id, s.opt.Now()); err != nil {
				s.opt.Log.Warn("revoke undelivered pairing credential", "agent", id, "error", err)
			}
		},
	}
	select {
	case p.claim <- req:
	case <-p.ended:
		return "", ErrInvalidCode
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case rep := <-req.reply:
		return rep.id, rep.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// pair serves agent.PairPath. It needs no credential, but the credential
// crosses this connection later, so the agent channel's transport rules apply.
func (s *Service) pair(w http.ResponseWriter, r *http.Request) {
	if !s.transportAllowed(r) {
		http.Error(w, "TLS required", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), agent.PairProtocol) {
		http.Error(w, "upgrade to "+agent.PairProtocol+" required", http.StatusBadRequest)
		return
	}
	shown, bucket := s.clientAddr(r)
	now := s.opt.Now()
	info := PendingPair{Hostname: cleanHostname(r.Header.Get(agent.HostnameHeader)), SourceIP: shown, DialledAt: now}
	p, code, err := s.pairs.add(info, bucket, now.Add(s.pairs.ttl))
	if err != nil {
		http.Error(w, "too many pending pairings; try again later", http.StatusTooManyRequests)
		return
	}
	conn, buf, ok := upgradePair(w)
	if !ok {
		s.pairs.remove(p)
		return
	}
	s.opt.Log.Info("pairing code issued", "source", shown, "hostname", info.Hostname)
	s.servePair(conn, buf.Reader, p, code)
}

// upgradePair hijacks the connection and answers 101.
func upgradePair(w http.ResponseWriter) (net.Conn, *bufio.ReadWriter, bool) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot upgrade", http.StatusInternalServerError)
		return nil, nil, false
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return nil, nil, false
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + agent.PairProtocol + "\r\n\r\n")); err != nil {
		_ = conn.Close()
		return nil, nil, false
	}
	return conn, buf, true
}

// servePair sends the code, then waits for a claim, the code's expiry, hostd
// leaving, or shutdown. A claim ends the connection after one credential frame.
func (s *Service) servePair(conn net.Conn, rd io.Reader, p *pair, code string) {
	defer func() { _ = conn.Close() }()
	defer s.pairs.remove(p)
	_ = conn.SetDeadline(time.Time{})
	gone := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, io.LimitReader(rd, 64<<10)); close(gone) }()
	ttl := s.pairs.ttl
	if writePair(conn, agent.PairFrame{Type: agent.PairTypeCode, Code: code, ExpiresIn: int(ttl / time.Second)}) != nil {
		return
	}
	timer := time.NewTimer(ttl)
	defer timer.Stop()
	select {
	case req := <-p.claim:
		s.deliverPair(conn, req)
	case <-timer.C:
		_ = writePair(conn, agent.PairFrame{Type: agent.PairTypeExpired})
	case <-gone:
	case <-p.stop:
	}
}

// deliverPair mints the credential and writes it. If the write fails, the
// credential is revoked at once: nobody holds it, so nothing should honor it.
func (s *Service) deliverPair(conn net.Conn, req claimReq) {
	id, credential, err := req.mint()
	if err != nil {
		req.reply <- claimReply{err: fmt.Errorf("pairing: %w", err)}
		return
	}
	if err = writePair(conn, agent.PairFrame{Type: agent.PairTypeCredential, Credential: credential}); err != nil {
		req.revoke(id)
		req.reply <- claimReply{err: ErrPairDelivery}
		return
	}
	req.reply <- claimReply{id: id}
}

func writePair(conn net.Conn, f agent.PairFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = conn.Write(append(b, '\n'))
	return err
}

// clientAddr names the dialling client: the address to show and the bucket
// the caps count it in (IPv6 by /64). It is the TCP peer, except behind a
// trusted proxy, where the address the proxy appended to X-Forwarded-For is
// used; entries before it are the client's own claim and are ignored.
func (s *Service) clientAddr(r *http.Request) (shown, bucket string) {
	remote, ok := peerAddr(r.RemoteAddr)
	if !ok {
		return r.RemoteAddr, r.RemoteAddr
	}
	if s.viaTrustedProxy(r, remote) {
		xff := r.Header.Get("X-Forwarded-For")
		last := strings.TrimSpace(xff[strings.LastIndexByte(xff, ',')+1:])
		if a, err := netip.ParseAddr(last); err == nil {
			remote = a.Unmap().WithZone("")
		}
	}
	bucket = remote.String()
	if remote.Is6() {
		if pre, err := remote.Prefix(64); err == nil {
			bucket = pre.String()
		}
	}
	return remote.String(), bucket
}

// cleanHostname keeps printable characters, at most maxHostnameRunes of them.
// hostd's word is not trusted: this is only a hint for the person confirming.
func cleanHostname(raw string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(raw) {
		if !unicode.IsPrint(r) {
			continue
		}
		if n++; n > maxHostnameRunes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
