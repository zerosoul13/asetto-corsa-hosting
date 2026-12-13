package agents_test

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

// rawPeer is a hand-driven hostd: it upgrades the connection with the rig's
// credential and then writes whatever bytes a test wants.
type rawPeer struct {
	conn  net.Conn
	codec *agent.Codec
}

func (r *rig) peer(t *testing.T) *rawPeer {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(r.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	req := "GET " + agent.Path + " HTTP/1.1\r\nHost: appd\r\nConnection: Upgrade\r\nUpgrade: " + agent.Protocol +
		"\r\nAuthorization: Bearer " + r.cred + "\r\n\r\n"
	if _, werr := conn.Write([]byte(req)); werr != nil {
		t.Fatal(werr)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil) //nolint:bodyclose // a 101 has no body; the conn is the stream
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade = %v, %v", resp, err)
	}
	return &rawPeer{conn: conn, codec: agent.NewCodec(br, conn)}
}

func (p *rawPeer) send(t *testing.T, f agent.Frame) {
	t.Helper()
	if err := p.codec.Write(f); err != nil {
		t.Fatal(err)
	}
}

func (p *rawPeer) raw(t *testing.T, line string) {
	t.Helper()
	if _, err := p.conn.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
}

// alive proves the session still serves frames: a heartbeat gets its ack.
func (p *rawPeer) alive(t *testing.T) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeHeartbeat})
	_ = p.conn.SetReadDeadline(time.Now().Add(wait))
	f, err := p.codec.Read()
	if err != nil || f.Type != agent.TypeAck {
		t.Fatalf("heartbeat answer = %+v, %v; the session is dead", f, err)
	}
}

func inventoryOf(cars, tracks int) agent.Inventory {
	var inv agent.Inventory
	for i := range cars {
		inv.Cars = append(inv.Cars, agent.InventoryCar{ID: fmt.Sprintf("car%d", i), Name: fmt.Sprintf("Car %d", i), Origin: agent.OriginKunos})
	}
	for i := range tracks {
		inv.Tracks = append(inv.Tracks, agent.InventoryTrack{ID: fmt.Sprintf("t%d", i), Layouts: []string{"a", "b"}})
	}
	return inv
}

// chunked splits inv into valid in-order parts of one batch, n items each.
func chunked(inv agent.Inventory, n int) []agent.Frame {
	var frames []agent.Frame
	for i := 0; i < len(inv.Cars); i += n {
		frames = append(frames, agent.Frame{Type: agent.TypeInventory, Batch: "b", Cars: inv.Cars[i:min(i+n, len(inv.Cars))]})
	}
	for i := 0; i < len(inv.Tracks); i += n {
		frames = append(frames, agent.Frame{Type: agent.TypeInventory, Batch: "b", Tracks: inv.Tracks[i:min(i+n, len(inv.Tracks))]})
	}
	for i := range frames {
		frames[i].Part, frames[i].Parts = i, len(frames)
	}
	return frames
}

func (r *rig) hasInventory() func() bool {
	return func() bool { _, ok := r.svc.Inventory(r.id); return ok }
}

func TestInventoryFromTheRealClientIsAssembledAndSurvivesDisconnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	inv := inventoryOf(1000, 50)
	r.connect(t, func(c *agent.Client) { c.Inventory = func() (agent.Inventory, bool) { return inv, true } })
	eventually(t, "inventory", r.hasInventory())
	got, _ := r.svc.Inventory(r.id)
	if len(got.Cars) != 1000 || len(got.Tracks) != 50 || got.ReportedAt.IsZero() || got.Tracks[0].Layouts[1] != "b" {
		t.Fatalf("inventory = %d cars, %d tracks", len(got.Cars), len(got.Tracks))
	}
}

func TestInventoryBoundsDiscardTheBatch(t *testing.T) {
	cases := map[string][]agent.Frame{
		"too many cars":   chunked(inventoryOf(agent.MaxInventoryCars+1, 0), 500),
		"too many tracks": chunked(inventoryOf(0, agent.MaxInventoryTracks+1), 250),
		"too many layouts": {{Type: agent.TypeInventory, Batch: "b", Parts: 1,
			Tracks: []agent.InventoryTrack{{ID: "t", Layouts: make([]string, agent.MaxInventoryLayouts+1)}}}},
		"too many parts":    {{Type: agent.TypeInventory, Batch: "b", Parts: agent.MaxInventoryParts + 1}},
		"zero parts":        {{Type: agent.TypeInventory, Batch: "b", Parts: 0}},
		"no batch id":       {{Type: agent.TypeInventory, Parts: 1}},
		"long batch id":     {{Type: agent.TypeInventory, Batch: strings.Repeat("x", 65), Parts: 1}},
		"part out of order": {{Type: agent.TypeInventory, Batch: "b", Part: 1, Parts: 2}},
		"parts changed":     {{Type: agent.TypeInventory, Batch: "b", Parts: 3}, {Type: agent.TypeInventory, Batch: "b", Part: 1, Parts: 2}},
		"repeated part":     {{Type: agent.TypeInventory, Batch: "b", Parts: 3}, {Type: agent.TypeInventory, Batch: "b", Parts: 3}},
	}
	for name, frames := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, agents.Options{})
			p := r.peer(t)
			for _, f := range frames {
				p.send(t, f)
			}
			p.alive(t) // frames are handled in order, so the ack means they were all processed
			if _, ok := r.svc.Inventory(r.id); ok {
				t.Fatal("a rejected batch became the inventory")
			}
			// The same session accepts a good batch afterwards.
			p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "good", Parts: 1, Cars: inventoryOf(2, 0).Cars})
			eventually(t, "good batch", r.hasInventory())
		})
	}
}

