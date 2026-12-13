package agents

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// Inventory is the last complete car and track list a VM reported.
type Inventory struct {
	Cars       []agent.InventoryCar
	Tracks     []agent.InventoryTrack
	ReportedAt time.Time
}

// assembly collects the parts of one inventory batch. Parts must arrive in
// order; anything else discards the batch.
type assembly struct {
	batch  string
	parts  int
	next   int
	cars   []agent.InventoryCar
	tracks []agent.InventoryTrack
}

// maxPitboxes caps a reported pit box count at what a game server can hold.
const maxPitboxes = 1000

var errBadInventory = errors.New("bad inventory frame")

// add takes one part and reports whether the batch is now complete. Every
// value comes from the peer, so everything is checked and clipped here.
func (a *assembly) add(f agent.Frame) (bool, error) {
	if err := a.check(f); err != nil {
		return false, err
	}
	for _, c := range f.Cars {
		if c.ID != "" {
			a.cars = append(a.cars, cleanCar(c))
		}
	}
	for _, t := range f.Tracks {
		if t.ID != "" {
			a.tracks = append(a.tracks, cleanTrack(t))
		}
	}
	a.next++
	return a.next == a.parts, nil
}

// check refuses a part that is out of order or would break a bound, before any
// of it is kept.
func (a *assembly) check(f agent.Frame) error {
	if f.Parts != a.parts || f.Part != a.next {
		return fmt.Errorf("%w: part %d of %d, want part %d of %d", errBadInventory, f.Part, f.Parts, a.next, a.parts)
	}
	if len(a.cars)+len(f.Cars) > agent.MaxInventoryCars || len(a.tracks)+len(f.Tracks) > agent.MaxInventoryTracks {
		return fmt.Errorf("%w: too many items", errBadInventory)
	}
	for _, t := range f.Tracks {
		if len(t.Layouts) > agent.MaxInventoryLayouts || len(t.Configs) > agent.MaxInventoryLayouts {
			return fmt.Errorf("%w: too many layouts", errBadInventory)
		}
	}
	return nil
}

func cleanCar(c agent.InventoryCar) agent.InventoryCar {
	return agent.InventoryCar{
		ID: agent.ClipString(c.ID), Name: agent.ClipString(c.Name), Author: agent.ClipString(c.Author),
		Version: agent.ClipString(c.Version), Origin: normalizeOrigin(c.Origin),
	}
}

func cleanTrack(t agent.InventoryTrack) agent.InventoryTrack {
	out := agent.InventoryTrack{
		ID: agent.ClipString(t.ID), Name: agent.ClipString(t.Name), Author: agent.ClipString(t.Author),
		Version: agent.ClipString(t.Version), Origin: normalizeOrigin(t.Origin),
	}
	for _, l := range t.Layouts {
		out.Layouts = append(out.Layouts, agent.ClipString(l))
	}
	for _, l := range t.Configs {
		if strings.Contains(l.ID, "/") || strings.Contains(t.ID, "/") {
			continue // "/" joins a track and its layout in a form value; folder names never hold one
		}
		out.Configs = append(out.Configs, agent.InventoryLayout{
			ID: agent.ClipString(l.ID), Name: agent.ClipString(l.Name), Pitboxes: min(max(l.Pitboxes, 0), maxPitboxes),
		})
	}
	return out
}

func normalizeOrigin(o string) string {
	switch o {
	case agent.OriginKunos, agent.OriginDoNotShare:
		return o
	}
	return agent.OriginThirdParty
}

func validInventoryHeader(f agent.Frame) bool {
	return f.Batch != "" && len(f.Batch) <= agent.MaxInventoryBatchIDBytes && f.Parts >= 1 && f.Parts <= agent.MaxInventoryParts
}

// acceptInventory folds one inventory frame into the session's pending batch.
// A new batch id discards the old one; a bad frame discards its batch. Only a
// complete batch replaces what the service remembers.
func (s *session) acceptInventory(f agent.Frame) {
	if !validInventoryHeader(f) {
		s.inv = nil
		s.svc.opt.Log.Warn("agent sent an invalid inventory frame; dropping the batch", "agent", s.id)
		return
	}
	if s.inv == nil || s.inv.batch != f.Batch {
		s.inv = &assembly{batch: f.Batch, parts: f.Parts}
	}
	done, err := s.inv.add(f)
	if err != nil {
		s.inv = nil
		s.svc.opt.Log.Warn("agent inventory rejected; dropping the batch", "agent", s.id, "error", err)
		return
	}
	if done {
		s.svc.setInventory(s.id, Inventory{Cars: s.inv.cars, Tracks: s.inv.tracks, ReportedAt: s.svc.opt.Now()})
		s.inv = nil
	}
}

func (s *Service) setInventory(id string, inv Inventory) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inventories[id] = inv
}

// Inventory returns the last complete inventory the VM reported, and false if
// it never has. The slices are shared and must not be modified.
func (s *Service) Inventory(id string) (Inventory, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv, ok := s.inventories[id]
	return inv, ok
}
