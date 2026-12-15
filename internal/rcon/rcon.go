// Package rcon is a minimal Source RCON client for an AssettoServer running on
// the same machine. It only dials loopback and only sends commands from the
// closed allowlist in command.go.
package rcon

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Source RCON packet types.
	serverdataResponseValue int32 = 0
	serverdataExecCommand   int32 = 2
	serverdataAuthResponse  int32 = 2
	serverdataAuth          int32 = 3

	// A packet size counts id(4)+type(4)+body+two NULs.
	minPacketSize = 10
	maxPacketSize = 4096 + 14

	// MaxReply bounds the concatenated reply to one command.
	MaxReply = 64 << 10

	defaultTimeout = 5 * time.Second
	// idleReplyWait ends a reply when the server never echoes the sentinel.
	idleReplyWait = 100 * time.Millisecond
)

var (
	// ErrAuth is returned when the server rejects the password.
	ErrAuth = errors.New("rcon: authentication failed")
	// ErrEmptyPassword is returned when Dial is given an empty password.
	ErrEmptyPassword = errors.New("rcon: password is empty")
	// ErrProtocol is returned for a malformed or unexpected packet.
	ErrProtocol = errors.New("rcon: protocol error")
	// ErrReplyTooLarge is returned when a reply exceeds MaxReply bytes.
	ErrReplyTooLarge = errors.New("rcon: reply exceeds maximum size")
)

type options struct {
	timeout time.Duration
	dialer  func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Option configures Dial.
type Option func(*options)

// WithTimeout sets the timeout for Dial, authentication and each Run. A value
// of zero or less leaves the default 5s in place.
func WithTimeout(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.timeout = d
		}
	}
}

// withDialer replaces net.Dialer for tests only. Production always dials
// 127.0.0.1 with net.Dialer.
func withDialer(fn func(ctx context.Context, network, addr string) (net.Conn, error)) Option {
	return func(o *options) {
		if fn != nil {
			o.dialer = fn
		}
	}
}

// Client is a connection to a Source RCON server. It is safe for concurrent
// use; Run calls are serialized.
type Client struct {
	conn    net.Conn
	timeout time.Duration

	mu     sync.Mutex
	nextID int32
}

// Dial connects to 127.0.0.1:port and authenticates with password.
func Dial(ctx context.Context, port int, password string, opts ...Option) (*Client, error) {
	o := options{timeout: defaultTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("%w: port %d is out of range", ErrInvalidArgument, port)
	}
	if password == "" {
		return nil, ErrEmptyPassword
	}
	dctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	dial := o.dialer
	if dial == nil {
		d := &net.Dialer{}
		dial = d.DialContext
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	conn, err := dial(dctx, "tcp", addr)
	if err != nil {
		if dctx.Err() != nil {
			return nil, fmt.Errorf("rcon: dial: %w", dctx.Err())
		}
		return nil, fmt.Errorf("rcon: dial: %w", err)
	}
	c := &Client{conn: conn, timeout: o.timeout, nextID: 1}
	if err := c.auth(ctx, password); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) auth(ctx context.Context, password string) error {
	opctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := c.setDeadline(opctx); err != nil {
		return err
	}
	if err := writePacket(c.conn, 1, serverdataAuth, password); err != nil {
		return stepError("auth", opctx, err)
	}
	for {
		pkt, err := readPacket(c.conn)
		if err != nil {
			return stepError("auth", opctx, err)
		}
		// Some servers send an empty RESPONSE_VALUE before the auth reply.
		if pkt.typ == serverdataResponseValue {
			continue
		}
		if pkt.typ != serverdataAuthResponse {
			return fmt.Errorf("%w: auth reply has type %d", ErrProtocol, pkt.typ)
		}
		if pkt.id == -1 {
			return ErrAuth
		}
		if pkt.id != 1 {
			return fmt.Errorf("%w: auth reply has id %d", ErrProtocol, pkt.id)
		}
		return nil
	}
}

// Run sends cmd as SERVERDATA_EXECCOMMAND and returns the reply body.
func (c *Client) Run(ctx context.Context, cmd Command) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	opctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := c.setDeadline(opctx); err != nil {
		return "", err
	}
	cmdID, sentinelID := c.allocID(), c.allocID()
	if err := writePacket(c.conn, cmdID, serverdataExecCommand, cmd.String()); err != nil {
		return "", stepError("run", opctx, err)
	}
	if err := writePacket(c.conn, sentinelID, serverdataResponseValue, ""); err != nil {
		return "", stepError("run", opctx, err)
	}
	return c.readReply(opctx, cmdID, sentinelID)
}

