package archive

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

const MaxSupportedSchemaVersion = 1

var (
	validEntryTypes = map[string]bool{"text": true, "audio": true, "video": true, "photo": true}
	validProvenance = map[string]bool{"typed": true, "dictated": true, "recorded": true, "transcribed_letter": true, "imported": true}
	validVisibility = map[string]bool{"private": true, "family": true, "after_death": true, "public": true}
	validPrecisions = map[string]bool{"exact": true, "month": true, "season": true, "year": true, "range": true, "approx": true}
	validBirthPrec  = map[string]bool{"exact": true, "month": true, "season": true, "year": true, "range": true, "approx": true, "before": true, "after": true}
	validEntityKind = map[string]bool{"person": true, "organization": true, "place": true, "project": true}
	validEntityVis  = map[string]bool{"archive": true, "private": true}
)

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

// QuarantineFile moves a corrupt or malformed file into <dataDir>/quarantine/
// preserving its archive-relative structure so bad files are never silently lost.
func QuarantineFile(dataDir, badPath string) (string, error) {
	qDir := filepath.Join(dataDir, "quarantine")
	if err := os.MkdirAll(qDir, 0o755); err != nil {
		return "", err
	}
	rel, err := RelSlash(dataDir, badPath)
	if err != nil || strings.HasPrefix(rel, "../") {
		rel = filepath.Base(badPath)
	}
	safeName := strings.ReplaceAll(rel, "/", "__")
	dest := filepath.Join(qDir, fmt.Sprintf("%s_%s", time.Now().UTC().Format("20060102T150405.000000000Z"), safeName))
	if err := os.Rename(badPath, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// ValidateEntryManifest checks all structural invariants, enums, dates, paths,
// and suite refs BEFORE anything is written to disk or SQLite.
func ValidateEntryManifest(m *EntryManifest) error {
	return validateEntryManifest(m, false)
}

// ValidateEntryManifestForIndex validates an entry manifest for read-only indexing
// (Rule 9: allows schema_version > MaxSupportedSchemaVersion and defaults missing
// timezones to "UTC").
func ValidateEntryManifestForIndex(m *EntryManifest) error {
	return validateEntryManifest(m, true)
}

func validateEntryManifest(m *EntryManifest, forIndex bool) error {
	if m.SchemaVersion == 0 {
		m.SchemaVersion = 1
	}
	if m.SchemaVersion < 1 || (!forIndex && m.SchemaVersion > MaxSupportedSchemaVersion) {
		return fmt.Errorf("%w: unsupported schema_version %d", ErrInvalid, m.SchemaVersion)
	}
	if m.ID != "" {
		if err := ValidateUUID(m.ID); err != nil {
			return err
		}
	}
	if err := ValidateUUID(m.ArchiveID); err != nil {
		return fmt.Errorf("%w: archive_id: %v", ErrInvalid, err)
	}
	if err := ValidateUsernameSafe(m.OwnerUsername); err != nil {
		return err
	}
	if !validEntryTypes[m.Type] {
		return fmt.Errorf("%w: invalid type %q", ErrInvalid, m.Type)
	}
	if !validProvenance[m.Provenance] {
		return fmt.Errorf("%w: invalid provenance %q", ErrInvalid, m.Provenance)
	}
	if !validVisibility[m.Visibility] {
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
	} else if strings.TrimSpace(m.Times.RecordedTimezone) == "" {
		m.Times.RecordedTimezone = "UTC"
	}
	if err := ValidateDateYYYYMMDD(da.DateSort); err != nil {
		return err
	}
	if da.DateStart == "" {
		da.DateStart = da.DateSort
	}
	if da.DateEnd == "" {
		da.DateEnd = da.DateSort
	}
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
		} else {
			norm, err := ValidateTimestampUTC(*m.Unlock.AtUTC)
			if err != nil {
				return fmt.Errorf("%w: unlock.at_utc: %v", ErrInvalid, err)
			}
			m.Unlock.AtUTC = &norm
		}
	}

	if m.Encryption != nil {
		if m.Encryption.Mode != "age-scrypt-v1" {
			return fmt.Errorf("%w: unsupported encryption mode %q", ErrInvalid, m.Encryption.Mode)
		}
		if _, err := SafeJoinInside("/__entry__", m.Encryption.PayloadRelpath); err != nil {
			return err
		}
	}

	for _, ln := range m.Links {
		if err := ValidateSuiteRef(ln.Ref); err != nil {
			return err
		}
	}
	for _, med := range m.Media {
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
		if med.OriginalRelpath != nil {
			if _, err := SafeJoinInside("/__entry__", *med.OriginalRelpath); err != nil {
				return err
			}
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
		case "after":
			if fd.Start == nil || fd.End != nil {
				return fmt.Errorf("%w: 'after' precision requires only date_start", ErrInvalid)
			}
			if err := ValidateDateYYYYMMDD(*fd.Start); err != nil {
				return err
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
		}
	}
	for _, ln := range links {
		if err := ValidateSuiteRef(ln.Ref); err != nil {
			return err
		}
	}
	return nil
}
