// Package semantic implements search by meaning (SCHEMA.md §11.10): the
// passages an entry's text is split into, the client for an OpenAI-compatible
// embeddings service, the disposable vector cache, and ranking.
package semantic

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Passage window (SCHEMA §11.10): 200 words, each starting 160 after the last.
const (
	PassageWords = 200
	PassageStep  = 160
)

// SourceText joins an entry's searchable parts in the order §11.10 names,
// leaving out blank ones.
func SourceText(title, caption, body, transcript, location, tags string) string {
	parts := make([]string, 0, 6)
	for _, p := range []string{title, caption, body, transcript, location, tags} {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// Passages splits text on whitespace into overlapping word windows. Each
// passage is its words joined by single spaces. Blank text has no passages.
func Passages(text string) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	if len(words) <= PassageWords {
		return []string{strings.Join(words, " ")}
	}
	var out []string
	for start := 0; ; start += PassageStep {
		end := start + PassageWords
		if end >= len(words) {
			out = append(out, strings.Join(words[start:], " "))
			break
		}
		out = append(out, strings.Join(words[start:end], " "))
	}
	return out
}

// SHA256Hex is the hex SHA-256 of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
