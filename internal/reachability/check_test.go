package reachability

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func TestDecide(t *testing.T) {
	ports := Ports{TCP: 9600, UDP: 9600, HTTP: 8081}
	up := Tailnet{Up: true, IPv4: "100.64.0.1"}
	okTCP := Check{Name: "TCP 100.64.0.1:9600", OK: true, Detail: "connected"}
	okHTTP := Check{Name: "HTTP 100.64.0.1:8081/INFO", OK: true, Detail: "200 OK"}
	badTCP := Check{Name: "TCP 100.64.0.1:9600", Detail: "connection refused"}
	badHTTP := Check{Name: "HTTP 100.64.0.1:8081/INFO", Detail: "503 Service Unavailable"}

	tests := []struct {
		name        string
		tailnet     Tailnet
		probes      []Check
		wantState   State
		wantAddress string
		wantFailed  []string // names of checks with OK=false that are probe failures
	}{
		{
			name:      "tailnet down",
			tailnet:   Tailnet{Reason: "NeedsLogin"},
			wantState: TailscaleUnavailable,
		},
		{
			name:        "both probes ok",
			tailnet:     up,
			probes:      []Check{okTCP, okHTTP},
			wantState:   Reachable,
			wantAddress: "100.64.0.1:9600",
		},
		{
			name:        "tcp fails",
			tailnet:     up,
			probes:      []Check{badTCP, okHTTP},
			wantState:   Unreachable,
			wantAddress: "100.64.0.1:9600",
			wantFailed:  []string{badTCP.Name},
		},
		{
			name:        "http fails",
			tailnet:     up,
			probes:      []Check{okTCP, badHTTP},
			wantState:   Unreachable,
			wantAddress: "100.64.0.1:9600",
			wantFailed:  []string{badHTTP.Name},
		},
		{
			name:        "both fail",
			tailnet:     up,
			probes:      []Check{badTCP, badHTTP},
			wantState:   Unreachable,
			wantAddress: "100.64.0.1:9600",
			wantFailed:  []string{badTCP.Name, badHTTP.Name},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Decide(tt.tailnet, ports, tt.probes, fixedNow)
			if r.State != tt.wantState {
				t.Fatalf("State = %q, want %q", r.State, tt.wantState)
			}
			if r.Address != tt.wantAddress {
				t.Errorf("Address = %q, want %q", r.Address, tt.wantAddress)
			}
			if !r.CheckedAt.Equal(fixedNow) {
				t.Errorf("CheckedAt = %v, want %v", r.CheckedAt, fixedNow)
			}
			for _, name := range tt.wantFailed {
				c, ok := findCheck(r.Checks, name)
				if !ok || c.OK || c.Detail == "" {
					t.Errorf("want failed check %q with a reason, got %+v", name, r.Checks)
				}
			}
		})
	}
}

func TestDecideTailnetDownCarriesReason(t *testing.T) {
	r := Decide(Tailnet{Reason: "Tailscale is stopped"}, Ports{TCP: 9600}, nil, fixedNow)
	if len(r.Checks) != 1 || r.Checks[0].OK || r.Checks[0].Detail != "Tailscale is stopped" {
		t.Fatalf("Checks = %+v, want one failed check carrying the reason", r.Checks)
	}
}

func TestDecideSaysUDPIsNotProbed(t *testing.T) {
	r := Decide(Tailnet{Up: true, IPv4: "100.64.0.1"}, Ports{TCP: 9600, UDP: 9601, HTTP: 8081}, nil, fixedNow)
	c, ok := findCheck(r.Checks, "UDP 100.64.0.1:9601")
	if r.State != Reachable {
		t.Fatalf("State = %q, want %q (UDP must not affect state)", r.State, Reachable)
	}
	if !ok || c.OK || !c.Skipped ||
		c.Detail != "not probed: UDP is connectionless, so no local check can prove friends reach it" {
		t.Fatalf("want a UDP check saying it was not probed, got %+v", r.Checks)
	}
}

type fakeTailscale struct {
	tn  Tailnet
	err error
}

func (f fakeTailscale) Status(context.Context) (Tailnet, error) { return f.tn, f.err }

type blockingTailscale struct{}

