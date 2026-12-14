package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
)

func TestAITracksFollowTheInventory(t *testing.T) {
	got := aiTracks(content.Inventory{Tracks: []content.Track{
		{ID: "magione", Layouts: []content.Layout{{ID: ""}}},
		{ID: "ks_silverstone", Layouts: []content.Layout{{ID: "gp"}, {ID: "national"}}},
	}})
	want := []aidetect.Track{{ID: "magione", Layouts: []string{""}}, {ID: "ks_silverstone", Layouts: []string{"gp", "national"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tracks = %+v", got)
	}
}

func TestConfigSourceCarriesTheAICapability(t *testing.T) {
	dir, path := configDirWith(t, "", "")
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir})
	// A server folder with no executable: AI is unavailable and says why.
	server := t.TempDir()
	det := aidetect.New(aidetect.Options{Exe: filepath.Join(server, "AssettoServer.exe"), ServerDir: server})
	cfg, ok := withAI(newConfigSource(path, applier), det)()
	if !ok || cfg.AI == nil || cfg.AI.Available || cfg.AI.Reason == "" {
		t.Fatalf("config = %+v, %t", cfg, ok)
	}
	if cfg.Validate() != nil {
		t.Fatal("the config with AI breaks a bound")
	}
	if withAI(nil, det) != nil {
		t.Fatal("no config source must stay no config source")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := withAI(newConfigSource(path, applier), det)(); ok {
		t.Fatal("an unreadable config was reported")
	}
}
