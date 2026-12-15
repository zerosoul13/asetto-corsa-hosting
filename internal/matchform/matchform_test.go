package matchform_test

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

var catalog = matchform.Catalog{
	Cars: []string{"bmw_m3_e30", "ks_mazda_miata"},
	Tracks: []matchform.Track{
		{ID: "magione", Layouts: []matchform.Layout{{Name: "Magione", Pitboxes: 18}}},
		{ID: "ks_vallelunga", Layouts: []matchform.Layout{{ID: "club_circuit", Name: "Club", Pitboxes: 4}, {ID: "extended_circuit", Name: "Extended"}}},
	},
}

func values() url.Values {
	return url.Values{
		"name": {" Cup\t"}, "track": {"ks_vallelunga/club_circuit"}, "car": {"bmw_m3_e30"}, "max_clients": {"4"},
		"practice_minutes": {"10"}, "practice_open": {"on"}, "qualify_minutes": {"0"},
		"race_mode": {"minutes"}, "race_length": {"12"}, "race_wait": {"30"},
	}
}

func TestParseBuildsTheMatch(t *testing.T) {
	m, problems := matchform.FromValues(values()).Parse(catalog)
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	want := servercfg.Match{
		Name: "Cup", Track: "ks_vallelunga", TrackLayout: "club_circuit", Cars: []string{"bmw_m3_e30"}, MaxClients: 4,
		Practice: &servercfg.TimedSession{Minutes: 10, Open: true},
		Race:     &servercfg.RaceSession{Minutes: 12, WaitSeconds: 30},
	}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("match = %+v\n want %+v", m, want)
	}
}

func TestFromMatchThenParseKeepsTheMatch(t *testing.T) {
	want := servercfg.Match{
		Name: "Cup", Track: "magione", Cars: []string{"ks_mazda_miata"}, MaxClients: 8,
		Qualify: &servercfg.TimedSession{Minutes: 5},
		Race:    &servercfg.RaceSession{Laps: 7, WaitSeconds: 60},
	}
	got, problems := matchform.FromMatch(want).Parse(catalog)
	if len(problems) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip = %+v, %v", got, problems)
	}
}

func TestProblemsNameTheirField(t *testing.T) {
	bad := url.Values{
		"name": {""}, "track": {"nowhere"}, "car": {"ghost"}, "max_clients": {"x"},
		"practice_minutes": {"999"}, "qualify_minutes": {"-1"}, "race_mode": {"sprint"}, "race_length": {"1"}, "race_wait": {"9999"},
	}
	_, problems := matchform.FromValues(bad).Parse(catalog)
	fields := map[string]bool{}
	for _, p := range problems {
		fields[p.Field] = true
		if p.Text == "" {
			t.Errorf("problem for %q has no text", p.Field)
		}
	}
	for _, f := range []string{matchform.FieldName, matchform.FieldTrack, matchform.FieldCars, matchform.FieldPlayers, matchform.FieldPractice, matchform.FieldQualify, matchform.FieldRace} {
		if !fields[f] {
			t.Errorf("no problem filed under %q: %v", f, problems)
		}
	}
	if len(matchform.Texts(problems)) != len(problems) {
		t.Error("Texts dropped a problem")
	}
}

func TestOnlyCatalogContentIsAccepted(t *testing.T) {
	form := values()
	form.Add("car", "ghost")
	if _, problems := matchform.FromValues(form).Parse(catalog); len(problems) != 1 || !strings.Contains(problems[0].Text, "ghost") {
		t.Fatalf("problems = %v", problems)
	}
	form = values()
	form.Set("track", "ks_vallelunga")
	if _, problems := matchform.FromValues(form).Parse(catalog); len(problems) == 0 {
		t.Fatal("a track without its layout was accepted")
	}
}

func TestPlayersAreBoundedByPitBoxes(t *testing.T) {
	form := values()
	form.Set("max_clients", "5")
	_, problems := matchform.FromValues(form).Parse(catalog)
	if len(problems) != 1 || problems[0].Field != matchform.FieldPlayers || !strings.Contains(problems[0].Text, "4 pit boxes") {
		t.Fatalf("problems = %v", problems)
	}
	form.Set("track", "ks_vallelunga/extended_circuit")
	form.Set("max_clients", "65")
	if _, problems = matchform.FromValues(form).Parse(catalog); len(problems) != 1 {
		t.Fatalf("an unknown pit box count must cap at %d: %v", matchform.DefaultMaxClients, problems)
	}
}

func TestAMatchNeedsASession(t *testing.T) {
	form := values()
	form.Set("practice_minutes", "0")
	form.Set("race_length", "0")
	if _, problems := matchform.FromValues(form).Parse(catalog); len(problems) != 1 || problems[0].Field != matchform.FieldSessions {
		t.Fatalf("problems = %v", problems)
	}
}

