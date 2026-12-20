package export

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

var ErrForbidden = errors.New("forbidden export scope")

// Options configures a plain-folder export (SCHEMA.md §6).
type Options struct {
	IncludeOwnPrivate   bool
	IncludeOwnLegacy    bool
	AllowedVisibilities []string // empty means unrestricted (legacy/admin direct callers)
	Scope               string   // "" | "family" | "private"
	ExcludeAgentHidden  bool     // a key's export: leave out entries hidden from agents (SCHEMA §12.5)
	Now                 time.Time
}

// ManifestFile records one file included in an export bundle along with its SHA-256 hash.
type ManifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// SkippedEntry records an unreadable or unsafe entry folder skipped during export (R3-N14).
type SkippedEntry struct {
	Path    string `json:"path"`
	EntryID string `json:"entry_id,omitempty"`
	Reason  string `json:"reason"`
}

// ExportManifest describes a self-contained export folder and provides hash verification.
type ExportManifest struct {
	SchemaVersion int            `json:"schema_version"`
	ArchiveSlug   string         `json:"archive_slug"`
	Scope         string         `json:"scope"`
	ExportedBy    string         `json:"exported_by"`
	ExportedUTC   string         `json:"exported_utc"`
	EntryCount    int            `json:"entry_count"`
	WorldDayCount int            `json:"world_day_count"`
	Skipped       []SkippedEntry `json:"skipped,omitempty"`
	Files         []ManifestFile `json:"files"`
}

// Result reports what was written to an export bundle folder (ExportDir is dataDir-relative).
type Result struct {
	ExportDir     string   `json:"export_dir"`
	EntryCount    int      `json:"entry_count"`
	WorldDayCount int      `json:"world_day_count"`
	Warnings      []string `json:"warnings,omitempty"`
}

