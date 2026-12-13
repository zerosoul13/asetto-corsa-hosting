package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sampleJoin() Join {
	return Join{
		ServerName: "Friday night", Track: "monza", Cars: []string{"abarth500", "ks_mazda_miata"},
		TailnetIPv4: "100.64.0.7", TCPPort: 9600, UDPPort: 9600, HTTPPort: 8081,
		Password: samplePassword, PasswordSet: true,
		CMInvite: "https://acstuff.ru/s/q:race/online/join?ip=100.64.0.7&httpPort=8081",
		Reach: &JoinReach{State: "Reachable", CheckedAt: time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC),
			Checks: []JoinCheck{{Name: "TCP 100.64.0.7:9600", State: CheckPass, Detail: "connected"}}},
	}
}

func TestJoinFrameRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	want := sampleJoin()
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeJoin, Join: &want}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Type != TypeJoin || got.Join == nil {
		t.Fatalf("read = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(*got.Join, want) {
		t.Fatalf("round trip changed the join info:\n got %+v\nwant %+v", *got.Join, want)
	}
}

func TestJoinFrameDecodeIsStrict(t *testing.T) {
	for name, line := range map[string]string{
		"unknown field":       `{"type":"join","join":{"server_name":"x","extra":1}}`,
		"unknown reach field": `{"type":"join","join":{"reach":{"state":"Reachable","oops":true}}}`,
		"not an object":       `{"type":"join","join":"nope"}`,
		"wrong type":          `{"type":"join","join":{"tcp_port":"9600"}}`,
	} {
		_, err := NewCodec(strings.NewReader(line+"\n"), nil).Read()
		if !errors.Is(err, ErrBadFrame) {
			t.Errorf("%s: err = %v, want ErrBadFrame", name, err)
		}
	}
	f, err := NewCodec(strings.NewReader(`{"type":"join"}`+"\n"), nil).Read()
	if err != nil || f.Join != nil {
		t.Errorf("a join frame with no payload = %+v, %v; want it to decode with a nil Join", f, err)
	}
}

func TestJoinFormatKeepsThePasswordOut(t *testing.T) {
	j := sampleJoin()
	for _, out := range []string{fmt.Sprintf("%v", j), fmt.Sprintf("%+v", j), fmt.Sprintf("%#v", j), fmt.Sprint(&j)} {
		if strings.Contains(out, "`+samplePassword+`") {
			t.Errorf("formatted join leaks the password: %s", out)
		}
	}
}

func TestJoinBoundedFrameFitsTheLimit(t *testing.T) {
	long := strings.Repeat("é", 400)
	j := Join{ServerName: long, Track: long, Password: "p", Reach: &JoinReach{State: long}}
	for range MaxJoinCars * 2 {
		j.Cars = append(j.Cars, long)
	}
	for range MaxJoinChecks * 2 {
		j.Reach.Checks = append(j.Reach.Checks, JoinCheck{Name: long, State: CheckPass, Detail: long})
	}
	b := j.Bounded()
	if len(b.Cars) != MaxJoinCars || len(b.Reach.Checks) != MaxJoinChecks {
		t.Fatalf("cars %d, checks %d", len(b.Cars), len(b.Reach.Checks))
	}
	if err := NewCodec(nil, &bytes.Buffer{}).Write(Frame{Type: TypeJoin, Join: &b}); err != nil {
		t.Fatalf("a bounded join frame must fit MaxFrameBytes: %v", err)
	}
}

