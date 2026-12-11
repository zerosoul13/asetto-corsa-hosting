package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// Setup reads and applies the match config: track, cars and sessions.
// configapply.Applier implements it.
type Setup interface {
	Current() (servercfg.Match, error)
	Apply(context.Context, servercfg.Match) ([]string, error)
	Restore(context.Context) error
	Report() configapply.Report
	Busy() bool
}

// Bounds of the match form. Without a known pit box count, a layout takes at
// most defaultMaxClients players.
const (
	maxNameRunes      = 64
	defaultMaxClients = 64
	maxSessionMinutes = 240
	maxRaceLaps       = 200
	maxWaitSeconds    = 300
	maxConfigForm     = 64 << 10 // one checkbox per installed car
)

var configPage = template.Must(template.New("config.html").Funcs(template.FuncMap{
	"originTone": originTone,
	"trackKey":   trackKey,
}).ParseFS(assets, "templates/config.html"))

// matchForm is the match form as text, as submitted or as read from disk, so
// a rejected submission renders again exactly as the operator left it.
type matchForm struct {
	Name, Track, MaxClients         string
	Cars                            map[string]bool
	PracticeMinutes, QualifyMinutes string
	PracticeOpen, QualifyOpen       bool
	RaceMode, RaceLength, RaceWait  string
}

// trackKey is the form value of one layout: the track folder, then "/" and
// the layout folder when the track has several. Folder names hold no "/".
func trackKey(track, layout string) string {
	if layout == "" {
		return track
	}
	return track + "/" + layout
}

func formFromMatch(m servercfg.Match) matchForm {
	f := matchForm{
		Name: m.Name, Track: trackKey(m.Track, m.TrackLayout), MaxClients: strconv.Itoa(m.MaxClients),
		Cars: map[string]bool{}, PracticeMinutes: "0", QualifyMinutes: "0",
		RaceMode: "laps", RaceLength: "0", RaceWait: "60",
	}
	for _, car := range m.Cars {
		f.Cars[car] = true
	}
	if p := m.Practice; p != nil {
		f.PracticeMinutes, f.PracticeOpen = strconv.Itoa(p.Minutes), p.Open
	}
	if q := m.Qualify; q != nil {
		f.QualifyMinutes, f.QualifyOpen = strconv.Itoa(q.Minutes), q.Open
	}
	if r := m.Race; r != nil {
		f.RaceLength, f.RaceWait = strconv.Itoa(r.Laps), strconv.Itoa(r.WaitSeconds)
		if r.Laps == 0 && r.Minutes > 0 {
			f.RaceMode, f.RaceLength = "minutes", strconv.Itoa(r.Minutes)
		}
	}
	return f
}

func formFromValues(v url.Values) matchForm {
	f := matchForm{
		Name: v.Get("name"), Track: v.Get("track"), MaxClients: v.Get("max_clients"), Cars: map[string]bool{},
		PracticeMinutes: v.Get("practice_minutes"), PracticeOpen: v.Get("practice_open") != "",
		QualifyMinutes: v.Get("qualify_minutes"), QualifyOpen: v.Get("qualify_open") != "",
		RaceMode: v.Get("race_mode"), RaceLength: v.Get("race_length"), RaceWait: v.Get("race_wait"),
	}
	for _, car := range v["car"] {
		f.Cars[car] = true
	}
	return f
}