func (blockingTailscale) Status(ctx context.Context) (Tailnet, error) {
	<-ctx.Done()
	return Tailnet{}, ctx.Err()
}

// gameServer starts a TCP listener and an HTTP server on 127.0.0.1 and
// returns the ports a Checker should probe.
func gameServer(t *testing.T, infoStatus int) Ports {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/INFO" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(infoStatus)
	}))
	t.Cleanup(srv.Close)
	return Ports{TCP: portOf(t, ln.Addr().String()), UDP: 9600, HTTP: portOf(t, srv.Listener.Addr().String())}
}

// closedPort returns a 127.0.0.1 port with nothing listening on it.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := portOf(t, ln.Addr().String())
	ln.Close()
	return p
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCheckerRun(t *testing.T) {
	local := fakeTailscale{tn: Tailnet{Up: true, IPv4: "127.0.0.1"}}

	healthy := gameServer(t, http.StatusOK)
	broken := gameServer(t, http.StatusServiceUnavailable)
	noTCP := healthy
	noTCP.TCP = closedPort(t)
	noHTTP := healthy
	noHTTP.HTTP = closedPort(t)

	tests := []struct {
		name       string
		ts         fakeTailscale
		ports      Ports
		wantState  State
		wantFailed string // prefix of the failing check's name
	}{
		{name: "server up", ts: local, ports: healthy, wantState: Reachable},
		{name: "tcp closed", ts: local, ports: noTCP, wantState: Unreachable, wantFailed: "TCP "},
		{name: "http closed", ts: local, ports: noHTTP, wantState: Unreachable, wantFailed: "HTTP "},
		{name: "info not 2xx", ts: local, ports: broken, wantState: Unreachable, wantFailed: "HTTP "},
		{name: "tailnet down", ts: fakeTailscale{tn: Tailnet{Reason: "NeedsLogin"}}, ports: healthy, wantState: TailscaleUnavailable},
		{name: "status error", ts: fakeTailscale{err: errors.New("tailscale: not found")}, ports: healthy, wantState: TailscaleUnavailable, wantFailed: "Tailscale"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Checker{Tailscale: tt.ts, Ports: tt.ports, Timeout: time.Second, Now: func() time.Time { return fixedNow }}
			r := c.Run(context.Background())
			if r.State != tt.wantState {
				t.Fatalf("State = %q, want %q (checks %+v)", r.State, tt.wantState, r.Checks)
			}
			if !r.CheckedAt.Equal(fixedNow) {
				t.Errorf("CheckedAt = %v, want %v", r.CheckedAt, fixedNow)
			}
			if tt.wantState == Reachable || tt.wantState == Unreachable {
				want := net.JoinHostPort("127.0.0.1", strconv.Itoa(tt.ports.TCP))
				if r.Address != want {
					t.Errorf("Address = %q, want %q", r.Address, want)
				}
			}
			if tt.wantFailed != "" && !hasFailed(r.Checks, tt.wantFailed) {
				t.Errorf("want a failed check starting %q with a reason, got %+v", tt.wantFailed, r.Checks)
			}
		})
	}
}

func TestCheckerRunStatusErrorDetail(t *testing.T) {
	c := &Checker{Tailscale: fakeTailscale{err: errors.New("tailscale: not found")}}
	r := c.Run(context.Background())
	if len(r.Checks) != 1 || !strings.Contains(r.Checks[0].Detail, "tailscale: not found") {
		t.Fatalf("Checks = %+v, want the status error in a check", r.Checks)
	}
}

func TestCheckerRunStatusTimeout(t *testing.T) {
	timeout := 60 * time.Millisecond
	c := &Checker{Tailscale: blockingTailscale{}, Timeout: timeout}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	r := c.Run(ctx)
	elapsed := time.Since(start)

	if elapsed < timeout {
		t.Errorf("Run returned in %v, before timeout %v", elapsed, timeout)
	}
	if elapsed > 250*time.Millisecond {
		t.Errorf("Run took %v, want it to return near timeout %v", elapsed, timeout)
	}
	if r.State != TailscaleUnavailable {
		t.Fatalf("State = %q, want %q", r.State, TailscaleUnavailable)
	}
	if len(r.Checks) != 1 || !strings.Contains(r.Checks[0].Detail, "Tailscale status did not answer within "+timeout.String()) {
		t.Fatalf("Checks = %+v, want timeout reason", r.Checks)
	}
}

