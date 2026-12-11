package main

import (
	"errors"
	"log/slog"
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
