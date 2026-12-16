package web

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// unknown is what the screen says for a value hostd does not have. It never
// guesses one.
const unknown = "Unknown"

// summary is the status overview at the top of the screen: what hostd knows
// about this PC's server, each value either real or Unknown.
type summary struct {
	Portal   portalView
	Match    matchView
	Hostd    string // hostd's version or Unknown
	Server   string // AssettoServer's version or Unknown
	Plugin   string // RubberbandPlugin's version, "Not installed" or Unknown
	Errors   []LogLine
	ErrorsOn bool // hostd reads the server's output for errors
}

// portalView is the banner that sends the owner to the portal.
type portalView struct {
	State         string // a PlatformState
	Link          string // the portal's Servers page; "" when hostd has no portal
	Host          string // the portal's host, for the link text
	Code          string
	Reason        string
	Text          string // where the agent channel stands, one line
	Tone          string // ok, busy, bad or idle
	Since         time.Time
	Down          time.Time
	LastHeartbeat time.Time
	PlainHTTP     bool // hostd reaches appd over plain http on the tailnet, which browsers cannot sign in on
}

// matchView is the match config on disk, as the screen shows it.
type matchView struct {
	Known    bool
	Why      string // why the match is unknown
	Name     string
	Track    named
	Layout   named // ID "" for a track with one layout
	Cars     []named
	Slots    string
	Sessions []string
	AIOn     bool
	AI       string // with AIOn, the AI cars and their difficulty
}

// named is a content id with its display name from the installed content,
// Name "" when the content scan does not know it.
type named struct{ ID, Name string }

var platformTones = map[PlatformState]string{
	PlatformConnected:    "ok",
	PlatformPairing:      "busy",
	PlatformDisconnected: "bad",
	PlatformFailed:       "bad",
}

func newPortalView(p Platform) portalView {
	v := portalView{
		State: string(p.State), Code: p.Code, Reason: shortReason(p.Reason),
		Text: newPlatformView(p).Text, Tone: platformTones[p.State],
		Since: p.Since, Down: p.Down, LastHeartbeat: p.LastHeartbeat,
	}
	if v.Tone == "" {
		v.State, v.Tone = string(PlatformOff), "idle"
	}
	if u, err := url.Parse(portalBase(p)); err == nil && v.State != string(PlatformOff) && u.Host != "" {
		v.Host = u.Host
		v.PlainHTTP = u.Scheme == "http" && !loopbackHost(u.Host)
		u.Path = strings.TrimRight(u.Path, "/") + "/portal/servers"
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		v.Link = u.String()
	}
	return v
}

// portalBase is where the portal link points: appd's public URL when appd sent
// a usable one, else the URL hostd dials, which is all an older appd offers.
func portalBase(p Platform) string {
	if u, err := url.Parse(p.PortalURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return p.PortalURL
	}
	return p.URL
}

// newMatchView describes m, naming its content from inv.
func newMatchView(m servercfg.Match, inv content.Inventory) matchView {
	v := matchView{Known: true, Name: m.Name, Track: named{ID: m.Track}, Layout: named{ID: m.TrackLayout}}
	for _, t := range inv.Tracks {
		if t.ID != m.Track {
			continue
		}
		v.Track.Name = t.Name
		for _, l := range t.Layouts {
			if l.ID == m.TrackLayout && l.ID != "" {
				v.Layout.Name = l.Name
			}
		}
	}
	cars := make(map[string]string, len(inv.Cars))
	for _, c := range inv.Cars {
		cars[c.ID] = c.Name
	}
	for _, id := range m.Cars {
		v.Cars = append(v.Cars, named{ID: id, Name: cars[id]})
	}
	v.Slots = unknown
	if m.MaxClients > 0 {
		v.Slots = strconv.Itoa(m.MaxClients)
	}
	v.Sessions = sessionLines(m)
	if m.AI != nil && m.AI.Slots > 0 {
		v.AIOn = true
		v.AI = plural(m.AI.Slots, "AI car", "AI cars") + ", " + m.AI.Difficulty + " difficulty"
		if m.AI.Overtaking {
			v.AI += ", overtaking"
		}
	}
	return v
}

func sessionLines(m servercfg.Match) []string {
	var out []string
	timed := func(label string, s *servercfg.TimedSession) {
		if s != nil {
			out = append(out, label+": "+plural(s.Minutes, "minute", "minutes"))
		}
	}
	timed("Practice", m.Practice)
	timed("Qualifying", m.Qualify)
	if r := m.Race; r != nil {
		switch {
		case r.Laps > 0:
			out = append(out, "Race: "+plural(r.Laps, "lap", "laps"))
		case r.Minutes > 0:
			out = append(out, "Race: "+plural(r.Minutes, "minute", "minutes"))
		default:
			out = append(out, "Race")
		}
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// orUnknown returns s, or Unknown when it is empty.
func orUnknown(s string) string {
	if s == "" {
		return unknown
	}
	return s
}

// players describes the live count, Unknown unless the server reported it.
func players(online, slots int, ok bool) string {
	if !ok {
		return unknown
	}
	return strconv.Itoa(online) + " of " + strconv.Itoa(slots)
}

// sessionName capitalizes the /INFO session name.
func sessionName(s string) string {
	if s == "" {
		return unknown
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// pluginVersion describes RubberbandPlugin as AI detection reports it: ""
// when it is not installed, "unknown" when its version is unreadable.
func pluginVersion(v string) string {
	switch v {
	case "unknown":
		return unknown
	case "":
		return "Not installed"
	}
	return v
}

// summary gathers the overview from every source hostd was given.
func (h *handler) summary(inv content.Inventory) summary {
	s := summary{
		Portal:   newPortalView(h.platformState()),
		Hostd:    orUnknown(h.opts.Version),
		Server:   unknown,
		Plugin:   unknown,
		ErrorsOn: h.opts.ServerErrors != nil,
		Match:    h.match(inv),
	}
	if h.opts.AI != nil {
		c := h.opts.AI.Capability()
		s.Server, s.Plugin = orUnknown(c.ServerVersion), pluginVersion(c.Plugin)
	}
	if h.opts.ServerErrors != nil {
		s.Errors = h.opts.ServerErrors()
	}
	return s
}

// live returns the connected players and the session, each Unknown unless
// the server reported it. A session belongs to a known count.
func (h *handler) live() (count, session string) {
	count, session = unknown, unknown
	if h.opts.Players != nil {
		count = players(h.opts.Players())
	}
	if h.opts.Session != nil && count != unknown {
		session = sessionName(h.opts.Session())
	}
	return count, session
}

func (h *handler) platformState() Platform {
	if h.opts.Platform == nil {
		return Platform{State: PlatformOff}
	}
	return h.opts.Platform()
}

func (h *handler) match(inv content.Inventory) matchView {
	if h.opts.Setup == nil {
		return matchView{Why: "hostd does not know where server_cfg.ini is. Start it with -server-cfg or -server-dir."}
	}
	m, err := h.opts.Setup.Current()
	if err != nil {
		return matchView{Why: "Could not read the server config: " + shortReason(err.Error())}
	}
	return newMatchView(m, inv)
}
