package portal_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func sampleInventory() agents.Inventory {
	return agents.Inventory{
		ReportedAt: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC),
		Cars: []agent.InventoryCar{
			{ID: "ks_zonda", Name: "Pagani Zonda R", Author: "Kunos", Origin: agent.OriginKunos},
			{ID: "bmw_m3", Name: "BMW M3 E30", Author: "Kunos", Origin: agent.OriginKunos},
			{ID: "mod_gt3", Name: "Zeta GT3 Mod", Author: "Modder", Origin: agent.OriginThirdParty},
		},
		Tracks: []agent.InventoryTrack{
			{ID: "monza", Name: "Monza", Author: "Kunos", Layouts: []string{"Junior", "GP"}, Origin: agent.OriginKunos},
			{ID: "mod_ring", Name: "Mod Ring", Author: "Someone", Origin: agent.OriginThirdParty},
		},
	}
}

func TestServerCardShowsContentCountsOrNotReported(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.addServer("srv-2", "vm-2", 1)
	e.channel.reportInventory("srv-1", sampleInventory())

	code, body := e.get("/portal/servers", nil)
	if code != http.StatusOK {
		t.Fatalf("/portal/servers = %d", code)
	}
	for _, want := range []string{"3 cars · 2 tracks", "/portal/servers/srv-1/content?tenant=1", "Content not reported"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "/portal/servers/srv-2/content") {
		t.Error("a server with no inventory links to a content page")
	}
}

func TestContentPageListsSortedItemsWithBadges(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.reportInventory("srv-1", sampleInventory())

	code, body := e.get("/portal/servers/srv-1/content?tenant=1", nil)
	if code != http.StatusOK {
		t.Fatalf("content page = %d", code)
	}
	for _, want := range []string{"3 cars · 2 tracks", "Monza", "Mod Ring", "Pagani Zonda R", ">Kunos<", ">Third-party<", "<td>2</td>"} {
		if !strings.Contains(body, want) {
			t.Errorf("content page lacks %q", want)
		}
	}
	bmw, pagani, zeta := strings.Index(body, "BMW M3 E30"), strings.Index(body, "Pagani Zonda R"), strings.Index(body, "Zeta GT3 Mod")
	if bmw < 0 || bmw >= pagani || pagani >= zeta {
		t.Errorf("cars are not sorted by name: %d %d %d", bmw, pagani, zeta)
	}
}

func TestContentPageFilter(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.reportInventory("srv-1", sampleInventory())

	code, body := e.get("/portal/servers/srv-1/content?tenant=1&q=ZONDA", nil)
	if code != http.StatusOK {
		t.Fatalf("filtered content page = %d", code)
	}
	if !strings.Contains(body, "Pagani Zonda R") || strings.Contains(body, "BMW M3 E30") || strings.Contains(body, "Monza") {
		t.Errorf("filter did not narrow the lists: %s", body)
	}
	_, body = e.get("/portal/servers/srv-1/content?tenant=1&q=modder", nil)
	if !strings.Contains(body, "Zeta GT3 Mod") || strings.Contains(body, "Pagani") {
		t.Error("filter should match the author")
	}
}

func TestContentPageWithoutInventorySaysNotReported(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	code, body := e.get("/portal/servers/srv-1/content?tenant=1", nil)
	if code != http.StatusOK || !strings.Contains(body, "Content not reported") {
		t.Fatalf("content page = %d, body lacks the not-reported text", code)
	}
}

func TestContentPageOfAnotherTenantsServerIs404(t *testing.T) {
	e := newServersEnv(t, false)
	foreign := e.otherTenant()
	e.addServer("srv-foreign", "vm-other", foreign)
	e.channel.reportInventory("srv-foreign", sampleInventory())

	if code, _ := e.get("/portal/servers/srv-foreign/content?tenant=1", nil); code != http.StatusNotFound {
		t.Errorf("another tenant's server under my tenant = %d, want 404", code)
	}
	if code, body := e.get("/portal/servers/srv-foreign/content?tenant="+strconv.FormatInt(foreign, 10), nil); code != http.StatusNotFound || strings.Contains(body, "Monza") {
		t.Errorf("another tenant, naming it outright = %d, want 404", code)
	}
	if code, _ := e.get("/portal/servers/missing/content?tenant=1", nil); code != http.StatusNotFound {
		t.Errorf("unknown server = %d, want 404", code)
	}
}

func TestContentPageEscapesAgentText(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.reportInventory("srv-1", agents.Inventory{
		Cars:   []agent.InventoryCar{{ID: "x", Name: "<script>alert(1)</script>", Author: `"><img src=x onerror=y>`}},
		Tracks: []agent.InventoryTrack{{ID: "t", Name: "<b>bold</b>"}},
	})
	_, body := e.get("/portal/servers/srv-1/content?tenant=1&q=%3Cscript%3E", nil)
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "<img src=x") || strings.Contains(body, "<b>bold") {
		t.Errorf("agent text reached the page unescaped: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("escaped name missing")
	}
}
