package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/players"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/rcon"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// rconServer is a fake AssettoServer RCON endpoint: it signs in with password,
// answers each command the way 0.0.54 does, and records what it was sent.
type rconServer struct {
	port     int
	password string
	mu       sync.Mutex
	commands []string
	auths    int
}

func (s *rconServer) logins() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auths
}

func (s *rconServer) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func newRconServer(t *testing.T, password string) *rconServer {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &rconServer{port: ln.Addr().(*net.TCPAddr).Port, password: password}
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { s.serve(conn) })
		}
	})
	return s
}

func (s *rconServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	id, _, body, err := readRconPacket(conn)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.auths++
	s.mu.Unlock()
	if body != s.password {
		id = -1
	}
	writeRconPacket(conn, id, 2, "")
	if id == -1 {
		return
	}
	for {
		cmdID, _, cmd, err := readRconPacket(conn)
		if err != nil {
			return
		}
		sentinel, _, _, err := readRconPacket(conn)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.commands = append(s.commands, cmd)
		s.mu.Unlock()
		writeRconPacket(conn, cmdID, 0, rconReply(cmd))
		writeRconPacket(conn, sentinel, 0, "")
	}
}

// rconReply is what AssettoServer 0.0.54 answers.
func rconReply(cmd string) string {
	switch {
	case strings.HasPrefix(cmd, "settime "):
		return "Time has been set."
	case strings.HasPrefix(cmd, "setweather "):
		return "Weather has been set."
	case strings.HasPrefix(cmd, "say "):
		return ""
	case strings.HasPrefix(cmd, "kick "), strings.HasPrefix(cmd, "ban "):
		return "Steam profile of Bob: https://steamcommunity.com/profiles/76561198000000000"
	}
	return "Unknown command"
}

func readRconPacket(r io.Reader) (id, typ int32, body string, err error) {
	var hdr [4]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, 0, "", err
	}
	buf := make([]byte, binary.LittleEndian.Uint32(hdr[:]))
	if _, err = io.ReadFull(r, buf); err != nil {
		return 0, 0, "", err
	}
	return int32(binary.LittleEndian.Uint32(buf[0:4])), int32(binary.LittleEndian.Uint32(buf[4:8])), string(buf[8 : len(buf)-2]), nil //nolint:gosec // test wire decoding
}

func writeRconPacket(w io.Writer, id, typ int32, body string) {
	buf := make([]byte, 12, 14+len(body))
	binary.LittleEndian.PutUint32(buf[0:], uint32(10+len(body))) //nolint:gosec // test wire encoding
	binary.LittleEndian.PutUint32(buf[4:], uint32(id))           //nolint:gosec // test wire encoding
	binary.LittleEndian.PutUint32(buf[8:], uint32(typ))          //nolint:gosec // test wire encoding
	buf = append(append(buf, body...), 0, 0)
	_, _ = w.Write(buf)
}

// weatherSections has WEATHER_0, WEATHER_1 and WEATHER_2 (no GRAPHICS), then
// a gap: AssettoServer never loads WEATHER_4, nor the lower-case weather_3.
const weatherSections = "\n[WEATHER_0]\nGRAPHICS=3_clear\nBASE_TEMPERATURE_AMBIENT=18\n\n[WEATHER_1]\nGRAPHICS=7_heavy_clouds\n\n[ WEATHER_2 ]\n\n[weather_3]\nGRAPHICS=1_heavy_fog\n[WEATHER_4]\nGRAPHICS=4_mid_clear\n"

