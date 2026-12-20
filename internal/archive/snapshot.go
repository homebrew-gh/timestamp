package archive

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

type fileBackup struct {
	existed bool
	data    []byte
	perm    os.FileMode
}

// EntryDirSnapshot captures pre-write state of an entry directory so any later
// database failure can restore archives/ byte-for-byte (INVARIANTS.md Rule 3).
type EntryDirSnapshot struct {
	entryJSON  fileBackup
	stateJSON  fileBackup
	entryOTS   fileBackup
	revFiles   map[string]bool
	mediaFiles map[string]bool
}

// CaptureEntryDirSnapshot snapshots entry.json, entry.state.json, entry.json.ots, revisions/, and media/.
func CaptureEntryDirSnapshot(entryDir string) (*EntryDirSnapshot, error) {
	s := &EntryDirSnapshot{
		revFiles:   map[string]bool{},
		mediaFiles: map[string]bool{},
	}
	var err error
	if s.entryJSON, err = captureOneFileStrict(filepath.Join(entryDir, "entry.json")); err != nil {
		return nil, err
	}
	if s.stateJSON, err = captureOneFileStrict(filepath.Join(entryDir, "entry.state.json")); err != nil {
		return nil, err
	}
	if s.entryOTS, err = captureOneFileStrict(filepath.Join(entryDir, "entry.json.ots")); err != nil {
		return nil, err
	}
	if ents, err := os.ReadDir(filepath.Join(entryDir, "revisions")); err == nil {
		for _, de := range ents {
			s.revFiles[de.Name()] = true
		}
	}
	mediaRoot := filepath.Join(entryDir, "media")
	_ = filepath.WalkDir(mediaRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if rel, rErr := filepath.Rel(mediaRoot, path); rErr == nil && rel != "." {
			s.mediaFiles[rel] = true
		}
		return nil
	})
	return s, nil
}

// Rollback restores entryDir to its exact pre-write byte state (moving currentDir
// back to origDir first if the folder moved across visibility buckets).
func (s *EntryDirSnapshot) Rollback(currentDir, origDir string) {
	if s == nil {
		return
	}
	targetDir := origDir
	if currentDir != "" && origDir != "" && filepath.Clean(currentDir) != filepath.Clean(origDir) {
		_ = os.MkdirAll(filepath.Dir(origDir), 0o755)
		if err := os.Rename(currentDir, origDir); err != nil {
			targetDir = currentDir
		} else {
			_ = os.Remove(filepath.Dir(filepath.Clean(currentDir)))
		}
	} else if targetDir == "" {
		targetDir = currentDir
	}
	restoreOneFile(filepath.Join(targetDir, "entry.json"), s.entryJSON)
	restoreOneFile(filepath.Join(targetDir, "entry.state.json"), s.stateJSON)
	restoreOneFile(filepath.Join(targetDir, "entry.json.ots"), s.entryOTS)

	revDir := filepath.Join(targetDir, "revisions")
	if ents, err := os.ReadDir(revDir); err == nil {
		for _, de := range ents {
			if !s.revFiles[de.Name()] {
				_ = os.RemoveAll(filepath.Join(revDir, de.Name()))
			}
		}
	}
	mediaRoot := filepath.Join(targetDir, "media")
	if _, err := os.Stat(mediaRoot); err == nil {
		var extras []string
		_ = filepath.WalkDir(mediaRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, rErr := filepath.Rel(mediaRoot, path)
			if rErr == nil && rel != "." && !s.mediaFiles[rel] {
				extras = append(extras, path)
			}
			return nil
		})
		for i := len(extras) - 1; i >= 0; i-- {
			_ = os.RemoveAll(extras[i])
		}
		if len(s.mediaFiles) == 0 {
			if ents, rErr := os.ReadDir(mediaRoot); rErr == nil && len(ents) == 0 {
				_ = os.Remove(mediaRoot)
			}
		}
	}
}

// CatalogSnapshot captures pre-write bytes of archive/private entities.json and archive.json
// so any DB failure after a catalog disk write restores exact bytes on disk.
type CatalogSnapshot struct {
	files map[string]fileBackup
}

// CaptureCatalogSnapshot snapshots entities.json and optional private/<owner>/entities.json.
// Callers MUST hold EntryLocker.LockArchive(archiveDir) across capture, disk write,
// database write, and any Rollback so an undo never overwrites concurrent catalog writes
// (INVARIANTS.md rule 3).
func CaptureCatalogSnapshot(archiveDir, ownerUsername string, includeArchiveManifest bool) *CatalogSnapshot {
	cs := &CatalogSnapshot{files: map[string]fileBackup{}}
	paths := []string{filepath.Join(archiveDir, "entities.json")}
	if ownerUsername != "" {
		paths = append(paths, filepath.Join(archiveDir, "private", ownerUsername, "entities.json"))
	}
	if includeArchiveManifest {
		paths = append(paths, filepath.Join(archiveDir, "archive.json"))
	}
	for _, p := range paths {
		cs.files[p] = captureOneFile(p)
	}
	return cs
}

// Rollback restores all snapshotted catalog files to their exact pre-write bytes.
func (cs *CatalogSnapshot) Rollback() {
	if cs == nil {
		return
	}
	for p, fb := range cs.files {
		restoreOneFile(p, fb)
	}
}

func captureOneFileStrict(path string) (fileBackup, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileBackup{existed: false}, nil
		}
		return fileBackup{}, err
	}
	b, rErr := os.ReadFile(path)
	if rErr != nil {
		if errors.Is(rErr, os.ErrNotExist) {
			return fileBackup{existed: false}, nil
		}
		return fileBackup{}, rErr
	}
	return fileBackup{existed: true, data: b, perm: info.Mode().Perm()}, nil
}

func captureOneFile(path string) fileBackup {
	fb, err := captureOneFileStrict(path)
	if err != nil {
		return fileBackup{existed: false}
	}
	return fb
}

func restoreOneFile(path string, fb fileBackup) {
	if !fb.existed {
		_ = os.Remove(path)
		return
	}
	perm := fb.perm
	if perm == 0 {
		perm = 0o644
	}
	_ = WriteFileAtomic(path, fb.data, perm)
}
