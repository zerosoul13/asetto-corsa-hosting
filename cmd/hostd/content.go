package main

import (
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

type contentScanResult struct {
	Inventory content.Inventory
	Errors    []error
	Err       string
}

type contentHolder struct {
	mu   sync.RWMutex
	view web.ContentView
}

func newContentHolder() *contentHolder {
	return &contentHolder{}
}

func (h *contentHolder) Snapshot() web.ContentView {
	h.mu.RLock()
	defer h.mu.RUnlock()

	v := h.view
	v.Inventory.Cars = slices.Clone(v.Inventory.Cars)
	v.Inventory.Tracks = slices.Clone(v.Inventory.Tracks)
	for i := range v.Inventory.Tracks {
		v.Inventory.Tracks[i].Layouts = slices.Clone(v.Inventory.Tracks[i].Layouts)
	}
	return v
}

func (h *contentHolder) startScan(scan func() contentScanResult, log *slog.Logger) <-chan struct{} {
	h.mu.Lock()
	h.view = web.ContentView{Scanning: true}
	h.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		started := time.Now()
		result := scan()
		elapsed := time.Since(started)
		v := web.ContentView{
			Inventory: result.Inventory,
			Errors:    len(result.Errors),
			ScannedAt: time.Now(),
			Err:       result.Err,
		}
		h.mu.Lock()
		h.view = v
		h.mu.Unlock()

		kunos, thirdParty, doNotShare := originCounts(v.Inventory)
		log.Info("content scan complete",
			"cars", len(v.Inventory.Cars),
			"tracks", len(v.Inventory.Tracks),
			"kunos", kunos,
			"third_party", thirdParty,
			"do_not_share", doNotShare,
			"errors", v.Errors,
			"duration", elapsed,
			"err", v.Err,
		)
	}()
	return done
}

func originCounts(inv content.Inventory) (kunos, thirdParty, doNotShare int) {
	count := func(origin content.Origin) {
		switch origin {
		case content.Kunos:
			kunos++
		case content.ThirdParty:
			thirdParty++
		case content.DoNotShare:
			doNotShare++
		}
	}
	for _, car := range inv.Cars {
		count(car.Origin)
	}
	for _, track := range inv.Tracks {
		count(track.Origin)
	}
	return kunos, thirdParty, doNotShare
}

func scanContentDir(dir string) contentScanResult {
	info, err := os.Stat(dir) //nolint:gosec // G703: dir is the operator-provided -content-dir path.
	if err != nil {
		return contentScanResult{Errors: []error{err}, Err: fmt.Sprintf("content directory %q: %v", dir, err)}
	}
	if !info.IsDir() {
		err := fmt.Errorf("content path %q is not a directory", dir)
		return contentScanResult{Errors: []error{err}, Err: err.Error()}
	}
	inv, errs := content.Scan(os.DirFS(dir))
	return contentScanResult{Inventory: inv, Errors: errs}
}

// firstSkin names the skin a new entry_list slot gets for model: the first
// folder under content/cars/<model>/skins, or "" when there is none.
func firstSkin(contentDir, model string) string {
	if contentDir == "" {
		return ""
	}
	dir := path.Join("cars", model, "skins")
	if !fs.ValidPath(dir) {
		return ""
	}
	entries, _ := fs.ReadDir(os.DirFS(contentDir), dir) // a car without skins gets ""
	for _, e := range entries {
		if e.IsDir() {
			return e.Name()
		}
	}
	return ""
}