func TestAIRoundTripsThroughTheForm(t *testing.T) {
	want := servercfg.Match{
		Name: "Cup", Track: "magione", Cars: []string{"ks_mazda_miata"}, MaxClients: 8,
		Race: &servercfg.RaceSession{Laps: 7, WaitSeconds: 60},
		AI:   &servercfg.AISetup{Slots: 6, Difficulty: "Hard", Overtaking: true},
	}
	got, problems := matchform.FromMatch(want).Parse(catalog)
	if len(problems) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip = %+v, %v", got, problems)
	}
	want.AI = nil
	if got, problems = matchform.FromMatch(want).Parse(catalog); len(problems) != 0 || got.AI != nil {
		t.Fatalf("no AI round trip = %+v, %v", got.AI, problems)
	}
}

func TestAIFieldsAreReadFromPostedValues(t *testing.T) {
	form := values()
	form.Set("max_clients", "2")
	form.Set("ai_form", "1")
	form.Set("ai_on", "on")
	form.Set("ai_slots", "2")
	form.Set("ai_difficulty", "Expert")
	form.Set("ai_overtaking", "on")
	m, problems := matchform.FromValues(form).Parse(catalog)
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if want := (&servercfg.AISetup{Slots: 2, Difficulty: "Expert", Overtaking: true}); !reflect.DeepEqual(m.AI, want) {
		t.Fatalf("AI = %+v, want %+v", m.AI, want)
	}
	form.Del("ai_on")
	form.Set("ai_slots", "junk")
	if m, problems = matchform.FromValues(form).Parse(catalog); len(problems) != 0 || m.AI != nil {
		t.Fatalf("AI off must ignore the other AI fields: %+v, %v", m.AI, problems)
	}
}

func TestAIProblemsNameTheAIField(t *testing.T) {
	for name, set := range map[string]map[string]string{
		"not a number":      {"ai_slots": "x", "ai_difficulty": "Hard", "max_clients": "2"},
		"zero":              {"ai_slots": "0", "ai_difficulty": "Hard", "max_clients": "2"},
		"over the pitboxes": {"ai_slots": "1", "ai_difficulty": "Hard", "max_clients": "4"},
		"bad difficulty":    {"ai_slots": "2", "ai_difficulty": "Godlike", "max_clients": "2"},
	} {
		t.Run(name, func(t *testing.T) {
			form := values()
			form.Set("ai_form", "1")
			form.Set("ai_on", "on")
			for k, v := range set {
				form.Set(k, v)
			}
			_, problems := matchform.FromValues(form).Parse(catalog)
			if len(problems) != 1 || problems[0].Field != matchform.FieldAI {
				t.Fatalf("problems = %+v, want one under %q", problems, matchform.FieldAI)
			}
		})
	}
}

func TestAFormWithoutTheAIFieldsetKeepsTheCurrentAI(t *testing.T) {
	current := &servercfg.AISetup{Slots: 2, Difficulty: "Expert", Overtaking: true}
	form := values() // no ai_form marker: a form that cannot edit AI
	form.Set("max_clients", "2")
	f := matchform.FromValues(form)
	f.AIKeep = current
	m, problems := f.Parse(catalog)
	if len(problems) != 0 || !reflect.DeepEqual(m.AI, current) || m.AI == current {
		t.Fatalf("AI = %+v (%v), want a copy of %+v", m.AI, problems, current)
	}
	// With the marker, an unticked box turns AI off.
	form.Set("ai_form", "1")
	f = matchform.FromValues(form)
	f.AIKeep = current
	if m, problems = f.Parse(catalog); len(problems) != 0 || m.AI != nil {
		t.Fatalf("AI = %+v (%v), want off", m.AI, problems)
	}
}

func TestKeptAIIsCheckedAgainstThePlayers(t *testing.T) {
	f := matchform.FromValues(values()) // 4 players on a 4 pit box layout
	f.AIKeep = &servercfg.AISetup{Slots: 2, Difficulty: "Hard"}
	if _, problems := f.Parse(catalog); len(problems) != 1 || problems[0].Field != matchform.FieldAI {
		t.Fatalf("problems = %+v, want one under the AI field", problems)
	}
}

func TestAIIsRefusedOnALayoutWithoutKnownPitBoxes(t *testing.T) {
	form := values()
	form.Set("track", "ks_vallelunga/extended_circuit") // no pit box count
	form.Set("max_clients", "2")
	form.Set("ai_form", "1")
	form.Set("ai_on", "on")
	form.Set("ai_slots", "2")
	form.Set("ai_difficulty", "Hard")
	_, problems := matchform.FromValues(form).Parse(catalog)
	if len(problems) != 1 || problems[0].Field != matchform.FieldAI || problems[0].Text != servercfg.UnknownLayoutProblem {
		t.Fatalf("problems = %+v", problems)
	}
	form.Set("track", "nowhere")
	if _, problems = matchform.FromValues(form).Parse(catalog); !slices.ContainsFunc(problems, func(p matchform.Problem) bool { return p.Text == servercfg.UnknownLayoutProblem }) {
		t.Fatalf("unknown track: problems = %+v", problems)
	}
}
