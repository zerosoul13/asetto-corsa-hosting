package main

import (
	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
)

// newAIDetector finds out what the server can do for AI. The layouts it checks
// are the ones in the content scan, so without -content-dir it lists none.
func newAIDetector(cfg config, state *contentHolder) *aidetect.Detector {
	o := aidetect.Options{Exe: cfg.Path, ServerDir: cfg.Dir, ContentDir: cfg.contentDir}
	if state != nil {
		o.Tracks = func() []aidetect.Track { return aiTracks(state.Snapshot().Inventory) }
	}
	return aidetect.New(o)
}

func aiTracks(inv content.Inventory) []aidetect.Track {
	out := make([]aidetect.Track, 0, len(inv.Tracks))
	for _, t := range inv.Tracks {
		track := aidetect.Track{ID: t.ID}
		for _, l := range t.Layouts {
			track.Layouts = append(track.Layouts, l.ID)
		}
		out = append(out, track)
	}
	return out
}

// withAI adds the AI capability to what src reports. It is cheap to call on
// every poll: the detector caches. A nil src stays nil.
func withAI(src func() (agent.Config, bool), det *aidetect.Detector) func() (agent.Config, bool) {
	if src == nil {
		return nil
	}
	return func() (agent.Config, bool) {
		cfg, ok := src()
		if !ok {
			return cfg, false
		}
		ai := det.Capability()
		cfg.AI = &ai
		cfg = cfg.Bounded()
		return cfg, cfg.Validate() == nil
	}
}

// noAILineProblem is why AI is refused on a layout without an AI line on the server.
const noAILineProblem = "This layout has no AI line on the server"

// aiCheck is the configapply.AICheck for a detector: AI is refused unless the
// capability is Available and the server holds an AI line for the layout.
func aiCheck(capability func() agent.AICapability) configapply.AICheck {
	if capability == nil {
		return nil
	}
	return func(track, layout string) string {
		c := capability()
		if !c.Available {
			if c.Reason == "" {
				return "AI opponents are not available on this server."
			}
			return c.Reason
		}
		for _, l := range c.Layouts {
			if l.Track == track && l.Layout == layout && l.Server {
				return ""
			}
		}
		return noAILineProblem
	}
}