// liveOn is a live environment whose RCON is on, on a fake server's port.
func liveOn(t *testing.T) (*liveEnv, *liveControls, *rconServer) {
	t.Helper()
	e := newLiveEnv(t, rconSecret)
	f, err := os.OpenFile(e.cfg, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(weatherSections); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	srv := newRconServer(t, rconSecret)
	e.setRcon(srv.port)
	return e, e.controls(srv.port), srv
}

func TestLiveCommandsRunOverRconAndAnswerWithTheReply(t *testing.T) {
	e, lc, srv := liveOn(t)
	one := 1
	for _, c := range []struct {
		cmd       agent.LiveCommand
		wantSent  string
		wantReply string
	}{
		{agent.LiveCommand{Command: agent.LiveSetTime, Time: "13:45"}, "settime 13:45", "Time has been set."},
		{agent.LiveCommand{Command: agent.LiveSetWeather, Weather: &one}, "setweather 1", "Weather has been set."},
		{agent.LiveCommand{Command: agent.LiveSay, Text: "Race starts in 5"}, "say Race starts in 5", ""},
	} {
		reply, err := lc.Run(t.Context(), c.cmd)
		if err != nil || reply != c.wantReply {
			t.Fatalf("Run(%+v) = %q, %v; want %q", c.cmd, reply, err, c.wantReply)
		}
		got := srv.received()
		if got[len(got)-1] != c.wantSent {
			t.Fatalf("server got %q, want %q", got[len(got)-1], c.wantSent)
		}
	}
	if strings.Contains(e.logs.String(), rconSecret) || strings.Contains(e.logs.String(), "Race starts") {
		t.Fatalf("logs carry the password or the broadcast: %s", e.logs.String())
	}
}

func TestTheCapabilityListsTheConfiguredWeathers(t *testing.T) {
	_, lc, _ := liveOn(t)
	got := lc.Capability(t.Context())
	want := []agent.LiveWeather{{ID: 0, Name: "3_clear"}, {ID: 1, Name: "7_heavy_clouds"}, {ID: 2, Name: "weather_2"}}
	if !got.Available || len(got.Weathers) != len(want) || strings.Join(got.Commands, ",") != "settime,setweather,say,kick,ban" {
		t.Fatalf("capability = %+v", got)
	}
	for i := range want {
		if got.Weathers[i] != want[i] {
			t.Fatalf("weather %d = %+v, want %+v", i, got.Weathers[i], want[i])
		}
	}
}

func TestLiveCommandsRefusedBeforeRcon(t *testing.T) {
	missing, invalid, afterGap := 2, 100, 4
	for _, c := range []struct {
		name  string
		setup func(e *liveEnv, lc *liveControls)
		cmd   agent.LiveCommand
		want  string
	}{
		{"weather after a gap", nil, agent.LiveCommand{Command: agent.LiveSetWeather, Weather: &afterGap}, "weather 4 is not configured"},
		{"invalid weather", nil, agent.LiveCommand{Command: agent.LiveSetWeather, Weather: &invalid}, "out of range"},
		{"bad time", nil, agent.LiveCommand{Command: agent.LiveSetTime, Time: "7:5"}, "HH:MM"},
		{"chained say", nil, agent.LiveCommand{Command: agent.LiveSay, Text: "hi; ban 0"}, "forbidden"},
		{"no flag", func(_ *liveEnv, lc *liveControls) { lc.enabled = false }, agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}, "without -live-controls"},
		{"guard fails", func(e *liveEnv, _ *liveControls) {
			e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port is reachable from the tailnet"}
		}, agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}, "not proven closed"},
		{"server_cfg.ini gone", func(e *liveEnv, _ *liveControls) { _ = os.Remove(e.cfg) }, agent.LiveCommand{Command: agent.LiveSetWeather, Weather: &missing}, "could not be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, lc, srv := liveOn(t)
			if c.setup != nil {
				c.setup(e, lc)
			}
			if _, err := lc.Run(t.Context(), c.cmd); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Run = %v, want %q", err, c.want)
			}
			if got := srv.received(); len(got) != 0 {
				t.Fatalf("a refused command reached RCON: %v", got)
			}
		})
	}
}

func TestLiveCommandFailuresNeverQuoteTheError(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{rcon.ErrAuth, "rejected the RCON password"},
		{context.DeadlineExceeded, "did not answer"},
		{rcon.ErrReplyTooLarge, "could not be read"},
		{rcon.ErrProtocol, "could not be read"},
		{errors.New("dial with " + rconSecret), "cannot reach RCON"},
	} {
		_, lc, _ := liveOn(t)
		lc.run = func(context.Context, int, string, rcon.Command) (string, error) { return "", c.err }
		_, err := lc.Run(t.Context(), agent.LiveCommand{Command: agent.LiveSay, Text: "hi"})
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), rconSecret) {
			t.Fatalf("Run with %v = %v, want %q", c.err, err, c.want)
		}
	}
}

func TestLiveCommandWithTheWrongPasswordIsRefused(t *testing.T) {
	e, lc, _ := liveOn(t)
	srv := newRconServer(t, "another")
	e.setRcon(srv.port)
	lc.port = srv.port
	if _, err := lc.Run(t.Context(), agent.LiveCommand{Command: agent.LiveSay, Text: "hi"}); err == nil || !strings.Contains(err.Error(), "rejected the RCON password") {
		t.Fatalf("Run = %v", err)
	}
}

func TestWeathersStartAtZeroAndSurviveABOM(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/server_cfg.ini"
	for body, want := range map[string]int{
		"\ufeff[WEATHER_0]\r\nGRAPHICS=3_clear\r\n[WEATHER_1]\r\nGRAPHICS=x\r\n": 2,
		"[WEATHER_1]\nGRAPHICS=3_clear\n":                                        0, // no WEATHER_0: AssettoServer loads none
		"[SERVER]\nNAME=x\n":                                                     0,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := weathersOf(path)
		if err != nil || len(got) != want {
			t.Errorf("weathersOf(%q) = %+v, %v; want %d", body, got, err, want)
		}
	}
}