func (c *Client) readReply(ctx context.Context, cmdID, sentinelID int32) (string, error) {
	var b strings.Builder
	received := false
	dl, ok := ctx.Deadline()
	for {
		pkt, err := readPacket(c.conn)
		if err != nil {
			if isTimeout(err) {
				if ctx.Err() != nil {
					return "", fmt.Errorf("rcon: run: %w", ctx.Err())
				}
				// Once a reply has started, a quiet server that never echoes
				// the sentinel ends the reply.
				if received {
					return b.String(), nil
				}
				return "", fmt.Errorf("rcon: run: %w", context.DeadlineExceeded)
			}
			if errors.Is(err, io.EOF) && received {
				return b.String(), nil
			}
			return "", stepError("run", ctx, err)
		}
		if pkt.typ != serverdataResponseValue {
			return "", fmt.Errorf("%w: reply packet has type %d", ErrProtocol, pkt.typ)
		}
		if pkt.id == sentinelID {
			return b.String(), nil
		}
		if pkt.id != cmdID {
			return "", fmt.Errorf("%w: reply packet has id %d", ErrProtocol, pkt.id)
		}
		received = true
		if b.Len()+len(pkt.body) > MaxReply {
			return "", ErrReplyTooLarge
		}
		b.WriteString(pkt.body)
		// Wait briefly for another packet or the sentinel echo, never past
		// the step deadline.
		idle := time.Now().Add(idleReplyWait)
		if ok && idle.After(dl) {
			idle = dl
		}
		if err := c.conn.SetReadDeadline(idle); err != nil {
			return "", fmt.Errorf("rcon: set deadline: %w", err)
		}
	}
}

// Close closes the connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *Client) setDeadline(ctx context.Context) error {
	dl, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	if err := c.conn.SetDeadline(dl); err != nil {
		return fmt.Errorf("rcon: set deadline: %w", err)
	}
	return nil
}

func (c *Client) allocID() int32 {
	c.nextID++
	if c.nextID <= 0 {
		c.nextID = 1
	}
	return c.nextID
}

func stepError(op string, ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("rcon: %s: %w", op, ctx.Err())
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("rcon: %s: %w", op, context.DeadlineExceeded)
	}
	return fmt.Errorf("rcon: %s: %w", op, err)
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

type packet struct {
	id   int32
	typ  int32
	body string
}

func writePacket(w io.Writer, id, typ int32, body string) error {
	if len(body) > maxPacketSize-minPacketSize {
		return fmt.Errorf("%w: command too long", ErrProtocol)
	}
	size := minPacketSize + len(body)
	buf := make([]byte, 12, 4+size)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(size)) //nolint:gosec // size is bounded by maxPacketSize above
	putInt32(buf[4:8], id)
	putInt32(buf[8:12], typ)
	buf = append(buf, body...)
	buf = append(buf, 0, 0)
	for len(buf) > 0 {
		n, err := w.Write(buf)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		buf = buf[n:]
	}
	return nil
}

func readPacket(r io.Reader) (packet, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return packet{}, err
	}
	size := binary.LittleEndian.Uint32(hdr[:])
	if size < minPacketSize || size > maxPacketSize {
		return packet{}, fmt.Errorf("%w: packet size %d out of range", ErrProtocol, size)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return packet{}, err
	}
	if payload[len(payload)-1] != 0 || payload[len(payload)-2] != 0 {
		return packet{}, fmt.Errorf("%w: packet is not NUL-terminated", ErrProtocol)
	}
	return packet{
		id:   getInt32(payload[0:4]),
		typ:  getInt32(payload[4:8]),
		body: string(payload[8 : len(payload)-2]),
	}, nil
}

// putInt32 and getInt32 store a signed field in its two's-complement wire
// form; the bit pattern is the protocol's, so the conversion is intended.
func putInt32(b []byte, v int32) {
	binary.LittleEndian.PutUint32(b, uint32(v)) //nolint:gosec // two's-complement wire encoding
}

func getInt32(b []byte) int32 {
	return int32(binary.LittleEndian.Uint32(b)) //nolint:gosec // two's-complement wire encoding
}
