package servercfg

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type iniLine struct {
	text   string
	ending string
}

type Document struct {
	lines   []iniLine
	newline string
	bom     bool
}

type sectionRange struct {
	name       string
	headerLine int
	endLine    int
}

type Config struct {
	Match
	Ports struct {
		TCP  int
		UDP  int
		HTTP int
	}
}

// Match is the part of the config the host screen edits. A nil session is
// absent from server_cfg.ini, so the server skips it.
type Match struct {
	Name        string        `json:"name"`
	Track       string        `json:"track"`
	TrackLayout string        `json:"trackLayout"`
	Cars        []string      `json:"cars"`
	MaxClients  int           `json:"maxClients"`
	Practice    *TimedSession `json:"practice"`
	Qualify     *TimedSession `json:"qualify"`
	Race        *RaceSession  `json:"race"`
	// AI is the AI opponents; nil means none. Slots count on top of MaxClients.
	AI *AISetup `json:"ai,omitempty"`
	// Mode is ModeRaceWeekend or ModeFreeRoam. Empty, as from an older
	// sender, leaves the keys a mode sets as they are.
	Mode string `json:"mode,omitempty"`
	// Rules is how the race starts and ends; nil keeps them as they are.
	Rules *RaceRules `json:"raceRules,omitempty"`
}

type TimedSession struct {
	Name    string `json:"name"`
	Minutes int    `json:"minutes"`
	Open    bool   `json:"open"`
}

type RaceSession struct {
	Name        string `json:"name"`
	Laps        int    `json:"laps"`
	Minutes     int    `json:"minutes"`
	WaitSeconds int    `json:"waitSeconds"`
	Open        bool   `json:"open"`
}

type Entry struct {
	Model     string
	Skin      string
	Spectator bool
}

type Problem = string

type Server struct {
	configFile *Document
	entryFile  *Document
	// extra holds extra_cfg.yml when the file exists (hasExtra). The match
	// never edits it here; configapply sets it with SetExtra so Save writes
	// and backs up all three files together and Version covers them.
	extra    []byte
	hasExtra bool
	// aiOwned says AI=fixed slots of the entry list are ours (RubberbandPlugin
	// is enabled), so Config reads them as Match.AI and SetMatch manages them.
	// Otherwise they are hand-made: kept as they are and never read as AI.
	aiOwned bool
}

func Parse(data []byte) *Document {
	doc := &Document{newline: "\n"}
	if bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		doc.bom = true
		data = data[3:]
	}

	for len(data) > 0 {
		index := bytes.IndexByte(data, '\n')
		if index < 0 {
			doc.lines = append(doc.lines, iniLine{text: string(data)})
			break
		}
		text := data[:index]
		ending := "\n"
		if len(text) > 0 && text[len(text)-1] == '\r' {
			text = text[:len(text)-1]
			ending = "\r\n"
		}
		if len(doc.lines) == 0 {
			doc.newline = ending
		}
		doc.lines = append(doc.lines, iniLine{text: string(text), ending: ending})
		data = data[index+1:]
	}
	return doc
}

func (d *Document) Bytes() []byte {
	var result bytes.Buffer
	if d.bom {
		result.Write([]byte{0xef, 0xbb, 0xbf})
	}
	for _, line := range d.lines {
		result.WriteString(line.text)
		result.WriteString(line.ending)
	}
	return result.Bytes()
}

