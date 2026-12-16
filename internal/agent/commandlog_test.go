package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// syncBuffer is a log sink the client goroutines and the test share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// The test secrets are assembled at run time so no key-shaped literal sits in
// the source for a secret scanner to flag.
var (
	logTestCredential = strings.Repeat("c", 3) + "-credential"
	logTestJoinSecret = strings.Repeat("j", 3) + "-joinsecret"
)

func commandLogClient(applier ConfigApplier, buf *syncBuffer) *Client {
	return &Client{
		Credential: logTestCredential, Controller: nopController{}, Applier: applier,
		Log:    slog.New(slog.NewJSONHandler(buf, nil)),
		Join:   func() (Join, bool) { return Join{Password: logTestJoinSecret}, true },
		AICopy: func(context.Context, string, string) error { return nil },
	}
}

func commandLines(t *testing.T, buf *syncBuffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line %q is not JSON: %v", l, err)
		}
		if m["msg"] == "agent command" {
			out = append(out, m)
		}
	}
	return out
}

func TestCommandsAreLoggedWithTheirOutcome(t *testing.T) {
	ai := &servercfg.AISetup{Slots: 5}
	match := func(a *servercfg.AISetup) *servercfg.Match {
		return &servercfg.Match{Track: "ks_laguna_seca", TrackLayout: "gp", AI: a}
	}
	for _, c := range []struct {
		name    string
		frame   Frame
		applier *raceApplier
		wantOut string
		want    map[string]any
	}{
		{"applied", Frame{Action: ActionApply, Match: match(ai)}, &raceApplier{}, "applied",
			map[string]any{"track": "ks_laguna_seca", "layout": "gp", "ai": true}},
		{"applied without ai", Frame{Action: ActionApply, Match: match(nil)}, &raceApplier{}, "applied",
			map[string]any{"ai": false}},
		{"unchanged", Frame{Action: ActionApply, Match: match(nil)}, &raceApplier{err: configapply.ErrNoChanges}, "unchanged", nil},
		{"refused with problems", Frame{Action: ActionApply, Match: match(ai)},
			&raceApplier{problems: []string{servercfg.UnknownLayoutProblem}}, "refused",
			map[string]any{"reason": servercfg.UnknownLayoutProblem, "track": "ks_laguna_seca", "ai": true}},
		{"refused stale", Frame{Action: ActionApply, Match: match(nil), BaseVersion: "v1"},
			&raceApplier{err: configapply.ErrStale}, "refused", map[string]any{"reason": StaleProblem}},
		{"failed", Frame{Action: ActionApply, Match: match(nil)}, &raceApplier{err: errors.New("disk full")}, "failed",
			map[string]any{"reason": "disk full"}},
		{"copy ai", Frame{Action: ActionCopyAI, Track: "ks_laguna_seca", Layout: "gp"}, &raceApplier{}, "applied",
			map[string]any{"track": "ks_laguna_seca", "layout": "gp"}},
		{"race now", Frame{Action: ActionRaceNow}, &raceApplier{}, "applied", nil},
		{"practice refused", Frame{Action: ActionPractice}, &raceApplier{problems: []string{configapply.NoRaceProblem}}, "refused",
			map[string]any{"reason": configapply.NoRaceProblem}},
		{"race not running", Frame{Action: ActionRaceNow}, &raceApplier{err: configapply.ErrNotRunning}, "failed",
			map[string]any{"reason": "the server is not running"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var buf syncBuffer
			// Apply goes through the embedded applier; race controls through the outer fields.
			c.applier.versionedApplier.err, c.applier.versionedApplier.problems = c.applier.err, c.applier.problems
			cl := commandLogClient(c.applier, &buf)
			cl.execute(t.Context(), c.frame)
			lines := commandLines(t, &buf)
			if len(lines) != 1 {
				t.Fatalf("got %d command log lines, want 1: %s", len(lines), buf.String())
			}
			l := lines[0]
			if l["level"] != "INFO" || l["action"] != c.frame.Action || l["outcome"] != c.wantOut {
				t.Fatalf("line = %v; want INFO %s %s", l, c.frame.Action, c.wantOut)
			}
			for k, v := range c.want {
				if l[k] != v {
					t.Errorf("%s = %v; want %v (line %v)", k, l[k], v, l)
				}
			}
		})
	}
}

func TestCommandLogNeverHoldsASecret(t *testing.T) {
	var buf syncBuffer
	cl := commandLogClient(&raceApplier{}, &buf)
	cl.execute(t.Context(), Frame{Action: ActionApply, Match: &servercfg.Match{
		Name: "n", Track: "monza", AI: &servercfg.AISetup{Slots: 2},
	}, BaseVersion: "base-v"})
	cl.execute(t.Context(), Frame{Action: ActionCopyAI, Track: "monza"})
	cl.execute(t.Context(), Frame{Action: ActionRaceNow})
	if len(commandLines(t, &buf)) != 3 {
		t.Fatalf("want 3 command lines: %s", buf.String())
	}
	for _, secret := range []string{logTestCredential, logTestJoinSecret, "assword"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("log holds %q: %s", secret, buf.String())
		}
	}
}