// parse turns the form into a Match, accepting only what inv holds. It never
// trusts the form: every choice is looked up, every number bounded.
func (f matchForm) parse(inv content.Inventory) (servercfg.Match, []string) {
	var m servercfg.Match
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	m.Name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, f.Name))
	switch {
	case m.Name == "":
		fail("The server name must not be empty.")
	case utf8.RuneCountInString(m.Name) > maxNameRunes:
		fail("The server name must be at most %d characters.", maxNameRunes)
	}

	var layout *content.Layout
	for i := range inv.Tracks {
		for j, l := range inv.Tracks[i].Layouts {
			if trackKey(inv.Tracks[i].ID, l.ID) == f.Track {
				m.Track, m.TrackLayout, layout = inv.Tracks[i].ID, l.ID, &inv.Tracks[i].Layouts[j]
			}
		}
	}
	switch {
	case f.Track == "":
		fail("Choose a track.")
	case layout == nil:
		fail("The track %q is not installed.", f.Track)
	}

	installed := map[string]bool{}
	for _, car := range inv.Cars {
		installed[car.ID] = true
		if f.Cars[car.ID] {
			m.Cars = append(m.Cars, car.ID)
		}
	}
	for _, car := range slices.Sorted(maps.Keys(f.Cars)) {
		if !installed[car] {
			fail("The car %q is not installed.", car)
		}
	}
	if len(f.Cars) == 0 {
		fail("Choose at least one car.")
	}

	limit := defaultMaxClients
	if layout != nil && layout.Pitboxes > 0 {
		limit = layout.Pitboxes
	}
	var ok bool
	if m.MaxClients, ok = bounded(f.MaxClients, 1, limit); !ok {
		if limit == defaultMaxClients {
			fail("Max players must be a whole number from 1 to %d.", limit)
		} else {
			fail("%s has %d pit boxes. Choose at most %d players.", layout.Name, limit, limit)
		}
	}

	timed := func(label, raw string, open bool) *servercfg.TimedSession {
		minutes, valid := bounded(raw, 0, maxSessionMinutes)
		if !valid {
			fail("%s minutes must be a whole number from 0 to %d.", label, maxSessionMinutes)
		}
		if minutes == 0 {
			return nil
		}
		return &servercfg.TimedSession{Minutes: minutes, Open: open}
	}
	m.Practice = timed("Practice", f.PracticeMinutes, f.PracticeOpen)
	m.Qualify = timed("Qualify", f.QualifyMinutes, f.QualifyOpen)

	race := &servercfg.RaceSession{}
	if race.WaitSeconds, ok = bounded(f.RaceWait, 0, maxWaitSeconds); !ok {
		fail("The race wait time must be a whole number of seconds from 0 to %d.", maxWaitSeconds)
	}
	length := 0
	switch f.RaceMode {
	case "laps":
		if length, ok = bounded(f.RaceLength, 0, maxRaceLaps); !ok {
			fail("Race laps must be a whole number from 0 to %d.", maxRaceLaps)
		}
		race.Laps = length
	case "minutes":
		if length, ok = bounded(f.RaceLength, 0, maxSessionMinutes); !ok {
			fail("Race minutes must be a whole number from 0 to %d.", maxSessionMinutes)
		}
		race.Minutes = length
	default:
		fail("Choose whether the race lasts a number of laps or minutes.")
	}
	if length > 0 {
		m.Race = race
	}
	if m.Practice == nil && m.Qualify == nil && m.Race == nil && len(problems) == 0 {
		fail("Choose at least one session: give practice, qualify or the race a length above 0.")
	}
	return m, problems
}

func bounded(raw string, lo, hi int) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

type configData struct {
	Name, Listen, TailnetHost, Token string
	Off                              string // why the form is not shown
	Busy                             bool
	State                            string
	Problems                         []string
	Form                             matchForm
	Inventory                        content.Inventory
}

// configOff says why the match form cannot be shown, or "" when it can.
func (h *handler) configOff(v ContentView) string {
	switch {
	case h.opts.Setup == nil:
		return "hostd does not know where server_cfg.ini is. Start hostd with -server-cfg (or -server-dir) to set up matches here."
	case h.opts.Content == nil:
		return "hostd does not know where the game's content folder is. Start hostd with -content-dir so you can choose from the installed cars and tracks."
	case v.Scanning:
		return "Scanning installed content. Reload this page in a moment."
	case v.Err != "":
		return "Could not read the content folder: " + v.Err
	}
	return ""
}

func (h *handler) configPage(w http.ResponseWriter, r *http.Request) {
	data := h.configData(r)
	if data.Off == "" {
		m, err := h.opts.Setup.Current()
		if err != nil {
			data.Off = "Could not read the server config: " + err.Error()
		}
		data.Form = formFromMatch(m)
	}
	h.renderConfig(w, http.StatusOK, data)
}

