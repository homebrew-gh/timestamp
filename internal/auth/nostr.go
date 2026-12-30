package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
)

const (
	nip98Kind           = 27235
	nip98ClockSkew      = 60 * time.Second
	nip98ReplayWindow   = 120 * time.Second
	maxReplayEntries    = 65536
	replaySweepInterval = 30 * time.Second
)

// ReplayCache prevents NIP-98 request replay within the active server process.
type ReplayCache struct {
	mu          sync.Mutex
	serverStart int64
	lastSweep   int64
	seen        map[string]int64 // event id -> expire unix sec
}

// NewReplayCache creates a ReplayCache anchored at serverStart.
func NewReplayCache(serverStart time.Time) *ReplayCache {
	return &ReplayCache{
		serverStart: serverStart.Unix(),
		seen:        make(map[string]int64),
	}
}

// CheckAndMark rejects events signed before serverStart or already seen within
// nip98ReplayWindow, recording evID until now + nip98ReplayWindow.
func (c *ReplayCache) CheckAndMark(evID string, createdAt int64, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if createdAt < c.serverStart {
		return fmt.Errorf("%w: nip-98 event predates current server start", ErrUnauthorized)
	}
	nowSec := now.Unix()
	if nowSec-c.lastSweep >= int64(replaySweepInterval.Seconds()) || len(c.seen) >= maxReplayEntries {
		for id, exp := range c.seen {
			if exp <= nowSec {
				delete(c.seen, id)
			}
		}
		c.lastSweep = nowSec
	}
	if exp, exists := c.seen[evID]; exists && exp > nowSec {
		return fmt.Errorf("%w: nip-98 event replay rejected", ErrUnauthorized)
	}
	if len(c.seen) >= maxReplayEntries {
		return fmt.Errorf("%w: replay cache full", ErrUnauthorized)
	}
	c.seen[evID] = nowSec + int64(nip98ReplayWindow.Seconds())
	return nil
}

// NormalizePubkey converts either an npub1... Bech32 string or a 64-character
// hex public key into canonical 64-character lowercase hex.
func NormalizePubkey(input string) (string, error) {
	s := strings.TrimSpace(input)
	if strings.HasPrefix(strings.ToLower(s), "npub1") {
		prefix, val, err := nip19.Decode(strings.ToLower(s))
		if err != nil || prefix != "npub" {
			return "", fmt.Errorf("%w: invalid npub", ErrValidation)
		}
		hexPK, ok := val.(string)
		if !ok {
			return "", fmt.Errorf("%w: invalid decoded npub", ErrValidation)
		}
		s = hexPK
	}
	s = strings.ToLower(s)
	if len(s) != 64 {
		return "", fmt.Errorf("%w: pubkey must be 64 hex chars or npub", ErrValidation)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("%w: invalid hex character in pubkey", ErrValidation)
		}
	}
	return s, nil
}

// EncodeNpub formats a 64-char hex pubkey as npub1...
func EncodeNpub(pubkeyHex string) (string, error) {
	return nip19.EncodePublicKey(pubkeyHex)
}

// VerifyNIP98StepUpEvent validates a NIP-98 (kind 27235) event used in X-TimeStamp-Step-Up:
// it requires exact u/method match, a non-empty single-use step_up challenge, and an explicit
// payload tag equal to sha256(bodyBytes) (including sha256("") when bodyBytes is empty).
func VerifyNIP98StepUpEvent(
	ev *nostr.Event,
	expectedURL string,
	expectedMethod string,
	bodyBytes []byte,
	now time.Time,
	replay *ReplayCache,
) (pubkey string, challenge string, err error) {
	return VerifyNIP98StepUpEventAnyURL(ev, []string{expectedURL}, expectedMethod, bodyBytes, now, replay)
}

func VerifyNIP98StepUpEventAnyURL(
	ev *nostr.Event,
	expectedURLs []string,
	expectedMethod string,
	bodyBytes []byte,
	now time.Time,
	replay *ReplayCache,
) (pubkey string, challenge string, err error) {
	if ev == nil {
		return "", "", fmt.Errorf("%w: missing nip-98 event", ErrUnauthorized)
	}
	if ev.Kind != nip98Kind {
		return "", "", fmt.Errorf("%w: expected kind %d, got %d", ErrUnauthorized, nip98Kind, ev.Kind)
	}
	diff := now.Sub(ev.CreatedAt.Time())
	if diff < 0 {
		diff = -diff
	}
	if diff > nip98ClockSkew {
		return "", "", fmt.Errorf("%w: nip-98 created_at outside 60s window", ErrUnauthorized)
	}
	pk, err := NormalizePubkey(ev.PubKey)
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid pubkey", ErrUnauthorized)
	}
	if ev.ID != ev.GetID() {
		return "", "", fmt.Errorf("%w: event id mismatch", ErrUnauthorized)
	}
	ok, err := ev.CheckSignature()
	if err != nil || !ok {
		return "", "", fmt.Errorf("%w: invalid schnorr signature", ErrUnauthorized)
	}

	var uTag, methodTag, payloadTag, challengeTag string
	for _, tag := range ev.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "u":
			uTag = tag[1]
		case "method":
			methodTag = tag[1]
		case "payload":
			payloadTag = tag[1]
		case "challenge":
			challengeTag = tag[1]
		}
	}
	if !urlsMatchAny(uTag, expectedURLs) {
		return "", "", fmt.Errorf("%w: nip-98 u tag mismatch", ErrUnauthorized)
	}
	if !strings.EqualFold(methodTag, expectedMethod) {
		return "", "", fmt.Errorf("%w: nip-98 method tag mismatch", ErrUnauthorized)
	}
	if strings.TrimSpace(challengeTag) == "" {
		return "", "", fmt.Errorf("%w: step-up event requires challenge tag", ErrUnauthorized)
	}
	sum := sha256.Sum256(bodyBytes)
	wantHash := hex.EncodeToString(sum[:])
	if !strings.EqualFold(payloadTag, wantHash) {
		return "", "", fmt.Errorf("%w: step-up event requires payload hash", ErrUnauthorized)
	}
	if replay != nil {
		if err := replay.CheckAndMark(ev.ID, int64(ev.CreatedAt), now); err != nil {
			return "", "", err
		}
	}
	return pk, challengeTag, nil
}