func TestInventoryStringsAreClippedAndOriginsNormalized(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	long := strings.Repeat("é", 500)
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "b", Parts: 1,
		Cars:   []agent.InventoryCar{{ID: long, Name: long, Origin: "<script>"}, {ID: ""}},
		Tracks: []agent.InventoryTrack{{ID: "t", Layouts: []string{long}, Origin: agent.OriginDoNotShare}}})
	eventually(t, "inventory", r.hasInventory())
	inv, _ := r.svc.Inventory(r.id)
	if len(inv.Cars) != 1 {
		t.Fatalf("cars = %d; an item with no id must be dropped", len(inv.Cars))
	}
	for _, s := range []string{inv.Cars[0].ID, inv.Cars[0].Name, inv.Tracks[0].Layouts[0]} {
		if len(s) > agent.MaxInventoryStringBytes {
			t.Errorf("string of %d bytes not clipped", len(s))
		}
	}
	if inv.Cars[0].Origin != agent.OriginThirdParty || inv.Tracks[0].Origin != agent.OriginDoNotShare {
		t.Errorf("origins = %q, %q", inv.Cars[0].Origin, inv.Tracks[0].Origin)
	}
}

func TestIncompleteBatchIsNotPublishedAndNewBatchReplacesTheOldOne(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "old", Parts: 2, Cars: inventoryOf(3, 0).Cars})
	p.alive(t)
	if _, ok := r.svc.Inventory(r.id); ok {
		t.Fatal("an incomplete batch was published")
	}
	// A new batch starts: the old pending part is discarded, not merged.
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "new", Parts: 2, Cars: inventoryOf(1, 0).Cars})
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "new", Part: 1, Parts: 2, Tracks: inventoryOf(0, 2).Tracks})
	eventually(t, "new batch", r.hasInventory())
	inv, _ := r.svc.Inventory(r.id)
	if len(inv.Cars) != 1 || len(inv.Tracks) != 2 {
		t.Fatalf("inventory = %d cars, %d tracks; want 1 and 2 (no merge with the old batch)", len(inv.Cars), len(inv.Tracks))
	}
	// A later complete batch replaces it, and a late part of "old" does nothing.
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "old", Part: 1, Parts: 2})
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "third", Parts: 1, Cars: inventoryOf(5, 0).Cars})
	eventually(t, "replacement", func() bool { i, _ := r.svc.Inventory(r.id); return len(i.Cars) == 5 })
}

func TestDisconnectDiscardsPendingParts(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "b", Parts: 2, Cars: inventoryOf(3, 0).Cars})
	p.alive(t)
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })

	// The second part arrives on a new connection: it cannot complete the batch.
	q := r.peer(t)
	q.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "b", Part: 1, Parts: 2})
	q.alive(t)
	if _, ok := r.svc.Inventory(r.id); ok {
		t.Fatal("parts from before the disconnect completed a batch")
	}
}

func TestUnknownAndGarbledFramesDoNotKillTheSession(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.send(t, agent.Frame{Type: "from-the-future"})
	p.raw(t, "{not json")
	p.raw(t, `{"state":"no type"}`)
	p.raw(t, `{"type":"inventory","batch":"b","parts":1,"cars":"not a list"}`)
	p.alive(t)
	p.send(t, agent.Frame{Type: agent.TypeStatus, State: "Running"})
	eventually(t, "status", r.viewIs("Running"))
}

func TestOnlyJunkEventuallyClosesTheSession(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	// appd hangs up after the cut-off, so a later write may fail with a
	// reset; that is the behaviour under test, not an error.
	for range 40 {
		if _, err := p.conn.Write([]byte("{junk\n")); err != nil {
			break
		}
	}
	eventually(t, "close", func() bool { return !r.svc.Connected(r.id) })
}