func TestCheckerRunHTTPDoesNotFollowRedirect(t *testing.T) {
	redirectedRequests := make(chan struct{}, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectedRequests <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()

	c := &Checker{
		Tailscale: fakeTailscale{tn: Tailnet{Up: true, IPv4: "127.0.0.1"}},
		Ports:     Ports{TCP: closedPort(t), HTTP: portOf(t, redirect.Listener.Addr().String())},
		Timeout:   time.Second,
	}
	r := c.Run(context.Background())
	httpCheck, ok := findCheck(r.Checks, "HTTP 127.0.0.1:"+strconv.Itoa(c.Ports.HTTP)+"/INFO")
	if !ok {
		t.Fatalf("missing HTTP check in %+v", r.Checks)
	}
	if httpCheck.OK || httpCheck.Detail != "GET /INFO returned 302 Found" {
		t.Errorf("HTTP check = %+v, want failed 302 response", httpCheck)
	}
	select {
	case <-redirectedRequests:
		t.Error("redirect target received a request, want none")
	default:
	}
}

func TestCheckerRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ts := range []fakeTailscale{
		{err: context.Canceled},
		{tn: Tailnet{Up: true, IPv4: "127.0.0.1"}},
	} {
		c := &Checker{Tailscale: ts, Ports: gameServer(t, http.StatusOK)}
		if r := c.Run(ctx); r.State != Unknown {
			t.Errorf("tailscale %+v: State = %q, want %q", ts, r.State, Unknown)
		}
	}
}

func TestCheckerRunDefaults(t *testing.T) {
	c := &Checker{Tailscale: fakeTailscale{tn: Tailnet{Up: true, IPv4: "127.0.0.1"}}, Ports: gameServer(t, http.StatusOK)}
	before := time.Now()
	r := c.Run(context.Background())
	if r.State != Reachable {
		t.Fatalf("State = %q, want %q (checks %+v)", r.State, Reachable, r.Checks)
	}
	if r.CheckedAt.Before(before) {
		t.Errorf("CheckedAt = %v, want a time at or after %v", r.CheckedAt, before)
	}
}

func findCheck(cs []Check, name string) (Check, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func hasFailed(cs []Check, prefix string) bool {
	for _, c := range cs {
		if strings.HasPrefix(c.Name, prefix) && !c.OK && c.Detail != "" {
			return true
		}
	}
	return false
}

func TestDialFailureNamesThePortAndTheLikelyFix(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	other := errors.New("no route to host")
	tests := []struct {
		name  string
		proto string
		port  int
		err   error
		want  string
	}{
		{"refused", "TCP", 9600, refused, "TCP 9600 refused the connection: nothing is listening. Is the game server running?"},
		{"timeout", "TCP", 9600, timeout, "TCP 9600 did not answer: a firewall may be dropping it. Allow it on Tailscale: sudo ufw allow in on tailscale0 to any port 9600 proto tcp"},
		{"context deadline", "HTTP", 8081, context.DeadlineExceeded, "HTTP 8081 did not answer: a firewall may be dropping it. Allow it on Tailscale: sudo ufw allow in on tailscale0 to any port 8081 proto tcp"},
		{"wrapped refused", "HTTP", 8081, fmt.Errorf("Get: %w", refused), "HTTP 8081 refused the connection: nothing is listening. Is the game server running?"},
		{"other", "TCP", 9600, other, "TCP 9600: no route to host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dialFailure(tt.proto, tt.port, tt.err); got != tt.want {
				t.Fatalf("dialFailure = %q\nwant         %q", got, tt.want)
			}
		})
	}
}

func TestProbeTCPOnAClosedPortSaysNothingIsListening(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	c := probeTCP(t.Context(), "127.0.0.1", port, time.Second)
	want := fmt.Sprintf("TCP %d refused the connection", port)
	if c.OK || !strings.HasPrefix(c.Detail, want) {
		t.Fatalf("probeTCP = %+v, want detail starting %q", c, want)
	}
}
