package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/media"
	"golang.org/x/sys/unix"
)

const (
	defaultUploadMaxBytes       int64 = 2 << 30  // 2 GiB
	defaultUploadQuotaCount     int   = 50       // 50 unattached uploads per uploader
	defaultUploadQuotaBytes     int64 = 5 << 30  // 5 GiB unattached total per uploader
	defaultUploadFreeSpaceFloor int64 = 5 << 30  // 5 GiB minimum free on data FS
	maxUploadChunkBytes         int64 = 64 << 20 // 64 MiB per PATCH
	uploadTTL                         = 24 * time.Hour
)

func (s *Server) uploadLimits() (maxFile, quotaBytes, freeFloor int64, quotaCount int) {
	maxFile = s.cfg.UploadMaxBytes
	if maxFile <= 0 {
		maxFile = defaultUploadMaxBytes
	}
	quotaCount = s.cfg.UploadQuotaCount
	if quotaCount <= 0 {
		quotaCount = defaultUploadQuotaCount
	}
	quotaBytes = s.cfg.UploadQuotaBytes
	if quotaBytes <= 0 {
		quotaBytes = defaultUploadQuotaBytes
	}
	freeFloor = s.cfg.UploadFreeSpaceFloor
	if freeFloor <= 0 {
		freeFloor = defaultUploadFreeSpaceFloor
	}
	return maxFile, quotaBytes, freeFloor, quotaCount
}

func (s *Server) withUploadWriteScope(next func(http.ResponseWriter, *http.Request, *auth.Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.isCookieAuthRequest(r) && isMutatingMethod(r.Method) {
			if err := s.verifyUploadCookieCSRF(r); err != nil {
				s.writeError(w, err)
				return
			}
		}
		p, err := s.auth.AuthenticateRequest(r.Context(), r, s.ExpectedRequestURL(r), nil)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if !p.HasScope("write") && !p.HasScope("capture") {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		next(w, r, p)
	}
}

func (s *Server) verifyUploadCookieCSRF(r *http.Request) error {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
		return fmt.Errorf("%w: cross-site request rejected", auth.ErrForbidden)
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return fmt.Errorf("%w: Origin header required for cookie writes", auth.ErrForbidden)
	}
	expU, err := urlParseClean(s.ExpectedRequestURL(r))
	if err != nil {
		return auth.ErrForbidden
	}
	origU, err := urlParseClean(origin)
	if err != nil || !originsMatchForCSRF(origU, expU) {
		return fmt.Errorf("%w: Origin mismatch", auth.ErrForbidden)
	}
	return nil
}

func parseTusFilename(metaHdr string) string {
	for _, pair := range strings.Split(metaHdr, ",") {
		fields := strings.Fields(strings.TrimSpace(pair))
		if len(fields) == 2 && fields[0] == "filename" {
			raw, err := base64.StdEncoding.DecodeString(fields[1])
			if err != nil {
				raw, err = base64.RawStdEncoding.DecodeString(fields[1])
			}
			if err == nil {
				name := filepath.Base(strings.TrimSpace(string(raw)))
				if name != "" && name != "." && name != ".." && !strings.ContainsRune(name, '\x00') {
					return name
				}
			}
		}
	}
	return ""
}

