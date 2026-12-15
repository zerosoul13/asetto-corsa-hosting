package rcon

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeConfig struct {
	password     string
	rejectAuth   bool
	preAuth      bool
	reply        []string
	echoSentinel bool
	oversize     bool
	overMax      bool
	hang         bool
}

func startFake(t *testing.T, cfg fakeConfig) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFake(conn, cfg)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func serveFake(conn net.Conn, cfg fakeConfig) {
	defer func() { _ = conn.Close() }()
	auth, err := readPacket(conn)
	if err != nil || auth.typ != serverdataAuth || auth.body != cfg.password || cfg.rejectAuth {
		_ = writePacket(conn, -1, serverdataAuthResponse, "")
		return
	}
	if cfg.preAuth {
		_ = writePacket(conn, 1, serverdataResponseValue, "")
	}
	if err := writePacket(conn, auth.id, serverdataAuthResponse, ""); err != nil {
		return
	}
	if cfg.hang {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	for {
		cmd, err := readPacket(conn)
		if err != nil {
			return
		}
		sentinel, err := readPacket(conn)
		if err != nil {
			return
		}
		if cfg.oversize {
			var hdr [4]byte
			binary.LittleEndian.PutUint32(hdr[:], uint32(maxPacketSize+1))
			_, _ = conn.Write(hdr[:])
			return
		}
		if cfg.overMax {
			part := strings.Repeat("a", 4000)
			for i := 0; i < 20; i++ {
				_ = writePacket(conn, cmd.id, serverdataResponseValue, part)
			}
			return
		}
		for _, body := range cfg.reply {
			if err := writePacket(conn, cmd.id, serverdataResponseValue, body); err != nil {
				return
			}
		}
		if cfg.echoSentinel {
			if err := writePacket(conn, sentinel.id, serverdataResponseValue, ""); err != nil {
				return
			}
		}
	}
}

func dialFake(t *testing.T, cfg fakeConfig, opts ...Option) (*Client, string) {
	t.Helper()
	secret := strings.Repeat("s", 12)
	if cfg.password == "" {
		cfg.password = secret
	}
	port := startFake(t, cfg)
	opts = append(opts, WithTimeout(2*time.Second))
	c, err := Dial(t.Context(), port, secret, opts...)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, secret
}

func TestSetTime(t *testing.T) {
	c, _ := dialFake(t, fakeConfig{reply: []string{"Time has been set."}, echoSentinel: true})
	cmd, err := SetTime(13, 45)
	if err != nil {
		t.Fatalf("SetTime: %v", err)
	}
	got, err := c.Run(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got != "Time has been set." {
		t.Fatalf("Run = %q, want %q", got, "Time has been set.")
	}
}

func TestWrongPassword(t *testing.T) {
	port := startFake(t, fakeConfig{password: strings.Repeat("r", 12), echoSentinel: true})
	_, err := Dial(t.Context(), port, strings.Repeat("w", 12), WithTimeout(time.Second))
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("Dial error = %v, want ErrAuth", err)
	}
}

func TestEmptyPasswordDoesNotDial(t *testing.T) {
	var dials atomic.Int64
	opt := withDialer(func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("should not dial")
	})
	_, err := Dial(t.Context(), 12345, "", opt)
	if !errors.Is(err, ErrEmptyPassword) {
		t.Fatalf("Dial error = %v, want ErrEmptyPassword", err)
	}
	if dials.Load() != 0 {
		t.Fatalf("dialed %d times, want 0", dials.Load())
	}
}

func TestInvalidPort(t *testing.T) {
	for _, port := range []int{-1, 0, 65536, 70000} {
		if _, err := Dial(t.Context(), port, strings.Repeat("s", 12)); err == nil {
			t.Fatalf("Dial port %d succeeded", port)
		}
	}
}

func TestPreAuthPacketIsSkipped(t *testing.T) {
	c, _ := dialFake(t, fakeConfig{preAuth: true, reply: []string{"ok"}, echoSentinel: true})
	cmd, err := SetWeather(7)
	if err != nil {
		t.Fatalf("SetWeather: %v", err)
	}
	got, err := c.Run(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got != "ok" {
		t.Fatalf("Run = %q, want %q", got, "ok")
	}
}

func TestMultiPacketReply(t *testing.T) {
	for _, echo := range []bool{true, false} {
		name := "with sentinel echo"
		if !echo {
			name = "without sentinel echo"
		}
		t.Run(name, func(t *testing.T) {
			c, _ := dialFake(t, fakeConfig{
				reply:        []string{"part one ", "part two"},
				echoSentinel: echo,
			})
			cmd, err := Say("hello")
			if err != nil {
				t.Fatalf("Say: %v", err)
			}
			got, err := c.Run(t.Context(), cmd)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if got != "part one part two" {
				t.Fatalf("Run = %q", got)
			}
		})
	}
}

func TestReplyTooLarge(t *testing.T) {
	c, _ := dialFake(t, fakeConfig{overMax: true})
	cmd, err := Whois(1)
	if err != nil {
		t.Fatalf("Whois: %v", err)
	}
	if _, err := c.Run(t.Context(), cmd); !errors.Is(err, ErrReplyTooLarge) {
		t.Fatalf("Run error = %v, want ErrReplyTooLarge", err)
	}
}

func TestBadPacketSize(t *testing.T) {
	c, _ := dialFake(t, fakeConfig{oversize: true})
	cmd, err := Kick(1)
	if err != nil {
		t.Fatalf("Kick: %v", err)
	}
	if _, err := c.Run(t.Context(), cmd); !errors.Is(err, ErrProtocol) {
		t.Fatalf("Run error = %v, want ErrProtocol", err)
	}
}

func TestHangingServerHonoursDeadline(t *testing.T) {
	c, _ := dialFake(t, fakeConfig{hang: true})
	cmd, err := Ban(2)
	if err != nil {
		t.Fatalf("Ban: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = c.Run(ctx, cmd)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run error = %v, want context.DeadlineExceeded", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Run took %v, deadline not honoured", time.Since(start))
	}
}

func TestConcurrentRun(t *testing.T) {
	c, _ := dialFake(t, fakeConfig{reply: []string{"Time has been set."}, echoSentinel: true}, WithTimeout(5*time.Second))
	cmd, err := SetTime(1, 2)
	if err != nil {
		t.Fatalf("SetTime: %v", err)
	}
	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c.Run(t.Context(), cmd)
			if err != nil {
				errs <- err
				return
			}
			if got != "Time has been set." {
				errs <- errors.New("unexpected reply: " + got)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Run: %v", err)
	}
}

func TestPasswordNeverInError(t *testing.T) {
	secret := strings.Repeat("z", 12)
	port := startFake(t, fakeConfig{password: secret, rejectAuth: true})
	cases := []struct {
		name string
		cfg  fakeConfig
	}{
		{name: "auth", cfg: fakeConfig{password: secret, rejectAuth: true}},
		{name: "too large", cfg: fakeConfig{password: secret, overMax: true}},
		{name: "protocol", cfg: fakeConfig{password: secret, oversize: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := port
			if tc.cfg.overMax || tc.cfg.oversize {
				p = startFake(t, tc.cfg)
			}
			c, err := Dial(t.Context(), p, secret, WithTimeout(time.Second))
			if err != nil {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaks password: %v", err)
				}
				return
			}
			t.Cleanup(func() { _ = c.Close() })
			cmd, _ := Whois(1)
			_, err = c.Run(t.Context(), cmd)
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaks password: %v", err)
			}
		})
	}
}
