package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func sampleConfig() Config {
	return Config{
		Match: servercfg.Match{
			Name: "VanCity", Track: "magione", TrackLayout: "", Cars: []string{"bmw_m3_e30", "abarth500"}, MaxClients: 18,
			Practice: &servercfg.TimedSession{Name: "Practice", Minutes: 10, Open: true},
			Race:     &servercfg.RaceSession{Name: "Race", Laps: 5, WaitSeconds: 60},
		},
		Version: strings.Repeat("ab", 32), PasswordSet: true, AdminPasswordSet: false,
		Last: &ConfigOutcome{Phase: "Restarted", At: time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC)},
	}
}

func TestConfigFrameRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	want := sampleConfig()
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &want}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Type != TypeConfig || got.Config == nil {
		t.Fatalf("read = %+v, %v", got, err)
	}
	if got.Config.Version != want.Version || !got.Config.PasswordSet || got.Config.AdminPasswordSet ||
		got.Config.Match.Name != "VanCity" || got.Config.Match.Race.Laps != 5 || got.Config.Last.Phase != "Restarted" ||
		!got.Config.Last.At.Equal(want.Last.At) {
		t.Fatalf("round trip changed the config: %+v", *got.Config)
	}
}

func TestConfigFrameDecodeIsStrictAndBounded(t *testing.T) {
	cars := `"` + strings.Repeat(`x","`, MaxApplyCars) + `x"`
	for name, line := range map[string]string{
		"not an object":     `{"type":"config","config":"nope"}`,
		"wrong type":        `{"type":"config","config":{"password_set":"yes"}}`,
		"too many cars":     `{"type":"config","config":{"version":"v","match":{"cars":[` + cars + `]}}}`,
		"long string":       `{"type":"config","config":{"version":"v","match":{"name":"` + strings.Repeat("n", MaxMatchStringBytes+1) + `"}}}`,
		"long version":      `{"type":"config","config":{"version":"` + strings.Repeat("v", MaxVersionBytes+1) + `"}}`,
		"long base version": `{"type":"command","action":"apply","base_version":"` + strings.Repeat("v", MaxVersionBytes+1) + `"}`,
	} {
		_, err := NewCodec(strings.NewReader(line+"\n"), nil).Read()
		if !errors.Is(err, ErrBadFrame) {
			t.Errorf("%s: err = %v, want ErrBadFrame", name, err)
		}
	}
	f, err := NewCodec(strings.NewReader(`{"type":"config"}`+"\n"), nil).Read()
	if err != nil || f.Config != nil {
		t.Errorf("a config frame with no payload = %+v, %v; want it to decode with a nil Config", f, err)
	}
}

// A newer hostd may add fields to its config report; the frame still decodes,
// the unknown fields are dropped (a password field among them), and the bounds
// still hold.
func TestConfigFrameToleratesUnknownFields(t *testing.T) {
	secret := strings.Repeat("s", 8)
	line := `{"type":"config","config":{"version":"v","future":{"a":1},"password":"` + secret + `","match":{"name":"n","oops":1},"last":{"phase":"Saved","extra":true}}}`
	f, err := NewCodec(strings.NewReader(line+"\n"), nil).Read()
	if err != nil || f.Config == nil || f.Config.Version != "v" || f.Config.Match.Name != "n" || f.Config.Last.Phase != "Saved" {
		t.Fatalf("read = %+v, %v", f, err)
	}
	if out := fmt.Sprintf("%+v", *f.Config); strings.Contains(out, secret) {
		t.Fatal("an unknown password field was kept")
	}
	// An apply match stays strict.
	_, err = NewCodec(strings.NewReader(`{"type":"command","action":"apply","match":{"name":"n","oops":1}}`+"\n"), nil).Read()
	if !errors.Is(err, ErrBadFrame) {
		t.Fatalf("an apply match with an unknown field: err = %v, want ErrBadFrame", err)
	}
}

