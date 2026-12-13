package agents_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

// End to end with the real hostd client.
func TestPairingWithTheRealClient(t *testing.T) {
	r := newPairRig(t, agents.Options{})
	announced := make(chan string, 1)
	got := make(chan string, 1)
	c := &agent.Client{URL: r.srv.URL, Hostname: "real-host"}
	go func() {
		cred, _ := c.Pair(t.Context(), func(code string, _ time.Duration) { announced <- code })
		got <- cred
	}()
	var code string
	select {
	case code = <-announced:
	case <-time.After(5 * time.Second):
		t.Fatal("no code announced")
	}
	if info, ok := r.svc.LookupPair(code); !ok || info.Hostname != "real-host" {
		t.Fatalf("lookup = %+v, %v", info, ok)
	}
	id, err := r.svc.ClaimPair(t.Context(), code, r.tenantID, "Real")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case cred := <-got:
		if !strings.HasPrefix(cred, id+".") {
			t.Fatalf("credential %q is not for agent %s", cred, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hostd never received the credential")
	}
}
