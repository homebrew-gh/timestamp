package media

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SniffMaxBytes is enough bytes to detect every media type in SCHEMA.md §10.6.
const SniffMaxBytes = 4096

// AllowedUploadExtensions is the exact allowlist from SCHEMA.md §10.3.
var AllowedUploadExtensions = map[string]bool{
	"jpg":  true,
	"jpeg": true,
	"png":  true,
	"webp": true,
	"heic": true,
	"mp4":  true,
	"mov":  true,
	"webm": true,
	"m4a":  true,
	"mp3":  true,
	"wav":  true,
	"ogg":  true,
	"opus": true,
	"flac": true,
	"age":  true,
}

// extToAllowedMIMEs defines exact magic-byte agreement per SCHEMA.md §10.3 and §10.6.
var extToAllowedMIMEs = map[string]map[string]bool{
	"jpg":  {"image/jpeg": true},
	"jpeg": {"image/jpeg": true},
	"png":  {"image/png": true},
	"webp": {"image/webp": true},
	"heic": {"image/heic": true},
	"mp4":  {"video/mp4": true, "audio/mp4": true},
	"mov":  {"video/quicktime": true, "video/mp4": true},
	"webm": {"video/webm": true, "video/x-matroska": true},
	"m4a":  {"audio/mp4": true, "video/mp4": true},
	"mp3":  {"audio/mpeg": true},
	"wav":  {"audio/wav": true},
	"ogg":  {"audio/ogg": true, "application/ogg": true},
	"opus": {"audio/ogg": true, "audio/opus": true, "application/ogg": true},
	"flac": {"audio/flac": true},
	"age":  {"application/octet-stream": true},
}

// DetectFile sniffs up to SniffMaxBytes from path to determine the canonical MIME type
// using the fixed magic-byte table (never trusting HTTP Content-Type or stored MIME).
func DetectFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, SniffMaxBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", err
	}
	return DetectBytes(buf[:n]), nil
}

// DetectBytes matches raw file header bytes against the fixed §10.6 table.
func DetectBytes(b []byte) string {
	// Reject / classify active markup explicitly as unknown (never inline).
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '<' {
		low := strings.ToLower(string(trimmed[:min(len(trimmed), 256)]))
		if strings.Contains(low, "<svg") || strings.Contains(low, "<html") || strings.Contains(low, "<?xml") || strings.Contains(low, "<!doctype") || strings.Contains(low, "<script") {
			return "application/octet-stream"
		}
	}

	// JPEG: FF D8 FF
	if len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF {
		return "image/jpeg"
	}
	// PNG: 89 50 4E 47 0D 0A 1A 0A
	if len(b) >= 8 && bytes.Equal(b[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		return "image/png"
	}
	// WebP: RIFF....WEBP
	if len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	// WAV: RIFF....WAVE
	if len(b) >= 12 && bytes.Equal(b[:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WAVE")) {
		return "audio/wav"
	}
	// ISO BMFF (ftyp box): HEIC / MP4 / MOV / M4A
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		brand := string(b[8:12])
		brands := brand
		// Also inspect compatible brands starting at offset 16.
		if len(b) >= 20 {
			brands = string(b[8:min(len(b), 64)])
		}
		switch brand {
		case "heic", "heix", "hevc", "hevx", "mif1", "msf1":
			if brand == "mif1" || brand == "msf1" {
				if strings.Contains(brands, "heic") || strings.Contains(brands, "heix") {
					return "image/heic"
				}
			}
			return "image/heic"
		case "qt  ":
			return "video/quicktime"
		case "M4A ", "M4B ":
			return "audio/mp4"
		case "mp41", "mp42", "isom", "iso2", "avc1", "f4v ", "dash":
			return "video/mp4"
		default:
			if strings.Contains(brands, "heic") || strings.Contains(brands, "heix") {
				return "image/heic"
			}
			if strings.Contains(brands, "qt  ") {
				return "video/quicktime"
			}
			return "video/mp4"
		}
	}
	// WebM / Matroska EBML header: 1A 45 DF A3
	if len(b) >= 4 && bytes.Equal(b[:4], []byte{0x1A, 0x45, 0xDF, 0xA3}) {
		if bytes.Contains(b[:min(len(b), 64)], []byte("matroska")) {
			return "video/x-matroska"
		}
		return "video/webm"
	}
	// FLAC: fLaC
	if len(b) >= 4 && bytes.Equal(b[:4], []byte("fLaC")) {
		return "audio/flac"
	}
	// Ogg / Opus: OggS
	if len(b) >= 4 && bytes.Equal(b[:4], []byte("OggS")) {
		if len(b) >= 36 && bytes.Equal(b[28:36], []byte("OpusHead")) {
			return "audio/ogg"
		}
		return "audio/ogg"
	}
	// MP3: ID3 tag or MPEG-1/2 Layer III frame sync (FF FB / FF F3 / FF F2 / FF FA)
	if len(b) >= 3 && bytes.Equal(b[:3], []byte("ID3")) {
		return "audio/mpeg"
	}
	if len(b) >= 2 && b[0] == 0xFF && (b[1]&0xE0) == 0xE0 && (b[1]&0x06) == 0x02 {
		return "audio/mpeg"
	}
	return "application/octet-stream"
}

// CleanExtension returns the lowercase extension without leading dot.
func CleanExtension(filename string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(strings.TrimSpace(filename)), "."))
	return ext
}

