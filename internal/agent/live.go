package agent

// Bounds on the live-controls capability a config frame carries. hostd bounds
// it before sending and appd enforces the same limits on receipt.
const (
	// MaxLiveActions bounds the actions listed.
	MaxLiveActions = 16
	// MaxLiveActionBytes bounds one action name.
	MaxLiveActionBytes = 32
	// MaxLiveReasonBytes bounds the sentence that says why live controls are off.
	MaxLiveReasonBytes = 256
)

// LiveControls says whether hostd can send admin commands to the game server
// over loopback RCON and, if not, why. It never carries the RCON password or
// the port. A config frame without it comes from an older hostd, or from a
// hostd that was not asked to offer live controls.
type LiveControls struct {
	Available bool     `json:"available"`
	Reason    string   `json:"reason,omitempty"`  // why not, one sentence for the owner
	Actions   []string `json:"actions,omitempty"` // the allowlisted commands, when Available
}

// Validate reports whether l meets every bound.
func (l LiveControls) Validate() error {
	if len(l.Reason) > MaxLiveReasonBytes || len(l.Actions) > MaxLiveActions || tooLongFor(MaxLiveActionBytes, l.Actions...) {
		return errLiveBound
	}
	return nil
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
	return out
}
