package configapply

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"slices"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// extraFile is AssettoServer's extra_cfg.yml, next to server_cfg.ini.
const extraFile = "extra_cfg.yml"

// pluginTag is the YAML tag of RubberbandPlugin's configuration document and
// pluginName its entry in EnablePlugins. RubberbandPlugin is a separate program
// the server owner installs into plugins/ (see issue #176 for licensing); hostd
// only detects it and writes its config block.
const (
	pluginTag  = "!RubberbandConfiguration"
	pluginName = "RubberbandPlugin"
)

// ExtraEditor edits extra_cfg.yml in memory and keeps its comments, key order
// and every key it does not touch. Paths name a top-level key ("EnableAi") or a
// key one level down ("AiParams.MaxSpeedKph"); a Set creates what is missing
// and writes nothing when the value is already there. A plugin document is the
// YAML document after "---" that starts with a tag such as
// "!RubberbandConfiguration".
//
// The real implementation is internal/extracfg (issue #177); the Applier is
// written against this small seam so it can be tested with a fake.
type ExtraEditor interface {
	// Bytes is the file as the editor would write it now.
	Bytes() []byte
	GetBool(path string) (value, ok bool)
	GetInt(path string) (value int, ok bool)
	SetBool(path string, v bool) error
	SetInt(path string, v int) error
	SetFloat(path string, v float64) error
	SetString(path, v string) error
	// Plugins is the EnablePlugins list; SetPlugins replaces it.
	Plugins() []string
	SetPlugins(names []string) error
	// PluginScalar returns the text of one scalar of the plugin document with
	// tag; SetPluginScalar writes a bool, int, float or string, creating the
	// document when it is missing.
	PluginScalar(tag, key string) (string, bool)
	SetPluginScalar(tag, key string, v any) error
}

// ParseExtra turns the bytes of extra_cfg.yml (empty when the file does not
// exist) into an editor.
type ParseExtra func(data []byte) (ExtraEditor, error)

// AICheck says why AI cannot run on the layout the match chooses: the plugin or
// the AssettoServer version is missing, or the layout has no AI line on the
// server. It returns "" when AI can run. Without an AICheck AI is refused.
type AICheck func(track, layout string) string

// aiRaceParams are the AiParams written when AI is switched on, so AI cars
// race instead of driving traffic: faster, later braking, closer spawns and
// no long stops after a collision. They are values of AssettoServer's own
// AiParams keys (class AiParams, https://assettoserver.org/docs/); the numbers are the race-mode ones RubberbandPlugin's wrapper
// publishes as facts about those keys. Our own list, chosen for racing a few
// AI cars rather than filling the road with traffic.
// aiRaceFractions are the race values that are not whole numbers.
var aiRaceFractions = []struct {
	key   string
	value float64
}{
	{"MaxSpeedVariationPercent", 0.1},
	{"CorneringBrakeDistanceFactor", 1.5},
}

var aiRaceParams = []struct {
	key   string
	value int
}{
	{"MaxSpeedKph", 160},
	{"RightLaneOffsetKph", 0},
	{"DefaultAcceleration", 5},
	{"DefaultDeceleration", 10},
	{"MinAiSafetyDistanceMeters", 12},
	{"MaxAiSafetyDistanceMeters", 25},
	{"MinSpawnDistancePoints", 50},
	{"MaxSpawnDistancePoints", 200},
	{"SpawnSafetyDistanceToPlayerMeters", 60},
	{"PlayerRadiusMeters", 400},
	{"MinCollisionStopTimeSeconds", 0},
	{"MaxCollisionStopTimeSeconds", 1},
	{"IgnoreObstaclesAfterSeconds", 20},
}

// aiOn is whether extra_cfg.yml has AI switched on with the plugin listed.
func aiOn(e ExtraEditor) bool {
	enabled, _ := e.GetBool("EnableAi")
	return enabled && slices.Contains(e.Plugins(), pluginName)
}

