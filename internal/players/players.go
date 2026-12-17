// Package players reads how many people are connected to the game server, and
// who, from AssettoServer's local HTTP endpoints: /INFO for the count and the
// session, /JSON| for the drivers in each car slot.
package players

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	// MaxBodyBytes bounds an /INFO response; a larger one is refused.
	MaxBodyBytes = 512 << 10
	// maxSlots rejects counts that cannot be real.
	maxSlots = 10000
	// maxEntries rejects an entry list longer than any server's car slots:
	// a session id is one byte.
	maxEntries = 256

	defaultInterval = 7 * time.Second
	defaultTimeout  = 3 * time.Second
)

// The sessions /INFO can name, as the agent protocol carries them.
const (
	Practice = "practice"
	Qualify  = "qualify"
	Race     = "race"
)

// sessionByID maps AssettoServer's fixed session type ids to their names.
// The ids come from AssettoServer 0.0.54 ACServerConfiguration.cs: Practice 0,
// Qualify 1, Race 2, fixed even when a session's section is missing.
var sessionByID = map[int]string{0: Practice, 1: Qualify, 2: Race}

// Count is how many players are connected and how many slots the server has,
// with the session it is running: Practice, Qualify, Race, or "" when /INFO
// does not say.
type Count struct {
	Online  int
	Max     int
	Session string
}

// InfoURL is the /INFO address of a server whose HTTP_PORT is port. The
// endpoint is local: hostd and the game server share a machine.
func InfoURL(port int) string {
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/INFO"
}

// EntryListURL is the /JSON| address of a server whose HTTP_PORT is port: the
// entry list Content Manager reads, one car per slot in session id order.
// The "|" is sent escaped; AssettoServer's router decodes it.
func EntryListURL(port int) string {
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/JSON%7C"
}

// Entry is one connected driver: the car slot (AssettoServer's session id,
// which kick and ban take), the driver name and the car model. Name and Car
// are the server's text as it sent it: untrusted, not yet cleaned or cut.
type Entry struct {
	Slot int
	Name string
	Car  string
}

// ParseEntryList reads a /JSON| body and returns the connected drivers. Each
// car's slot is its index in "Cars": AssettoServer 0.0.54 builds EntryCars
// with session id i at index i, and /JSON lists them in that order. A car
// that is not connected, or has no driver name, is not listed.
func ParseEntryList(r io.Reader) ([]Entry, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxBodyBytes {
		return nil, fmt.Errorf("players: /JSON response exceeds %d bytes", MaxBodyBytes)
	}
	var list struct {
		Cars *[]struct {
			Model       *string `json:"Model"`
			DriverName  *string `json:"DriverName"`
			IsConnected bool    `json:"IsConnected"`
		} `json:"Cars"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, errors.New("players: /JSON is not valid JSON")
	}
	if list.Cars == nil {
		return nil, errors.New("players: /JSON has no cars")
	}
	if len(*list.Cars) > maxEntries {
		return nil, errors.New("players: /JSON lists more cars than a server has slots")
	}
	out := []Entry{}
	for slot, car := range *list.Cars {
		if !car.IsConnected || car.DriverName == nil || *car.DriverName == "" {
			continue
		}
		e := Entry{Slot: slot, Name: *car.DriverName}
		if car.Model != nil {
			e.Car = *car.Model
		}
		out = append(out, e)
	}
	return out, nil
}

// FetchEntryList asks the server at url for its connected drivers.
func FetchEntryList(ctx context.Context, hc *http.Client, url string) ([]Entry, error) {
	resp, err := get(ctx, hc, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return ParseEntryList(resp.Body)
}

// get sends a GET to url and returns a 200 response; any other is an error.
func get(ctx context.Context, hc *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("players: %s answered %s", req.URL.Path, resp.Status)
	}
	return resp, nil
}

// NewClient returns an HTTP client for /INFO: no proxy, no redirects, and a
// hard timeout.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Parse reads an /INFO body. It needs "clients" and "maxclients" and refuses
// anything else, so a wrong answer is unknown rather than a wrong number. The
// "session" id is optional: a missing or unknown one leaves Session empty and
// keeps the count.
func Parse(r io.Reader) (Count, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxBodyBytes+1))
	if err != nil {
		return Count{}, err
	}
	if len(body) > MaxBodyBytes {
		return Count{}, fmt.Errorf("players: /INFO response exceeds %d bytes", MaxBodyBytes)
	}
	var info struct {
		Clients    *int            `json:"clients"`
		MaxClients *int            `json:"maxclients"`
		Session    json.RawMessage `json:"session"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return Count{}, errors.New("players: /INFO is not valid JSON")
	}
	if info.Clients == nil || info.MaxClients == nil {
		return Count{}, errors.New("players: /INFO has no clients or maxclients")
	}
	c := Count{Online: *info.Clients, Max: *info.MaxClients, Session: sessionName(info.Session)}
	if !c.plausible() {
		return Count{}, errors.New("players: /INFO counts are out of range")
	}
	return c, nil
}

