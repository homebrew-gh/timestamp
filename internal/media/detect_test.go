package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectBytesAndMismatchFallback(t *testing.T) {
	dir := t.TempDir()

	// Real JPEG
	jpg := filepath.Join(dir, "photo.jpg")
	_ = os.WriteFile(jpg, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, 0o600)
	ct, disp, err := SafeContentTypeForPath(jpg, "media")
	if err != nil || ct != "image/jpeg" || disp != "" {
		t.Fatalf("valid jpg: ct=%q disp=%q err=%v", ct, disp, err)
	}

	// HTML/SVG disguised as .jpg -> octet-stream + attachment
	svg := filepath.Join(dir, "evil.jpg")
	_ = os.WriteFile(svg, []byte(`<svg onload="alert(1)"></svg>`), 0o600)
	ct, disp, err = SafeContentTypeForPath(svg, "media")
	if err != nil || ct != "application/octet-stream" || disp != `attachment; filename="media"` {
		t.Fatalf("svg disguised as jpg: ct=%q disp=%q err=%v", ct, disp, err)
	}

	// WebVTT check
	vtt := filepath.Join(dir, "captions.vtt")
	_ = os.WriteFile(vtt, []byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nhi\n"), 0o600)
	ct, disp, err = SafeContentTypeForPath(vtt, "vtt")
	if err != nil || ct != "text/vtt; charset=utf-8" || disp != "" {
		t.Fatalf("vtt: ct=%q disp=%q err=%v", ct, disp, err)
	}
}
