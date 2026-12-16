package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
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

const maxConfigForm = 64 << 10 // one checkbox per installed car

var configPage = template.Must(template.New("config.html").Funcs(template.FuncMap{
	"originTone": originTone,
	"trackKey":   matchform.TrackKey,
}).ParseFS(assets, "templates/config.html"))

// catalogOf is what the form may choose from: the installed content.
func catalogOf(inv content.Inventory) matchform.Catalog {
	var cat matchform.Catalog
	for _, car := range inv.Cars {
		cat.Cars = append(cat.Cars, car.ID)
	}
	for _, t := range inv.Tracks {
		track := matchform.Track{ID: t.ID}
		for _, l := range t.Layouts {
			track.Layouts = append(track.Layouts, matchform.Layout{ID: l.ID, Name: l.Name, Pitboxes: l.Pitboxes})
		}
		cat.Tracks = append(cat.Tracks, track)
	}
	return cat
}

type configData struct {
	Name, Listen, TailnetHost, Token string
	Off                              string // why the form is not shown
	Busy                             bool
	State                            string
	Problems                         []string
	Form                             matchform.Form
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
		data.Form = matchform.FromMatch(m)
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
	data.Form = matchform.FromValues(r.PostForm)
	if current, err := h.opts.Setup.Current(); err == nil {
		data.Form.AIKeep = current.AI // this form has no AI fieldset: keep what the server has
	}
	m, found := data.Form.Parse(catalogOf(data.Inventory))
	problems := matchform.Texts(found)
	code := http.StatusUnprocessableEntity
	if len(problems) == 0 {
		var unchanged bool
		if problems, code, unchanged = h.tryApply(r.Context(), m); unchanged {
			http.Redirect(w, r, "/?notice=config-unchanged", http.StatusSeeOther)
			return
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

// tryApply applies m. It returns the problems to show with the status to show
// them under, or unchanged when m matched what the server already has.
func (h *handler) tryApply(ctx context.Context, m servercfg.Match) (problems []string, code int, unchanged bool) {
	problems, err := h.opts.Setup.Apply(ctx, m)
	switch {
	case errors.Is(err, configapply.ErrNoChanges):
		return nil, 0, true
	case errors.Is(err, configapply.ErrBusy):
		return []string{"A match config change is in progress. Wait for it to finish, then try again."}, http.StatusConflict, false
	case err != nil:
		h.opts.Log.Error("apply config", "error", err)
		return []string{"Could not save the config: " + err.Error()}, http.StatusInternalServerError, false
	}
	return problems, http.StatusUnprocessableEntity, false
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
	Key     string    `json:"key"` // changes whenever the report does
	Text    string    `json:"text"`
	Tone    string    `json:"tone"`
	Restore bool      `json:"restore"` // offer "Restore previous config"
	At      time.Time `json:"at"`
}

func newApplyView(r configapply.Report) *applyView {
	if r.Phase == configapply.Idle {
		return nil
	}
	which, saved := "new", "Match config saved."
	if r.Restore {
		which, saved = "previous", "Previous match config restored."
	}
	v := &applyView{Key: r.Phase.String() + "@" + r.At.UTC().Format(time.RFC3339Nano), At: r.At}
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
