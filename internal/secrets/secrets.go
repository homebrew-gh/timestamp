package secrets

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/homebrew-gh/timestamp/internal/config"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

const (
	VersionByte = byte(0x01)
	KeySize     = config.ServerKeySize // 32
	KIDSize     = 8
	NonceSize   = chacha20poly1305.NonceSizeX // 24

	aeadInfo = "timestamp:secrets:v1:aead"
	kidInfo  = "timestamp:secrets:v1:kid"

	serverKeyName = "server.key"
	nextKeyName   = "server.key.next"
	prevKeyName   = "server.key.prev"
)

var (
	ErrInvalidKey      = errors.New("invalid server key")
	ErrInvalidEnvelope = errors.New("invalid secret envelope")
	ErrUnknownKeyID    = errors.New("unknown key id")
	ErrDecryptFailed   = errors.New("secret decryption failed")
)

// DerivedKey holds the raw 32-byte key plus HKDF-derived AEAD key and 8-byte key ID.
type DerivedKey struct {
	Raw    []byte
	EncKey [32]byte
	KID    [KIDSize]byte
}

// KeyRing holds the active server key and any grace-period keys (e.g. .prev/.next).
type KeyRing struct {
	Current *DerivedKey
	All     []*DerivedKey
}

// LoadReport summarizes startup key recovery and any undecryptable rows.
type LoadReport struct {
	UndecryptableCredentials int
	UndecryptableChannels    int
	Warning                  string
}

// ChannelEnvelope is the JSON format for notification_channels.config_json (SCHEMA.md §10.1).
type ChannelEnvelope struct {
	V   int    `json:"v"`
	Alg string `json:"alg"`
	KID string `json:"kid"`
	CT  string `json:"ct"`
}

// Derive computes enc_key and 8-byte kid from a 32-byte server.key using HKDF-SHA256 (no salt).
func Derive(raw []byte) (*DerivedKey, error) {
	if len(raw) != KeySize {
		return nil, fmt.Errorf("%w: want %d bytes, got %d", ErrInvalidKey, KeySize, len(raw))
	}
	dk := &DerivedKey{
		Raw: append([]byte(nil), raw...),
	}
	rAEAD := hkdf.New(sha256.New, dk.Raw, nil, []byte(aeadInfo))
	if _, err := io.ReadFull(rAEAD, dk.EncKey[:]); err != nil {
		return nil, err
	}
	rKID := hkdf.New(sha256.New, dk.Raw, nil, []byte(kidInfo))
	if _, err := io.ReadFull(rKID, dk.KID[:]); err != nil {
		return nil, err
	}
	return dk, nil
}

// Zero clears sensitive key material in memory.
func (k *DerivedKey) Zero() {
	if k == nil {
		return
	}
	for i := range k.Raw {
		k.Raw[i] = 0
	}
	for i := range k.EncKey {
		k.EncKey[i] = 0
	}
}

// CredentialAAD builds NUL-separated associated data for a credentials row.
func CredentialAAD(id, ownerUserID, archiveID, kind, adapter string) []byte {
	return []byte("credentials:v1\x00" + id + "\x00" + ownerUserID + "\x00" + archiveID + "\x00" + kind + "\x00" + adapter)
}

// ChannelAAD builds NUL-separated associated data for a notification_channels row.
func ChannelAAD(id, userID, kind string) []byte {
	return []byte("notification_channels:v1\x00" + id + "\x00" + userID + "\x00" + kind)
}

// SealBlob encrypts plaintext under k with aad into `0x01 || kid(8) || nonce(24) || ct+tag`.
func SealBlob(k *DerivedKey, aad, plaintext []byte) ([]byte, error) {
	if k == nil {
		return nil, ErrInvalidKey
	}
	aead, err := chacha20poly1305.NewX(k.EncKey[:])
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+KIDSize+NonceSize+len(plaintext)+aead.Overhead())
	out = append(out, VersionByte)
	out = append(out, k.KID[:]...)
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, plaintext, aad)
	return out, nil
}

// ExtractKID validates envelope framing and returns its 8-byte key ID.
func ExtractKID(blob []byte) ([KIDSize]byte, bool) {
	var kid [KIDSize]byte
	if len(blob) < 1+KIDSize+NonceSize+chacha20poly1305.Overhead {
		return kid, false
	}
	if blob[0] != VersionByte {
		return kid, false
	}
	copy(kid[:], blob[1:1+KIDSize])
	return kid, true
}

