package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLimitedBufferCapsOutput(t *testing.T) {
	lb := &limitedBuffer{max: 10}
	n, err := lb.Write([]byte("123456"))
	if err != nil || n != 6 {
		t.Fatalf("write 1: n=%d err=%v", n, err)
	}
	n, err = lb.Write([]byte("7890abcdef"))
	if err != nil || n != 10 {
		t.Fatalf("write 2: n=%d err=%v", n, err)
	}
	if got := lb.String(); got != "1234567890" {
		t.Fatalf("got %q, want %q", got, "1234567890")
	}
}

func TestGenerateThumbnailRejectsOversizedPNG(t *testing.T) {
	var buf bytes.Buffer
	// PNG signature
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	// IHDR chunk claiming 20000 x 20000 (400M pixels > 100M maxThumbPixels)
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], 20000)
	binary.BigEndian.PutUint32(ihdr[4:8], 20000)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...)))
	buf.Write(crcBuf[:])

	dir := t.TempDir()
	inPath := filepath.Join(dir, "bomb.png")
	if err := os.WriteFile(inPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	err := GenerateThumbnail(context.Background(), dir, "bomb.png", "image", 400, filepath.Join(dir, "out.jpg"))
	if err == nil || !strings.Contains(err.Error(), "exceed limit") {
		t.Fatalf("expected oversized image rejection, got: %v", err)
	}
}