// ExportFolder atomically writes a self-contained plain-folder archive with
// export.manifest.json under <archiveDir>/exports/ (owner) or
// <archiveDir>/private/<callerUsername>/exports/ (private-only), returning a
// dataDir-relative ExportDir path.
func ExportFolder(
	ctx context.Context,
	dataDir string,
	sqlDB *sql.DB,
	archiveSlug string,
	callerUsername string,
	isArchiveOwner bool,
	opts Options,
) (*Result, error) {
	switch opts.Scope {
	case "", "family", "private":
	default:
		return nil, fmt.Errorf("%w: invalid export scope %q", archive.ErrInvalid, opts.Scope)
	}
	allowsVis := func(v string) bool {
		return opts.AllowedVisibilities == nil || slices.Contains(opts.AllowedVisibilities, v)
	}
	privateOnly := !isArchiveOwner || opts.Scope == "private"
	if !isArchiveOwner && !opts.IncludeOwnPrivate && !opts.IncludeOwnLegacy {
		return nil, fmt.Errorf("%w: non-owners may only export their own private or legacy entries", ErrForbidden)
	}
	if opts.IncludeOwnPrivate && !allowsVis("private") {
		return nil, fmt.Errorf("%w: token does not allow private visibility", ErrForbidden)
	}
	if opts.IncludeOwnLegacy && !allowsVis("after_death") {
		return nil, fmt.Errorf("%w: token does not allow after_death visibility", ErrForbidden)
	}
	if !privateOnly && !allowsVis("family") {
		return nil, fmt.Errorf("%w: token does not allow family visibility", ErrForbidden)
	}
	if privateOnly && !opts.IncludeOwnPrivate && !opts.IncludeOwnLegacy {
		if !allowsVis("private") {
			return nil, fmt.Errorf("%w: token does not allow private visibility", ErrForbidden)
		}
		opts.IncludeOwnPrivate = true
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}

	absDataDir, err := filepath.Abs(filepath.Clean(dataDir))
	if err != nil {
		return nil, err
	}
	dataDir = absDataDir
	archiveDir := filepath.Join(dataDir, "archives", archiveSlug)
	exportsParent := filepath.Join(archiveDir, "exports")
	dirPerm := os.FileMode(0o755)
	if privateOnly && callerUsername != "" {
		exportsParent = filepath.Join(archiveDir, "exports", "private", callerUsername)
		dirPerm = 0o700
	}
	if err := os.MkdirAll(exportsParent, dirPerm); err != nil {
		return nil, fmt.Errorf("create exports root: %w", err)
	}

	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	exportName := fmt.Sprintf("export-%s-%s", opts.Now.UTC().Format("20060102-150405"), hex.EncodeToString(suffix[:]))
	finalDir := filepath.Join(exportsParent, exportName)
	stagingDir := filepath.Join(exportsParent, ".export-"+hex.EncodeToString(suffix[:]))
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return nil, fmt.Errorf("create staging export dir: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	// Always copy archive.json, README.md, and archive-wide entities.json (needed so
	// private exports can still resolve referenced archive-wide entities).
	for _, name := range []string{"archive.json", "README.md", "entities.json"} {
		src := filepath.Join(archiveDir, name)
		if _, err := os.Stat(src); err == nil {
			if err := archive.CopyFileAtomic(src, filepath.Join(stagingDir, name), 0o644); err != nil {
				return nil, err
			}
		}
	}
	if !privateOnly || opts.IncludeOwnLegacy {
		src := filepath.Join(archiveDir, "legacy.json")
		if _, err := os.Stat(src); err == nil {
			if err := archive.CopyFileAtomic(src, filepath.Join(stagingDir, "legacy.json"), 0o644); err != nil {
				return nil, err
			}
		}
	}

	if opts.IncludeOwnPrivate && callerUsername != "" {
		privEnt := filepath.Join(archiveDir, "private", callerUsername, "entities.json")
		if _, err := os.Stat(privEnt); err == nil {
			dst := filepath.Join(stagingDir, "private", callerUsername, "entities.json")
			if err := archive.CopyFileAtomic(privEnt, dst, 0o644); err != nil {
				return nil, err
			}
		}
	}

	var roots []string
	if !privateOnly {
		roots = append(roots, filepath.Join(archiveDir, "family"))
	}
	if opts.IncludeOwnPrivate && callerUsername != "" {
		roots = append(roots, filepath.Join(archiveDir, "private", callerUsername))
	}
	if opts.IncludeOwnLegacy && callerUsername != "" {
		roots = append(roots, filepath.Join(archiveDir, "legacy", callerUsername))
	}

	nowRFC := opts.Now.UTC().Format(time.RFC3339)
	entryCount := 0
	worldDayCount := 0
	referencedDates := map[string]bool{}
	var skipped []SkippedEntry
	var warnings []string
	exportsRoot := filepath.Join(archiveDir, "exports")

	recordSkip := func(entryPath, eid, reason string) {
		rel, rErr := archive.RelSlash(archiveDir, entryPath)
		if rErr != nil {
			rel = filepath.Base(entryPath)
		}
		skipped = append(skipped, SkippedEntry{
			Path:    rel,
			EntryID: eid,
			Reason:  reason,
		})
		warnings = append(warnings, fmt.Sprintf("skipped entry %s: %s", rel, reason))
	}

	// Collect exact-depth entry directories per allowed root (SCHEMA.md §6, R4-S7).
	scanExportRoot := func(bucketRoot string) []string {
		var out []string
		years, err := os.ReadDir(bucketRoot)
		if err != nil {
			return nil
		}
		for _, y := range years {
			if !y.IsDir() || strings.HasPrefix(y.Name(), ".") {
				continue
			}
			yp := filepath.Join(bucketRoot, y.Name())
			entries, err := os.ReadDir(yp)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				ep := filepath.Join(yp, e.Name())
				if _, sErr := os.Stat(filepath.Join(ep, "entry.json")); sErr == nil {
					out = append(out, ep)
				}
			}
		}
		sort.Strings(out)
		return out
	}

	var candidateDirs []string
	if !privateOnly {
		candidateDirs = append(candidateDirs, scanExportRoot(filepath.Join(archiveDir, "family"))...)
	}
	if opts.IncludeOwnPrivate && callerUsername != "" {
		candidateDirs = append(candidateDirs, scanExportRoot(filepath.Join(archiveDir, "private", callerUsername))...)
	}
	if opts.IncludeOwnLegacy && callerUsername != "" {
		candidateDirs = append(candidateDirs, scanExportRoot(filepath.Join(archiveDir, "legacy", callerUsername))...)
	}

	for _, path := range candidateDirs {
		manifestPath := filepath.Join(path, "entry.json")
		rawM, statErr := os.ReadFile(manifestPath)
		if statErr != nil {
			recordSkip(path, "", fmt.Sprintf("read entry.json: %v", statErr))
			continue
		}
		parsed := archive.ParseEntryForIndex(rawM)
		if parsed.Case == archive.ParseCaseUnparseable || parsed.Case == archive.ParseCaseNoIdentity {
			// Also try extracting id string if present so skipped entry manifest names the torn entry ID.
			var partial struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(rawM, &partial)
			if partial.ID == "" {
				// Best-effort regex/scan fallback if JSON truncated right after id string.
				if idx := strings.Index(string(rawM), `"id"`); idx >= 0 {
					rest := string(rawM)[idx+4:]
					if q1 := strings.IndexByte(rest, '"'); q1 >= 0 {
						rest = rest[q1+1:]
						if q2 := strings.IndexByte(rest, '"'); q2 > 0 && q2 < 64 {
							partial.ID = rest[:q2]
						}
					}
				}
			}
			recordSkip(path, partial.ID, strings.Join(parsed.Warnings, "; "))
			continue
		}
		m := parsed.Manifest
		if !allowsVis(parsed.EffectiveVisibility) {
			continue
		}
		if (parsed.EffectiveVisibility == "private" || parsed.EffectiveVisibility == "after_death") && m.OwnerUsername != callerUsername {
			continue
		}
		if parsed.AccessFailClosed && m.OwnerUsername != callerUsername {
			continue
		}
		if m.OwnerUsername != callerUsername && m.Unlock.AtUTC != nil && *m.Unlock.AtUTC > nowRFC {
			continue
		}
		if hidden, _ := m.AgentHidden(); hidden && opts.ExcludeAgentHidden {
			continue
		}

		var st archive.EntryState
		if rawSt, err := os.ReadFile(filepath.Join(path, "entry.state.json")); err == nil {
			st, _, _ = archive.ParseEntryStateForIndex(rawSt)
		}
		if st.DeletedUTC != nil {
			continue
		}

		relEntryDir, err := archive.RelSlash(archiveDir, path)
		if err != nil {
			return nil, err
		}
		dstEntryDir := filepath.Join(stagingDir, filepath.FromSlash(relEntryDir))
		if err := copyEntryBundle(ctx, path, dstEntryDir, m, st); err != nil {
			_ = os.RemoveAll(dstEntryDir)
			recordSkip(path, m.ID, err.Error())
			continue
		}
		entryCount++
		if len(m.Times.DateAbout.DateSort) >= 10 {
			referencedDates[m.Times.DateAbout.DateSort] = true
		}
	}
	_ = exportsRoot
	_ = fs.SkipDir
	_ = roots

	// Copy referenced world snapshots when exporting family timeline.
	if !privateOnly {
		for dateStr := range referencedDates {
			if len(dateStr) < 4 {
				continue
			}
			relW := filepath.Join("world", dateStr[:4], dateStr+".json")
			srcW := filepath.Join(archiveDir, relW)
			if _, err := os.Stat(srcW); err == nil {
				if err := archive.CopyFileAtomic(srcW, filepath.Join(stagingDir, relW), 0o644); err != nil {
					return nil, err
				}
				worldDayCount++
			}
		}
	}

	// Build export.manifest.json with SHA-256 hash of every exported file.
	var files []ManifestFile
	if err := filepath.WalkDir(stagingDir, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return wErr
		}
		rel, err := filepath.Rel(stagingDir, path)
		if err != nil {
			return err
		}
		sha, err := archive.SHA256File(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, ManifestFile{
			Path:   filepath.ToSlash(rel),
			SHA256: sha,
			Bytes:  info.Size(),
		})
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	scopeName := "family"
	if privateOnly {
		scopeName = "private"
	} else if opts.IncludeOwnPrivate {
		scopeName = "full"
	}
	man := ExportManifest{
		SchemaVersion: 1,
		ArchiveSlug:   archiveSlug,
		Scope:         scopeName,
		ExportedBy:    callerUsername,
		ExportedUTC:   nowRFC,
		EntryCount:    entryCount,
		WorldDayCount: worldDayCount,
		Skipped:       skipped,
		Files:         files,
	}
	manRaw, err := archive.MarshalCanonical(man)
	if err != nil {
		return nil, err
	}
	if err := archive.WriteFileAtomic(filepath.Join(stagingDir, "export.manifest.json"), manRaw, 0o644); err != nil {
		return nil, err
	}

	if err := os.Rename(stagingDir, finalDir); err != nil {
		return nil, fmt.Errorf("finalize export dir: %w", err)
	}
	committed = true

	relExportDir, err := archive.RelSlash(dataDir, finalDir)
	if err != nil {
		return nil, err
	}
	_ = sqlDB
	return &Result{
		ExportDir:     relExportDir,
		EntryCount:    entryCount,
		WorldDayCount: worldDayCount,
		Warnings:      warnings,
	}, nil
}

