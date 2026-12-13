package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	// maxCredentialBytes bounds the credential hostd accepts and stores.
	maxCredentialBytes = 512
	// pairGrace is how long past the announced validity hostd waits for appd
	// to say "expired" before it gives up on the connection itself.
	pairGrace = 30 * time.Second
)

// Pair asks appd for a pairing code, calls announce with it and how long it is
// valid, and waits for someone to claim it. It returns the credential. A
// code that expires, or a connection that drops, starts over with backoff
// until ctx ends. The credential is never logged. Only URL (and optionally
// Hostname) are required; Credential and Controller are not used.
func (c *Client) Pair(ctx context.Context, announce func(code string, valid time.Duration)) (string, error) {
	if err := ValidateURL(c.URL); err != nil {
		return "", err
	}
	c.setDefaults()
	for attempt := 0; ; attempt++ {
		cred, fresh, err := c.pairOnce(ctx, announce)
		if cred != "" {
			return cred, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if fresh {
			attempt = 0 // an expiry is routine, not a failure
		}
		wait := Backoff(attempt, c.MinBackoff, c.MaxBackoff, c.rnd)
		c.Log.Warn("pairing session ended", "error", err, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(wait):
		}
	}
}

// pairOnce runs one pairing connection. fresh reports that appd issued a code,
// so the failure that ended it is not a reason to back off further.
func (c *Client) pairOnce(ctx context.Context, announce func(string, time.Duration)) (cred string, fresh bool, err error) {
	hdr := http.Header{}
	if h := strings.TrimSpace(c.Hostname); h != "" {
		hdr.Set(HostnameHeader, h)
	}
	rwc, err := c.upgrade(ctx, PairPath, PairProtocol, hdr)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = rwc.Close() }()
	defer context.AfterFunc(ctx, func() { _ = rwc.Close() })()
	return readPairFrames(rwc, announce)
}

// readPairFrames follows the conversation: a code, then a credential or an
// expiry. It closes rwc itself if appd stays silent long past the code's
// announced validity.
func readPairFrames(rwc io.ReadWriteCloser, announce func(string, time.Duration)) (cred string, fresh bool, err error) {
	scan := bufio.NewScanner(rwc)
	scan.Buffer(make([]byte, 0, 512), MaxPairFrameBytes)
	for scan.Scan() {
		f, derr := decodePairFrame(scan.Bytes())
		if derr != nil {
			return "", fresh, derr
		}
		if f.Type == PairTypeCredential {
			return f.Credential, fresh, nil
		}
		if f.Type == PairTypeExpired {
			return "", true, errors.New("pairing code expired")
		}
		if fresh {
			return "", fresh, errors.New("agent: appd sent a second pairing code")
		}
		fresh = true
		valid := time.Duration(f.ExpiresIn) * time.Second
		announce(f.Code, valid)
		defer time.AfterFunc(valid+pairGrace, func() { _ = rwc.Close() }).Stop()
	}
	if err = scan.Err(); err != nil {
		return "", fresh, err
	}
	return "", fresh, errors.New("appd closed the pairing connection")
}

// decodePairFrame parses and checks one frame from appd.
func decodePairFrame(b []byte) (PairFrame, error) {
	var f PairFrame
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("agent: bad pairing frame: %w", err)
	}
	var ok bool
	switch f.Type {
	case PairTypeCode:
		ok = codeShaped(f.Code, f.ExpiresIn)
	case PairTypeCredential:
		ok = credentialShaped(f.Credential)
	case PairTypeExpired:
		ok = true
	}
	if !ok {
		return f, fmt.Errorf("agent: appd sent an unusable pairing frame of type %q", f.Type)
	}
	return f, nil
}

// codeShaped reports whether a code and its validity (seconds) are usable.
func codeShaped(code string, expiresIn int) bool {
	return code != "" && len(code) <= 32 && expiresIn > 0 && expiresIn <= 3600
}

// credentialShaped reports whether s looks like "id.secret": bounded, with no
// whitespace or control characters, so it is safe to write to a file.
func credentialShaped(s string) bool {
	if s == "" || len(s) > maxCredentialBytes || !strings.Contains(s, ".") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
