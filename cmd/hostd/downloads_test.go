package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/cmcontent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

func writeCfg(t *testing.T, links string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"server_cfg.ini": "[SERVER]\nCARS=tc_gt86\nTRACK=magione\n",
		"entry_list.ini": "[CAR_0]\nMODEL=tc_gt86\n",
		"extra_cfg.yml":  "EnableServerDetails: true\n",
	}
	if links != "" {
		files[cmcontent.LinksFile] = links
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func staticInventory(inv content.Inventory) func(context.Context) (content.Inventory, error) {
	return func(context.Context) (content.Inventory, error) { return inv, nil }
}

func TestLaunchGeneratesContentJSONFirst(t *testing.T) {
	dir := writeCfg(t, `{"cars":{"tc_gt86":"https://example.com/old.7z"}}`)
	d := &downloads{cfgDir: dir, log: slog.New(slog.DiscardHandler), inventory: staticInventory(content.Inventory{
		Cars: []content.Car{{ID: "tc_gt86", Origin: content.ThirdParty}},
	})}
	d.refresh(context.Background())
	// The operator edits the links file while the server is stopped.
	if err := os.WriteFile(filepath.Join(dir, cmcontent.LinksFile), []byte(`{"cars":{"tc_gt86":"https://example.com/new.7z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	base := lifecycletest.NewAdapter(t)
	adapter := downloadsAdapter{Adapter: base, refresh: d.refresh}
	result := make(chan error, 1)
	go func() {
		_, err := adapter.Launch(context.Background())
		result <- err
	}()
	pending := base.NextLaunch(t)
	got, err := os.ReadFile(filepath.Join(dir, "cm_content", "content.json"))
	if err != nil || !strings.Contains(string(got), "new.7z") {
		t.Fatalf("content.json when the server launched = %q, %v; want the new link", got, err)
	}
	if v := d.Snapshot(); len(v.Items) != 2 || v.Items[0].ID != "tc_gt86" || v.Items[0].Status != cmcontent.Offered {
		t.Fatalf("view = %+v, want tc_gt86 offered", v)
	}
	pending.Fail(errors.New("launch failed"))
	if err := <-result; err == nil {
		t.Fatal("Launch error = nil, want the delegated error")
	}
}

var _ lifecycle.Adapter = downloadsAdapter{}

func TestDownloadsOffWithoutLinksFile(t *testing.T) {
	dir := writeCfg(t, "")
	d := &downloads{cfgDir: dir, log: slog.New(slog.DiscardHandler), inventory: staticInventory(content.Inventory{})}
	d.refresh(context.Background())
	if v := d.Snapshot(); v.Off == "" || !strings.Contains(v.Off, cmcontent.LinksFile) {
		t.Fatalf("view = %+v, want Off naming %s", v, cmcontent.LinksFile)
	}
}

func TestDownloadsErrorDoesNotBlockLaunch(t *testing.T) {
	dir := writeCfg(t, `{"cars": [`)
	d := &downloads{cfgDir: dir, log: slog.New(slog.DiscardHandler), inventory: staticInventory(content.Inventory{})}
	base := lifecycletest.NewAdapter(t)
	adapter := downloadsAdapter{Adapter: base, refresh: d.refresh}
	go func() { _, _ = adapter.Launch(context.Background()) }()
	base.NextLaunch(t).Fail(errors.New("stop"))
	if v := d.Snapshot(); v.Err == "" {
		t.Fatalf("view = %+v, want the parse error shown", v)
	}
}
