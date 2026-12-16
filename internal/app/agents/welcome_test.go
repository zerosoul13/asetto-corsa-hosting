package agents_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

func TestAppdTellsHostdItsPublicURL(t *testing.T) {
	for name, tc := range map[string]struct {
		public string
		want   string
	}{
		"set":     {public: "http://localhost:8190", want: "http://localhost:8190"},
		"trimmed": {public: "https://portal.example/", want: "https://portal.example"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, agents.Options{Heartbeat: time.Hour, PublicURL: tc.public})
			var mu sync.Mutex
			var got []string
			r.connect(t, func(c *agent.Client) {
				c.OnPortal = func(u string) {
					mu.Lock()
					got = append(got, u)
					mu.Unlock()
				}
			})
			eventually(t, "hostd to learn the public URL", func() bool {
				mu.Lock()
				defer mu.Unlock()
				return slices.Equal(got, []string{tc.want})
			})
		})
	}
}

// An older hostd reads frames it does not know and skips them; the welcome
// must still decode as a plain frame, and appd must keep answering heartbeats.
func TestWelcomeIsTheFirstFrameAndTheChannelCarriesOn(t *testing.T) {
	r := newRig(t, agents.Options{Heartbeat: time.Hour, PublicURL: "http://localhost:8190"})
	status, rw := dial(t, r.srv.URL, r.cred)
	if status != 101 {
		t.Fatalf("status = %d", status)
	}
	codec := agent.NewCodec(rw, rw)
	first, err := codec.Read()
	if err != nil || first.Type != agent.TypeWelcome || first.PublicURL != "http://localhost:8190" {
		t.Fatalf("first frame = %+v, %v", first, err)
	}
	if err := codec.Write(agent.Frame{Type: agent.TypeHeartbeat}); err != nil {
		t.Fatal(err)
	}
	if ack, err := codec.Read(); err != nil || ack.Type != agent.TypeAck {
		t.Fatalf("after the welcome, a heartbeat got %+v, %v", ack, err)
	}
}

// An appd with no -public-url sends no welcome: the first frame hostd sees is
// the ack to its heartbeat, as before.
func TestNoWelcomeWithoutAPublicURL(t *testing.T) {
	r := newRig(t, agents.Options{Heartbeat: time.Hour})
	_, rw := dial(t, r.srv.URL, r.cred)
	codec := agent.NewCodec(rw, rw)
	if err := codec.Write(agent.Frame{Type: agent.TypeHeartbeat}); err != nil {
		t.Fatal(err)
	}
	if f, err := codec.Read(); err != nil || f.Type != agent.TypeAck {
		t.Fatalf("first frame = %+v, %v; want the heartbeat's ack", f, err)
	}
}