func TestAllowRestartIsAbsentUnlessSet(t *testing.T) {
	m := sampleConfig().Match
	no, yes := false, true
	for name, tc := range map[string]struct {
		in   *bool
		want string
	}{"absent": {nil, ""}, "false": {&no, "false"}, "true": {&yes, "true"}} {
		var wire bytes.Buffer
		if err := NewCodec(nil, &wire).Write(Frame{Type: TypeCommand, ID: "1", Action: ActionApply, Match: &m, AllowRestart: tc.in}); err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(wire.String(), "allow_restart"); has != (tc.want != "") {
			t.Errorf("%s: wire has allow_restart = %t: %s", name, has, wire.String())
		}
		got, err := NewCodec(&wire, nil).Read()
		if err != nil || (tc.in == nil) != (got.AllowRestart == nil) || (tc.in != nil && *got.AllowRestart != *tc.in) {
			t.Errorf("%s: round trip = %+v, %v", name, got.AllowRestart, err)
		}
	}
}

func TestApplyCommandCarriesTheBaseVersion(t *testing.T) {
	var wire bytes.Buffer
	m := sampleConfig().Match
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeCommand, ID: "1", Action: ActionApply, Match: &m, BaseVersion: "abc"}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.BaseVersion != "abc" || got.Match == nil {
		t.Fatalf("read = %+v, %v", got, err)
	}
}

func TestConfigBoundedClipsTheOutcomeText(t *testing.T) {
	c := sampleConfig()
	c.Last = &ConfigOutcome{Phase: strings.Repeat("p", 500), Detail: strings.Repeat("é", 600)}
	b := c.Bounded()
	if len(b.Last.Phase) > MaxInventoryStringBytes || len(b.Last.Detail) > MaxConfigDetailBytes {
		t.Fatalf("not clipped: %d, %d", len(b.Last.Phase), len(b.Last.Detail))
	}
	if len(c.Last.Detail) != 1200 {
		t.Fatal("Bounded changed the original")
	}
}

