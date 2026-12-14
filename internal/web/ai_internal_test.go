package web

import (
	"errors"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
)

func TestAINoticeKeyNamesEveryCopyOutcome(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "ai-copied"},
		{aidetect.ErrNoSource, "ai-no-source"},
		{aidetect.ErrNotHostd, "ai-foreign"},
		{aidetect.ErrExists, "ai-exists"},
		{aidetect.ErrUnsafe, "ai-refused"},
		{aidetect.ErrInvalidName, "ai-refused"},
		{errors.New("disk full"), "ai-failed"},
	} {
		if got := aiNoticeKey(tc.err); got != tc.want {
			t.Errorf("aiNoticeKey(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestAICardWithoutATrackHasNoLayoutState(t *testing.T) {
	card := aiCardFor(agent.AICapability{Available: true, ServerVersion: "0.0.54"}, "", "")
	if card.State != "" || !card.Available || card.ServerVersion != "0.0.54" {
		t.Fatalf("card = %+v", card)
	}
}