// OpenBlob decrypts a versioned credential blob using the matching key from keys.
func OpenBlob(keys []*DerivedKey, aad, blob []byte) ([]byte, [KIDSize]byte, error) {
	kid, ok := ExtractKID(blob)
	if !ok {
		return nil, kid, ErrInvalidEnvelope
	}
	k := findKeyByKID(keys, kid)
	if k == nil {
		return nil, kid, ErrUnknownKeyID
	}
	aead, err := chacha20poly1305.NewX(k.EncKey[:])
	if err != nil {
		return nil, kid, err
	}
	nonce := blob[1+KIDSize : 1+KIDSize+NonceSize]
	ct := blob[1+KIDSize+NonceSize:]
	pt, err := aead.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, kid, ErrDecryptFailed
	}
	return pt, kid, nil
}

// SealChannelJSON encrypts channel config JSON into SCHEMA.md §10.1 ChannelEnvelope JSON.
func SealChannelJSON(k *DerivedKey, aad, plaintext []byte) (string, error) {
	if k == nil {
		return "", ErrInvalidKey
	}
	aead, err := chacha20poly1305.NewX(k.EncKey[:])
	if err != nil {
		return "", err
	}
	nonce := make([]byte, NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := make([]byte, 0, NonceSize+len(plaintext)+aead.Overhead())
	sealed = append(sealed, nonce...)
	sealed = aead.Seal(sealed, nonce, plaintext, aad)
	env := ChannelEnvelope{
		V:   1,
		Alg: "xchacha20-poly1305",
		KID: hex.EncodeToString(k.KID[:]),
		CT:  base64.StdEncoding.EncodeToString(sealed),
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ExtractChannelKID parses ChannelEnvelope JSON and returns its 8-byte KID.
func ExtractChannelKID(rawJSON string) ([KIDSize]byte, bool) {
	var kid [KIDSize]byte
	env, ok := parseChannelEnvelope(rawJSON)
	if !ok {
		return kid, false
	}
	b, err := hex.DecodeString(env.KID)
	if err != nil || len(b) != KIDSize {
		return kid, false
	}
	copy(kid[:], b)
	return kid, true
}

func parseChannelEnvelope(rawJSON string) (ChannelEnvelope, bool) {
	var env ChannelEnvelope
	if !strings.HasPrefix(strings.TrimSpace(rawJSON), "{") {
		return env, false
	}
	if err := json.Unmarshal([]byte(rawJSON), &env); err != nil {
		return env, false
	}
	if env.V != 1 || env.Alg != "xchacha20-poly1305" || len(env.KID) != KIDSize*2 || env.KID != strings.ToLower(env.KID) || env.CT == "" {
		return env, false
	}
	return env, true
}

// OpenChannelJSON decrypts a notification_channels.config_json envelope.
func OpenChannelJSON(keys []*DerivedKey, aad []byte, rawJSON string) ([]byte, [KIDSize]byte, error) {
	var zero [KIDSize]byte
	env, ok := parseChannelEnvelope(rawJSON)
	if !ok {
		return nil, zero, ErrInvalidEnvelope
	}
	kidBytes, err := hex.DecodeString(env.KID)
	if err != nil || len(kidBytes) != KIDSize {
		return nil, zero, ErrInvalidEnvelope
	}
	var kid [KIDSize]byte
	copy(kid[:], kidBytes)
	k := findKeyByKID(keys, kid)
	if k == nil {
		return nil, kid, ErrUnknownKeyID
	}
	rawCT, err := base64.StdEncoding.DecodeString(env.CT)
	if err != nil || len(rawCT) < NonceSize+chacha20poly1305.Overhead {
		return nil, kid, ErrInvalidEnvelope
	}
	aead, err := chacha20poly1305.NewX(k.EncKey[:])
	if err != nil {
		return nil, kid, err
	}
	pt, err := aead.Open(nil, rawCT[:NonceSize], rawCT[NonceSize:], aad)
	if err != nil {
		return nil, kid, ErrDecryptFailed
	}
	return pt, kid, nil
}

func findKeyByKID(keys []*DerivedKey, kid [KIDSize]byte) *DerivedKey {
	for _, k := range keys {
		if k != nil && k.KID == kid {
			return k
		}
	}
	return nil
}

// All returns all non-nil keys in ring without mutating internal slices.
func (r *KeyRing) Keys() []*DerivedKey {
	if r == nil {
		return nil
	}
	return r.All
}

// RecoverAndLoadKeys performs crash recovery on secrets/ BEFORE generating any fresh
// server.key (SCHEMA.md §10.1), cleans up obsolete .next/.prev files without deleting any
// key still referenced by rows, and reports any undecryptable rows without failing startup.
func RecoverAndLoadKeys(dataDir string, sqlDB *sql.DB) (*KeyRing, LoadReport, error) {
	var rep LoadReport
	secretsDir := filepath.Join(dataDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return nil, rep, fmt.Errorf("mkdir secrets dir: %w", err)
	}
	_ = os.Chmod(secretsDir, 0o700)

	curPath := filepath.Join(secretsDir, serverKeyName)
	nextPath := filepath.Join(secretsDir, nextKeyName)
	prevPath := filepath.Join(secretsDir, prevKeyName)

	curKey, curExists, err := tryLoadKeyFile(curPath)
	if err != nil {
		return nil, rep, err
	}
	nextKey, nextExists, err := tryLoadKeyFile(nextPath)
	if err != nil {
		return nil, rep, err
	}
	prevKey, prevExists, err := tryLoadKeyFile(prevPath)
	if err != nil {
		return nil, rep, err
	}

	// Only generate a brand-new server.key when none of server.key, .next, .prev exists.
	if !curExists && !nextExists && !prevExists {
		raw := make([]byte, KeySize)
		if _, err := rand.Read(raw); err != nil {
			return nil, rep, fmt.Errorf("generate server.key: %w", err)
		}
		if err := writeSecretAtomic(curPath, raw, 0o600); err != nil {
			return nil, rep, fmt.Errorf("write server.key: %w", err)
		}
		curKey, err = Derive(raw)
		if err != nil {
			return nil, rep, err
		}
		curExists = true
	}

	usedKIDs, err := collectUsedKIDs(sqlDB)
	if err != nil {
		return nil, rep, fmt.Errorf("collect used key ids: %w", err)
	}

	// Recover missing server.key if crashed between renames in RotateKey step 3.
	if !curExists {
		nextUsed := nextKey != nil && usedKIDs[nextKey.KID]
		prevUsed := prevKey != nil && usedKIDs[prevKey.KID]
		switch {
		case nextExists && (nextUsed || !prevExists || !prevUsed):
			if err := renameAndSync(nextPath, curPath, secretsDir); err != nil {
				return nil, rep, err
			}
			curKey, curExists = nextKey, true
			nextKey, nextExists = nil, false
		case prevExists:
			if err := renameAndSync(prevPath, curPath, secretsDir); err != nil {
				return nil, rep, err
			}
			curKey, curExists = prevKey, true
			prevKey, prevExists = nil, false
		}
	}

	// Reconcile server.key.next when both server.key and .next exist.
	if nextExists && nextKey != nil {
		if usedKIDs[nextKey.KID] {
			// Rotation committed DB under .next before step 3 finished.
			if curExists {
				if err := renameAndSync(curPath, prevPath, secretsDir); err != nil {
					return nil, rep, err
				}
				prevKey, prevExists = curKey, true
			}
			if err := renameAndSync(nextPath, curPath, secretsDir); err != nil {
				return nil, rep, err
			}
			curKey, curExists = nextKey, true
			nextKey, nextExists = nil, false
		} else {
			if err := removeAndSync(nextPath, secretsDir); err != nil {
				return nil, rep, err
			}
			nextKey.Zero()
			nextKey, nextExists = nil, false
		}
	}

	// Delete server.key.prev only once no row's kid is its kid.
	if prevExists && prevKey != nil {
		if !usedKIDs[prevKey.KID] {
			if err := removeAndSync(prevPath, secretsDir); err != nil {
				return nil, rep, err
			}
			prevKey.Zero()
			prevKey, prevExists = nil, false
		}
	}

	ring := &KeyRing{Current: curKey}
	if curKey != nil {
		ring.All = append(ring.All, curKey)
	}
	if prevExists && prevKey != nil && (curKey == nil || prevKey.KID != curKey.KID) {
		ring.All = append(ring.All, prevKey)
	}

	if sqlDB != nil {
		rep.UndecryptableCredentials, rep.UndecryptableChannels = countUndecryptable(sqlDB, ring.All)
		if rep.UndecryptableCredentials > 0 || rep.UndecryptableChannels > 0 {
			rep.Warning = fmt.Sprintf(
				"%d credentials and %d notification channels cannot be decrypted with the current server.key",
				rep.UndecryptableCredentials, rep.UndecryptableChannels,
			)
		}
	}

	return ring, rep, nil
}

// RotateKey performs offline server.key rotation (SCHEMA.md §10.1 steps 1–4).
// Callers must hold the exclusive data-dir lock and have already verified dataDir exists.
func RotateKey(dataDir string, sqlDB *sql.DB) error {
	if sqlDB == nil {
		return errors.New("database handle is required")
	}
	secretsDir := filepath.Join(dataDir, "secrets")
	fi, err := os.Stat(secretsDir)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("secrets directory %q missing", secretsDir)
	}

	ring, _, err := RecoverAndLoadKeys(dataDir, sqlDB)
	if err != nil {
		return err
	}
	if ring.Current == nil {
		return errors.New("no current server.key loaded")
	}

	// Step 1: Write new key to secrets/server.key.next; fsync file and secrets/.
	newRaw := make([]byte, KeySize)
	if _, err := rand.Read(newRaw); err != nil {
		return fmt.Errorf("generate new server.key: %w", err)
	}
	newKey, err := Derive(newRaw)
	if err != nil {
		return err
	}
	curPath := filepath.Join(secretsDir, serverKeyName)
	nextPath := filepath.Join(secretsDir, nextKeyName)
	prevPath := filepath.Join(secretsDir, prevKeyName)
	if err := writeSecretAtomic(nextPath, newRaw, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", nextKeyName, err)
	}

	// Step 2: Re-encrypt all decryptable credentials and notification_channels in one transaction.
	tx, err := sqlDB.Begin()
	if err != nil {
		return fmt.Errorf("begin rotation tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := reencryptCredentialsTx(tx, ring.All, newKey); err != nil {
		return err
	}
	if err := reencryptChannelsTx(tx, ring.All, newKey); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit rotation tx: %w", err)
	}

	// Step 3: Rename server.key -> server.key.prev (fsync), then server.key.next -> server.key (fsync).
	// Leave server.key.prev for next clean startup (step 4).
	if err := renameAndSync(curPath, prevPath, secretsDir); err != nil {
		return fmt.Errorf("rename server.key to prev: %w", err)
	}
	if err := renameAndSync(nextPath, curPath, secretsDir); err != nil {
		return fmt.Errorf("rename server.key.next to server.key: %w", err)
	}
	return nil
}

func reencryptCredentialsTx(tx *sql.Tx, oldKeys []*DerivedKey, newKey *DerivedKey) error {
	rows, err := tx.Query(`SELECT id, owner_user_id, archive_id, kind, adapter, secret_encrypted FROM credentials`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil
		}
		return fmt.Errorf("query credentials: %w", err)
	}
	type credRec struct {
		id, owner, arch, kind, adapter string
		blob                           []byte
	}
	var list []credRec
	for rows.Next() {
		var r credRec
		var owner, arch, adapter sql.NullString
		if err := rows.Scan(&r.id, &owner, &arch, &r.kind, &adapter, &r.blob); err != nil {
			_ = rows.Close()
			return err
		}
		r.owner, r.arch, r.adapter = owner.String, arch.String, adapter.String
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	for _, r := range list {
		aad := CredentialAAD(r.id, r.owner, r.arch, r.kind, r.adapter)
		pt, _, err := OpenBlob(oldKeys, aad, r.blob)
		if err != nil {
			// Leave undecryptable rows untouched rather than aborting rotation of valid rows.
			continue
		}
		sealed, err := SealBlob(newKey, aad, pt)
		zeroBytes(pt)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE credentials SET secret_encrypted = ? WHERE id = ?`, sealed, r.id); err != nil {
			return err
		}
	}
	return nil
}

func reencryptChannelsTx(tx *sql.Tx, oldKeys []*DerivedKey, newKey *DerivedKey) error {
	rows, err := tx.Query(`SELECT id, user_id, kind, config_json FROM notification_channels`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil
		}
		return fmt.Errorf("query notification_channels: %w", err)
	}
	type chanRec struct {
		id, userID, kind, cfgJSON string
	}
	var list []chanRec
	for rows.Next() {
		var r chanRec
		if err := rows.Scan(&r.id, &r.userID, &r.kind, &r.cfgJSON); err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	for _, r := range list {
		aad := ChannelAAD(r.id, r.userID, r.kind)
		pt, _, err := OpenChannelJSON(oldKeys, aad, r.cfgJSON)
		if err != nil {
			continue
		}
		sealed, err := SealChannelJSON(newKey, aad, pt)
		zeroBytes(pt)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE notification_channels SET config_json = ? WHERE id = ?`, sealed, r.id); err != nil {
			return err
		}
	}
	return nil
}

func tryLoadKeyFile(path string) (*DerivedKey, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	dk, err := Derive(raw)
	if err != nil {
		// Malformed key file: treat as invalid/non-matching key rather than crashing if other keys exist?
		// Keep strict error on corrupted size only if it cannot be used? Actually SCHEMA §10.1 says
		// startup derives kid for each existing file; return error if size invalid so operator notices.
		return nil, false, fmt.Errorf("invalid key file %s: %w", filepath.Base(path), err)
	}
	return dk, true, nil
}

func collectUsedKIDs(sqlDB *sql.DB) (map[[KIDSize]byte]bool, error) {
	used := make(map[[KIDSize]byte]bool)
	if sqlDB == nil {
		return used, nil
	}
	rows, err := sqlDB.Query(`SELECT secret_encrypted FROM credentials`)
	if err != nil {
		return nil, fmt.Errorf("query credentials kids: %w", err)
	}
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan credentials kid: %w", err)
		}
		if kid, ok := ExtractKID(blob); ok {
			used[kid] = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate credentials kids: %w", err)
	}
	_ = rows.Close()

	chRows, err := sqlDB.Query(`SELECT config_json FROM notification_channels`)
	if err != nil {
		return nil, fmt.Errorf("query notification_channels kids: %w", err)
	}
	for chRows.Next() {
		var cfg string
		if err := chRows.Scan(&cfg); err != nil {
			_ = chRows.Close()
			return nil, fmt.Errorf("scan notification_channels kid: %w", err)
		}
		if kid, ok := ExtractChannelKID(cfg); ok {
			used[kid] = true
		}
	}
	if err := chRows.Err(); err != nil {
		_ = chRows.Close()
		return nil, fmt.Errorf("iterate notification_channels kids: %w", err)
	}
	_ = chRows.Close()
	return used, nil
}

