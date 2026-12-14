package main

import (
	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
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
