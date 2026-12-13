package agents

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"testing"
	"time"
)

func TestPendingPairsHoldOnlyAKeyedHashOfTheCode(t *testing.T) {
	s := New(nil, Options{})
	_, code, err := s.pairs.add(PendingPair{SourceIP: "203.0.113.5"}, "203.0.113.5", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.ReplaceAll(code, "-", "")
	// The registry is keyed by the hash; the clear code is only in the
	// connection's own frame, never in the shared maps.
	for key, pp := range s.pairs.byHash {
		if bytes.Contains(key[:], []byte(raw)) || pp.hash != key {
			t.Fatal("registry key is not the hash")
		}
		if strings.Contains(pp.info.Hostname+pp.info.SourceIP, raw) {
			t.Fatal("code in info")
		}
		plain := sha256.Sum256([]byte(raw))
		if key == plain {
			t.Fatal("registry key is an unkeyed SHA-256 of the code; it must be keyed so a memory dump cannot be brute-forced offline")
		}
		if key != s.pairs.hash(raw) {
			t.Fatal("registry key does not match the keyed hash")
		}
	}
}