// writeAI sets what AI needs in extra_cfg.yml. AiParams are written only when
// AI was off, so a later apply does not undo an owner's own tuning.
func writeAI(e ExtraEditor, ai *servercfg.AISetup) error {
	wasOn := aiOn(e)
	if err := e.SetBool("EnableAi", true); err != nil {
		return err
	}
	if err := enablePlugin(e); err != nil {
		return err
	}
	if !wasOn {
		if err := writeRaceParams(e); err != nil {
			return err
		}
	}
	return writePluginConfig(e, ai)
}

// enablePlugin adds the plugin to EnablePlugins, keeping the others.
func enablePlugin(e ExtraEditor) error {
	plugins := e.Plugins()
	if slices.Contains(plugins, pluginName) {
		return nil
	}
	return e.SetPlugins(append(slices.Clone(plugins), pluginName))
}

// writePluginConfig writes the plugin's own configuration document for ai.
func writePluginConfig(e ExtraEditor, ai *servercfg.AISetup) error {
	for _, kv := range []struct {
		key string
		v   any
	}{
		{"Difficulty", ai.Difficulty},
		{"Mode", "Nearest"},
		{"CarPerformanceWeight", 1.0},
		{"AdjustCarPhysics", true},
		{"SmartOvertaking", ai.Overtaking},
	} {
		if err := e.SetPluginScalar(pluginTag, kv.key, kv.v); err != nil {
			return err
		}
	}
	return nil
}

func writeRaceParams(e ExtraEditor) error {
	for _, p := range aiRaceParams {
		if err := e.SetInt("AiParams."+p.key, p.value); err != nil {
			return err
		}
	}
	for _, p := range aiRaceFractions {
		if err := e.SetFloat("AiParams."+p.key, p.value); err != nil {
			return err
		}
	}
	return nil
}

// removeAI undoes writeAI: EnableAi off and the plugin out of EnablePlugins,
// every other plugin kept. That is what turns AI off. The AiParams race values
// and the plugin's configuration document stay in extra_cfg.yml: the values
// from before AI was switched on are not kept anywhere, and extracfg cannot
// delete a document (the plugin ignores the document of a disabled plugin).
func removeAI(e ExtraEditor) error {
	if enabled, _ := e.GetBool("EnableAi"); enabled {
		if err := e.SetBool("EnableAi", false); err != nil {
			return err
		}
	}
	return disablePlugin(e)
}

// disablePlugin takes the plugin out of EnablePlugins, keeping the others.
func disablePlugin(e ExtraEditor) error {
	plugins := e.Plugins()
	if !slices.Contains(plugins, pluginName) {
		return nil
	}
	return e.SetPlugins(slices.DeleteFunc(slices.Clone(plugins), func(n string) bool { return n == pluginName }))
}

// readAI fills the difficulty and overtaking of ai from extra_cfg.yml. It
// returns false when extra_cfg.yml does not have AI on.
func readAI(e ExtraEditor, ai *servercfg.AISetup) bool {
	if !aiOn(e) {
		return false
	}
	ai.Difficulty = servercfg.Difficulties[1] // Medium: the plugin's own default
	if d, ok := e.PluginScalar(pluginTag, "Difficulty"); ok && slices.Contains(servercfg.Difficulties, d) {
		ai.Difficulty = d
	}
	o, _ := e.PluginScalar(pluginTag, "SmartOvertaking")
	ai.Overtaking = o == "true"
	return true
}

// planExtra returns the new bytes of extra_cfg.yml for m, or nil when m needs
// no change. A refusal is a problem error.
//
// The config version covers extra_cfg.yml (servercfg.Server.Version), so the
// caller sets the bytes this returns on the server before comparing versions.
func (a *Applier) planExtra(m, was servercfg.Match) ([]byte, error) {
	if err := a.checkAI(m, was); err != nil {
		return nil, err
	}
	if a.opts.ParseExtra == nil {
		return nil, nil
	}
	editor, data, err := a.openExtra(m)
	if err != nil || editor == nil {
		return nil, err
	}
	if err = editAI(editor, m.AI); err != nil {
		return nil, problem("extra_cfg.yml cannot be edited: " + err.Error())
	}
	if next := editor.Bytes(); !bytes.Equal(next, data) {
		return next, nil
	}
	return nil, nil
}

