package agent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Bounds on an inventory. hostd clips to them before sending and appd enforces
// them on receipt, so neither side trusts the other.
const (
	MaxInventoryCars         = 5000
	MaxInventoryTracks       = 2000
	MaxInventoryLayouts      = 50
	MaxInventoryStringBytes  = 128
	MaxInventoryParts        = 1024
	MaxInventoryBatchIDBytes = 64
	// inventoryPartBytes is the most item JSON one part carries, far under
	// MaxFrameBytes so envelope and escaping never push a frame over.
	inventoryPartBytes = 32 << 10
)

// Origins an inventory item may carry. appd shows anything else as ThirdParty.
const (
	OriginKunos      = "Kunos"
	OriginThirdParty = "Third-party"
	OriginDoNotShare = "Do not share"
)

// InventoryCar is one installed car.
type InventoryCar struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Author  string `json:"author,omitempty"`
	Version string `json:"version,omitempty"`
	Origin  string `json:"origin,omitempty"`
}

// InventoryLayout is one drivable layout of a track as server_cfg.ini names it:
// ID is the CONFIG_TRACK value, empty for a single-layout track. Pitboxes is 0
// when the track does not say.
type InventoryLayout struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
	Pitboxes int    `json:"pitboxes,omitempty"`
}

// InventoryTrack is one installed track; Layouts names each of its layouts and
// Configs says which layout id each name belongs to, so a portal can pick one.
type InventoryTrack struct {
	ID      string            `json:"id"`
	Name    string            `json:"name,omitempty"`
	Author  string            `json:"author,omitempty"`
	Version string            `json:"version,omitempty"`
	Layouts []string          `json:"layouts,omitempty"`
	Configs []InventoryLayout `json:"configs,omitempty"`
	Origin  string            `json:"origin,omitempty"`
}

// Inventory is the cars and tracks one hostd has installed.
type Inventory struct {
	Cars   []InventoryCar
	Tracks []InventoryTrack
}

// ClipString cuts s to MaxInventoryStringBytes on a rune boundary.
func ClipString(s string) string {
	if len(s) > MaxInventoryStringBytes {
		s = s[:MaxInventoryStringBytes]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return strings.ToValidUTF8(s, "")
}

func cleanLayout(l InventoryLayout) InventoryLayout {
	return InventoryLayout{ID: ClipString(l.ID), Name: ClipString(l.Name), Pitboxes: max(l.Pitboxes, 0)}
}

func clipCar(c InventoryCar) InventoryCar {
	return InventoryCar{ID: ClipString(c.ID), Name: ClipString(c.Name), Author: ClipString(c.Author), Version: ClipString(c.Version), Origin: ClipString(c.Origin)}
}

func clipTrack(t InventoryTrack) InventoryTrack {
	out := InventoryTrack{ID: ClipString(t.ID), Name: ClipString(t.Name), Author: ClipString(t.Author), Version: ClipString(t.Version), Origin: ClipString(t.Origin)}
	for _, l := range t.Layouts[:min(len(t.Layouts), MaxInventoryLayouts)] {
		out.Layouts = append(out.Layouts, ClipString(l))
	}
	for _, l := range t.Configs[:min(len(t.Configs), MaxInventoryLayouts)] {
		out.Configs = append(out.Configs, cleanLayout(l))
	}
	return out
}

// InventoryFrames splits inv into inventory frames that each fit well under
// MaxFrameBytes, all sharing one fresh batch id. Items beyond the bounds are
// dropped and strings clipped, so every frame it returns is accepted by
// Codec.Write. An empty inventory is one empty part: "scanned, found nothing".
func InventoryFrames(inv Inventory) []Frame {
	return inventoryFrames(newBatchID(), inv)
}

func inventoryFrames(batch string, inv Inventory) []Frame {
	var parts []Frame
	cur, size := Frame{Type: TypeInventory, Batch: batch}, 0
	flush := func() {
		parts = append(parts, cur)
		cur, size = Frame{Type: TypeInventory, Batch: batch}, 0
	}
	room := func(n int) {
		if size > 0 && size+n > inventoryPartBytes {
			flush()
		}
		size += n
	}
	for _, c := range inv.Cars[:min(len(inv.Cars), MaxInventoryCars)] {
		c = clipCar(c)
		b, _ := json.Marshal(c)
		room(len(b) + 1)
		cur.Cars = append(cur.Cars, c)
	}
	for _, t := range inv.Tracks[:min(len(inv.Tracks), MaxInventoryTracks)] {
		t = clipTrack(t)
		b, _ := json.Marshal(t)
		room(len(b) + 1)
		cur.Tracks = append(cur.Tracks, t)
	}
	flush()
	for i := range parts {
		parts[i].Part, parts[i].Parts = i, len(parts)
	}
	return parts
}

func newBatchID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