func copyEntryBundle(ctx context.Context, srcDir, dstDir string, m archive.EntryManifest, st archive.EntryState) error {
	_ = ctx
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"entry.json", "entry.json.ots", "entry.state.json", "payload.json.age"} {
		src := filepath.Join(srcDir, name)
		if _, err := os.Stat(src); err == nil {
			if err := archive.CopyFileAtomic(src, filepath.Join(dstDir, name), 0o644); err != nil {
				return err
			}
		}
	}
	// Copy any additional *.age encrypted files inside the entry directory (e.g. encrypted attachments).
	if topEntries, err := os.ReadDir(srcDir); err == nil {
		for _, de := range topEntries {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".age") || de.Name() == "payload.json.age" {
				continue
			}
			if err := archive.CopyFileAtomic(filepath.Join(srcDir, de.Name()), filepath.Join(dstDir, de.Name()), 0o644); err != nil {
				return err
			}
		}
	}

	// Copy revisions/
	revSrc := filepath.Join(srcDir, "revisions")
	if entries, err := os.ReadDir(revSrc); err == nil {
		revDst := filepath.Join(dstDir, "revisions")
		if err := os.MkdirAll(revDst, 0o755); err != nil {
			return err
		}
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			if err := archive.CopyFileAtomic(filepath.Join(revSrc, de.Name()), filepath.Join(revDst, de.Name()), 0o644); err != nil {
				return err
			}
		}
	}

	// Copy local original media & verify SHA-256 integrity.
	for _, med := range m.Media {
		if med.Origin != "local" || med.OriginalRelpath == nil || strings.TrimSpace(*med.OriginalRelpath) == "" {
			continue
		}
		srcMed, err := archive.SafeJoinInside(srcDir, *med.OriginalRelpath)
		if err != nil {
			return err
		}
		if _, err := os.Stat(srcMed); err != nil {
			return fmt.Errorf("missing local media %s for entry %s: %w", *med.OriginalRelpath, m.ID, err)
		}
		gotSHA, err := archive.SHA256File(srcMed)
		if err != nil {
			return err
		}
		if med.SHA256 != "" && gotSHA != med.SHA256 {
			return fmt.Errorf("sha256 mismatch on %s: got %s want %s", srcMed, gotSHA, med.SHA256)
		}
		dstMed, err := archive.SafeJoinInside(dstDir, *med.OriginalRelpath)
		if err != nil {
			return err
		}
		if err := archive.CopyFileAtomic(srcMed, dstMed, 0o644); err != nil {
			return err
		}
	}

	// Generate plain-text Markdown companion entry.md for zero-software reading.
	md := renderEntryMarkdown(m, st)
	return archive.WriteFileAtomic(filepath.Join(dstDir, "entry.md"), []byte(md), 0o644)
}