// openExtra reads extra_cfg.yml into an editor. A nil editor with no error
// means there is nothing of ours to edit.
func (a *Applier) openExtra(m servercfg.Match) (ExtraEditor, []byte, error) {
	data, err := readOptional(a.opts.Dir, extraFile)
	if err != nil {
		return nil, nil, err
	}
	if m.AI != nil && data == nil {
		// extracfg edits what AssettoServer wrote; it cannot start the file.
		return nil, nil, problem("extra_cfg.yml was not found next to server_cfg.ini. Start AssettoServer once so it creates it.")
	}
	editor, err := a.opts.ParseExtra(data)
	if err != nil {
		return nil, nil, unreadableExtra(m, err)
	}
	return editor, data, nil
}

// unreadableExtra is the outcome of an extra_cfg.yml that does not parse: a
// problem when AI is asked for, nothing to do when it is not.
func unreadableExtra(m servercfg.Match, err error) error {
	if m.AI == nil {
		return nil // no AI of ours to undo
	}
	return problem("extra_cfg.yml cannot be edited: " + err.Error())
}

// sameAIPlace says AI, track and layout are all as they are now.
func sameAIPlace(m, was servercfg.Match) bool {
	return was.AI != nil && *m.AI == *was.AI && m.Track == was.Track && m.TrackLayout == was.TrackLayout
}

// checkAI refuses AI the server cannot run on the chosen layout. It is skipped
// only when the track, the layout and the AI are all unchanged, so other edits
// still apply when the plugin is gone, but moving AI to a layout is checked.
func (a *Applier) checkAI(m, was servercfg.Match) error {
	if m.AI == nil || sameAIPlace(m, was) {
		return nil
	}
	if a.opts.ParseExtra == nil || a.opts.AICheck == nil {
		return problem("AI opponents are not available on this server.")
	}
	if why := a.opts.AICheck(m.Track, m.TrackLayout); why != "" {
		return problem(why)
	}
	return nil
}

// editAI makes extra_cfg.yml say ai: written when set, undone when nil.
func editAI(e ExtraEditor, ai *servercfg.AISetup) error {
	if ai != nil {
		return writeAI(e, ai)
	}
	if aiOn(e) || hasPluginDocument(e) {
		return removeAI(e)
	}
	return nil
}

// problem is an error that ApplyWith reports as a validation problem, not a failure.
type problem string

func (p problem) Error() string { return string(p) }

func hasPluginDocument(e ExtraEditor) bool {
	_, ok := e.PluginScalar(pluginTag, "Difficulty")
	return ok
}

// aiOwned says whether the AI=fixed slots of the entry list are ours: the
// plugin is in EnablePlugins, or there are no such slots at all. Otherwise they
// were made by hand and are left alone.
func (a *Applier) aiOwned(server *servercfg.Server) bool {
	if server.AISlotCount() == 0 {
		return true
	}
	editor, ok := a.diskExtra()
	return ok && slices.Contains(editor.Plugins(), pluginName)
}

// diskExtra parses the extra_cfg.yml on disk; false when it cannot be read or parsed.
func (a *Applier) diskExtra() (ExtraEditor, bool) {
	if a.opts.ParseExtra == nil {
		return nil, false
	}
	data, err := readOptional(a.opts.Dir, extraFile)
	if err != nil {
		return nil, false
	}
	editor, err := a.opts.ParseExtra(data)
	return editor, err == nil
}

// currentAI is the AI of the files on disk: the slots from entry_list.ini with
// the difficulty and overtaking from extra_cfg.yml, or nil when extra_cfg.yml
// does not have AI on.
func (a *Applier) currentAI(slots *servercfg.AISetup) *servercfg.AISetup {
	if slots == nil {
		return nil
	}
	editor, ok := a.diskExtra()
	if !ok {
		return nil
	}
	ai := *slots
	if !readAI(editor, &ai) {
		return nil
	}
	return &ai
}

// readOptional reads a file; a missing one is empty.
func readOptional(dir, name string) ([]byte, error) {
	data, err := fs.ReadFile(os.DirFS(dir), name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}
