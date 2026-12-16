package configapply_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// hostd never trusts the sender: a mode the sessions do not fit, or a rule out
// of bounds, is refused with nothing written.
func TestApplyRefusesABadModeOrRuleAndWritesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*servercfg.Match)
		want string
	}{
		{"weekend without sessions", func(m *servercfg.Match) { m.Practice, m.Qualify, m.Race = nil, nil, nil }, servercfg.RaceWeekendProblem},
		{"free roam with race", func(m *servercfg.Match) { m.Mode, m.Qualify = servercfg.ModeFreeRoam, nil }, servercfg.FreeRoamSessionsProblem},
		{"free roam closed", func(m *servercfg.Match) {
			m.Mode, m.Qualify, m.Race = servercfg.ModeFreeRoam, nil, nil
			m.Practice.Open = false
		}, servercfg.FreeRoamOpenProblem},
		{"rule out of bounds", func(m *servercfg.Match) { m.Rules.StartRule = 7 }, "Jump start penalty must be 0, 1 or 2."},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, configapply.Options{})
			m := e.match("monza")
			c.edit(&m)
			problems, err := e.applier.Apply(t.Context(), m)
			if err != nil || !slices.Contains(problems, c.want) {
				t.Fatalf("Apply: problems %q, error %v; want %q", problems, err, c.want)
			}
			if !bytes.Equal(e.read("server_cfg.ini"), fixture(t, "server_cfg.ini")) {
				t.Fatal("server_cfg.ini changed")
			}
		})
	}
}

func TestApplyFreeRoamAndRulesRoundTrip(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	m := e.match("magione")
	m.Mode, m.Qualify, m.Race = servercfg.ModeFreeRoam, nil, nil
	m.Rules = &servercfg.RaceRules{RaceOpen: 1, ExtraLap: true, StartRule: 2}
	e.apply(m)
	got, err := e.applier.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != servercfg.ModeFreeRoam || got.Qualify != nil || got.Race != nil || *got.Rules != *m.Rules {
		t.Fatalf("Current() = mode %q, qualify %+v, race %+v, rules %+v", got.Mode, got.Qualify, got.Race, got.Rules)
	}
}

// An older appd sends no mode and no rules: their keys stay as they are.
func TestApplyFromAnOlderSenderKeepsModeAndRules(t *testing.T) {
	e := newEnv(t, configapply.Options{})
	m := e.match("monza")
	m.Mode, m.Rules = "", nil
	e.apply(m)
	want := bytes.Replace(fixture(t, "server_cfg.ini"), []byte("TRACK=magione"), []byte("TRACK=monza"), 1)
	if got := e.read("server_cfg.ini"); !bytes.Equal(got, want) {
		t.Fatalf("server_cfg.ini =\n%s", got)
	}
}