func (d *Document) Get(section, key string) (string, bool) {
	currentSection := ""
	for _, line := range d.lines {
		if name, ok := parseSection(line.text); ok {
			currentSection = name
			continue
		}
		if !strings.EqualFold(currentSection, section) {
			continue
		}
		lineKey, value, ok := parseKeyValue(line.text)
		if ok && strings.EqualFold(lineKey, key) {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

func (d *Document) Set(section, key, value string) {
	sections := d.sections()
	for _, sectionInfo := range sections {
		if !strings.EqualFold(sectionInfo.name, section) {
			continue
		}
		for i := sectionInfo.headerLine + 1; i < sectionInfo.endLine; i++ {
			lineKey, _, ok := parseKeyValue(d.lines[i].text)
			if ok && strings.EqualFold(lineKey, key) {
				d.setLineValue(i, value)
				return
			}
		}
		d.insertLine(sectionInfo.endLine, iniLine{text: key + "=" + value})
		return
	}

	terminated := len(d.lines) > 0 && d.lines[len(d.lines)-1].ending != ""
	if len(d.lines) > 0 && d.lines[len(d.lines)-1].ending == "" {
		d.lines[len(d.lines)-1].ending = d.newline
	}
	d.lines = append(d.lines, iniLine{text: "[" + section + "]", ending: d.newline})
	lastEnding := ""
	if terminated {
		lastEnding = d.newline
	}
	d.lines = append(d.lines, iniLine{text: key + "=" + value, ending: lastEnding})
}

func (d *Document) HasPassword() bool {
	for _, key := range []string{"PASSWORD", "ADMIN_PASSWORD"} {
		if value, ok := d.Get("SERVER", key); ok && value != "" {
			return true
		}
	}
	return false
}

// PasswordSet reports whether the join password and the admin password are set.
// The values themselves never leave the Document.
func (d *Document) PasswordSet() (password, admin bool) {
	set := func(key string) bool { v, ok := d.Get("SERVER", key); return ok && v != "" }
	return set("PASSWORD"), set("ADMIN_PASSWORD")
}

// Format keeps a Document out of logs and %v output: its bytes hold
// PASSWORD and ADMIN_PASSWORD. Use Bytes to write the file.
func (d *Document) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "servercfg.Document{%d lines}", len(d.lines))
}

func (d *Document) sections() []sectionRange {
	var result []sectionRange
	for i, line := range d.lines {
		name, ok := parseSection(line.text)
		if !ok {
			continue
		}
		if len(result) > 0 {
			result[len(result)-1].endLine = i
		}
		result = append(result, sectionRange{name: name, headerLine: i, endLine: len(d.lines)})
	}
	return result
}

func (d *Document) setLineValue(index int, value string) {
	text := d.lines[index].text
	equals := strings.IndexByte(text, '=')
	if equals < 0 {
		return
	}
	oldValue := text[equals+1:]
	leading := len(oldValue) - len(strings.TrimLeft(oldValue, " \t"))
	trimmed := strings.TrimSpace(oldValue)
	trailing := ""
	if trimmed != "" {
		trailing = oldValue[len(strings.TrimRight(oldValue, " \t")):]
	}
	d.lines[index].text = text[:equals+1] + oldValue[:leading] + value + trailing
}

func (d *Document) insertLine(index int, line iniLine) {
	if index > 0 && d.lines[index-1].ending == "" {
		d.lines[index-1].ending = d.newline
	}
	if index == len(d.lines) {
		if len(d.lines) > 0 && d.lines[len(d.lines)-1].ending != "" {
			line.ending = d.lines[len(d.lines)-1].ending
		}
	} else {
		line.ending = d.newline
	}
	d.lines = append(d.lines, iniLine{})
	copy(d.lines[index+1:], d.lines[index:])
	d.lines[index] = line
}

func parseSection(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if len(line) < 2 || line[0] != '[' || line[len(line)-1] != ']' {
		return "", false
	}
	return strings.TrimSpace(line[1 : len(line)-1]), true
}

func parseKeyValue(line string) (string, string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	index := strings.IndexByte(line, '=')
	if index < 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:index]), line[index+1:], true
}

func Load(dir string) (*Server, error) { return load(dir, "") }

// LoadBackup reads the .bak copies the last Save left in dir: the config as
// it was before that Save.
func LoadBackup(dir string) (*Server, error) { return load(dir, ".bak") }

func load(dir, suffix string) (*Server, error) {
	server, _, err := loadVersioned(dir, suffix)
	return server, err
}