// configServer accepts upgrades and reports each config frame; for each apply
// command it was told to send, it sends the command once the client is up.
func configServer(t *testing.T, commands []Frame) (string, <-chan Frame, <-chan Frame) {
	t.Helper()
	configs, results := make(chan Frame, 32), make(chan Frame, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		codec := NewCodec(buf.Reader, conn)
		for _, c := range commands {
			_ = codec.Write(c)
		}
		for {
			f, err := codec.Read()
			if err != nil {
				return
			}
			switch f.Type {
			case TypeConfig:
				configs <- f
			case TypeResult:
				results <- f
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, configs, results
}

func configClient(url string, source func() (Config, bool)) *Client {
	return &Client{
		URL: url, Credential: "x", Controller: nopController{}, Config: source,
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
}

func nextConfig(t *testing.T, ch <-chan Frame) Config {
	t.Helper()
	select {
	case f := <-ch:
		return *f.Config
	case <-time.After(5 * time.Second):
		t.Fatal("no config frame arrived")
		return Config{}
	}
}

func TestClientSendsConfigOnConnectAndAgainOnlyWhenItChanges(t *testing.T) {
	url, configs, _ := configServer(t, nil)
	var mu sync.Mutex
	current := sampleConfig()
	set := func(c Config) { mu.Lock(); current = c; mu.Unlock() }
	c := configClient(url, func() (Config, bool) { mu.Lock(); defer mu.Unlock(); return current, true })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()

	if got := nextConfig(t, configs); got.Version != sampleConfig().Version {
		t.Fatalf("first config = %+v", got)
	}
	time.Sleep(60 * time.Millisecond) // many polls with no change
	select {
	case <-configs:
		t.Fatal("an unchanged config was sent again")
	default:
	}
	changed := sampleConfig()
	changed.Version = strings.Repeat("cd", 32)
	set(changed)
	if got := nextConfig(t, configs); got.Version != changed.Version {
		t.Fatalf("a change on the host was not reported: %+v", got)
	}
}

func TestClientWithoutConfigSourceSendsNone(t *testing.T) {
	url, configs, _ := configServer(t, nil)
	c := configClient(url, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx)
	select {
	case <-configs:
		t.Fatal("a client with no Config sent one")
	default:
	}
}

// versionedApplier records what the client asked of it.
type versionedApplier struct {
	mu        sync.Mutex
	err       error
	problems  []string
	plain     int
	bases     []string
	noRestart []bool
}

func (a *versionedApplier) Apply(context.Context, servercfg.Match) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plain++
	return a.problems, a.err
}

func (a *versionedApplier) ApplyWith(_ context.Context, _ servercfg.Match, opts configapply.ApplyOptions) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bases = append(a.bases, opts.BaseVersion)
	a.noRestart = append(a.noRestart, opts.NoRestart)
	return a.problems, a.err
}

type plainApplier struct{ calls int }

func (a *plainApplier) Apply(context.Context, servercfg.Match) ([]string, error) {
	a.calls++
	return nil, nil
}

func runApply(t *testing.T, applier ConfigApplier, base string) Frame {
	t.Helper()
	return runApplyAllow(t, applier, base, nil)
}

func runApplyAllow(t *testing.T, applier ConfigApplier, base string, allow *bool) Frame {
	t.Helper()
	m := sampleConfig().Match
	url, _, results := configServer(t, []Frame{{Type: TypeCommand, ID: "1", Action: ActionApply, Match: &m, BaseVersion: base, AllowRestart: allow}})
	c := configClient(url, nil)
	c.Applier = applier
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	select {
	case f := <-results:
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("no result arrived")
		return Frame{}
	}
}

func TestApplyWithBaseVersionGoesThroughTheVersionCheck(t *testing.T) {
	a := &versionedApplier{}
	if res := runApply(t, a, "v1"); !res.OK || res.Outcome != "Applied" {
		t.Fatalf("result = %+v", res)
	}
	if len(a.bases) != 1 || a.bases[0] != "v1" || a.plain != 0 {
		t.Fatalf("bases %v, plain calls %d", a.bases, a.plain)
	}
}

func TestApplyWithoutBaseVersionStillWorks(t *testing.T) {
	a := &versionedApplier{}
	if res := runApply(t, a, ""); !res.OK {
		t.Fatalf("result = %+v", res)
	}
	if a.plain != 1 || len(a.bases) != 0 {
		t.Fatalf("plain %d, bases %v; an apply with no base must not be checked", a.plain, a.bases)
	}
	p := &plainApplier{}
	if res := runApply(t, p, ""); !res.OK || p.calls != 1 {
		t.Fatalf("a plain applier: result %+v, calls %d", res, p.calls)
	}
}

func TestStaleBaseVersionIsRefusedWithAClearProblem(t *testing.T) {
	a := &versionedApplier{err: configapply.ErrStale}
	res := runApply(t, a, "old")
	if res.OK || res.Outcome != "Rejected" || len(res.Problems) != 1 || res.Problems[0] != StaleProblem || res.Error != "" {
		t.Fatalf("result = %+v", res)
	}
	if !strings.HasPrefix(StaleProblem, "stale:") {
		t.Fatalf("StaleProblem = %q", StaleProblem)
	}
}

func TestApplierThatCannotCheckRefusesABaseVersion(t *testing.T) {
	p := &plainApplier{}
	res := runApply(t, p, "v1")
	if res.OK || p.calls != 0 || res.Error == "" {
		t.Fatalf("result = %+v, calls %d; applying unchecked defeats the base version", res, p.calls)
	}
}

func TestApplyForbiddenToRestartIsRefusedWithAClearProblem(t *testing.T) {
	no := false
	a := &versionedApplier{err: configapply.ErrWouldRestart}
	res := runApplyAllow(t, a, "", &no)
	if res.OK || res.Outcome != "Rejected" || len(res.Problems) != 1 || res.Problems[0] != RestartRefusedProblem {
		t.Fatalf("result = %+v", res)
	}
	if len(a.noRestart) != 1 || !a.noRestart[0] || a.plain != 0 {
		t.Fatalf("noRestart %v, plain %d; allow_restart=false must reach the applier", a.noRestart, a.plain)
	}
}

func TestApplyWithRestartAllowedOrAbsentKeepsTheOldBehaviour(t *testing.T) {
	yes := true
	for name, allow := range map[string]*bool{"absent": nil, "true": &yes} {
		a := &versionedApplier{}
		if res := runApplyAllow(t, a, "", allow); !res.OK || a.plain != 1 || len(a.noRestart) != 0 {
			t.Errorf("%s: result %+v, plain %d, checked %v; an apply allowed to restart needs no check", name, res, a.plain, a.noRestart)
		}
	}
}

func TestApplyThatChangesNothingSaysSo(t *testing.T) {
	a := &versionedApplier{err: configapply.ErrNoChanges}
	if res := runApply(t, a, ""); !res.OK || res.Outcome != OutcomeNoChange {
		t.Fatalf("result = %+v", res)
	}
}
