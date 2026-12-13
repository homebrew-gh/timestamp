package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLayoutSingleFilesystemAndServerKey(t *testing.T) {
	dir := t.TempDir()

	if err := EnsureLayout(dir); err != nil {
		t.Fatalf("EnsureLayout: %v", err)
	}
	if err := CheckSingleFilesystem(dir); err != nil {
		t.Fatalf("CheckSingleFilesystem: %v", err)
	}

	k1, err := EnsureServerKey(dir)
	if err != nil {
		t.Fatalf("EnsureServerKey (create): %v", err)
	}
	if len(k1) != ServerKeySize {
		t.Fatalf("expected %d-byte key, got %d", ServerKeySize, len(k1))
	}

	info, err := os.Stat(filepath.Join(dir, "secrets", "server.key"))
	if err != nil {
		t.Fatalf("stat server.key: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", info.Mode().Perm())
	}

	k2, err := EnsureServerKey(dir)
	if err != nil {
		t.Fatalf("EnsureServerKey (reload): %v", err)
	}
	if !bytes.Equal(k1, k2) {
		t.Fatalf("expected reloaded server.key to match created key")
	}
}