func loadVersioned(dir, suffix string) (*Server, string, error) {
	configData, err := fs.ReadFile(os.DirFS(dir), "server_cfg.ini"+suffix)
	if err != nil {
		return nil, "", fmt.Errorf("read server_cfg.ini%s: %w", suffix, err)
	}
	entryData, err := fs.ReadFile(os.DirFS(dir), "entry_list.ini"+suffix)
	if err != nil {
		return nil, "", fmt.Errorf("read entry_list.ini%s: %w", suffix, err)
	}
	server := &Server{configFile: Parse(configData), entryFile: Parse(entryData)}
	extraData, extraErr := fs.ReadFile(os.DirFS(dir), extraFileName+suffix)
	if extraErr != nil && !errors.Is(extraErr, fs.ErrNotExist) {
		return nil, "", fmt.Errorf("read %s%s: %w", extraFileName, suffix, extraErr)
	}
	server.extra, server.hasExtra = extraData, extraErr == nil
	if _, err := configFromDocument(server.configFile); err != nil {
		return nil, "", fmt.Errorf("parse server_cfg.ini: %w", err)
	}
	return server, server.Version(), nil
}

// SetExtra sets the content of extra_cfg.yml that Save writes, and makes the
// file part of Version.
func (s *Server) SetExtra(data []byte) { s.extra, s.hasExtra = data, true }

// SetAIOwned says whether the AI=fixed slots of the entry list are ours; see Server.
func (s *Server) SetAIOwned(owned bool) { s.aiOwned = owned }

// AISlotCount is the number of AI=fixed slots in the entry list, ours or not.
func (s *Server) AISlotCount() int { return s.aiSlots() }

func (s *Server) Config() Config {
	config, _ := configFromDocument(s.configFile)
	// The AI slots are in MAX_CLIENTS; the match's MaxClients is the players'.
	// Difficulty and overtaking live in extra_cfg.yml, which configapply reads.
	if n := s.aiSlots(); n > 0 {
		config.MaxClients = max(config.MaxClients-n, 0)
		if s.aiOwned {
			config.AI = &AISetup{Slots: n}
		}
	}
	return config
}

func (s *Server) Entries() []Entry {
	var entries []Entry
	for _, section := range s.entryFile.sections() {
		if !isCarSection(section.name) {
			continue
		}
		model, _ := s.entryFile.Get(section.name, "MODEL")
		skin, _ := s.entryFile.Get(section.name, "SKIN")
		spectator, _ := s.entryFile.Get(section.name, "SPECTATOR_MODE")
		entries = append(entries, Entry{
			Model:     model,
			Skin:      skin,
			Spectator: parseBool(spectator),
		})
	}
	return entries
}

func (s *Server) ConfigDocument() *Document {
	return s.configFile
}

func (s *Server) EntryListDocument() *Document {
	return s.entryFile
}

func (s *Server) Validate() []Problem {
	config := s.Config()
	var problems []Problem
	if len(config.Cars) == 0 {
		problems = append(problems, "CARS must not be empty")
	}
	if config.Track == "" {
		problems = append(problems, "TRACK must not be empty")
	}
	for _, port := range []struct {
		name  string
		value int
	}{
		{name: "TCP_PORT", value: config.Ports.TCP},
		{name: "UDP_PORT", value: config.Ports.UDP},
		{name: "HTTP_PORT", value: config.Ports.HTTP},
	} {
		if port.value < 1 || port.value > 65535 {
			problems = append(problems, fmt.Sprintf("%s must be between 1 and 65535", port.name))
		}
	}
	carSet := make(map[string]struct{}, len(config.Cars))
	for _, car := range config.Cars {
		carSet[car] = struct{}{}
	}
	entries := s.Entries()
	reportedModels := make(map[string]struct{})
	for _, entry := range entries {
		if _, ok := carSet[entry.Model]; !ok {
			if _, reported := reportedModels[entry.Model]; !reported {
				problems = append(problems, fmt.Sprintf("entry_list.ini uses %s, which is not in CARS (%s)", entry.Model, strings.Join(config.Cars, ", ")))
				reportedModels[entry.Model] = struct{}{}
			}
		}
	}
	if total := config.MaxClients + s.aiSlots(); len(entries) > total {
		problems = append(problems, fmt.Sprintf("entry_list.ini has %d entries, exceeding MAX_CLIENTS (%d)", len(entries), total))
	}
	return problems
}