func checkTusResumable(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Tus-Resumable", "1.0.0")
	if strings.TrimSpace(r.Header.Get("Tus-Resumable")) != "1.0.0" {
		w.WriteHeader(http.StatusPreconditionFailed)
		return false
	}
	return true
}

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if acc.Role == "reader" {
		s.writeError(w, auth.ErrForbidden)
		return
	}
	if !checkTusResumable(w, r) {
		return
	}

	rawLen := strings.TrimSpace(r.Header.Get("Upload-Length"))
	if rawLen == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Upload-Length header is required"})
		return
	}
	expectedBytes, err := strconv.ParseInt(rawLen, 10, 64)
	if err != nil || expectedBytes < 0 {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid Upload-Length"})
		return
	}
	maxFile, quotaBytes, freeFloor, quotaCount := s.uploadLimits()
	if expectedBytes > maxFile {
		s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "upload exceeds maximum size"})
		return
	}

	// Free-space floor on the data filesystem (SCHEMA.md §10.3 -> 507).
	stagingDir := s.cfg.StagingUploadsDir()
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		s.writeError(w, err)
		return
	}
	var fsStat unix.Statfs_t
	if err := unix.Statfs(stagingDir, &fsStat); err == nil && fsStat.Bsize > 0 {
		avail := uint64(fsStat.Bavail) * uint64(fsStat.Bsize)
		need := uint64(freeFloor) + uint64(expectedBytes)
		if avail < need {
			s.writeJSON(w, http.StatusInsufficientStorage, map[string]any{"error": "insufficient storage"})
			return
		}
	}

	var curCount int
	var curBytes int64
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*), COALESCE(SUM(expected_bytes), 0)
		   FROM uploads
		  WHERE owner_user_id = ? AND status IN ('uploading', 'complete')`,
		p.UserID,
	).Scan(&curCount, &curBytes); err != nil {
		s.writeError(w, err)
		return
	}
	if curCount >= quotaCount || curBytes+expectedBytes > quotaBytes {
		s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "quota exceeded"})
		return
	}

	uploadID := uuid.NewString()
	filename := parseTusFilename(r.Header.Get("Upload-Metadata"))
	relpath := filepath.ToSlash(filepath.Join("staging", "uploads", uploadID))
	absPath, err := archive.SafeJoinInside(stagingDir, uploadID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	f, err := os.OpenFile(absPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		s.writeError(w, err)
		return
	}
	_ = f.Close()

	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	expStr := now.Add(uploadTTL).Format(time.RFC3339)
	status := "uploading"
	var shaPtr *string
	if expectedBytes == 0 {
		status = "complete"
		h := sha256.Sum256(nil)
		sHex := hex.EncodeToString(h[:])
		shaPtr = &sHex
	}

	if _, err := s.db.ExecContext(r.Context(),
		`INSERT INTO uploads (
			id, archive_id, owner_user_id, filename, mime, detected_mime,
			expected_bytes, received_bytes, sha256, status, relpath, created_utc, updated_utc, expires_utc
		) VALUES (?, ?, ?, ?, 'application/octet-stream', 'application/octet-stream', ?, 0, ?, ?, ?, ?, ?, ?)`,
		uploadID, acc.ArchiveID, p.UserID, filename, expectedBytes, shaPtr, status, relpath, nowStr, nowStr, expStr,
	); err != nil {
		_ = os.Remove(absPath)
		s.writeError(w, err)
		return
	}

	w.Header().Set("Tus-Resumable", "1.0.0")
	w.Header().Set("Location", fmt.Sprintf("/api/v1/archives/%s/uploads/%s", acc.Slug, uploadID))
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) handleHeadUpload(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if acc.Role == "reader" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	uploadID := strings.TrimSpace(r.PathValue("uploadId"))
	if uploadID == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	defer s.locker.Lock("upload:" + uploadID)()

	var expected, received int64
	var status string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT expected_bytes, received_bytes, status
		   FROM uploads
		  WHERE id = ? AND archive_id = ? AND owner_user_id = ? AND status IN ('uploading', 'complete')`,
		uploadID, acc.ArchiveID, p.UserID,
	).Scan(&expected, &received, &status)
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	if !checkTusResumable(w, r) {
		return
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(received, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(expected, 10))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handlePatchUpload(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if acc.Role == "reader" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	uploadID := strings.TrimSpace(r.PathValue("uploadId"))
	if uploadID == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	defer s.locker.Lock("upload:" + uploadID)()

	var expected, received int64
	var status, relpath string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT expected_bytes, received_bytes, status, relpath
		   FROM uploads
		  WHERE id = ? AND archive_id = ? AND owner_user_id = ? AND status IN ('uploading', 'complete')`,
		uploadID, acc.ArchiveID, p.UserID,
	).Scan(&expected, &received, &status, &relpath)
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	if !checkTusResumable(w, r) {
		return
	}
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
	if err != nil || mt != "application/offset+octet-stream" {
		s.writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "Content-Type must be application/offset+octet-stream"})
		return
	}
	rawOff := strings.TrimSpace(r.Header.Get("Upload-Offset"))
	if rawOff == "" {
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": "offset mismatch"})
		return
	}
	off, err := strconv.ParseInt(rawOff, 10, 64)
	if err != nil || off != received {
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": "offset mismatch"})
		return
	}

	// Read chunk into memory (up to maxUploadChunkBytes+1) before touching disk so >64 MiB
	// or overflow past Upload-Length leaves staging file untouched with 413.
	chunk, err := io.ReadAll(io.LimitReader(r.Body, maxUploadChunkBytes+1))
	if err != nil {
		s.writeError(w, err)
		return
	}
	if int64(len(chunk)) > maxUploadChunkBytes || received+int64(len(chunk)) > expected {
		s.writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "upload chunk exceeds limits"})
		return
	}

	absPath, err := archive.SafeJoinInside(s.cfg.DataDir, filepath.FromSlash(relpath))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	f, err := os.OpenFile(absPath, os.O_WRONLY, 0o600)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if _, err := f.Seek(received, io.SeekStart); err != nil {
		_ = f.Close()
		s.writeError(w, err)
		return
	}
	if len(chunk) > 0 {
		if _, err := f.Write(chunk); err != nil {
			_ = f.Close()
			s.writeError(w, err)
			return
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		s.writeError(w, err)
		return
	}
	if err := f.Close(); err != nil {
		s.writeError(w, err)
		return
	}

	newReceived := received + int64(len(chunk))
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	expStr := now.Add(uploadTTL).Format(time.RFC3339)

	newStatus := status
	detectedMIME := "application/octet-stream"
	var shaPtr *string
	if newReceived == expected {
		newStatus = "complete"
		sumHex, err := archive.SHA256File(absPath)
		if err != nil {
			s.writeError(w, err)
			return
		}
		shaPtr = &sumHex
		if dm, dErr := media.DetectFile(absPath); dErr == nil && dm != "" {
			detectedMIME = dm
		}
	}

	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE uploads
		    SET received_bytes = ?, status = ?, detected_mime = ?, sha256 = COALESCE(?, sha256), updated_utc = ?, expires_utc = ?
		  WHERE id = ? AND owner_user_id = ? AND status IN ('uploading', 'complete')`,
		newReceived, newStatus, detectedMIME, shaPtr, nowStr, expStr, uploadID, p.UserID,
	); err != nil {
		s.writeError(w, err)
		return
	}

	w.Header().Set("Tus-Resumable", "1.0.0")
	w.Header().Set("Upload-Offset", strconv.FormatInt(newReceived, 10))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteUpload(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if acc.Role == "reader" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	uploadID := strings.TrimSpace(r.PathValue("uploadId"))
	if uploadID == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	defer s.locker.Lock("upload:" + uploadID)()

	var status, relpath string
	err = s.db.QueryRowContext(r.Context(),
		`SELECT status, relpath FROM uploads WHERE id = ? AND archive_id = ? AND owner_user_id = ?`,
		uploadID, acc.ArchiveID, p.UserID,
	).Scan(&status, &relpath)
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	if _, err := s.db.ExecContext(r.Context(),
		`DELETE FROM uploads WHERE id = ? AND archive_id = ? AND owner_user_id = ?`,
		uploadID, acc.ArchiveID, p.UserID,
	); err != nil {
		s.writeError(w, err)
		return
	}
	// DELETE of an attached upload removes only its DB row, never the entry's media file (§10.3).
	if status != "attached" {
		if absPath, jErr := archive.SafeJoinInside(s.cfg.DataDir, filepath.FromSlash(relpath)); jErr == nil {
			_ = os.Remove(absPath)
		}
	}
	w.Header().Set("Tus-Resumable", "1.0.0")
	w.WriteHeader(http.StatusNoContent)
}

func urlParseClean(raw string) (*urlWrapper, error) {
	return parseURLWrapper(raw)
}
