package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const ServerKeySize = 32

// DefaultOTSCalendars lists the four default public OpenTimestamps calendars (SCHEMA.md §10.9).
var DefaultOTSCalendars = []string{
	"https://a.pool.opentimestamps.org",
	"https://b.pool.opentimestamps.org",
	"https://a.pool.eternitywall.com",
	"https://ots.btc.catallaxy.com",
}

// NormalizeOTSCalendars trims entries, drops blanks, and ensures bare hostnames have https://.
func NormalizeOTSCalendars(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		s := strings.TrimSpace(entry)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		out = append(out, strings.TrimRight(s, "/"))
	}
	return out
}

const DefaultTranscribeModel = "whisper-1"

// Config holds server and archive runtime configuration.
type Config struct {
	DataDir                  string
	Timezone                 string // PHASE4 P4-1: the server's home zone (IANA); empty = UTC
	ListenAddr               string
	PublicURL                string
	AlsoURLs                 []string // additional public URLs accepted for CSRF Origin and NIP-98 u checks (e.g. LAN, Tailscale, Tor)
	TrustProxy               bool
	TrustedProxies           []string
	DefaultArchiveSlug       string
	TranscribeURL            string
	TranscribeModel          string
	TranscribeLocal          bool
	AllowRemoteTranscription bool
	EmbedURL                 string   // §11.10: OpenAI-compatible embeddings service; empty = off
	EmbedModel               string   // default DefaultEmbedModel
	EmbedQueryPrefix         *string  // nil = the model's built-in prefix
	EmbedDocPrefix           *string  // nil = the model's built-in prefix
	EmbedMinScore            *float64 // nil = DefaultEmbedMinScore
	EmbedMargin              *float64 // nil = DefaultEmbedMargin
	OTSEnabled               bool
	OTSCalendars             []string
	OutboundAllowedHosts     []string
	SMTPHost                 string
	SMTPPort                 int
	SMTPUser                 string
	SMTPPass                 string
	SMTPFrom                 string
	UploadMaxBytes           int64
	UploadQuotaCount         int
	UploadQuotaBytes         int64
	UploadFreeSpaceFloor     int64
}

// Default returns a Config initialized with sensible defaults.
func Default() Config {
	return Config{
		DataDir:            "./data",
		ListenAddr:         "127.0.0.1:8765",
		PublicURL:          "http://127.0.0.1:8765",
		TrustProxy:         false,
		DefaultArchiveSlug: "family",
		TranscribeModel:    DefaultTranscribeModel,
	}
}

// ResolveDataDir cleans raw and resolves it to an absolute path so all downstream
// relative path calculations and archive/db operations agree (Must-Fix A1).
func ResolveDataDir(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("data directory path is required")
	}
	return filepath.Abs(filepath.Clean(raw))
}

// DBPath returns the path to the SQLite index file inside DataDir.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "timestamp.db") }

// ArchivesDir returns the root directory containing archive folders.
func (c Config) ArchivesDir() string { return filepath.Join(c.DataDir, "archives") }

// BackupsDir returns the directory for nightly SQLite VACUUM INTO backups.
func (c Config) BackupsDir() string { return filepath.Join(c.DataDir, "backups") }

// StagingWorldDir returns the temporary capture directory for world adapters.
func (c Config) StagingWorldDir() string { return filepath.Join(c.DataDir, "staging", "world") }

// StagingUploadsDir returns the temporary tus upload directory (mode 0700).
func (c Config) StagingUploadsDir() string { return filepath.Join(c.DataDir, "staging", "uploads") }

// ThemesDir returns the root directory containing user and archive themes.
func (c Config) ThemesDir() string { return filepath.Join(c.DataDir, "themes") }

// StagingThemesDir returns the temporary staging directory for uploaded theme zips.
func (c Config) StagingThemesDir() string { return filepath.Join(c.DataDir, "staging", "themes") }

// SecretsDir returns the directory containing server secrets.
func (c Config) SecretsDir() string { return filepath.Join(c.DataDir, "secrets") }

// EnsureLayout creates the expected top-level directory tree under dataDir.
func EnsureLayout(dataDir string) error {
	if dataDir == "" {
		return errors.New("data directory path is required")
	}
	dirs := []struct {
		path string
		perm os.FileMode
	}{
		{dataDir, 0o755},
		{filepath.Join(dataDir, "archives"), 0o755},
		{filepath.Join(dataDir, "backups"), 0o755},
		{filepath.Join(dataDir, "staging", "world"), 0o755},
		{filepath.Join(dataDir, "staging", "uploads"), 0o700},
		{filepath.Join(dataDir, "staging", "themes"), 0o755},
		{filepath.Join(dataDir, "themes", "user"), 0o755},
		{filepath.Join(dataDir, "themes", "archive"), 0o755},
		{filepath.Join(dataDir, "secrets"), 0o700},
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d.path, d.perm); err != nil {
			return fmt.Errorf("create layout directory %s: %w", d.path, err)
		}
	}
	return nil
}

// CheckSingleFilesystem enforces SCHEMA.md Rule 8 by verifying that dataDir,
// archives/, staging/, and backups/ all reside on the same filesystem device so
// hard links and atomic renames work across folders.
func CheckSingleFilesystem(dataDir string) error {
	rootDev, err := deviceID(dataDir)
	if err != nil {
		return fmt.Errorf("stat data dir %s: %w", dataDir, err)
	}
	for _, sub := range []string{"archives", "staging", "backups"} {
		p := filepath.Join(dataDir, sub)
		dev, err := deviceID(p)
		if err != nil {
			return fmt.Errorf("stat %s: %w", p, err)
		}
		if dev != rootDev {
			return fmt.Errorf("%s is on device %d, expected same filesystem as %s (device %d)", p, dev, dataDir, rootDev)
		}
	}
	return nil
}

func deviceID(path string) (uint64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("unexpected stat type %T for %s", info.Sys(), path)
	}
	return uint64(st.Dev), nil
}

// EnsureServerKey loads /secrets/server.key or generates and atomically stores
// a new 32-byte key with mode 0600.
func EnsureServerKey(dataDir string) ([]byte, error) {
	secretsDir := filepath.Join(dataDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return nil, fmt.Errorf("ensure secrets dir: %w", err)
	}
	keyPath := filepath.Join(secretsDir, "server.key")
	if existing, err := os.ReadFile(keyPath); err == nil {
		if len(existing) != ServerKeySize {
			return nil, fmt.Errorf("invalid server.key length %d (expected %d bytes)", len(existing), ServerKeySize)
		}
		return existing, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read server.key: %w", err)
	}

	key := make([]byte, ServerKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate server.key: %w", err)
	}
	if err := writeSecretAtomic(keyPath, key, 0o600); err != nil {
		return nil, fmt.Errorf("write server.key: %w", err)
	}
	return key, nil
}

func writeSecretAtomic(path string, data []byte, perm os.FileMode) error {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmpPath := filepath.Join(dir, filepath.Base(path)+".tmp-"+hex.EncodeToString(suffix[:]))
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	d, err := os.Open(dir)
	if err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Search by meaning defaults (SCHEMA.md §11.10).
const (
	DefaultEmbedModel    = "nomic-embed-text"
	DefaultEmbedMinScore = 0.45
	DefaultEmbedMargin   = 0.08
)
