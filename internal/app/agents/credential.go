package agents

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const secretBytes = 32

// Mint creates a credential for a VM. The returned string is the only copy of
// the secret: appd keeps its SHA-256, which is enough because the secret is 32
// random bytes, so there is nothing to brute-force. Show it once.
func Mint(ctx context.Context, st Store, name string, now time.Time) (id, credential string, err error) {
	idRaw, secret := make([]byte, 8), make([]byte, secretBytes)
	if _, err = rand.Read(idRaw); err != nil {
		return "", "", err
	}
	if _, err = rand.Read(secret); err != nil {
		return "", "", err
	}
	id = hex.EncodeToString(idRaw)
	secretText := base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256([]byte(secretText))
	if err = st.CreateAgent(ctx, store.Agent{ID: id, Name: name, SecretHash: hash[:], CreatedAt: now}); err != nil {
		return "", "", fmt.Errorf("mint credential: %w", err)
	}
	return id, id + "." + secretText, nil
}

// verify returns the agent id when credential belongs to an existing,
// unrevoked agent. The id half only selects the record; the identity a
// connection gets is the record's, and the secret is compared in constant time.
func verify(ctx context.Context, st Store, credential string) (string, bool) {
	id, secretText, ok := strings.Cut(credential, ".")
	if !ok || id == "" || secretText == "" {
		return "", false
	}
	a, err := st.AgentByID(ctx, id)
	stored := a.SecretHash
	if err != nil {
		stored = make([]byte, sha256.Size) // still compare, so a miss costs the same
	}
	got := sha256.Sum256([]byte(secretText))
	match := subtle.ConstantTimeCompare(got[:], stored) == 1
	return a.ID, err == nil && match && !a.Revoked
}
