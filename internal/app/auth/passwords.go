package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Local account passwords are argon2id, the password-hash winner, with the
// parameters below. They are stored in the PHC string format, which records
// them alongside the salt, so they can be raised later without a migration:
// VerifyPassword reads the parameters from the stored string, not from these
// constants.
const (
	argonMemory  = 64 * 1024 // KiB, so 64 MiB per hash
	argonTime    = 3
	argonThreads = 2
	argonKeyLen  = 32
	argonSaltLen = 16

	// MinPasswordLen is the shortest password appd accepts. A length floor is
	// the one rule that reliably helps, and argon2id makes each guess costly.
	MinPasswordLen = 12
	// Username length bounds, in bytes after lower-casing.
	minUsernameLen = 3
	maxUsernameLen = 32
)

// ErrBadUsername and ErrWeakPassword are validation failures a person can fix,
// so the caller may say which rule was broken.
var (
	ErrBadUsername  = errors.New("username must be 3 to 32 characters of a-z, 0-9, _ . -")
	ErrWeakPassword = fmt.Errorf("password must be at least %d characters", MinPasswordLen)
)

// NormalizeUsername lower-cases and validates a username. Local subjects are
// always the normalized form, so Alice, alice and ALICE are one account.
func NormalizeUsername(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if len(name) < minUsernameLen || len(name) > maxUsernameLen || !validUsername(name) {
		return "", ErrBadUsername
	}
	return name, nil
}

// validUsername reports whether name is already only the allowed characters:
// a-z, 0-9, underscore, dot and hyphen.
const usernameAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789_.-"

func validUsername(name string) bool {
	// IndexFunc returns -1 when every rune is in the alphabet. Trim cannot be
	// used here: it would also accept a name with a leading or trailing
	// character it stripped, losing the check.
	return strings.IndexFunc(name, func(r rune) bool {
		return !strings.ContainsRune(usernameAlphabet, r)
	}) < 0
}

// ValidatePassword applies the one rule appd enforces on a password. Length is
// counted in characters, so a short string of multi-byte letters is refused.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLen {
		return ErrWeakPassword
	}
	return nil
}

// GeneratePassword returns a 20-character password drawn from crypto/rand. 15
// random bytes encode to exactly 20 base64url characters, so every position is
// unbiased and the result is 120 bits of entropy.
func GeneratePassword() (string, error) {
	raw := make([]byte, 15)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// HashPassword returns the argon2id PHC string for password.
// hashSlots bounds how many argon2id computations run at once. Each one takes
// argonMemory of RAM, and anonymous visitors can start them (sign-in, the
// first-account form), so a burst of requests must queue instead of
// exhausting memory.
var hashSlots = make(chan struct{}, 4)

// idKey is argon2.IDKey, run in one of hashSlots.
func idKey(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	return argon2.IDKey(password, salt, time, memory, threads, keyLen)
}

func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := idKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return encodePHC(passwordParams{
		memory: argonMemory, time: argonTime, threads: argonThreads,
		salt: salt, hash: sum,
	}), nil
}

// passwordParams is one parsed PHC string: the parameters and salt needed to
// recompute the hash, and the stored hash to compare against.
type passwordParams struct {
	memory, time uint32
	threads      uint8
	salt, hash   []byte
}

// phcPrefix is the algorithm and version every string this package writes
// starts with.
const phcPrefix = "$argon2id$v=19$"

func encodePHC(p passwordParams) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("%sm=%d,t=%d,p=%d$%s$%s", phcPrefix,
		p.memory, p.time, p.threads, b64.EncodeToString(p.salt), b64.EncodeToString(p.hash))
}

// parsePHC parses the PHC string this package writes. It accepts the argon2id
// parameters in the documented order and nothing else, so a stored hash cannot
// smuggle in a weaker cost.
func parsePHC(phc string) (passwordParams, error) {
	rest, ok := strings.CutPrefix(phc, phcPrefix)
	if !ok {
		return passwordParams{}, errors.New("password hash is not an argon2id PHC string")
	}
	parts := strings.Split(rest, "$")
	if len(parts) != 3 {
		return passwordParams{}, errors.New("password hash must have parameters, salt and hash")
	}
	params, err := parseParams(parts[0])
	if err != nil {
		return passwordParams{}, err
	}
	if params.salt, err = decodeField(parts[1], "salt"); err != nil {
		return passwordParams{}, err
	}
	if params.hash, err = decodeField(parts[2], "hash"); err != nil {
		return passwordParams{}, err
	}
	return params, nil
}

// parseParams reads "m=N,t=N,p=N".
func parseParams(s string) (passwordParams, error) {
	var p passwordParams
	if _, err := fmt.Sscanf(s, "m=%d,t=%d,p=%d", &p.memory, &p.time, &p.threads); err != nil {
		return passwordParams{}, fmt.Errorf("password hash parameters: %w", err)
	}
	if p.memory == 0 || p.time == 0 || p.threads == 0 {
		return passwordParams{}, errors.New("password hash parameters must be positive")
	}
	return p, nil
}

// maxHashBytes bounds a decoded salt or hash, so a stored value can never ask
// argon2 for an absurd key length.
const maxHashBytes = 64

// decodeField decodes one base64 field, which must not be empty.
func decodeField(s, what string) ([]byte, error) {
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil || len(b) == 0 || len(b) > maxHashBytes {
		return nil, fmt.Errorf("password hash %s is not base64", what)
	}
	return b, nil
}

// VerifyPassword reports whether password matches the stored PHC string. The
// comparison is constant-time, and the parameters come from the stored string,
// so an old hash keeps verifying after the defaults change.
func VerifyPassword(password, phc string) (bool, error) {
	p, err := parsePHC(phc)
	if err != nil {
		return false, err
	}
	got := idKey([]byte(password), p.salt, p.time, p.memory, p.threads, uint32(len(p.hash))) //nolint:gosec // G115: decodeField bounds the hash to maxHashBytes

	return subtle.ConstantTimeCompare(got, p.hash) == 1, nil
}

// dummyHash is verified when a username is unknown, so a failed sign-in costs
// the same time whether the account exists or not. It is built once.
var dummyHash = sync.OnceValues(func() (string, error) {
	return HashPassword("appd-timing-equalizer-not-a-real-password")
})

// burnPasswordCheck spends the time one password verification takes, so the
// unknown-username path is not measurably faster than a wrong password.
func burnPasswordCheck(password string) {
	phc, err := dummyHash()
	if err != nil {
		return
	}
	_, _ = VerifyPassword(password, phc)
}