func (h *handler) configData(r *http.Request) configData {
	v := h.contentView()
	d := configData{
		Name: h.opts.Name, Listen: r.Host, TailnetHost: h.opts.TailnetHost, Token: h.token,
		Off: h.configOff(v), State: h.sup.Status().State.String(), Inventory: v.Inventory,
	}
	if h.opts.Setup != nil {
		d.Busy = h.opts.Setup.Busy()
	}
	return d
}

func (h *handler) renderConfig(w http.ResponseWriter, code int, data configData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := configPage.Execute(w, data); err != nil {
		h.opts.Log.Error("render config page", "error", err)
	}
}

func (h *handler) applyConfig(w http.ResponseWriter, r *http.Request) {
	if !h.fromOwnPage(w, r, maxConfigForm) {
		return
	}
	data := h.configData(r)
	if data.Off != "" {
		h.renderConfig(w, http.StatusServiceUnavailable, data)
		return
	}
	data.Form = formFromValues(r.PostForm)
	m, problems := data.Form.parse(data.Inventory)
	code := http.StatusUnprocessableEntity
	if len(problems) == 0 {
		var err error
		problems, err = h.opts.Setup.Apply(r.Context(), m)
		switch {
		case errors.Is(err, configapply.ErrBusy):
			code, problems = http.StatusConflict, []string{"A match config change is in progress. Wait for it to finish, then try again."}
		case err != nil:
			h.opts.Log.Error("apply config", "error", err)
			code, problems = http.StatusInternalServerError, []string{"Could not save the config: " + err.Error()}
		}
	}
	if len(problems) > 0 {
		data.Problems, data.Busy = problems, h.opts.Setup.Busy()
		h.renderConfig(w, code, data)
		return
	}
	key := "config-saved"
	if h.opts.Setup.Report().Phase == configapply.Restarting {
		key = "config-restarting"
	}
	http.Redirect(w, r, "/?notice="+key, http.StatusSeeOther)
}

func (h *handler) restoreConfig(w http.ResponseWriter, r *http.Request) {
	if !h.fromOwnPage(w, r, 4<<10) {
		return
	}
	key := "config-off"
	if h.opts.Setup != nil {
		switch err := h.opts.Setup.Restore(r.Context()); {
		case errors.Is(err, configapply.ErrBusy):
			key = "config-busy"
		case err != nil:
			h.opts.Log.Error("restore config", "error", err)
			key = "restore-failed"
		case h.opts.Setup.Report().Phase == configapply.Restarting:
			key = "config-restoring"
		default:
			key = "config-restored"
		}
	}
	http.Redirect(w, r, "/?notice="+key, http.StatusSeeOther)
}

// applyView is the main screen's line about the last config change.
type applyView struct {
	Key     string `json:"key"` // changes whenever the report does
	Text    string `json:"text"`
	Tone    string `json:"tone"`
	Restore bool   `json:"restore"` // offer "Restore previous config"
}

func newApplyView(r configapply.Report) *applyView {
	if r.Phase == configapply.Idle {
		return nil
	}
	which, saved := "new", "Match config saved."
	if r.Restore {
		which, saved = "previous", "Previous match config restored."
	}
	v := &applyView{Key: r.Phase.String() + "@" + r.At.UTC().Format(time.RFC3339Nano)}
	switch r.Phase {
	case configapply.Restarting:
		v.Tone, v.Text = "busy", "Applying the "+which+" match config. The server is restarting; everyone connected must rejoin."
	case configapply.Restarted:
		v.Tone, v.Text = "ok", "The server restarted with the "+which+" match config."
	case configapply.Saved:
		v.Tone = "ok"
		switch r.State {
		case lifecycle.Failed:
			v.Text = saved + " The server failed; use Retry to start it with this config."
		case lifecycle.Stopping:
			v.Text = saved + " Start the server once it has stopped."
		default:
			v.Text = saved + " Start the server to use it."
		}
	case configapply.RestartFailed:
		v.Tone, v.Text, v.Restore = "bad", "The server did not come back with the "+which+" match config. "+r.Detail, !r.Restore
		if v.Restore {
			v.Text += " The previous config is kept as a backup."
		}
	case configapply.NotApplied:
		v.Tone, v.Text = "bad", "The match config was not applied. "+r.Detail
	}
	return v
}
