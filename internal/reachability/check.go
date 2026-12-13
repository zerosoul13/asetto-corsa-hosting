package reachability

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"
)

const defaultTimeout = 3 * time.Second

// Decide turns observed facts into a Report. probes are the TCP and HTTP
// probe results against tn.IPv4; they are ignored when the tailnet is not up.
// It is pure: it never looks at lifecycle or process state.
func Decide(tn Tailnet, ports Ports, probes []Check, at time.Time) Report {
	if !tn.Up {
		return Report{
			State:     TailscaleUnavailable,
			Checks:    []Check{{Name: "Tailscale", Detail: tn.Reason}},
			CheckedAt: at,
		}
	}
	state := Reachable
	for _, p := range probes {
		if !p.Skipped && !p.OK {
			state = Unreachable
		}
	}
	checks := append([]Check{}, probes...)
	checks = append(checks, Check{
		Name:    "UDP " + hostPort(tn.IPv4, ports.UDP),
		Skipped: true,
		Detail:  "not probed: UDP is connectionless, so no local check can prove friends reach it",
	})
	return Report{
		State:     state,
		Address:   hostPort(tn.IPv4, ports.TCP),
		Checks:    checks,
		CheckedAt: at,
	}
}

// Checker observes the tailnet and probes the game server at the address
// friends would join.
type Checker struct {
	Tailscale interface {
		Status(context.Context) (Tailnet, error)
	}
	Ports Ports
	// Firewall adds host firewall checks to the probes. Nil reports none.
	Firewall *FirewallChecker
	Timeout  time.Duration    // per probe; default 3s
	Now      func() time.Time // default time.Now
}

// Run observes and decides. It never fails: a Status error becomes a
// TailscaleUnavailable report, and a cancelled ctx yields State Unknown.
func (c *Checker) Run(ctx context.Context) Report {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	statusCtx, cancel := context.WithTimeout(ctx, timeout)
	tn, err := c.Tailscale.Status(statusCtx)
	statusTimedOut := statusCtx.Err() == context.DeadlineExceeded
	cancel()
	if ctx.Err() != nil {
		return Report{State: Unknown, CheckedAt: now()}
	}
	if statusTimedOut {
		tn = Tailnet{Reason: fmt.Sprintf("Tailscale status did not answer within %s", timeout)}
	} else if err != nil {
		tn = Tailnet{Reason: err.Error()}
	}
	var probes []Check
	if tn.Up {
		probes = []Check{
			probeTCP(ctx, tn.IPv4, c.Ports.TCP, timeout),
			probeHTTP(ctx, tn.IPv4, c.Ports.HTTP, timeout),
		}
		probes = append(probes, c.Firewall.Check(ctx, c.Ports)...)
		if ctx.Err() != nil {
			return Report{State: Unknown, CheckedAt: now()}
		}
	}
	return Decide(tn, c.Ports, probes, now())
}

func probeTCP(ctx context.Context, ip string, port int, timeout time.Duration) Check {
	addr := hostPort(ip, port)
	check := Check{Name: "TCP " + addr}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		check.Detail = dialFailure("TCP", port, err)
		return check
	}
	_ = conn.Close()
	check.OK, check.Detail = true, "connected"
	return check
}

func probeHTTP(ctx context.Context, ip string, port int, timeout time.Duration) Check {
	url := "http://" + hostPort(ip, port) + "/INFO"
	check := Check{Name: "HTTP " + hostPort(ip, port) + "/INFO"}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		check.Detail = err.Error()
		return check
	}
	// A bare transport: the tailnet address must be dialed directly, never
	// through an HTTP_PROXY from the environment.
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		check.Detail = dialFailure("HTTP", port, err)
		return check
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	check.Detail = resp.Status
	check.OK = resp.StatusCode >= 200 && resp.StatusCode < 300
	if !check.OK {
		check.Detail = fmt.Sprintf("GET /INFO returned %s", resp.Status)
	}
	return check
}

// dialFailure explains a failed probe in terms of what to fix. A refused
// connection means nothing listens on the port, so the game server is down; a
// timeout means packets are dropped, which points at a firewall. Probes target
// the tailnet address, so the rule to add is on the tailscale0 interface: no
// router forwarding is involved.
func dialFailure(proto string, port int, err error) string {
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Sprintf("%s %d refused the connection: nothing is listening. Is the game server running?", proto, port)
	case errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("%s %d did not answer: a firewall may be dropping it. Allow it on Tailscale: sudo ufw allow in on tailscale0 to any port %d proto tcp", proto, port, port)
	default:
		return fmt.Sprintf("%s %d: %v", proto, port, err)
	}
}

func hostPort(ip string, port int) string {
	return net.JoinHostPort(ip, strconv.Itoa(port))
}
