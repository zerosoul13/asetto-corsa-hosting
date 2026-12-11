package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/cmcontent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// downloads regenerates cm_content/content.json and keeps the latest result
// for the screen.
type downloads struct {
	cfgDir    string
	inventory func(context.Context) (content.Inventory, error)
	log       *slog.Logger

	gen  sync.Mutex // one generation at a time
	mu   sync.RWMutex
	view web.DownloadsView
}

func (d *downloads) refresh(ctx context.Context) {
	d.gen.Lock()
	defer d.gen.Unlock()
	var v web.DownloadsView
	inv, err := d.inventory(ctx)
	if err == nil {
		var report cmcontent.Report
		report, err = cmcontent.Generate(d.cfgDir, inv)
		v.Items, v.Warnings = report.Items, report.Warnings
	}
	switch {
	case errors.Is(err, cmcontent.ErrNoLinks):
		v.Off = "Add cfg/" + cmcontent.LinksFile + " to offer mod downloads in Content Manager."
	case err != nil:
		v.Err = err.Error()
		d.log.Warn("content.json not generated", "error", err)
	default:
		d.log.Info("content.json generated", "dir", d.cfgDir, "items", len(v.Items), "warnings", v.Warnings)
	}
	d.mu.Lock()
	d.view = v
	d.mu.Unlock()
}

func (d *downloads) Snapshot() web.DownloadsView {
	d.mu.RLock()
	defer d.mu.RUnlock()
	v := d.view
	v.Items = slices.Clone(v.Items)
	v.Warnings = slices.Clone(v.Warnings)
	return v
}

// downloadsAdapter regenerates content.json before every launch, because
// AssettoServer reads it only at startup. A failure is shown, not fatal: the
// server still starts, without offered downloads.
type downloadsAdapter struct {
	lifecycle.Adapter
	refresh func(context.Context)
}

func (a downloadsAdapter) Launch(ctx context.Context) (lifecycle.Handle, error) {
	a.refresh(ctx)
	return a.Adapter.Launch(ctx)
}

// scannedInventory waits for the startup content scan. Without -content-dir
// it is empty, so every linked item is refused as unverifiable.
func scannedInventory(state *contentHolder, done <-chan struct{}) func(context.Context) (content.Inventory, error) {
	return func(ctx context.Context) (content.Inventory, error) {
		if state == nil {
			return content.Inventory{}, nil
		}
		select {
		case <-done:
			return state.Snapshot().Inventory, nil
		case <-ctx.Done():
			return content.Inventory{}, ctx.Err()
		}
	}
}
