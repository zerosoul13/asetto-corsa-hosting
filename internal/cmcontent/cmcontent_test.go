package cmcontent

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

var update = flag.Bool("update", false, "rewrite testdata golden files")

var inventory = content.Inventory{
	Cars: []content.Car{
		{ID: "ks_mazda_miata", Origin: content.Kunos},
		{ID: "rss_formula_hybrid", Version: "1.4", Origin: content.ThirdParty},
		{ID: "tc_gt86", Origin: content.ThirdParty},
		{ID: "fm7_ripped_car", Origin: content.DoNotShare},
	},
	Tracks: []content.Track{
		{ID: "shuto_revival_project_beta", Version: "0.9.2", Origin: content.ThirdParty},
		{ID: "gt_dragontrail", Origin: content.DoNotShare},
		{ID: "magione", Origin: content.Kunos},
	},
}

func find(t *testing.T, items []Item, kind Kind, id string) Item {
	t.Helper()
	for _, it := range items {
		if it.Kind == kind && it.ID == id {
			return it
		}
	}
	t.Fatalf("no %s %q in %+v", kind, id, items)
	return Item{}
}

func TestPlanDecidesEachItem(t *testing.T) {
	cfg := config([]string{"ks_mazda_miata", "rss_formula_hybrid", "tc_gt86", "fm7_ripped_car", "not_installed", "plain_http"}, "csp/3749/../shuto_revival_project_beta", "")
	links := Links{
		Cars: map[string]string{
			"ks_mazda_miata":     "https://example.com/miata.zip",
			"rss_formula_hybrid": "https://www.racesimstudio.com/download/rss_formula_hybrid",
			"fm7_ripped_car":     "https://example.com/rip.zip",
			"not_installed":      "https://example.com/x.zip",
			"plain_http":         "http://example.com/car.zip",
			"unused_car":         "https://example.com/unused.zip",
		},
		Tracks: map[string]string{"shuto_revival_project_beta": "https://discord.gg/shutokorevivalproject"},
	}
	inv := inventory
	inv.Cars = append(inv.Cars, content.Car{ID: "plain_http", Origin: content.ThirdParty}, content.Car{ID: "not_linked_installed", Origin: content.ThirdParty})
	items := Plan(cfg, inv, links)

	tests := []struct {
		kind       Kind
		id         string
		status     Status
		reasonPart string
	}{
		{Car, "ks_mazda_miata", Refused, "Kunos"},
		{Car, "rss_formula_hybrid", Offered, ""},
		{Car, "tc_gt86", NoLink, ""},
		{Car, "fm7_ripped_car", Refused, "Do not share"},
		{Car, "not_installed", Refused, "content folder"},
		{Car, "plain_http", Refused, "https"},
		{Track, "shuto_revival_project_beta", Offered, ""},
	}
	for _, tt := range tests {
		got := find(t, items, tt.kind, tt.id)
		if got.Status != tt.status || !strings.Contains(got.Reason, tt.reasonPart) {
			t.Errorf("%s %s = %+v, want status %q with reason containing %q", tt.kind, tt.id, got, tt.status, tt.reasonPart)
		}
		if tt.status == Refused && got.Reason == "" {
			t.Errorf("%s %s refused without a reason", tt.kind, tt.id)
		}
	}
	if len(items) != len(cfg.Cars)+1 {
		t.Errorf("Plan returned %d items, want one per CARS entry plus the track: %+v", len(items), items)
	}
	if got := find(t, items, Track, "shuto_revival_project_beta").Host(); got != "discord.gg" {
		t.Errorf("Host() = %q, want discord.gg", got)
	}
}

func TestPlanRefusesDoNotShareTrack(t *testing.T) {
	items := Plan(config(nil, "gt_dragontrail", ""), inventory, Links{Tracks: map[string]string{"gt_dragontrail": "https://example.com/t.zip"}})
	if got := find(t, items, Track, "gt_dragontrail"); got.Status != Refused || !strings.Contains(got.Reason, "Do not share") {
		t.Fatalf("track = %+v, want refused as Do not share", got)
	}
	if bytes.Contains(Encode(items), []byte("example.com")) {
		t.Fatalf("content.json offers a refused track: %s", Encode(items))
	}
}

func TestPlanRejectsMalformedLinks(t *testing.T) {
	for _, link := range []string{"ftp://example.com/x", "https://", "https://user:pw@example.com/x", "example.com/x", "javascript:alert(1)"} {
		items := Plan(config([]string{"tc_gt86"}, "", ""), inventory, Links{Cars: map[string]string{"tc_gt86": link}})
		if got := items[0]; got.Status != Refused {
			t.Errorf("link %q = %+v, want refused", link, got)
		}
	}
}

