package archive

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

const MaxSupportedSchemaVersion = 1

var (
	// ErrUnknownVisibility indicates an entry.json is parseable and has valid identity
	// but uses an unrecognized visibility value; callers must leave it on disk and
	// skip indexing/exporting it for privacy safety (Rule 9 / R3-N1).
	ErrUnknownVisibility = errors.New("unknown visibility")
	// ErrCorruptIdentity indicates an entry.json lacks required core identity fields
	// (id, archive_id, owner_username, date_about.date_sort) and may be quarantined.
	ErrCorruptIdentity = errors.New("missing or invalid entry identity")
)

var (
	validEntryTypes       = map[string]bool{"text": true, "audio": true, "video": true, "photo": true}
	validProvenance       = map[string]bool{"typed": true, "dictated": true, "recorded": true, "transcribed_letter": true, "imported": true}
	validVisibility       = map[string]bool{"private": true, "family": true, "after_death": true, "public": true}
	validPrecisions       = map[string]bool{"exact": true, "month": true, "season": true, "year": true, "range": true, "approx": true}
	validBirthPrec        = map[string]bool{"exact": true, "month": true, "season": true, "year": true, "range": true, "approx": true, "before": true, "after": true}
	validEntityKind       = map[string]bool{"person": true, "organization": true, "place": true, "project": true}
	validEntityVis        = map[string]bool{"archive": true, "private": true}
	validArchiveKind      = map[string]bool{"family": true, "personal": true, "research": true, "case": true}
	validTranscriptStatus = map[string]bool{"none": true, "pending": true, "ready": true, "failed": true, "skipped_encrypted": true}
	validMediaRole        = map[string]bool{"primary": true, "attachment": true}
)

func normalizeArchiveKind(kind string) (string, bool) {
	if kind == "" {
		return "family", true
	}
	if validArchiveKind[kind] {
		return kind, true
	}
	return "family", false
}

func normalizeTranscriptStatus(status string) (string, bool) {
	if status == "" {
		return "none", true
	}
	if validTranscriptStatus[status] {
		return status, true
	}
	return "none", false
}

func normalizeMediaRole(role string) (string, bool) {
	if role == "" {
		return "primary", true
	}
	if validMediaRole[role] {
		return role, true
	}
	return "attachment", false
}

// ValidateUUID checks that s is a valid UUID string.
func ValidateUUID(s string) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("%w: uuid is required", ErrInvalid)
	}
	if _, err := uuid.Parse(s); err != nil {
		return fmt.Errorf("%w: invalid uuid %q", ErrInvalid, s)
	}
	return nil
}

// ValidateUsernameSafe checks plain-folder safe username syntax ([a-z0-9][a-z0-9._-]{0,31}).
func ValidateUsernameSafe(u string) error {
	if len(u) == 0 || len(u) > 32 {
		return fmt.Errorf("%w: invalid owner_username %q", ErrInvalid, u)
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isPunct := i > 0 && (c == '.' || c == '_' || c == '-')
		if !isAlphaNum && !isPunct {
			return fmt.Errorf("%w: unsafe owner_username %q", ErrInvalid, u)
		}
	}
	return nil
}

// ValidateDateYYYYMMDD enforces strict YYYY-MM-DD calendar syntax with no slashes or traversal.
func ValidateDateYYYYMMDD(s string) error {
	if len(s) != 10 {
		return fmt.Errorf("%w: date %q must be YYYY-MM-DD", ErrInvalid, s)
	}
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return fmt.Errorf("%w: invalid calendar date %q", ErrInvalid, s)
	}
	return nil
}

// ValidateTimestampUTC checks RFC3339 timestamp syntax and returns canonical UTC Z format.
func ValidateTimestampUTC(s string) (string, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return "", fmt.Errorf("%w: invalid RFC3339 timestamp %q", ErrInvalid, s)
	}
	return t.UTC().Format(time.RFC3339), nil
}

// ValidateSuiteRef validates `<app>:<type>:<id>` with 3 non-empty segments and no whitespace.
func ValidateSuiteRef(ref string) error {
	if strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("%w: ref %q must not contain whitespace", ErrInvalid, ref)
	}
	parts := strings.SplitN(ref, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return fmt.Errorf("%w: ref %q must match <app>:<type>:<id>", ErrInvalid, ref)
	}
	return nil
}

// SafeJoinInside joins rel under baseDir and fails if rel escapes baseDir.
func SafeJoinInside(baseDir, rel string) (string, error) {
	cleanRel := filepath.FromSlash(strings.TrimSpace(rel))
	if cleanRel == "" || !filepath.IsLocal(cleanRel) {
		return "", fmt.Errorf("%w: unsafe relative path %q", ErrInvalid, rel)
	}
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(baseAbs, cleanRel)
	check, err := filepath.Rel(baseAbs, joined)
	if err != nil || check == "." || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path %q escapes base directory", ErrInvalid, rel)
	}
	return joined, nil
}

