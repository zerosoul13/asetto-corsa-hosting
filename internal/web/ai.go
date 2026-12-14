package web

import (
	"context"
	"errors"
	"net/http"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
)

// AIControl is what the screen needs for AI racing: whether the server can do
// it, and the copy of a layout's AI line from the game install.
// aidetect.Detector implements it.
type AIControl interface {
	Capability() agent.AICapability
	Copy(ctx context.Context, track, layout string) error
}

// Layout states of the AI card.
const (
	aiReady    = "ready"    // the server has the line
	aiCopyable = "copyable" // only the game install has it
	aiNone     = "none"     // nobody has it
)

// aiCard is the AI section of the screen.
type aiCard struct {
	Available     bool
	Reason        string
	ServerVersion string
	Plugin        string
	Track, Layout string // the track and layout of the current match; Track "" when unknown
	State         string // aiReady, aiCopyable or aiNone; "" when the match is unknown
	Message       string
	Lines         int
	Other         bool // the server's line for this track is for another or an unknown layout
}

// aiCardFor describes cap for the match on track and layout.
func aiCardFor(c agent.AICapability, track, layout string) aiCard {
	card := aiCard{Available: c.Available, Reason: c.Reason, ServerVersion: c.ServerVersion, Plugin: c.Plugin, Track: track, Layout: layout}
	if track == "" {
		return card
	}
	card.State = aiNone
	for _, l := range c.Layouts {
		if l.Track != track || l.Layout != layout {
			continue
		}
		switch {
		case l.Server:
			card.State, card.Lines = aiReady, l.Lines
		case l.Game:
			card.State, card.Other = aiCopyable, l.Other
		}
	}
	card.Message = map[string]string{
		aiReady:    "This layout has an AI line on the server.",
		aiCopyable: "This layout has no AI line on the server.",
		aiNone:     "This track has no AI line. AI is not available here.",
	}[card.State]
	return card
}

// aiCard returns the AI section, or nil when hostd has no AI support.
func (h *handler) aiCard() *aiCard {
	if h.opts.AI == nil {
		return nil
	}
	var track, layout string
	if h.opts.Setup != nil {
		if m, err := h.opts.Setup.Current(); err == nil {
			track, layout = m.Track, m.TrackLayout
		}
	}
	card := aiCardFor(h.opts.AI.Capability(), track, layout)
	return &card
}

// copyAI copies one layout's AI line from the game install to the server.
func (h *handler) copyAI(w http.ResponseWriter, r *http.Request) {
	if !h.fromOwnPage(w, r, 4<<10) {
		return
	}
	if h.opts.AI == nil {
		h.reply(w, r, "ai-off", false)
		return
	}
	if agent.Busy(h.opts.Setup) {
		h.reply(w, r, "config-busy", false)
		return
	}
	err := h.opts.AI.Copy(r.Context(), r.PostForm.Get("track"), r.PostForm.Get("layout"))
	key := aiNoticeKey(err)
	if key == "ai-failed" {
		h.opts.Log.Error("copy AI line", "error", err)
	}
	h.reply(w, r, key, err == nil)
}

func aiNoticeKey(err error) string {
	switch {
	case err == nil:
		return "ai-copied"
	case errors.Is(err, aidetect.ErrNoSource):
		return "ai-no-source"
	case errors.Is(err, aidetect.ErrNotHostd):
		return "ai-foreign"
	case errors.Is(err, aidetect.ErrExists):
		return "ai-exists"
	case errors.Is(err, aidetect.ErrUnsafe), errors.Is(err, aidetect.ErrInvalidName):
		return "ai-refused"
	}
	return "ai-failed"
}