func TestEncodeMatchesGolden(t *testing.T) {
	cfg := config([]string{"ks_mazda_miata", "tc_gt86", "rss_formula_hybrid"}, "shuto_revival_project_beta", "heiwajima_pa_n")
	links := Links{
		Cars: map[string]string{
			"tc_gt86":            "https://example.com/tc_gt86.7z",
			"rss_formula_hybrid": "https://www.racesimstudio.com/download/rss_formula_hybrid",
		},
		Tracks: map[string]string{"shuto_revival_project_beta": "https://example.com/srp.7z"},
	}
	got := Encode(Plan(cfg, inventory, links))
	golden := filepath.Join("testdata", "content.json")
	if *update {
		if err := os.WriteFile(golden, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Encode() =\n%s\nwant\n%s", got, want)
	}
}

func TestEncodeWithNothingOfferedIsEmptyObject(t *testing.T) {
	if got := string(Encode(Plan(config([]string{"tc_gt86"}, "magione", ""), inventory, Links{}))); got != "{}\n" {
		t.Fatalf("Encode() = %q, want {}", got)
	}
}

// writeServer lays out an AssettoServer cfg folder.
func writeServer(t *testing.T, extra, links string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"server_cfg.ini": "[SERVER]\nCARS=tc_gt86;ks_mazda_miata\nTRACK=magione\nMAX_CLIENTS=2\n",
		"entry_list.ini": "[CAR_0]\nMODEL=tc_gt86\n",
		"extra_cfg.yml":  extra,
	}
	if links != "" {
		files[LinksFile] = links
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestGenerateWritesContentJSON(t *testing.T) {
	dir := writeServer(t, "EnableServerDetails: true\n", `{"cars":{"tc_gt86":"https://example.com/tc_gt86.7z"}}`)
	report, err := Generate(dir, inventory)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("warnings = %q, want none", report.Warnings)
	}
	got, err := os.ReadFile(filepath.Join(dir, "cm_content", "content.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"cars\": {\n    \"tc_gt86\": {\n      \"url\": \"https://example.com/tc_gt86.7z\"\n    }\n  }\n}\n"
	if string(got) != want {
		t.Fatalf("content.json = %s, want %s", got, want)
	}
	if !bytes.Equal(got, Encode(report.Items)) {
		t.Fatal("content.json differs from the report's items")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "cm_content"))
	if len(entries) != 1 {
		t.Fatalf("cm_content holds %d entries, want only content.json (no temp files left)", len(entries))
	}
}

func TestGenerateReplacesAtomically(t *testing.T) {
	dir := writeServer(t, "EnableServerDetails: true\n", `{"cars":{"tc_gt86":"https://example.com/new.7z"}}`)
	target := filepath.Join(dir, "cm_content", "content.json")
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(`{"cars":{"tc_gt86":{"url":"https://example.com/old.7z"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := Generate(dir, inventory); err != nil {
		t.Fatal(err)
	}
	// A reader that opened the old file keeps reading the whole old file:
	// the new content arrived by rename, not by rewriting in place.
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(old); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "old.7z") {
		t.Fatalf("open handle reads %q, want the old file intact", buf.String())
	}
	got, _ := os.ReadFile(target)
	if !strings.Contains(string(got), "new.7z") {
		t.Fatalf("content.json = %s, want the new link", got)
	}
}

func TestGenerateWithoutLinksFileWritesNothing(t *testing.T) {
	dir := writeServer(t, "EnableServerDetails: true\n", "")
	_, err := Generate(dir, inventory)
	if !errors.Is(err, ErrNoLinks) {
		t.Fatalf("Generate() error = %v, want ErrNoLinks", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cm_content")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cm_content exists without a links file: %v", err)
	}
}

func TestGenerateRejectsBadLinksFile(t *testing.T) {
	dir := writeServer(t, "EnableServerDetails: true\n", `{"cars": [`)
	if _, err := Generate(dir, inventory); err == nil || errors.Is(err, ErrNoLinks) {
		t.Fatalf("Generate() error = %v, want a parse error", err)
	}
}

func TestServerDetailsWarning(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		warn  bool
	}{
		{"enabled", "Foo: 1\nEnableServerDetails: true\n", false},
		{"enabled with comment and CRLF", "EnableServerDetails: True # shown in CM\r\n", false},
		{"disabled", "EnableServerDetails: false\n", true},
		{"missing", "Foo: 1\n", true},
		{"nested key does not count", "Plugin:\n  EnableServerDetails: true\n", true},
		{"commented out", "# EnableServerDetails: true\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeServer(t, tt.extra, `{}`)
			report, err := Generate(dir, inventory)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(report.Warnings) > 0; got != tt.warn {
				t.Fatalf("warnings = %q, want warning %v", report.Warnings, tt.warn)
			}
		})
	}
}

// config sets fields by assignment so the test does not depend on where
// servercfg.Config declares them.
func config(cars []string, track, layout string) servercfg.Config {
	var c servercfg.Config
	c.Cars, c.Track, c.TrackLayout = cars, track, layout
	return c
}
