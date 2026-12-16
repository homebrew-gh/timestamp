package outbound

import (
	"net/http"
	"testing"
	"time"
)

// A Whisper-style server sends no response headers until the transcript is done,
// so a long-running client (transcription, 10 min) must not be cut off by the
// 15 s header timeout that short requests use. Short requests keep 15 s.
// Found when a 10 s voice note on CPU Whisper failed with "timeout awaiting
// response headers" (PHASE3_PROPOSALS.md E8).
func TestHeaderTimeoutFollowsLongRequestTimeout(t *testing.T) {
	cases := []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{"default request", 0, DefaultResponseHeader},
		{"short request", DefaultRequestTimeout, DefaultResponseHeader},
		{"transcription", DefaultTranscribeTimeout, DefaultTranscribeTimeout},
	}
	for _, c := range cases {
		cl := NewClient(Policy{Timeout: c.timeout})
		tr, ok := cl.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("%s: transport is %T, want *http.Transport", c.name, cl.Transport)
		}
		if tr.ResponseHeaderTimeout != c.want {
			t.Errorf("%s: ResponseHeaderTimeout = %v, want %v", c.name, tr.ResponseHeaderTimeout, c.want)
		}
	}
}