// MatchesExtension reports whether filename/relpath's extension is in AllowedUploadExtensions
// and agrees with detectedMIME. For .age, any bytes are accepted (checked only for size).
func MatchesExtension(filenameOrRel, detectedMIME string) (ext string, ok bool) {
	ext = CleanExtension(filenameOrRel)
	if !AllowedUploadExtensions[ext] {
		return ext, false
	}
	if ext == "age" {
		return ext, true
	}
	allowed, exists := extToAllowedMIMEs[ext]
	if !exists {
		return ext, false
	}
	return ext, allowed[detectedMIME]
}

// SafeContentTypeForPath determines the safe Content-Type and Content-Disposition
// for serving a file on /api/v1/media/{id}/* per SCHEMA.md §10.6.
func SafeContentTypeForPath(absPath string, expectedKind string) (contentType string, disposition string, err error) {
	switch expectedKind {
	case "words":
		data, err := os.ReadFile(absPath)
		if err != nil {
			return "", "", err
		}
		var v any
		if json.Valid(data) && json.Unmarshal(data, &v) == nil {
			return "application/json; charset=utf-8", "", nil
		}
		return "application/octet-stream", `attachment; filename="media"`, nil
	case "vtt":
		f, err := os.Open(absPath)
		if err != nil {
			return "", "", err
		}
		buf := make([]byte, 512)
		n, rErr := io.ReadFull(f, buf)
		_ = f.Close()
		if rErr != nil && rErr != io.EOF && rErr != io.ErrUnexpectedEOF {
			return "", "", rErr
		}
		head := strings.TrimPrefix(string(buf[:n]), "\xEF\xBB\xBF")
		if strings.HasPrefix(head, "WEBVTT") && (len(head) == 6 || head[6] == '\n' || head[6] == '\r' || head[6] == ' ' || head[6] == '\t') {
			return "text/vtt; charset=utf-8", "", nil
		}
		return "application/octet-stream", `attachment; filename="media"`, nil
	default:
		detected, err := DetectFile(absPath)
		if err != nil {
			return "", "", err
		}
		ext := CleanExtension(absPath)
		if ext != "" && ext != "age" {
			if _, ok := MatchesExtension(absPath, detected); ok && detected != "application/octet-stream" {
				return detected, "", nil
			}
		}
		return "application/octet-stream", `attachment; filename="media"`, nil
	}
}

// DefaultMIMEForExt returns a canonical MIME string when an extension and bytes match.
func DefaultMIMEForExt(ext, detected string) string {
	switch ext {
	case "age":
		return "application/octet-stream"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "heic":
		return "image/heic"
	case "mp4":
		return "video/mp4"
	case "mov":
		return "video/quicktime"
	case "m4a":
		return "audio/mp4"
	case "webm":
		if detected == "video/x-matroska" {
			return "video/x-matroska"
		}
		return "video/webm"
	case "mp3":
		return "audio/mpeg"
	case "wav":
		return "audio/wav"
	case "ogg", "opus":
		return "audio/ogg"
	case "flac":
		return "audio/flac"
	default:
		return detected
	}
}