// Save writes server_cfg.ini, entry_list.ini and, when it exists or was set,
// extra_cfg.yml. Each existing file is first copied to name.bak. If any write
// fails, the files already written are put back from what they held, so the
// three are never left half applied.
func (s *Server) Save(dir string) error {
	if s == nil || s.configFile == nil || s.entryFile == nil {
		return errors.New("server configuration documents are not initialized")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	files := []saveFile{
		{name: "server_cfg.ini", data: s.configFile.Bytes()},
		{name: "entry_list.ini", data: s.entryFile.Bytes()},
	}
	if s.hasExtra {
		files = append(files, saveFile{name: extraFileName, data: s.extra})
	}
	for i := range files {
		if err := files[i].backUp(dir); err != nil {
			return err
		}
	}
	for i := range files {
		if err := writeFile(filepath.Join(dir, files[i].name), files[i].data, files[i].mode()); err != nil {
			rollback := rollBack(dir, files[:i+1])
			return fmt.Errorf("write %s: %w; %s", files[i].name, err, rollback)
		}
	}
	return nil
}

// saveFile is one file of a Save and what it held before.
type saveFile struct {
	name     string
	data     []byte
	existed  bool
	previous []byte
	perm     os.FileMode
}

func (f *saveFile) mode() os.FileMode {
	if f.existed {
		return f.perm
	}
	return 0o600
}

// writeFile is atomicWrite; tests replace it to inject a failing write.
var writeFile = atomicWrite

func (f *saveFile) backUp(dir string) error {
	path := filepath.Join(dir, f.name)
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stat %s: %w", f.name, err)
	}
	previous, err := fs.ReadFile(os.DirFS(dir), f.name)
	if err != nil {
		return fmt.Errorf("read previous %s: %w", f.name, err)
	}
	f.existed, f.previous, f.perm = true, previous, info.Mode().Perm()
	if err = atomicWrite(path+".bak", previous, f.perm); err != nil {
		return fmt.Errorf("back up %s: %w", f.name, err)
	}
	return nil
}

// WriteAtomic writes data to path through a temporary file renamed into
// place, so a reader never sees a partial file. It is the write Save uses.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	return atomicWrite(path, data, mode)
}

// rollBack puts back what files held before the failed Save and says how it went.
func rollBack(dir string, files []saveFile) string {
	failed := false
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		var err error
		if f.existed {
			err = atomicWrite(path, f.previous, f.perm)
		} else if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = rmErr
		}
		failed = failed || err != nil
	}
	if failed {
		return "the previous files could not all be put back: restore them from the .bak copies"
	}
	return "the previous files were put back"
}

func configFromDocument(doc *Document) (Config, error) {
	config := Config{Match: Match{
		Name:        sectionValue(doc, "SERVER", "NAME"),
		Track:       sectionValue(doc, "SERVER", "TRACK"),
		TrackLayout: sectionValue(doc, "SERVER", "CONFIG_TRACK"),
		Cars:        splitCars(sectionValue(doc, "SERVER", "CARS")),
	}}
	for _, field := range []struct {
		key string
		dst *int
	}{
		{"MAX_CLIENTS", &config.MaxClients}, {"TCP_PORT", &config.Ports.TCP},
		{"UDP_PORT", &config.Ports.UDP}, {"HTTP_PORT", &config.Ports.HTTP},
	} {
		value, err := readInt(doc, "SERVER", field.key)
		if err != nil {
			return Config{}, err
		}
		*field.dst = value
	}
	if err := readSessions(doc, &config.Match); err != nil {
		return Config{}, err
	}
	config.Mode = modeOf(config.Match)
	rules, err := readRules(doc)
	if err != nil {
		return Config{}, err
	}
	config.Rules = rules
	return config, nil
}

