package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/tailnet"
)

// Bounds on a join frame. hostd clips to them before sending and appd enforces
// them on receipt, so neither side trusts the other.
const (
	MaxJoinCars        = 200
	MaxJoinChecks      = 16
	MaxJoinStringBytes = 256
	// MaxJoinPasswordBytes bounds the server password. A longer one is not
	// clipped, because a clipped password would be a wrong one: it is dropped
	// and PasswordSet stays true.
	MaxJoinPasswordBytes = 128
)

// Join check results.
const (
	CheckPass    = "pass"
	CheckFail    = "fail"
	CheckSkipped = "not checked"
)

// JoinCheck is one observed fact behind a reachability result.
type JoinCheck struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// JoinReach is hostd's latest reachability result for the server.
type JoinReach struct {
	State     string      `json:"state"`
	CheckedAt time.Time   `json:"checked_at,omitzero"`
	Checks    []JoinCheck `json:"checks,omitempty"`
}

// Join is what a player needs to join the running server. It travels hostd to
// appd in a join frame. Password is a secret: it is never logged, and Format
// keeps it out of %v and %+v output.
type Join struct {
	ServerName  string     `json:"server_name,omitempty"`
	Track       string     `json:"track,omitempty"`
	Cars        []string   `json:"cars,omitempty"`
	TailnetIPv4 string     `json:"tailnet_ipv4,omitempty"`
	TCPPort     int        `json:"tcp_port,omitempty"`
	UDPPort     int        `json:"udp_port,omitempty"`
	HTTPPort    int        `json:"http_port,omitempty"`
	Password    string     `json:"password,omitempty"`
	PasswordSet bool       `json:"password_set,omitempty"`
	Reach       *JoinReach `json:"reach,omitempty"`
	CMInvite    string     `json:"cm_invite,omitempty"`
}

// Format keeps the password out of logs and error text.
func (j Join) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "agent.Join{%q, %d cars, password set: %t}", j.ServerName, len(j.Cars), j.PasswordSet)
}

// LogValue keeps the password out of structured logs, which format a value
// with its LogValuer instead of Format. Whether a password is set is not secret.
func (j Join) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("server_name", j.ServerName), slog.Int("cars", len(j.Cars)),
		slog.Bool("password_set", j.PasswordSet),
	)
}

// Fit returns j with cars dropped from the end until its join frame, as
// encoded (JSON escaping can grow a string six-fold), fits MaxFrameBytes.
func (j Join) Fit() Join {
	for len(j.Cars) > 0 {
		b, err := json.Marshal(Frame{Type: TypeJoin, Join: &j})
		if err != nil || len(b)+1 <= MaxFrameBytes {
			break
		}
		j.Cars = j.Cars[:len(j.Cars)-1]
	}
	return j
}

// clipTo cuts s to n bytes on a rune boundary and drops invalid UTF-8.
func clipTo(s string, n int) string {
	if len(s) > n {
		s = s[:n]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return strings.ToValidUTF8(s, "")
}

func clipJoin(s string) string { return clipTo(s, MaxJoinStringBytes) }

func cleanPort(p int) int {
	if p < 1 || p > 65535 {
		return 0
	}
	return p
}

// Bounded returns a copy of j that meets every bound: strings clipped, lists
// capped, ports and addresses checked. Both ends call it, so a value that
// crosses the channel is never trusted as sent.
func (j Join) Bounded() Join {
	return Join{
		ServerName: ClipString(j.ServerName), Track: ClipString(j.Track),
		Cars:    cleanCars(j.Cars),
		TCPPort: cleanPort(j.TCPPort), UDPPort: cleanPort(j.UDPPort), HTTPPort: cleanPort(j.HTTPPort),
		TailnetIPv4: cleanIPv4(j.TailnetIPv4),
		Password:    cleanPassword(j.Password),
		PasswordSet: j.PasswordSet || j.Password != "",
		CMInvite:    cleanInvite(j.CMInvite),
		Reach:       cleanReach(j.Reach),
	}
}

func cleanCars(cars []string) []string {
	var out []string
	for _, c := range cars[:min(len(cars), MaxJoinCars)] {
		if c = ClipString(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func cleanIPv4(s string) string {
	if ip, err := netip.ParseAddr(s); err == nil && ip.Is4() && tailnet.Contains(ip) {
		return ip.String()
	}
	return ""
}

// cleanPassword drops, never clips, a password that breaks the bound.
func cleanPassword(p string) string {
	if len(p) > MaxJoinPasswordBytes || !utf8.ValidString(p) {
		return ""
	}
	return p
}

// cleanInvite keeps only the Content Manager invite form hostd builds: https on
// acstuff.ru, no credentials, and no query parameter that looks like a
// password, so the server password never travels in a link.
func cleanInvite(s string) string {
	u, err := url.Parse(s)
	if err != nil || len(s) > 2*MaxJoinStringBytes || u.Scheme != "https" || u.Hostname() != "acstuff.ru" || u.Port() != "" || u.User != nil {
		return ""
	}
	if hasPasswordParam(u.Query()) {
		return ""
	}
	return s
}

func hasPasswordParam(q url.Values) bool {
	for key := range q {
		if strings.Contains(strings.ToLower(key), "pass") {
			return true
		}
	}
	return false
}

func cleanReach(r *JoinReach) *JoinReach {
	if r == nil {
		return nil
	}
	out := &JoinReach{State: ClipString(r.State), CheckedAt: r.CheckedAt}
	for _, c := range r.Checks[:min(len(r.Checks), MaxJoinChecks)] {
		out.Checks = append(out.Checks, JoinCheck{Name: ClipString(c.Name), State: cleanCheckState(c.State), Detail: clipJoin(c.Detail)})
	}
	return out
}

func cleanCheckState(s string) string {
	switch s {
	case CheckPass, CheckSkipped:
		return s
	}
	return CheckFail
}