// RelSlash returns targetPath relative to baseDir using forward slashes,
// resolving both sides to absolute paths first so mixed relative/absolute inputs
// never fail filepath.Rel (Must-Fix A1).
func RelSlash(baseDir, targetPath string) (string, error) {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

// QuarantineFile COPIES an unparseable JSON file into <dataDir>/quarantine/
// preserving its archive-relative structure so corrupt inputs are preserved for
// inspection without ever moving or deleting files in archives/ (SCHEMA.md §6).
// Directory mode is 0700 and quarantined files are 0600.
func QuarantineFile(dataDir, badPath string) (string, error) {
	qDir := filepath.Join(dataDir, "quarantine")
	if err := os.MkdirAll(qDir, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(qDir, 0o700)
	rel, err := RelSlash(dataDir, badPath)
	if err != nil || strings.HasPrefix(rel, "../") {
		rel = filepath.Base(badPath)
	}
	safeName := strings.ReplaceAll(rel, "/", "__")
	dest := filepath.Join(qDir, fmt.Sprintf("%s_%s", time.Now().UTC().Format("20060102T150405.000000000Z"), safeName))
	if err := CopyFileAtomic(badPath, dest, 0o600); err != nil {
		return "", err
	}
	_ = os.Chmod(dest, 0o600)
	return dest, nil
}

// ValidateEntryManifest checks all structural invariants, enums, dates, paths,
// and suite refs BEFORE anything is written to disk or SQLite.
func ValidateEntryManifest(m *EntryManifest) error {
	return validateEntryManifest(m, false, nil)
}

// ValidateEntryManifestForRevise validates a revised entry manifest while
// tolerating pre-existing legacy media shapes already present on disk (e.g.,
// 1ce2e91 manifests with nil external_ref or nil original_relpath).
func ValidateEntryManifestForRevise(m *EntryManifest, legacyMedia []MediaManifest) error {
	allowed := make(map[string]bool, len(legacyMedia))
	for _, med := range legacyMedia {
		if med.ID != "" {
			allowed[med.ID] = true
		}
	}
	return validateEntryManifest(m, false, allowed)
}

// ValidateEntryManifestForIndex validates an entry manifest for read-only indexing
// or export (Rule 9 / R3-N1): requires core identity and safe relative paths,
// allows unknown schema versions, types, provenance, precisions, link refs,
// missing timezones, and legacy media shapes, and flags unknown visibility with
// ErrUnknownVisibility without rejecting the file as corrupt.
func ValidateEntryManifestForIndex(m *EntryManifest) error {
	return validateEntryManifest(m, true, nil)
}

func validateEntryManifest(m *EntryManifest, forIndex bool, legacyMediaIDs map[string]bool) error {
	if m.SchemaVersion == 0 {
		m.SchemaVersion = 1
	}
	if m.SchemaVersion < 1 || (!forIndex && m.SchemaVersion > MaxSupportedSchemaVersion) {
		return fmt.Errorf("%w: unsupported schema_version %d", ErrInvalid, m.SchemaVersion)
	}
	if forIndex || m.ID != "" {
		if err := ValidateUUID(m.ID); err != nil {
			if forIndex {
				return fmt.Errorf("%w: id: %v", ErrCorruptIdentity, err)
			}
			return err
		}
	}
	if err := ValidateUUID(m.ArchiveID); err != nil {
		if forIndex {
			return fmt.Errorf("%w: archive_id: %v", ErrCorruptIdentity, err)
		}
		return fmt.Errorf("%w: archive_id: %v", ErrInvalid, err)
	}
	if err := ValidateUsernameSafe(m.OwnerUsername); err != nil {
		if forIndex {
			return fmt.Errorf("%w: %v", ErrCorruptIdentity, err)
		}
		return err
	}
	if err := ValidateDateYYYYMMDD(m.Times.DateAbout.DateSort); err != nil {
		if forIndex {
			return fmt.Errorf("%w: %v", ErrCorruptIdentity, err)
		}
		return err
	}

	if !forIndex {
		if !validEntryTypes[m.Type] {
			return fmt.Errorf("%w: invalid type %q", ErrInvalid, m.Type)
		}
		if !validProvenance[m.Provenance] {
			return fmt.Errorf("%w: invalid provenance %q", ErrInvalid, m.Provenance)
		}
	} else {
		if strings.TrimSpace(m.Type) == "" {
			m.Type = "text"
		}
		if strings.TrimSpace(m.Provenance) == "" {
			m.Provenance = "typed"
		}
	}
	if !validVisibility[m.Visibility] {
		if forIndex {
			return fmt.Errorf("%w: %q", ErrUnknownVisibility, m.Visibility)
		}
		return fmt.Errorf("%w: invalid visibility %q", ErrInvalid, m.Visibility)
	}

	da := &m.Times.DateAbout
	if !forIndex {
		normRec, err := ValidateTimestampUTC(m.Times.RecordedUTC)
		if err != nil {
			return fmt.Errorf("%w: recorded_utc: %v", ErrInvalid, err)
		}
		m.Times.RecordedUTC = normRec
		if strings.TrimSpace(m.Times.RecordedTimezone) == "" {
			return fmt.Errorf("%w: recorded_timezone is required", ErrInvalid)
		}
		if _, err := time.LoadLocation(m.Times.RecordedTimezone); err != nil {
			return fmt.Errorf("%w: invalid recorded_timezone %q", ErrInvalid, m.Times.RecordedTimezone)
		}
	} else {
		if normRec, err := ValidateTimestampUTC(m.Times.RecordedUTC); err == nil {
			m.Times.RecordedUTC = normRec
		} else if strings.TrimSpace(m.Times.RecordedUTC) == "" {
			if normRev, rErr := ValidateTimestampUTC(m.Revision.CreatedUTC); rErr == nil {
				m.Times.RecordedUTC = normRev
			} else {
				m.Times.RecordedUTC = da.DateSort + "T00:00:00Z"
			}
		}
		if strings.TrimSpace(m.Times.RecordedTimezone) == "" {
			m.Times.RecordedTimezone = "UTC"
		}
	}

	if da.DateStart == "" {
		da.DateStart = da.DateSort
	}
	if da.DateEnd == "" {
		da.DateEnd = da.DateSort
	}
	if !forIndex {
		if err := ValidateDateYYYYMMDD(da.DateStart); err != nil {
			return err
		}
		if err := ValidateDateYYYYMMDD(da.DateEnd); err != nil {
			return err
		}
		if da.DateStart > da.DateEnd || da.DateSort < da.DateStart || da.DateSort > da.DateEnd {
			return fmt.Errorf("%w: date_about requires date_start <= date_sort <= date_end", ErrInvalid)
		}
		if !validPrecisions[da.Precision] {
			return fmt.Errorf("%w: invalid date precision %q", ErrInvalid, da.Precision)
		}
	} else {
		if ValidateDateYYYYMMDD(da.DateStart) != nil || ValidateDateYYYYMMDD(da.DateEnd) != nil ||
			da.DateStart > da.DateEnd || da.DateSort < da.DateStart || da.DateSort > da.DateEnd {
			da.DateStart = da.DateSort
			da.DateEnd = da.DateSort
		}
		if strings.TrimSpace(da.Precision) == "" {
			da.Precision = "exact"
		}
	}

	if strings.TrimSpace(da.Timezone) == "" {
		if forIndex {
			da.Timezone = "UTC"
		} else {
			return fmt.Errorf("%w: date_about.timezone is required", ErrInvalid)
		}
	} else if !forIndex {
		if _, err := time.LoadLocation(da.Timezone); err != nil {
			return fmt.Errorf("%w: invalid date_about.timezone %q", ErrInvalid, da.Timezone)
		}
	}

	if m.Unlock.AtUTC != nil {
		if strings.TrimSpace(*m.Unlock.AtUTC) == "" {
			m.Unlock.AtUTC = nil
		} else if norm, err := ValidateTimestampUTC(*m.Unlock.AtUTC); err == nil {
			m.Unlock.AtUTC = &norm
		} else if !forIndex {
			return fmt.Errorf("%w: unlock.at_utc: %v", ErrInvalid, err)
		}
	}

	if m.Encryption != nil {
		if !forIndex && m.Encryption.Mode != "age-scrypt-v1" {
			return fmt.Errorf("%w: unsupported encryption mode %q", ErrInvalid, m.Encryption.Mode)
		}
		if m.Encryption.PayloadRelpath != "" {
			if _, err := SafeJoinInside("/__entry__", m.Encryption.PayloadRelpath); err != nil {
				return err
			}
		}
	}

	if !forIndex {
		seenEnts := make(map[string]bool, len(m.EntityIDs))
		for _, eid := range m.EntityIDs {
			if seenEnts[eid] {
				return fmt.Errorf("%w: duplicate entity_id %s", ErrInvalid, eid)
			}
			seenEnts[eid] = true
		}
		seenLinks := make(map[string]bool, len(m.Links))
		for _, ln := range m.Links {
			if err := ValidateSuiteRef(ln.Ref); err != nil {
				return err
			}
			rel := ln.Relation
			if rel == "" {
				rel = "related"
			}
			k := ln.Ref + "\x00" + rel
			if seenLinks[k] {
				return fmt.Errorf("%w: duplicate link (%s, %s)", ErrInvalid, ln.Ref, rel)
			}
			seenLinks[k] = true
		}
	}
	for _, med := range m.Media {
		if med.OriginalRelpath != nil && strings.TrimSpace(*med.OriginalRelpath) != "" {
			if _, err := SafeJoinInside("/__entry__", *med.OriginalRelpath); err != nil {
				return err
			}
		}
		if forIndex || legacyMediaIDs[med.ID] {
			continue
		}
		if err := ValidateUUID(med.ID); err != nil {
			return err
		}
		if med.Role != "primary" && med.Role != "attachment" {
			return fmt.Errorf("%w: invalid media role %q", ErrInvalid, med.Role)
		}
		switch med.Origin {
		case "local", "immich", "nas", "gdrive":
		default:
			return fmt.Errorf("%w: invalid media origin %q", ErrInvalid, med.Origin)
		}
		if med.Origin == "local" {
			if med.OriginalRelpath == nil || strings.TrimSpace(*med.OriginalRelpath) == "" {
				return fmt.Errorf("%w: local media requires original_relpath", ErrInvalid)
			}
			if med.ExternalRef != nil && strings.TrimSpace(*med.ExternalRef) != "" {
				return fmt.Errorf("%w: local media cannot have external_ref", ErrInvalid)
			}
		} else if med.ExternalRef == nil || strings.TrimSpace(*med.ExternalRef) == "" {
			return fmt.Errorf("%w: non-local media requires external_ref", ErrInvalid)
		}
	}
	return nil
}

// ValidateEntityInput validates entity kind, visibility, optional fuzzy dates, and links.
func ValidateEntityInput(kind, visibility string, birth, death *FuzzyDate, links []RecordLink) error {
	if !validEntityKind[kind] {
		return fmt.Errorf("%w: invalid entity kind %q", ErrInvalid, kind)
	}
	if !validEntityVis[visibility] {
		return fmt.Errorf("%w: invalid entity visibility %q", ErrInvalid, visibility)
	}
	for _, fd := range []*FuzzyDate{birth, death} {
		if fd == nil {
			continue
		}
		if fd.Sort == nil && fd.Start == nil && fd.End == nil && fd.Precision == nil && fd.Label == nil {
			continue
		}
		if fd.Precision == nil {
			return fmt.Errorf("%w: fuzzy date requires precision", ErrInvalid)
		}
		if !validBirthPrec[*fd.Precision] {
			return fmt.Errorf("%w: invalid genealogy date precision %q", ErrInvalid, *fd.Precision)
		}
		if fd.Sort == nil {
			return fmt.Errorf("%w: fuzzy date requires date_sort", ErrInvalid)
		}
		if err := ValidateDateYYYYMMDD(*fd.Sort); err != nil {
			return err
		}
		switch *fd.Precision {
		case "before":
			if fd.Start != nil || fd.End == nil {
				return fmt.Errorf("%w: 'before' precision requires only date_end", ErrInvalid)
			}
			if err := ValidateDateYYYYMMDD(*fd.End); err != nil {
				return err
			}
			if *fd.Sort > *fd.End {
				return fmt.Errorf("%w: 'before' precision requires date_sort <= date_end", ErrInvalid)
			}
		case "after":
			if fd.Start == nil || fd.End != nil {
				return fmt.Errorf("%w: 'after' precision requires only date_start", ErrInvalid)
			}
			if err := ValidateDateYYYYMMDD(*fd.Start); err != nil {
				return err
			}
			if *fd.Sort < *fd.Start {
				return fmt.Errorf("%w: 'after' precision requires date_sort >= date_start", ErrInvalid)
			}
		default:
			if fd.Start == nil || fd.End == nil {
				return fmt.Errorf("%w: precision %q requires date_start and date_end", ErrInvalid, *fd.Precision)
			}
			if err := ValidateDateYYYYMMDD(*fd.Start); err != nil {
				return err
			}
			if err := ValidateDateYYYYMMDD(*fd.End); err != nil {
				return err
			}
			if *fd.Start > *fd.End || *fd.Sort < *fd.Start || *fd.Sort > *fd.End {
				return fmt.Errorf("%w: fuzzy date requires date_start <= date_sort <= date_end", ErrInvalid)
			}
		}
	}
	for _, ln := range links {
		if err := ValidateSuiteRef(ln.Ref); err != nil {
			return err
		}
	}
	return nil
}
