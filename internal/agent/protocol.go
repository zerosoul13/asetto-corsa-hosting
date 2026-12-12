// Package agent is the protocol of the agent channel: the one authenticated
// connection a hostd opens to appd. Status and heartbeats flow up, commands
// flow down. The package also holds the hostd side that keeps the connection.
//
// Transport: hostd sends an HTTP/1.1 request with "Upgrade: asetto-agent/1"
// and its credential as a Bearer token; appd answers 101 and both sides then
// exchange newline-delimited JSON frames on that one connection. The VM's
// identity comes from the credential, never from a frame.
package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	// Protocol is the Upgrade token that names this protocol and its version.
	Protocol = "asetto-agent/1"
	// Path is where appd serves the channel.
	Path = "/agent/v1/connect"
	// MaxFrameBytes bounds one frame so a peer cannot exhaust memory.
	MaxFrameBytes = 64 << 10
	// MaxIDLen bounds a command id.
	MaxIDLen = 64
)

// Frame types. Up (hostd to appd): heartbeat, status, result. Down: command, ack.
const (
	TypeHeartbeat = "heartbeat"
	TypeStatus    = "status"
	TypeResult    = "result"
	TypeCommand   = "command"
	TypeAck       = "ack"
)

// Command actions.
const (
	ActionStart = "start"
	ActionStop  = "stop"
)

// Frame is the one message shape; Type decides which fields matter.
type Frame struct {
	Type    string `json:"type"`
	ID      string `json:"id,omitempty"`      // command and result: correlates the two
	Action  string `json:"action,omitempty"`  // command
	State   string `json:"state,omitempty"`   // status: the lifecycle state name
	OK      bool   `json:"ok,omitempty"`      // result: the supervisor accepted the command
	Outcome string `json:"outcome,omitempty"` // result: Applied, NoOp or Rejected
	Error   string `json:"error,omitempty"`   // result: why it was not accepted
}

// ErrFrameTooLarge means a peer sent a frame over MaxFrameBytes.
var ErrFrameTooLarge = errors.New("agent: frame too large")

// Codec reads and writes frames. Write is safe for concurrent use; Read is for
// one goroutine.
type Codec struct {
	scan *bufio.Scanner
	mu   sync.Mutex
	w    io.Writer
}

// NewCodec returns a Codec over r and w. Either may be nil if unused.
func NewCodec(r io.Reader, w io.Writer) *Codec {
	c := &Codec{w: w}
	if r != nil {
		c.scan = bufio.NewScanner(r)
		c.scan.Buffer(make([]byte, 0, 4096), MaxFrameBytes)
	}
	return c
}

// Read returns the next frame, or the error that ended the stream.
func (c *Codec) Read() (Frame, error) {
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return Frame{}, ErrFrameTooLarge
			}
			return Frame{}, err
		}
		return Frame{}, io.EOF
	}
	var f Frame
	if err := json.Unmarshal(c.scan.Bytes(), &f); err != nil {
		return Frame{}, fmt.Errorf("agent: bad frame: %w", err)
	}
	if f.Type == "" {
		return Frame{}, errors.New("agent: frame has no type")
	}
	return f, nil
}

// Write sends one frame in a single Write call.
func (c *Codec) Write(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > MaxFrameBytes {
		return ErrFrameTooLarge
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.w.Write(b)
	return err
}
