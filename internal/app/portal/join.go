package portal

import (
	"fmt"
	"html/template"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// maxSummaryCars is how many car ids the header names before "+N more".
const (
	maxSummaryCars = 3
	maxInviteCars  = 10
)

// joinView is what a player needs to join, as the card shows it. Password is a
// secret for the workspace's members: it is rendered only inside the tenant
// scoped Servers page and never goes into a link, the invite or a log.
type joinView struct {
	Name    string
	Summary string
	// CMLink is the Content Manager join link; empty unless the address and
	// HTTP port are valid.
	CMLink  template.URL
	CMText  string
	Address string
	// HasPassword is true when the server has a password; Password is empty
	// when it was too long to relay, and then there is nothing to reveal.
	HasPassword bool
	Password    string
	Invite      string
	// Players is "yes", "not-yet" or "checking"; Reason explains not-yet.
	Players string
	Reason  string
}

// newJoinView builds the join section from the info the server reported.
func newJoinView(a store.Agent, info agents.JoinInfo) *joinView {
	j := info.Join
	v := &joinView{
		Name: j.ServerName, Summary: joinSummary(j), HasPassword: j.PasswordSet || j.Password != "",
		Password: j.Password,
	}
	if v.Name == "" {
		v.Name = a.Name
	}
	if ip, ok := validIPv4(j.TailnetIPv4); ok && validPort(j.TCPPort) {
		v.Address = ip + ":" + strconv.Itoa(j.TCPPort)
	}
	if link, ok := acmanagerLink(j.TailnetIPv4, j.HTTPPort); ok {
		v.CMLink = template.URL(link) //nolint:gosec // built only by acmanagerLink from a validated IPv4 and port
		v.CMText = link
	}
	v.Players, v.Reason = playersState(j.Reach)
	v.Invite = inviteText(v, j)
	return v
}

// playersState maps hostd's reachability result to the "Players can join" line.
func playersState(r *agent.JoinReach) (state, reason string) {
	if r == nil {
		return "checking", ""
	}
	switch r.State {
	case "Reachable":
		return "yes", ""
	case "Unreachable", "Tailscale unavailable":
		return "not-yet", notYetReason(r)
	}
	return "checking", ""
}

// notYetReason names the first failing check once, without repeating the
// state label: "TCP 9600 refused", or the state when no check says why.
func notYetReason(r *agent.JoinReach) string {
	for _, c := range r.Checks {
		if c.State == agent.CheckFail {
			return truncateNotice(strings.TrimSpace(c.Name + " " + c.Detail))
		}
	}
	return r.State
}

// inviteText is the plain text a member sends to friends. It never carries the
// password.
func inviteText(v *joinView, j agent.Join) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s is up", v.Name)
	if j.Track != "" {
		b.WriteString(": " + j.Track)
		if cars := carList(j.Cars); cars != "" {
			b.WriteString(", " + cars)
		}
	}
	b.WriteString("\n1) Ask me to share my Tailscale machine with you (one time)\n")
	switch {
	case v.CMText != "" && v.Address != "":
		fmt.Fprintf(&b, "2) Open in Content Manager: %s  or join %s\n", v.CMText, v.Address)
	case v.CMText != "":
		fmt.Fprintf(&b, "2) Open in Content Manager: %s\n", v.CMText)
	case v.Address != "":
		fmt.Fprintf(&b, "2) Join %s\n", v.Address)
	}
	b.WriteString("3) You need: " + needList(j))
	return b.String()
}

// acmanagerLink builds the Content Manager join link. It is the only place a
// link with a custom scheme is made, and it accepts only a tailnet-style IPv4
// literal and a valid port, so nothing from the invite string or free text can
// reach it.
func acmanagerLink(ip string, httpPort int) (string, bool) {
	addr, ok := validIPv4(ip)
	if !ok || !validPort(httpPort) {
		return "", false
	}
	return "acmanager://race/online/join?ip=" + url.QueryEscape(addr) + "&httpPort=" + strconv.Itoa(httpPort), true
}

func validIPv4(s string) (string, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return "", false
	}
	return a.String(), true
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

// joinSummary is "track · cars" for the card header.
func joinSummary(j agent.Join) string {
	parts := make([]string, 0, 2)
	if j.Track != "" {
		parts = append(parts, j.Track)
	}
	if c := carList(j.Cars); c != "" {
		parts = append(parts, c)
	}
	return strings.Join(parts, " · ")
}

// needList is what a friend must have installed, as plain text.
func needList(j agent.Join) string {
	var parts []string
	if j.Track != "" {
		parts = append(parts, "track "+j.Track)
	}
	if len(j.Cars) > 0 {
		parts = append(parts, "cars "+capped(j.Cars, maxInviteCars))
	}
	if len(parts) == 0 {
		return "nothing reported"
	}
	return strings.Join(parts, ", ")
}

func capped(cars []string, n int) string {
	if len(cars) <= n {
		return strings.Join(cars, ", ")
	}
	return fmt.Sprintf("%s +%d more", strings.Join(cars[:n], ", "), len(cars)-n)
}

func carList(cars []string) string {
	return capped(cars, maxSummaryCars)
}

// relativeTime says how long ago t was, coarsely.
func relativeTime(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%d days ago", int(d/(24*time.Hour)))
}