// joinServer accepts upgrades and reports each join frame, per connection. It
// closes the connection after the first join when drop is set.
func joinServer(t *testing.T, drop bool) (string, <-chan Join) {
	t.Helper()
	joins := make(chan Join, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		codec := NewCodec(buf.Reader, nil)
		for {
			f, err := codec.Read()
			if err != nil {
				return
			}
			if f.Type != TypeJoin || f.Join == nil {
				continue
			}
			joins <- *f.Join
			if drop {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, joins
}

func joinClient(url string, join func() (Join, bool)) *Client {
	return &Client{
		URL: url, Credential: "x", Controller: nopController{}, Join: join,
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
}

func nextJoin(t *testing.T, ch <-chan Join) Join {
	t.Helper()
	select {
	case j := <-ch:
		return j
	case <-time.After(5 * time.Second):
		t.Fatal("no join frame arrived")
		return Join{}
	}
}

func TestClientSendsNothingUntilJoinIsKnownThenOnceAndAgainOnReconnect(t *testing.T) {
	url, joins := joinServer(t, true)
	var calls atomic.Int32
	c := joinClient(url, func() (Join, bool) { return sampleJoin(), calls.Add(1) > 3 })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()

	first := nextJoin(t, joins)
	if calls.Load() <= 3 {
		t.Fatalf("a join was sent after %d calls, while the provider still said unknown", calls.Load())
	}
	if first.ServerName != "Friday night" || first.Password != samplePassword {
		t.Fatalf("join = %+v", first)
	}
	nextJoin(t, joins) // the server dropped the connection: the next one starts over
}

func TestClientSendsJoinAgainOnlyWhenItChanges(t *testing.T) {
	url, joins := joinServer(t, false)
	var mu sync.Mutex
	current, known := sampleJoin(), true
	c := joinClient(url, func() (Join, bool) { mu.Lock(); defer mu.Unlock(); return current, known })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	set := func(j Join, ok bool) { mu.Lock(); current, known = j, ok; mu.Unlock() }

	nextJoin(t, joins)
	time.Sleep(60 * time.Millisecond) // many polls with no change
	select {
	case j := <-joins:
		t.Fatalf("an unchanged join was sent again: %+v", j)
	default:
	}
	changed := sampleJoin()
	changed.Reach.State = "Unreachable"
	set(changed, true)
	if got := nextJoin(t, joins); got.Reach.State != "Unreachable" {
		t.Fatalf("changed join = %+v", got)
	}
	set(Join{}, false) // the server stopped
	time.Sleep(30 * time.Millisecond)
	set(changed, true) // and started again: appd dropped it, so it is sent afresh
	nextJoin(t, joins)
}

func TestClientWithoutJoinSendsNone(t *testing.T) {
	url, joins := joinServer(t, false)
	c := joinClient(url, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx)
	select {
	case j := <-joins:
		t.Fatalf("a client with no Join sent %+v", j)
	default:
	}
}

func TestClientReportsLinkUpAndDown(t *testing.T) {
	url, _ := joinServer(t, true)
	var mu sync.Mutex
	var events []bool
	c := joinClient(url, nil)
	c.OnLink = func(up bool) { mu.Lock(); events = append(events, up); mu.Unlock() }
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	if len(events) < 2 || !events[0] || events[1] {
		t.Fatalf("link events = %v, want up then down", events)
	}
}

func TestJoinNeverReachesStructuredLogs(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	j := sampleJoin()
	log.Info("join", "join", j, "ptr", &j, "frame", Frame{Type: TypeJoin, Join: &j}, "framePtr", &Frame{Type: TypeJoin, Join: &j})
	if strings.Contains(out.String(), samplePassword) {
		t.Fatalf("password in JSON log: %s", out.String())
	}
	if !strings.Contains(out.String(), `"password_set":true`) {
		t.Fatalf("log lost the harmless facts: %s", out.String())
	}
}

func TestJoinInviteMustBeTheAcstuffFormWithoutAPassword(t *testing.T) {
	const ok = "https://acstuff.ru/s/q:race/online/join?ip=100.64.0.7&httpPort=8081"
	for invite, keep := range map[string]bool{
		ok: true,
		"https://evil.example/s/q:race/online/join?ip=100.64.0.7": false,
		"https://acstuff.ru.evil.example/x?ip=100.64.0.7":         false,
		"http://acstuff.ru/x?ip=100.64.0.7":                       false,
		"https://user@acstuff.ru/x?ip=100.64.0.7":                 false,
		"https://acstuff.ru:8443/x?ip=100.64.0.7":                 false,
		ok + "&password=x":                                        false,
		ok + "&Password=x":                                        false,
		ok + "&passwd=x":                                          false,
	} {
		got := Join{CMInvite: invite}.Bounded().CMInvite
		if (got != "") != keep {
			t.Errorf("invite %q: kept = %q, want kept %t", invite, got, keep)
		}
	}
}

func TestJoinTailnetAddressMustBeInTheTailnetRange(t *testing.T) {
	for ip, keep := range map[string]bool{"100.64.0.7": true, "100.127.255.1": true, "192.168.1.5": false, "8.8.8.8": false, "100.128.0.1": false, "fd7a:115c:a1e0::1": false} {
		if got := (Join{TailnetIPv4: ip}).Bounded().TailnetIPv4; (got != "") != keep {
			t.Errorf("%s: kept = %q, want kept %t", ip, got, keep)
		}
	}
}

func TestJoinFitTrimsCarsUntilTheEncodedFrameFits(t *testing.T) {
	j := Join{ServerName: "x"}
	for range MaxJoinCars {
		j.Cars = append(j.Cars, strings.Repeat("<", MaxInventoryStringBytes)) // each "<" encodes as 6 bytes
	}
	j = j.Bounded()
	if err := NewCodec(nil, &bytes.Buffer{}).Write(Frame{Type: TypeJoin, Join: &j}); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("setup: the bounded frame must be too large, got %v", err)
	}
	fit := j.Fit()
	if len(fit.Cars) == 0 || len(fit.Cars) >= len(j.Cars) {
		t.Fatalf("cars after fit = %d of %d", len(fit.Cars), len(j.Cars))
	}
	if err := NewCodec(nil, &bytes.Buffer{}).Write(Frame{Type: TypeJoin, Join: &fit}); err != nil {
		t.Fatalf("fitted frame refused: %v", err)
	}
}

func TestClientSendsAnOversizedJoinTrimmedAndKeepsReporting(t *testing.T) {
	url, joins := joinServer(t, false)
	var mu sync.Mutex
	big := Join{ServerName: "big"}
	for range MaxJoinCars {
		big.Cars = append(big.Cars, strings.Repeat("<", MaxInventoryStringBytes))
	}
	cur := big
	c := joinClient(url, func() (Join, bool) { mu.Lock(); defer mu.Unlock(); return cur, true })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	if got := nextJoin(t, joins); got.ServerName != "big" || len(got.Cars) == 0 || len(got.Cars) >= MaxJoinCars {
		t.Fatalf("oversized join arrived with %d cars", len(got.Cars))
	}
	mu.Lock()
	cur = Join{ServerName: "small"}
	mu.Unlock()
	if got := nextJoin(t, joins); got.ServerName != "small" {
		t.Fatalf("join after the oversized one = %+v", got)
	}
}

// A stop and start between two polls leaves the provider saying "known" all
// along, while appd dropped the info: resending unchanged info heals it.
func TestClientResendsUnchangedJoinPeriodically(t *testing.T) {
	url, joins := joinServer(t, false)
	c := joinClient(url, func() (Join, bool) { return sampleJoin(), true })
	c.JoinResend = 30 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	nextJoin(t, joins)
	nextJoin(t, joins)
}

// samplePassword is a fake server password the tests expect never to leak.
// It is built at run time so secret scanners do not mistake it for a real one.
var samplePassword = strings.Repeat("pw", 6)
