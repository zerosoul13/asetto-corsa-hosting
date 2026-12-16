package web

import (
	"strings"
	"time"
)

// PlatformState is where hostd's connection to the platform (appd) stands.
type PlatformState string

const (
	PlatformOff          PlatformState = "off"          // hostd was not started with -agent
	PlatformPairing      PlatformState = "pairing"      // waiting for someone to enter the code in the portal
	PlatformConnected    PlatformState = "connected"    // the agent channel is up
	PlatformDisconnected PlatformState = "disconnected" // the channel is down and hostd is retrying
	PlatformFailed       PlatformState = "failed"       // pairing gave up; only a restart gets a new code
)

// Platform is the agent channel as the screen shows it. Code is set only while
// pairing and URL is appd's address.
type Platform struct {
	State PlatformState
	URL   string // the URL hostd dials appd on
	// PortalURL is appd's public URL, the one its portal accepts sign-ins on,
	// as appd sent it. "" from an older appd: the portal link then falls back
	// to URL.
	PortalURL string
	Code      string
	// Reason is why pairing failed, set only in PlatformFailed.
	Reason string
	// Since is when the channel last came up, zero when it never has.
	Since time.Time
	// Down is when the channel last went down, zero when it never has.
	Down time.Time
	// LastHeartbeat is when hostd last sent appd a heartbeat, zero when it
	// never has.
	LastHeartbeat time.Time
}

// platformView is the screen's one line about the platform. Text is escaped by
// the template and rendered as text by the page script.
type platformView struct {
	State         string    `json:"state"`
	Text          string    `json:"text"`
	LastHeartbeat time.Time `json:"lastHeartbeat,omitzero"`
}

func newPlatformView(p Platform) platformView {
	v := platformView{State: string(p.State), LastHeartbeat: p.LastHeartbeat}
	switch p.State {
	case PlatformPairing:
		v.Text = "Waiting for pairing. Enter code " + p.Code + " in the portal."
	case PlatformConnected:
		v.Text = "Connected to " + p.URL
	case PlatformFailed:
		v.Text = "Pairing failed: " + shortReason(p.Reason) + ". Restart hostd to get a new code."
	case PlatformDisconnected:
		v.Text = "Disconnected, retrying"
	default:
		v.State = string(PlatformOff)
		v.Text = "Not configured. Start hostd with -agent to connect it to the platform."
	}
	return v
}

// shortReason keeps a failure to one short line.
func shortReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120]) + "…"
	}
	return s
}
