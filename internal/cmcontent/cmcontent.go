// Package cmcontent writes the cm_content/content.json that AssettoServer
// passes to Content Manager, so a player missing a mod car or track is offered
// a download when joining.
//
// AssettoServer v0.0.54 reads <cfg>/cm_content/content.json once at startup,
// only with EnableServerDetails: true in extra_cfg.yml, and serves it as
// "content" in /api/details:
// https://github.com/compujuckel/AssettoServer/blob/v0.0.54/AssettoServer/Server/Configuration/ACServerConfiguration.cs#L148-L155
// https://github.com/compujuckel/AssettoServer/blob/v0.0.54/AssettoServer.Shared/Network/Http/Responses/CMContentConfiguration.cs
//
// The legal rule: only links the operator wrote, only for third-party
// content found in the game's content folder. Kunos content is never offered
// (players own it through Steam) and neither is content marked Do not share.
// hostd never hosts files.
package cmcontent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// LinksFile is the operator-owned file, next to server_cfg.ini, that maps
// car and track ids to download links:
//
//	{"cars": {"<car id>": "https://..."}, "tracks": {"<track id>": "https://..."}}
const LinksFile = "hostd-downloads.json"

// ErrNoLinks means the links file does not exist, so nothing is generated.
var ErrNoLinks = errors.New(LinksFile + " not found")

// Links is the parsed LinksFile. Ids not in the current CARS or TRACK are
// ignored, so one file can cover several configurations.
type Links struct {
	Cars   map[string]string `json:"cars"`
	Tracks map[string]string `json:"tracks"`
}

type Kind string

const (
	Car   Kind = "car"
	Track Kind = "track"
)

type Status string

const (
	Offered Status = "offered"
	NoLink  Status = "no link"
	Refused Status = "refused"
)

// Item is the decision for one car in CARS or for TRACK.
type Item struct {
	Kind    Kind
	ID      string
	Status  Status
	URL     string // set when Offered
	Version string // the installed version, sent so CM can offer updates
	Reason  string // set when Refused
}

// Host is the link's host name, the part of the link shown on the screen.
func (i Item) Host() string {
	u, err := url.Parse(i.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Report is the outcome of one Generate.
type Report struct {
	Items    []Item
	Warnings []string
}

// Plan decides every car in cfg.Cars and the track in cfg.Track, in that
// order.
func Plan(cfg servercfg.Config, inv content.Inventory, links Links) []Item {
	var items []Item
	for _, id := range cfg.Cars {
		car, found := findCar(inv, id)
		items = append(items, decide(Car, id, links.Cars[id], car.Origin, car.Version, found))
	}
	if cfg.Track != "" {
		// CSP names extended tracks "csp/<version>/../<id>".
		id := cfg.Track[strings.LastIndex(cfg.Track, "/")+1:]
		track, found := findTrack(inv, id)
		items = append(items, decide(Track, id, links.Tracks[id], track.Origin, track.Version, found))
	}
	return items
}

func decide(kind Kind, id, link string, origin content.Origin, version string, found bool) Item {
	item := Item{Kind: kind, ID: id, Status: Refused}
	switch {
	case link == "":
		item.Status = NoLink
	case !found:
		item.Reason = "not found in the content folder, so its origin cannot be checked"
	case origin == content.Kunos:
		item.Reason = "Kunos content: players get it from Steam, it is never offered"
	case origin == content.DoNotShare:
		item.Reason = "Do not share: ripped from another game, it is never offered"
	case !validLink(link):
		item.Reason = "link must be an https:// address"
	default:
		item.Status, item.URL, item.Version = Offered, link, version
	}
	return item
}

func validLink(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func findCar(inv content.Inventory, id string) (content.Car, bool) {
	for _, c := range inv.Cars {
		if strings.EqualFold(c.ID, id) {
			return c, true
		}
	}
	return content.Car{}, false
}

func findTrack(inv content.Inventory, id string) (content.Track, bool) {
	for _, t := range inv.Tracks {
		if strings.EqualFold(t.ID, id) {
			return t, true
		}
	}
	return content.Track{}, false
}

// entry is one content.json entry. Content Manager reads "url" and
// "version"; with no "url" it would fall back to a download from the server
// itself, which AssettoServer v0.0.54 does not serve.
type entry struct {
	URL     string `json:"url"`
	Version string `json:"version,omitempty"`
}

type file struct {
	Cars  map[string]entry `json:"cars,omitempty"`
	Track *entry           `json:"track,omitempty"`
}

// Encode returns content.json holding the Offered items.
func Encode(items []Item) []byte {
	var f file
	for _, it := range items {
		if it.Status != Offered {
			continue
		}
		e := entry{URL: it.URL, Version: it.Version}
		switch it.Kind {
		case Car:
			if f.Cars == nil {
				f.Cars = map[string]entry{}
			}
			f.Cars[it.ID] = e
		case Track:
			f.Track = &e
		}
	}
	data, _ := json.MarshalIndent(f, "", "  ") // cannot fail: strings and maps of strings
	return append(data, '\n')
}

// Generate reads server_cfg.ini and LinksFile from cfgDir, the folder
// AssettoServer reads its configuration from, and writes
// cfgDir/cm_content/content.json. Without LinksFile it writes nothing and
// returns ErrNoLinks.
func Generate(cfgDir string, inv content.Inventory) (Report, error) {
	data, err := os.ReadFile(filepath.Join(cfgDir, LinksFile)) //nolint:gosec // G304: cfgDir is the operator's -server-cfg folder.
	if errors.Is(err, os.ErrNotExist) {
		return Report{}, ErrNoLinks
	}
	if err != nil {
		return Report{}, err
	}
	var links Links
	if err = json.Unmarshal(data, &links); err != nil {
		return Report{}, fmt.Errorf("%s: %w", LinksFile, err)
	}
	server, err := servercfg.Load(cfgDir)
	if err != nil {
		return Report{}, err
	}
	report := Report{Items: Plan(server.Config(), inv, links)}
	if !serverDetailsEnabled(filepath.Join(cfgDir, "extra_cfg.yml")) {
		report.Warnings = append(report.Warnings, "extra_cfg.yml does not set EnableServerDetails: true, so AssettoServer ignores content.json and Content Manager offers no downloads")
	}
	if err := writeAtomic(filepath.Join(cfgDir, "cm_content", "content.json"), Encode(report.Items)); err != nil {
		return report, fmt.Errorf("write content.json: %w", err)
	}
	return report, nil
}

// serverDetailsEnabled looks for a top-level "EnableServerDetails: true"
// line. A line scan, not a YAML parser: the key is top-level in extra_cfg.yml.
func serverDetailsEnabled(path string) bool {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is under the operator's -server-cfg folder.
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), ":")
		if !ok || key != "EnableServerDetails" {
			continue
		}
		value, _, _ = strings.Cut(value, "#")
		return strings.EqualFold(strings.TrimSpace(value), "true")
	}
	return false
}

// writeAtomic replaces path by rename, so AssettoServer never reads a
// half-written file.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".content-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly once renamed
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