func renderEntryMarkdown(m archive.EntryManifest, st archive.EntryState) string {
	var b strings.Builder
	dateStr := m.Times.DateAbout.DateSort
	if m.Times.DateAbout.DisplayLabel != nil && *m.Times.DateAbout.DisplayLabel != "" {
		dateStr = *m.Times.DateAbout.DisplayLabel
	}
	title := "(Untitled Entry)"
	if m.Title != nil && *m.Title != "" {
		title = *m.Title
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- **Date:** %s (%s)\n", dateStr, m.Times.DateAbout.Precision)
	fmt.Fprintf(&b, "- **Recorded:** %s (%s)\n", m.Times.RecordedUTC, m.Times.RecordedTimezone)
	fmt.Fprintf(&b, "- **Visibility:** %s\n", m.Visibility)
	fmt.Fprintf(&b, "- **Owner:** %s\n", m.OwnerUsername)
	fmt.Fprintf(&b, "- **Entry ID:** %s\n", m.ID)
	fmt.Fprintf(&b, "- **Revision:** %d\n", m.Revision.Version)
	if len(m.Tags) > 0 {
		fmt.Fprintf(&b, "- **Tags:** %s\n", strings.Join(m.Tags, ", "))
	}
	if m.Location.Label != nil && *m.Location.Label != "" {
		fmt.Fprintf(&b, "- **Location:** %s\n", *m.Location.Label)
	}
	if st.OTS.Status != "" {
		fmt.Fprintf(&b, "- **OpenTimestamps:** %s\n", st.OTS.Status)
	}
	b.WriteString("\n---\n\n")
	if m.Body != nil && *m.Body != "" {
		// A rich body is exported as its plain text (SCHEMA §11.8).
		b.WriteString(archive.SearchableBody(m.Body, m.BodyFormat))
		b.WriteString("\n")
	} else if m.Caption != nil && *m.Caption != "" {
		b.WriteString(*m.Caption)
		b.WriteString("\n")
	} else if m.Encryption != nil {
		fmt.Fprintf(&b, "*Encrypted entry payload (%s): `%s`*\n", m.Encryption.Mode, m.Encryption.PayloadRelpath)
	}
	return b.String()
}