func countUndecryptable(sqlDB *sql.DB, keys []*DerivedKey) (creds int, channels int) {
	if rows, err := sqlDB.Query(`SELECT id, owner_user_id, archive_id, kind, adapter, secret_encrypted FROM credentials`); err == nil {
		type item struct {
			id, owner, arch, kind, adapter string
			blob                           []byte
		}
		var items []item
		for rows.Next() {
			var it item
			var owner, arch, adapter sql.NullString
			if rows.Scan(&it.id, &owner, &arch, &it.kind, &adapter, &it.blob) == nil {
				it.owner, it.arch, it.adapter = owner.String, arch.String, adapter.String
				items = append(items, it)
			}
		}
		_ = rows.Close()
		for _, it := range items {
			aad := CredentialAAD(it.id, it.owner, it.arch, it.kind, it.adapter)
			if pt, _, err := OpenBlob(keys, aad, it.blob); err != nil {
				creds++
			} else {
				zeroBytes(pt)
			}
		}
	}
	if rows, err := sqlDB.Query(`SELECT id, user_id, kind, config_json FROM notification_channels`); err == nil {
		type item struct {
			id, userID, kind, cfg string
		}
		var items []item
		for rows.Next() {
			var it item
			if rows.Scan(&it.id, &it.userID, &it.kind, &it.cfg) == nil {
				items = append(items, it)
			}
		}
		_ = rows.Close()
		for _, it := range items {
			aad := ChannelAAD(it.id, it.userID, it.kind)
			if pt, _, err := OpenChannelJSON(keys, aad, it.cfg); err != nil {
				channels++
			} else {
				zeroBytes(pt)
			}
		}
	}
	return creds, channels
}

func renameAndSync(oldPath, newPath, dir string) error {
	if err := os.Rename(oldPath, newPath); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", filepath.Base(oldPath), filepath.Base(newPath), err)
	}
	return syncDirPath(dir)
}

func removeAndSync(path, dir string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", filepath.Base(path), err)
	}
	return syncDirPath(dir)
}

func syncDirPath(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer d.Close()
	return d.Sync()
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
	return syncDirPath(dir)
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
