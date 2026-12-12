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

// GenerateCredential creates a fresh agent id, the SHA-256 of its secret, and
// the credential string "id.secret". It only generates; nothing is stored. The
// returned credential is the only copy of the secret, so it must be shown once
// and never logged.
func GenerateCredential() (id string, secretHash []byte, credential string, err error) {
	idRaw, secret := make([]byte, 8), make([]byte, secretBytes)
	if _, err = rand.Read(idRaw); err != nil {
		return "", nil, "", err
	}
	if _, err = rand.Read(secret); err != nil {
		return "", nil, "", err
	}
	id = hex.EncodeToString(idRaw)
	secretText := base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256([]byte(secretText))
	return id, hash[:], id + "." + secretText, nil
}

// Mint creates a credential for a VM with no tenant, as `appd agent mint`
// does. The returned string is the only copy of the secret: appd keeps its
// SHA-256, which is enough because the secret is 32 random bytes, so there is
// nothing to brute-force. Show it once.
func Mint(ctx context.Context, st Store, name string, now time.Time) (id, credential string, err error) {
	return MintForTenant(ctx, st, 0, name, now)
}

// MintForTenant creates a credential for a VM bound to tenantID (0 means no
// tenant) and stores it. Like Mint, the returned credential is the only copy
// of the secret and must be shown once.
func MintForTenant(ctx context.Context, st Store, tenantID int64, name string, now time.Time) (id, credential string, err error) {
	var hash []byte
	id, hash, credential, err = GenerateCredential()
	if err != nil {
		return "", "", err
	}
	a := store.Agent{ID: id, Name: name, SecretHash: hash, TenantID: tenantID, CreatedAt: now}
	if err = st.CreateAgent(ctx, a); err != nil {
		return "", "", fmt.Errorf("mint credential: %w", err)
	}
	return id, credential, nil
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
