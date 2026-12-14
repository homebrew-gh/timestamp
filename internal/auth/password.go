package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory  = 64 * 1024
	argonTime    = 3
	argonThreads = 2
	argonKeyLen  = 32
	saltLen      = 16
)

var (
	argon2Sem         = make(chan struct{}, 4)
	Argon2WaitTimeout = 10 * time.Second
	dummyPasswordHash string
)

func acquireArgon2Slot() error {
	if Argon2WaitTimeout <= 0 {
		select {
		case argon2Sem <- struct{}{}:
			return nil
		default:
			return ErrServiceBusy
		}
	}
	t := time.NewTimer(Argon2WaitTimeout)
	defer t.Stop()
	select {
	case argon2Sem <- struct{}{}:
		return nil
	case <-t.C:
		return ErrServiceBusy
	}
}

func init() {
	// Precompute a valid PHC hash so LoginPassword performs equal argon2 work
	// on unknown/unclaimed accounts (Should-Fix timing oracle).
	dummyPasswordHash, _ = HashPassword("timestamp-dummy-timing-guard-2026")
}

// HashPassword derives a PHC-formatted argon2id hash for password.
func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", fmt.Errorf("%w: password must be at least 8 characters", ErrValidation)
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	if err := acquireArgon2Slot(); err != nil {
		return "", err
	}
	sum := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	<-argon2Sem
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemory,
		argonTime,
		argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(sum),
	), nil
}

// VerifyPassword checks password against a PHC-formatted argon2id hash.
func VerifyPassword(password, encoded string) bool {
	ok, _ := VerifyPasswordChecked(password, encoded)
	return ok
}

// VerifyPasswordChecked checks password against a PHC-formatted argon2id hash and
// returns ErrServiceBusy if the argon2 concurrency slot times out (C10).
func VerifyPasswordChecked(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, nil
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, nil
	}
	var mem uint32
	var iter uint32
	var par uint8
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return false, nil
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return false, nil
		}
		switch k {
		case "m":
			mem = uint32(n)
		case "t":
			iter = uint32(n)
		case "p":
			par = uint8(n)
		default:
			return false, nil
		}
	}
	if mem == 0 || iter == 0 || par == 0 {
		return false, nil
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, nil
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false, nil
	}
	if err := acquireArgon2Slot(); err != nil {
		return false, err
	}
	got := argon2.IDKey([]byte(password), salt, iter, mem, par, uint32(len(want)))
	<-argon2Sem
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// GenerateOpaqueToken returns a random URL-safe bearer token and its hex SHA-256 hash.
func GenerateOpaqueToken() (raw string, hashHex string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("generate token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b[:])
	return raw, HashToken(raw), nil
}

// HashToken returns the lowercase hex SHA-256 hash of a raw token string.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// RandomHex generates byteLen random bytes encoded as lowercase hex.
func RandomHex(byteLen int) (string, error) {
	if byteLen <= 0 {
		return "", errors.New("byteLen must be positive")
	}
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
