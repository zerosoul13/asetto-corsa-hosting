package portal

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// maxQueryRunes bounds the filter text echoed into the page and matched.
const maxQueryRunes = 100

const contentNotReported = "Content not reported"

// contentSummary is the card's one line about a server's installed content.
func (p *Portal) contentSummary(id string) (string, bool) {
	if p.servers == nil {
		return contentNotReported, false
	}
	inv, ok := p.servers.Inventory(id)
	if !ok {
		return contentNotReported, false
	}
	return fmt.Sprintf("%d cars · %d tracks", len(inv.Cars), len(inv.Tracks)), true
}

// contentRow is one car or track in the listing. Every field is agent-supplied
// text, so it reaches the page only through html/template.
type contentRow struct {
	ID      string
	Name    string
	Author  string
	Origin  string
	Layouts int
}

// contentView is the content page of one server.
type contentView struct {
	TenantID    int64
	ServerID    string
	ServerName  string
	Reported    bool
	ReportedAt  string
	Query       string
	Summary     string
	CarsTotal   int
	TracksTotal int
	Cars        []contentRow
	Tracks      []contentRow
}

// serverContent lists the cars and tracks a tenant's server reported. It
// follows the Servers page's scoping: a server outside the current tenant, or a
// tenant the caller is not in, is 404.
func (p *Portal) serverContent(w http.ResponseWriter, r *http.Request, c request) {
	a, ok := p.tenantServer(w, r, c)
	if !ok {
		return
	}
	q := clipRunes(strings.TrimSpace(r.URL.Query().Get("q")), maxQueryRunes)
	v := contentView{TenantID: c.tenant.ID, ServerID: a.ID, ServerName: a.Name, Query: q}
	if p.servers != nil {
		if inv, ok := p.servers.Inventory(a.ID); ok {
			v.fill(inv.Cars, inv.Tracks, inv.ReportedAt, q)
		}
	}
	view := newPageView(c, "servers", "Content: "+a.Name)
	view.Content = v
	p.render(w, http.StatusOK, "server-content", view)
}

func (v *contentView) fill(cars []agent.InventoryCar, tracks []agent.InventoryTrack, at time.Time, q string) {
	v.Reported = true
	if !at.IsZero() {
		v.ReportedAt = at.UTC().Format(time.RFC3339)
	}
	v.CarsTotal, v.TracksTotal = len(cars), len(tracks)
	v.Summary = fmt.Sprintf("%d cars · %d tracks", len(cars), len(tracks))
	for _, car := range cars {
		if matches(q, car.ID, car.Name, car.Author) {
			v.Cars = append(v.Cars, contentRow{ID: car.ID, Name: car.Name, Author: car.Author, Origin: originLabel(car.Origin)})
		}
	}
	for _, t := range tracks {
		if matches(q, t.ID, t.Name, t.Author) {
			v.Tracks = append(v.Tracks, contentRow{ID: t.ID, Name: t.Name, Author: t.Author, Origin: originLabel(t.Origin), Layouts: len(t.Layouts)})
		}
	}
	sortRows(v.Cars)
	sortRows(v.Tracks)
}

// originLabel is the badge text: Kunos, or Third-party for anything else
// (ripped content is flagged by hostd, shown here as its own label).
func originLabel(o string) string {
	switch o {
	case agent.OriginKunos, agent.OriginDoNotShare:
		return o
	}
	return agent.OriginThirdParty
}

func matches(q string, fields ...string) bool {
	if q == "" {
		return true
	}
	q = strings.ToLower(q)
	return slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}

func sortRows(rows []contentRow) {
	slices.SortStableFunc(rows, func(a, b contentRow) int {
		return cmp.Or(
			cmp.Compare(strings.ToLower(cmp.Or(a.Name, a.ID)), strings.ToLower(cmp.Or(b.Name, b.ID))),
			cmp.Compare(a.ID, b.ID),
		)
	})
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