// RCON opens a few seconds after the server starts. A capability evaluated
// before that must not stand for the full minute while the server runs, and
// a new run re-evaluates it at once.
func TestLiveControlsComeOnSoonAfterTheServerRuns(t *testing.T) {
	e, lc, _ := liveOn(t)
	running := true
	lc.running = func() bool { return running }
	e.dialErr = errors.New("connection refused")
	if got := lc.Capability(t.Context()); got.Available {
		t.Fatal("available before RCON answered")
	}
	e.dialErr = nil
	e.now = e.now.Add(liveRetryTTL - time.Second)
	if got := lc.Capability(t.Context()); got.Available {
		t.Fatal("the off answer was not reused within the retry window")
	}
	e.now = e.now.Add(2 * time.Second)
	if got := lc.Capability(t.Context()); !got.Available {
		t.Fatalf("still off %s after the failure while running: %+v", liveRetryTTL+time.Second, got)
	}

	// Stopped, an off answer stands for the full minute; Refresh drops it.
	running = false
	e.dialErr = errors.New("connection refused")
	_ = lc.Refresh(t.Context())
	e.dialErr = nil
	e.now = e.now.Add(liveRetryTTL + time.Second)
	if got := lc.Capability(t.Context()); got.Available {
		t.Fatal("a stopped server's off answer was not reused")
	}
	if err := lc.Refresh(t.Context()); err != nil || !lc.Capability(t.Context()).Available {
		t.Fatal("Refresh did not evaluate again")
	}
}

func TestStartLiveRefreshesWhenTheServerEntersRunning(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	srv := newRconServer(t, rconSecret)
	sup := &statusSeq{}
	var opts web.Options
	cfg := config{liveControls: true, serverCfg: e.cfg, rconPort: srv.port,
		liveGuard: func(context.Context, int) reachability.RconVerdict { return reachability.RconVerdict{OK: true} }}
	_, stop := startLive(t.Context(), cfg, e.applier, sup, &rconAdapter{}, &opts, e.log)
	defer stop()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) { // Enable writes RconPort in the background
		if p, _ := e.applier.RconPort(); p == srv.port {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("RconPort was never set")
		}
	}
	before := srv.logins()
	sup.set(lifecycle.Snapshot{State: lifecycle.Running, Since: time.Now()})
	deadline := time.Now().Add(5 * time.Second)
	for srv.logins() == before {
		if time.Now().After(deadline) {
			t.Fatal("entering Running did not evaluate live controls")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// statusSeq is a supervisor status a test changes.
type statusSeq struct {
	mu sync.Mutex
	s  lifecycle.Snapshot
}

func (q *statusSeq) Status() lifecycle.Snapshot { q.mu.Lock(); defer q.mu.Unlock(); return q.s }
func (q *statusSeq) set(s lifecycle.Snapshot)   { q.mu.Lock(); q.s = s; q.mu.Unlock() }

// rosterOf is a player reader that lists entries, as /JSON| would.
func rosterOf(entries ...players.Entry) func(context.Context) ([]players.Entry, error) {
	return func(context.Context) ([]players.Entry, error) { return entries, nil }
}

func TestKickAndBanRunOnlyWhenTheSlotStillHoldsTheConfirmedPlayer(t *testing.T) {
	_, lc, srv := liveOn(t)
	two := 2
	kick := agent.LiveCommand{Command: agent.LiveKick, Slot: &two, Name: "Bob"}
	ban := agent.LiveCommand{Command: agent.LiveBan, Slot: &two, Name: "Bob"}

	lc.players = rosterOf(players.Entry{Slot: 0, Name: "Alice"}, players.Entry{Slot: 2, Name: "  Bob\u202e"})
	if _, err := lc.Run(t.Context(), kick); err != nil {
		t.Fatalf("kick: %v", err)
	}
	if _, err := lc.Run(t.Context(), ban); err != nil {
		t.Fatalf("ban: %v", err)
	}
	if got := srv.received(); len(got) != 2 || got[0] != "kick 2" || got[1] != "ban 2" {
		t.Fatalf("server got %q", got)
	}

	for name, reader := range map[string]func(context.Context) ([]players.Entry, error){
		"another player": rosterOf(players.Entry{Slot: 2, Name: "Carol"}),
		"an empty slot":  rosterOf(players.Entry{Slot: 0, Name: "Bob"}),
		"an unread list": func(context.Context) ([]players.Entry, error) { return nil, errors.New("connection refused") },
		"no list at all": nil,
	} {
		lc.players = reader
		if _, err := lc.Run(t.Context(), kick); err == nil {
			t.Errorf("%s: the kick was not refused", name)
		}
	}
	lc.players = rosterOf(players.Entry{Slot: 2, Name: "Carol"})
	if _, err := lc.Run(t.Context(), kick); !errors.Is(err, errPlayerChanged) {
		t.Fatalf("changed slot = %v, want errPlayerChanged", err)
	}
	if got := srv.received(); len(got) != 2 {
		t.Fatalf("a kick went to a changed or unchecked slot: %q", got)
	}
}
