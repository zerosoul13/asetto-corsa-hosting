package agent

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds on the player list a status frame carries. hostd cleans and bounds
// it before sending; appd refuses a frame past the byte bounds and cleans the
// names again on receipt.
const (
	// MaxRosterPlayers bounds the players listed. With every name and car at
	// its bound and JSON-escaped, the list still fits a frame.
	MaxRosterPlayers = 64
	// MaxPlayerNameRunes is the longest driver name kept, in characters.
	// AssettoServer 0.0.54 cuts a name to 25 at the handshake.
	MaxPlayerNameRunes = 32
	// MaxPlayerCarRunes is the longest car id kept, in characters.
	MaxPlayerCarRunes = 48
	// maxPlayerTextBytes bounds one name or car on the wire: the rune bound
	// at four bytes a rune.
	maxPlayerTextBytes = 4 * MaxPlayerCarRunes
	// MaxPlayerSlot is the highest car slot (session id) a player can hold.
	MaxPlayerSlot = 255
)

// Roster is who is connected to a running game server. It rides on a status
// frame while the server is Running and the list is known. A status frame
// without it comes from an older hostd, or the list is unknown.
type Roster struct {
	Players []Player `json:"players"`
}

// Player is one connected driver. Name and Car are untrusted text from the
// game server: CleanPlayerText has removed control and bidi characters and
// cut them, and a page must still escape them.
type Player struct {
	Slot int    `json:"slot"` // the car slot, AssettoServer's session id: kick and ban take it
	Name string `json:"name"` // the driver name
	Car  string `json:"car"`  // the car model id, such as ks_mazda_mx5_cup
}

// Validate reports whether r meets the wire bounds.
func (r Roster) Validate() error {
	if len(r.Players) > MaxRosterPlayers {
		return errRosterBound
	}
	for _, p := range r.Players {
		if p.Slot < 0 || p.Slot > MaxPlayerSlot || len(p.Name) > maxPlayerTextBytes || len(p.Car) > maxPlayerTextBytes {
			return errRosterBound
		}
	}
	return nil
}

const errRosterBound = configError("agent: player list breaks a bound")

// Cleaned returns a copy of r with every name and car cleaned, players with
// an empty name or an out-of-range slot dropped, and the list cut to
// MaxRosterPlayers.
func (r Roster) Cleaned() Roster {
	out := Roster{Players: make([]Player, 0, min(len(r.Players), MaxRosterPlayers))}
	for _, p := range r.Players {
		if len(out.Players) == MaxRosterPlayers {
			break
		}
		p.Name, p.Car = CleanPlayerText(p.Name, MaxPlayerNameRunes), CleanPlayerText(p.Car, MaxPlayerCarRunes)
		if p.Name == "" || p.Slot < 0 || p.Slot > MaxPlayerSlot {
			continue
		}
		out.Players = append(out.Players, p)
	}
	return out
}

// Player returns the player in slot, false when nobody holds it.
func (r Roster) Player(slot int) (Player, bool) {
	for _, p := range r.Players {
		if p.Slot == slot {
			return p, true
		}
	}
	return Player{}, false
}

// CleanPlayerText makes untrusted text from the game server safe to keep and
// show: invalid UTF-8, control characters and format characters (bidi
// overrides, zero-width joiners) are dropped, outer space is trimmed, and at
// most n characters are kept. HTML escaping is still the page's job.
func CleanPlayerText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > n {
		s = strings.TrimSpace(string([]rune(s)[:n]))
	}
	return s
}
