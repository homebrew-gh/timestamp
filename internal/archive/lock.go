package archive

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// EntryLocker provides per-entry and per-archive in-process mutexes so
// concurrent edits, shares, pins, and entity catalog updates serialize cleanly
// without blocking unrelated entries.
type EntryLocker struct {
	mu      sync.Mutex
	entries map[string]*refLock
}

type refLock struct {
	mu   sync.Mutex
	refs int
}

// NewEntryLocker creates a ready-to-use EntryLocker.
func NewEntryLocker() *EntryLocker {
	return &EntryLocker{
		entries: make(map[string]*refLock),
	}
}

// Lock acquires an exclusive mutex for key and returns its unlock function.
func (l *EntryLocker) Lock(key string) func() {
	l.mu.Lock()
	rl, ok := l.entries[key]
	if !ok {
		rl = &refLock{}
		l.entries[key] = rl
	}
	rl.refs++
	l.mu.Unlock()

	rl.mu.Lock()
	return func() {
		rl.mu.Unlock()
		l.mu.Lock()
		rl.refs--
		if rl.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
	}
}

// LockArchive serializes read-modify-write operations on an archive's catalog JSON files.
func (l *EntryLocker) LockArchive(archiveDir string) func() {
	return l.Lock("archive:" + filepath.Clean(archiveDir))
}

// DataDirLock holds an OS-level flock on <dataDir>/.timestamp.lock so reindex
// and a live serve process do not trample in-flight temp files.
type DataDirLock struct {
	f *os.File
}

// AcquireDataDirLock opens and locks <dataDir>/.timestamp.lock (exclusive=true
// for reindex/restore, exclusive=false for serve startup/runtime).
func AcquireDataDirLock(dataDir string, exclusive bool) (*DataDirLock, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir dataDir lock parent: %w", err)
	}
	lockPath := filepath.Join(dataDir, ".timestamp.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open data lock %s: %w", lockPath, err)
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("acquire data lock %s: %w (is another TimeStamp process running?)", lockPath, err)
	}
	return &DataDirLock{f: f}, nil
}

// Release unlocks and closes the underlying lock file.
func (d *DataDirLock) Release() {
	if d == nil || d.f == nil {
		return
	}
	_ = syscall.Flock(int(d.f.Fd()), syscall.LOCK_UN)
	_ = d.f.Close()
	d.f = nil
}