// sessionName names a session type id, or "" when raw is not one.
func sessionName(raw json.RawMessage) string {
	var id *int // null leaves it nil: no session, not Practice
	if json.Unmarshal(raw, &id) != nil || id == nil {
		return ""
	}
	return sessionByID[*id]
}

func (c Count) plausible() bool {
	inRange := func(n int) bool { return n >= 0 && n <= maxSlots }
	// More players than slots cannot be true; the count is unknown, not clamped.
	return inRange(c.Online) && inRange(c.Max) && c.Online <= c.Max
}

// Fetch asks the server at url for its player count.
func Fetch(ctx context.Context, hc *http.Client, url string) (Count, error) {
	resp, err := get(ctx, hc, url)
	if err != nil {
		return Count{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	return Parse(resp.Body)
}

// Poller keeps the latest count, refreshed on an interval while the server is
// running. Any failure makes the count unknown.
type Poller struct {
	// URL returns the /INFO address, and false while the server is not Running
	// or its port is not known.
	URL func() (string, bool)
	// ListURL returns the /JSON| address, and false while it is not known.
	// Nil means the poller reads no driver list, only the count.
	ListURL func() (string, bool)
	// Session identifies the current run of the server: when it began, and
	// whether it is Running. A count belongs to the run it was read from, so
	// Latest is unknown at once when the server leaves Running, even if it is
	// started again before the next poll. Nil means counts are not tied to a run.
	Session  func() (began time.Time, running bool)
	Client   *http.Client  // default: NewClient(Timeout)
	Interval time.Duration // default 7s
	Timeout  time.Duration // default 3s

	mu      sync.Mutex
	latest  Count
	known   bool
	entries []Entry   // nil while unknown
	began   time.Time // the run latest and entries were read from
}

// Latest returns the last count, and false when it is unknown.
func (p *Poller) Latest() (Count, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.known {
		return Count{}, false
	}
	if p.Session != nil {
		if began, running := p.Session(); !running || !began.Equal(p.began) {
			return Count{}, false
		}
	}
	return p.latest, true
}

// Entries returns the connected drivers from the last poll, and false when
// they are unknown. Like Latest, they belong to the run they were read from.
func (p *Poller) Entries() ([]Entry, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries == nil {
		return nil, false
	}
	if p.Session != nil {
		if began, running := p.Session(); !running || !began.Equal(p.began) {
			return nil, false
		}
	}
	return slices.Clone(p.entries), true
}

func (p *Poller) set(c Count, known bool, entries []Entry, began time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.latest, p.known, p.entries, p.began = c, known, entries, began
}

// Run polls until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	interval, timeout := p.Interval, p.Timeout
	if interval <= 0 {
		interval = defaultInterval
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	hc := p.Client
	if hc == nil {
		hc = NewClient(timeout)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		p.poll(ctx, hc, timeout)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (p *Poller) poll(ctx context.Context, hc *http.Client, timeout time.Duration) {
	var began time.Time
	if p.Session != nil {
		var running bool
		if began, running = p.Session(); !running {
			p.set(Count{}, false, nil, began)
			return
		}
	}
	url, ok := p.URL()
	if !ok {
		p.set(Count{}, false, nil, began)
		return
	}
	countCtx, cancel := context.WithTimeout(ctx, timeout)
	c, err := Fetch(countCtx, hc, url)
	cancel()
	p.set(c, err == nil, p.fetchEntries(ctx, hc, timeout), began)
}

// fetchEntries reads the driver list, nil when there is no ListURL or the
// read fails.
func (p *Poller) fetchEntries(ctx context.Context, hc *http.Client, timeout time.Duration) []Entry {
	if p.ListURL == nil {
		return nil
	}
	url, ok := p.ListURL()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	entries, err := FetchEntryList(ctx, hc, url)
	if err != nil {
		return nil
	}
	return entries
}
