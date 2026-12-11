package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
)

func TestContentHolderScanPublishesResult(t *testing.T) {
	holder := newContentHolder()
	started := make(chan struct{})
	release := make(chan struct{})
	done := holder.startScan(func() contentScanResult {
		close(started)
		<-release
		return contentScanResult{
			Inventory: content.Inventory{Cars: []content.Car{{ID: "test-car", Origin: content.Kunos}}},
			Errors:    []error{errors.New("bad ui file")},
		}
	}, slog.New(slog.DiscardHandler))

	<-started
	if got := holder.Snapshot(); !got.Scanning {
		t.Fatalf("holder while scanner is blocked = %+v, want Scanning", got)
	}
	close(release)
	<-done

	got := holder.Snapshot()
	if got.Scanning || got.Errors != 1 || got.ScannedAt.IsZero() || len(got.Inventory.Cars) != 1 || got.Inventory.Cars[0].ID != "test-car" {
		t.Fatalf("holder after scan = %+v, want completed inventory and one error", got)
	}
	if time.Since(got.ScannedAt) > time.Minute {
		t.Fatalf("scannedAt = %v, want a recent timestamp", got.ScannedAt)
	}
}

func TestScanContentDirMissingReportsError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing-content")
	result := scanContentDir(dir)
	if result.Err == "" || len(result.Errors) != 1 {
		t.Fatalf("scan result = %+v, want a reported error for missing content directory", result)
	}
}

func TestFirstSkin(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"cars/bmw/skins/b_red", "cars/bmw/skins/a_blue", "cars/bare"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for model, want := range map[string]string{"bmw": "a_blue", "bare": "", "missing": "", "../bmw": ""} {
		if got := firstSkin(dir, model); got != want {
			t.Errorf("firstSkin(%q) = %q, want %q", model, got, want)
		}
	}
	if got := firstSkin("", "bmw"); got != "" {
		t.Errorf("without a content dir: %q", got)
	}
}