// readInt reads a whole number; a missing or empty key is 0.
func readInt(doc *Document, section, key string) (int, error) {
	raw, ok := doc.Get(section, key)
	if !ok || raw == "" {
		return 0, nil
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s.%s: %w", section, key, err)
	}
	return parsed, nil
}

func splitCars(cars string) []string {
	var out []string
	for car := range strings.SplitSeq(cars, ";") {
		if trimmed := strings.TrimSpace(car); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// readSessions reads practice, qualify and race into m.
func readSessions(doc *Document, m *Match) error {
	var err error
	if m.Practice, err = timedSession(doc, "PRACTICE"); err != nil {
		return err
	}
	if m.Qualify, err = timedSession(doc, "QUALIFY"); err != nil {
		return err
	}
	m.Race, err = raceSession(doc)
	return err
}

func raceSession(doc *Document) (*RaceSession, error) {
	if !doc.hasSection("RACE") {
		return nil, nil
	}
	race := &RaceSession{Name: sectionValue(doc, "RACE", "NAME"), Open: parseBool(sectionValue(doc, "RACE", "IS_OPEN"))}
	for _, field := range []struct {
		key string
		dst *int
	}{{"LAPS", &race.Laps}, {"TIME", &race.Minutes}, {"WAIT_TIME", &race.WaitSeconds}} {
		value, err := readInt(doc, "RACE", field.key)
		if err != nil {
			return nil, err
		}
		*field.dst = value
	}
	return race, nil
}

func timedSession(doc *Document, name string) (*TimedSession, error) {
	if !doc.hasSection(name) {
		return nil, nil
	}
	session := &TimedSession{
		Name: sectionValue(doc, name, "NAME"),
		Open: parseBool(sectionValue(doc, name, "IS_OPEN")),
	}
	minutes, err := readInt(doc, name, "TIME")
	if err != nil {
		return nil, err
	}
	session.Minutes = minutes
	return session, nil
}

func (d *Document) hasSection(name string) bool {
	for _, section := range d.sections() {
		if strings.EqualFold(section.name, name) {
			return true
		}
	}
	return false
}

func sectionValue(doc *Document, section, key string) string {
	value, _ := doc.Get(section, key)
	return value
}

func parseBool(value string) bool {
	return value == "1" || strings.EqualFold(value, "true") || strings.EqualFold(value, "yes")
}

func isCarSection(name string) bool {
	if !strings.HasPrefix(strings.ToUpper(name), "CAR_") {
		return false
	}
	_, err := strconv.Atoi(name[len("CAR_"):])
	return err == nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".servercfg-*")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tempPath)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	keep = true
	return nil
}

// Version identifies the config on disk: the hex SHA-256 of server_cfg.ini,
// entry_list.ini and, when it exists, extra_cfg.yml, each prefixed with its
// length so the boundaries between them are part of the hash. A missing
// extra_cfg.yml adds nothing, so hosts without one keep their version. It changes whenever either file's bytes do, whoever
// wrote them. A portal that read one version and applies against another is
// working from a stale view.
func Version(dir string) (string, error) {
	_, version, err := LoadVersioned(dir)
	return version, err
}

// LoadVersioned is Load, and also returns the Version of the very bytes it
// parsed, so a match and its version always describe the same files.
func LoadVersioned(dir string) (*Server, string, error) {
	return loadVersioned(dir, "")
}

// Version is the version these documents would have if written to disk now.
// Comparing it with the version loaded tells whether an edit changed anything.
func (s *Server) Version() string {
	parts := [][]byte{s.configFile.Bytes(), s.entryFile.Bytes()}
	if s.hasExtra {
		parts = append(parts, s.extra)
	}
	return contentVersion(parts...)
}

func contentVersion(parts ...[]byte) string {
	h := sha256.New()
	for _, data := range parts {
		_ = binary.Write(h, binary.BigEndian, uint64(len(data)))
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))
}