// VerifyNIP98Event validates a NIP-98 (kind 27235) HTTP auth event locally
// with zero relay connections.
func VerifyNIP98Event(
	ev *nostr.Event,
	expectedURL string,
	expectedMethod string,
	bodyBytes []byte,
	expectedChallenge string,
	now time.Time,
	replay *ReplayCache,
) (string, error) {
	return VerifyNIP98EventAnyURL(ev, []string{expectedURL}, expectedMethod, bodyBytes, expectedChallenge, now, replay)
}

// VerifyNIP98EventAnyURL validates a NIP-98 (kind 27235) HTTP auth event locally
// against any configured server URL (PublicURL or AlsoURLs), with zero relay connections.
func VerifyNIP98EventAnyURL(
	ev *nostr.Event,
	expectedURLs []string,
	expectedMethod string,
	bodyBytes []byte,
	expectedChallenge string,
	now time.Time,
	replay *ReplayCache,
) (string, error) {
	if ev == nil {
		return "", fmt.Errorf("%w: missing nip-98 event", ErrUnauthorized)
	}
	if ev.Kind != nip98Kind {
		return "", fmt.Errorf("%w: expected kind %d, got %d", ErrUnauthorized, nip98Kind, ev.Kind)
	}

	diff := now.Sub(ev.CreatedAt.Time())
	if diff < 0 {
		diff = -diff
	}
	if diff > nip98ClockSkew {
		return "", fmt.Errorf("%w: nip-98 created_at outside 60s window", ErrUnauthorized)
	}

	pubkey, err := NormalizePubkey(ev.PubKey)
	if err != nil {
		return "", fmt.Errorf("%w: invalid pubkey", ErrUnauthorized)
	}

	if ev.ID != ev.GetID() {
		return "", fmt.Errorf("%w: event id mismatch", ErrUnauthorized)
	}
	ok, err := ev.CheckSignature()
	if err != nil || !ok {
		return "", fmt.Errorf("%w: invalid schnorr signature", ErrUnauthorized)
	}

	var uTag, methodTag, payloadTag, challengeTag string
	for _, tag := range ev.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "u":
			uTag = tag[1]
		case "method":
			methodTag = tag[1]
		case "payload":
			payloadTag = tag[1]
		case "challenge":
			challengeTag = tag[1]
		}
	}

	if !urlsMatchAny(uTag, expectedURLs) {
		return "", fmt.Errorf("%w: nip-98 u tag mismatch", ErrUnauthorized)
	}
	if !strings.EqualFold(methodTag, expectedMethod) {
		return "", fmt.Errorf("%w: nip-98 method tag %q does not match %q", ErrUnauthorized, methodTag, expectedMethod)
	}

	if expectedChallenge != "" {
		if challengeTag != expectedChallenge {
			return "", fmt.Errorf("%w: challenge mismatch", ErrUnauthorized)
		}
	} else {
		// Per-request API auth: enforce payload hash whenever a body is present,
		// and enforce one-time replay protection.
		if len(bodyBytes) > 0 || payloadTag != "" {
			sum := sha256.Sum256(bodyBytes)
			wantHash := hex.EncodeToString(sum[:])
			if !strings.EqualFold(payloadTag, wantHash) {
				return "", fmt.Errorf("%w: nip-98 payload hash mismatch", ErrUnauthorized)
			}
		}
		if replay != nil {
			if err := replay.CheckAndMark(ev.ID, int64(ev.CreatedAt), now); err != nil {
				return "", err
			}
		}
	}

	return pubkey, nil
}

func urlsMatchAny(signedURL string, expectedURLs []string) bool {
	for _, eu := range expectedURLs {
		if urlsMatch(signedURL, eu) {
			return true
		}
	}
	return false
}

func urlsMatch(signedURL, expectedURL string) bool {
	if signedURL == "" || expectedURL == "" {
		return false
	}
	su, err1 := url.Parse(signedURL)
	eu, err2 := url.Parse(expectedURL)
	if err1 != nil || err2 != nil {
		return false
	}
	// Must-Fix #2: require absolute URL with explicit scheme + host; never accept
	// relative u tags or hostless comparisons.
	if !su.IsAbs() || su.Host == "" || !eu.IsAbs() || eu.Host == "" {
		return false
	}
	return strings.EqualFold(su.Scheme, eu.Scheme) &&
		strings.EqualFold(su.Host, eu.Host) &&
		su.Path == eu.Path &&
		su.RawQuery == eu.RawQuery
}
