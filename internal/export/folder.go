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
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

var ErrForbidden = errors.New("forbidden export scope")

// Options configures a plain-folder export (SCHEMA.md §6).
type Options struct {
	IncludeOwnPrivate bool
	IncludeOwnLegacy  bool
	Now               time.Time
}

// Result reports what was written to an export bundle folder.
type Result struct {
	ExportDir     string `json:"export_dir"`
	EntryCount    int    `json:"entry_count"`
	WorldDayCount int    `json:"world_day_count"`
}

// ExportFolder writes a self-contained plain-folder archive under
// <archiveDir>/exports/export-<stamp>-<rand>/ following SCHEMA.md §6 permissions.
func ExportFolder(
	ctx context.Context,
	dataDir string,
	sqlDB *sql.DB,
	archiveSlug string,
	callerUsername string,
	isArchiveOwner bool,
	opts Options,
) (*Result, error) {
	if !isArchiveOwner && !opts.IncludeOwnPrivate && !opts.IncludeOwnLegacy {
		return nil, fmt.Errorf("%w: non-owners may only export their own private or legacy entries", ErrForbidden)
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}

	archiveDir := filepath.Join(dataDir, "archives", archiveSlug)
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	exportName := fmt.Sprintf("export-%s-%s", opts.Now.UTC().Format("20060102-150405"), hex.EncodeToString(suffix[:]))
	exportDir := filepath.Join(archiveDir, "exports", exportName)
	if err := os.MkdirAll(exportDir, 0o755); err != nil {
		return nil, fmt.Errorf("create export dir: %w", err)
	}

	// Always copy archive.json and README.md.
	for _, name := range []string{"archive.json", "README.md"} {
		src := filepath.Join(archiveDir, name)
		if _, err := os.Stat(src); err == nil {
			if err := archive.CopyFileAtomic(src, filepath.Join(exportDir, name), 0o644); err != nil {
				return nil, err
			}
		}
	}

	if isArchiveOwner {
		for _, name := range []string{"entities.json", "legacy.json"} {
			src := filepath.Join(archiveDir, name)
			if _, err := os.Stat(src); err == nil {
				if err := archive.CopyFileAtomic(src, filepath.Join(exportDir, name), 0o644); err != nil {
					return nil, err
				}
			}
		}
	}

	if opts.IncludeOwnPrivate && callerUsername != "" {
		privEnt := filepath.Join(archiveDir, "private", callerUsername, "entities.json")
		if _, err := os.Stat(privEnt); err == nil {
			dst := filepath.Join(exportDir, "private", callerUsername, "entities.json")
			if err := archive.CopyFileAtomic(privEnt, dst, 0o644); err != nil {
				return nil, err
			}
		}
	}

	// Collect allowed entry folders using SQLite metadata + visibility rules,
	// falling back directly to disk manifests.
	var roots []string
	if isArchiveOwner {
		roots = append(roots, filepath.Join(archiveDir, "family"))
	}
	if opts.IncludeOwnPrivate && callerUsername != "" {
		roots = append(roots, filepath.Join(archiveDir, "private", callerUsername))
	}
	if opts.IncludeOwnLegacy && callerUsername != "" {
		roots = append(roots, filepath.Join(archiveDir, "legacy", callerUsername))
	}

	res := &Result{ExportDir: exportDir}
	referencedDates := map[string]bool{}

	for _, root := range roots {
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			manifestPath := filepath.Join(path, "entry.json")
			rawM, statErr := os.ReadFile(manifestPath)
			if statErr != nil {
				return nil
			}
			var m archive.EntryManifest
			if jErr := json.Unmarshal(rawM, &m); jErr != nil {
				return fmt.Errorf("parse %s: %w", manifestPath, jErr)
			}
			// Never export another user's private or legacy entries even if misplaced.
			if (m.Visibility == "private" || m.Visibility == "after_death") && m.OwnerUsername != callerUsername {
				return filepath.SkipDir
			}
			var st archive.EntryState
			if rawSt, err := os.ReadFile(filepath.Join(path, "entry.state.json")); err == nil {
				_ = json.Unmarshal(rawSt, &st)
			}
			if st.DeletedUTC != nil {
				return filepath.SkipDir
			}

			relEntryDir, err := filepath.Rel(archiveDir, path)
			if err != nil {
				return err
			}
			dstEntryDir := filepath.Join(exportDir, relEntryDir)
			if err := copyEntryBundle(ctx, path, dstEntryDir, m, st); err != nil {
				return err
			}
			res.EntryCount++
			if len(m.Times.DateAbout.DateSort) >= 10 {
				referencedDates[m.Times.DateAbout.DateSort] = true
			}
			return filepath.SkipDir
		})
		if err != nil {
			return nil, err
		}
	}

	// Copy only the world snapshots referenced by exported entries (rule 10).
	if isArchiveOwner {
		for dateStr := range referencedDates {
			if len(dateStr) < 4 {
				continue
			}
			relW := filepath.Join("world", dateStr[:4], dateStr+".json")
			srcW := filepath.Join(archiveDir, relW)
			if _, err := os.Stat(srcW); err == nil {
				if err := archive.CopyFileAtomic(srcW, filepath.Join(exportDir, relW), 0o644); err != nil {
					return nil, err
				}
				res.WorldDayCount++
			}
		}
	}

	_ = sqlDB
	return res, nil
}

func copyEntryBundle(ctx context.Context, srcDir, dstDir string, m archive.EntryManifest, st archive.EntryState) error {
	_ = ctx
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"entry.json", "entry.json.ots", "entry.state.json"} {
		src := filepath.Join(srcDir, name)
		if _, err := os.Stat(src); err == nil {
			if err := archive.CopyFileAtomic(src, filepath.Join(dstDir, name), 0o644); err != nil {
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
		if med.Origin != "local" || med.OriginalRelpath == nil {
			continue
		}
		srcMed := filepath.Join(srcDir, filepath.FromSlash(*med.OriginalRelpath))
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
		dstMed := filepath.Join(dstDir, filepath.FromSlash(*med.OriginalRelpath))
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
	fmt.Fprintf(&b, "- **Owner:** %s\n", m.OwnerUsername)
	fmt.Fprintf(&b, "- **Type / Visibility:** %s / %s\n", m.Type, m.Visibility)
	if len(m.Tags) > 0 {
		fmt.Fprintf(&b, "- **Tags:** %s\n", strings.Join(m.Tags, ", "))
	}
	if m.Location.Label != nil && *m.Location.Label != "" {
		fmt.Fprintf(&b, "- **Location:** %s\n", *m.Location.Label)
	}
	b.WriteString("\n")
	if m.Encryption != nil {
		fmt.Fprintf(&b, "_Content is encrypted (%s) in `%s`._\n", m.Encryption.Mode, m.Encryption.PayloadRelpath)
		return b.String()
	}
	if m.Caption != nil && *m.Caption != "" {
		b.WriteString(*m.Caption + "\n\n")
	}
	if m.Body != nil && *m.Body != "" {
		b.WriteString(*m.Body + "\n\n")
	}
	for _, med := range m.Media {
		if corr, ok := m.TranscriptCorrections[med.ID]; ok && corr != "" {
			fmt.Fprintf(&b, "## Transcript (%s)\n\n%s\n\n", med.ID, corr)
		} else if mst, ok := st.Media[med.ID]; ok && mst.Transcript.Text != nil && *mst.Transcript.Text != "" {
			fmt.Fprintf(&b, "## Transcript (%s)\n\n%s\n\n", med.ID, *mst.Transcript.Text)
		}
	}
	return b.String()
}
