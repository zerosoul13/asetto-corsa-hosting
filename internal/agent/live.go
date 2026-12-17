package agent

import "slices"

// Bounds on the live-controls capability a config frame carries. hostd bounds
// it before sending and appd enforces the same limits on receipt.
const (
	// MaxLiveActions bounds the actions listed.
	MaxLiveActions = 16
	// MaxLiveActionBytes bounds one action name.
	MaxLiveActionBytes = 32
	// MaxLiveReasonBytes bounds the sentence that says why live controls are off.
	MaxLiveReasonBytes = 256
	// MaxLiveWeathers bounds the weathers listed: one per [WEATHER_n] section,
	// whose ids run 0 to 99.
	MaxLiveWeathers = 100
	// MaxLiveWeatherNameBytes bounds one weather's name (its GRAPHICS value).
	MaxLiveWeatherNameBytes = 64
	// MaxLiveWeatherID is the highest weather id setweather takes.
	MaxLiveWeatherID = 99
)

// LiveControls says whether hostd can send admin commands to the game server
// over loopback RCON and, if not, why. It never carries the RCON password or
// the port. A config frame without it comes from an older hostd, or from a
// hostd that was not asked to offer live controls.
type LiveControls struct {
	Available bool     `json:"available"`
	Reason    string   `json:"reason,omitempty"`  // why not, one sentence for the owner
	Actions   []string `json:"actions,omitempty"` // the allowlisted commands, when Available
	// Weathers are the [WEATHER_n] sections of server_cfg.ini, in file order,
	// when Available. setweather takes only one of their ids. An older hostd
	// sends none, and then the portal offers no weather change.
	Weathers []LiveWeather `json:"weathers,omitempty"`
	// Commands are the live commands this hostd runs from the agent channel
	// (ActionLive), when Available. A hostd built before the live command
	// existed lists Actions but no Commands, and appd offers it no forms.
	Commands []string `json:"commands,omitempty"`
}

// LiveWeather is one weather the server is configured with: the n of its
// [WEATHER_n] section and its GRAPHICS value, such as 3_clear.
type LiveWeather struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Offers reports whether l is available and hostd runs command, one of
// LiveSetTime, LiveSetWeather or LiveSay, from the agent channel.
func (l LiveControls) Offers(command string) bool {
	return l.Available && slices.Contains(l.Commands, command)
}

// Weather returns the configured weather with id, false when there is none.
func (l LiveControls) Weather(id int) (LiveWeather, bool) {
	for _, w := range l.Weathers {
		if w.ID == id {
			return w, true
		}
	}
	return LiveWeather{}, false
}

// Validate reports whether l meets every bound.
func (l LiveControls) Validate() error {
	if len(l.Reason) > MaxLiveReasonBytes || len(l.Actions) > MaxLiveActions || tooLongFor(MaxLiveActionBytes, l.Actions...) {
		return errLiveBound
	}
	if len(l.Commands) > MaxLiveActions || tooLongFor(MaxLiveActionBytes, l.Commands...) {
		return errLiveBound
	}
	if len(l.Weathers) > MaxLiveWeathers {
		return errLiveBound
	}
	for _, w := range l.Weathers {
		if !w.valid() {
			return errLiveBound
		}
	}
	return nil
}

func (w LiveWeather) valid() bool {
	return w.ID >= 0 && w.ID <= MaxLiveWeatherID && len(w.Name) <= MaxLiveWeatherNameBytes
}

func tooLongFor(n int, ss ...string) bool {
	for _, s := range ss {
		if len(s) > n {
			return true
		}
	}
	return false
}

const errLiveBound = configError("agent: live controls break a bound")

// Bounded returns a copy of l with strings clipped and the actions cut.
func (l LiveControls) Bounded() LiveControls {
	out := LiveControls{Available: l.Available, Reason: clipTo(l.Reason, MaxLiveReasonBytes)}
	for _, a := range l.Actions[:min(len(l.Actions), MaxLiveActions)] {
		out.Actions = append(out.Actions, clipTo(a, MaxLiveActionBytes))
	}
	for _, c := range l.Commands[:min(len(l.Commands), MaxLiveActions)] {
		out.Commands = append(out.Commands, clipTo(c, MaxLiveActionBytes))
	}
	for _, w := range l.Weathers {
		w.Name = clipTo(w.Name, MaxLiveWeatherNameBytes)
		if w.valid() && len(out.Weathers) < MaxLiveWeathers {
			out.Weathers = append(out.Weathers, w)
		}
	}
	return out
}
