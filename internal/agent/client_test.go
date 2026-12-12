package agent

import (
	"context"
	"testing"
	"time"
)

func TestBackoffGrowsCapsAndJitters(t *testing.T) {
	lo, hi := time.Second, 30*time.Second
	top := func(n int64) int64 { return n - 1 } // largest jitter
	zero := func(int64) int64 { return 0 }      // smallest jitter

	wantMax := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for attempt, ceiling := range wantMax {
		if got := Backoff(attempt, lo, hi, top); got != ceiling {
			t.Errorf("attempt %d, max jitter = %v, want %v", attempt, got, ceiling)
		}
		if got := Backoff(attempt, lo, hi, zero); got != ceiling/2 {
			t.Errorf("attempt %d, min jitter = %v, want %v", attempt, got, ceiling/2)
		}
	}
	if got := Backoff(1<<20, lo, hi, top); got != hi {
		t.Errorf("huge attempt = %v, want the cap %v", got, hi)
	}
}

func TestValidateURL(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://appd.example.com":         true,
		"http://127.0.0.1:8090":            true,
		"http://localhost:8090":            true,
		"http://[::1]:8090":                true,
		"http://appd.example.com":          false,
		"http://10.0.0.5:8090":             false,
		"ftp://appd.example.com":           false,
		"https://user:pw@appd.example.com": false,
		"appd.example.com":                 false,
		"":                                 false,
	} {
		if err := ValidateURL(url); (err == nil) != ok {
			t.Errorf("ValidateURL(%q) = %v, want ok=%v", url, err, ok)
		}
	}
}

func TestRunRejectsUnusableConfig(t *testing.T) {
	for name, c := range map[string]*Client{
		"plain http off loopback": {URL: "http://appd.example.com", Credential: "x", Controller: nopController{}},
		"no credential":           {URL: "https://appd.example.com", Controller: nopController{}},
		"no controller":           {URL: "https://appd.example.com", Credential: "x"},
	} {
		if err := c.Run(context.Background()); err == nil {
			t.Errorf("%s: Run accepted it", name)
		}
	}
}
