package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/media"
)

type urlWrapper = url.URL

func parseURLWrapper(raw string) (*url.URL, error) {
	return url.Parse(raw)
}

func (s *Server) handleMediaOriginal(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.serveMediaKind(w, r, p, "original")
}

func (s *Server) handleMediaProxy(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.serveMediaKind(w, r, p, "proxy")
}

func (s *Server) handleMediaThumb(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.serveMediaKind(w, r, p, "thumb")
}

func (s *Server) handleMediaWordsJSON(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.serveMediaKind(w, r, p, "words")
}

func (s *Server) handleMediaCaptionsVTT(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	s.serveMediaKind(w, r, p, "vtt")
}

func (s *Server) serveMediaKind(w http.ResponseWriter, r *http.Request, p *auth.Principal, kind string) {
	mediaID := strings.TrimSpace(r.PathValue("mediaId"))
	if mediaID == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	visCond, visArgs := visibleEntryAccessWhere("e", p, nowStr, "all", "any")

	var (
		archiveID, archiveSlug, entryRel, ownerUID, vis, encMode string
		deletedUTC, unlockUTC                                    sql.NullString
		readOnly                                                 int
		origRel, proxyRel, t400Rel, t1080Rel                     sql.NullString
		wordsRel, vttRel                                         sql.NullString
	)
	query := fmt.Sprintf(
		`SELECT a.id, a.slug, e.manifest_relpath, e.owner_user_id, e.visibility, e.encryption_mode,
		        e.deleted_utc, e.unlock_at_utc, e.read_only,
		        m.original_relpath, m.proxy_relpath, m.thumb_400_relpath, m.thumb_1080_relpath,
		        m.words_relpath, m.vtt_relpath
		   FROM media_assets m
		   JOIN entries e ON e.id = m.entry_id
		   JOIN archives a ON a.id = e.archive_id
		   JOIN archive_members am ON am.archive_id = a.id AND am.user_id = ?
		  WHERE m.id = ?
		    AND (e.deleted_utc IS NULL OR e.owner_user_id = ?)
		    AND %s`,
		visCond,
	)
	args := make([]any, 0, 3+len(visArgs))
	args = append(args, p.UserID, mediaID, p.UserID)
	args = append(args, visArgs...)

	err := s.db.QueryRowContext(r.Context(), query, args...).Scan(
		&archiveID, &archiveSlug, &entryRel, &ownerUID, &vis, &encMode,
		&deletedUTC, &unlockUTC, &readOnly,
		&origRel, &proxyRel, &t400Rel, &t1080Rel,
		&wordsRel, &vttRel,
	)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !p.AllowsArchive(archiveID) {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	// Encrypted entries are strictly owner-only, and serve `original` only (§10.6).
	if encMode != "none" {
		if ownerUID != p.UserID || kind != "original" {
			s.writeError(w, auth.ErrNotFound)
			return
		}
	}

	cacheCtrl := "private, no-cache"
	isTimeLocked := unlockUTC.Valid && unlockUTC.String > nowStr
	if vis == "private" || vis == "after_death" || isTimeLocked || encMode != "none" || deletedUTC.Valid || readOnly == 1 {
		cacheCtrl = "private, no-store"
	}
	setMediaSecurityHeaders := func() {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		w.Header().Set("Vary", "Authorization, Cookie")
		w.Header().Set("Cache-Control", cacheCtrl)
	}

	var rel sql.NullString
	var detectKind string
	switch kind {
	case "original":
		rel = origRel
		detectKind = "media"
	case "proxy":
		rel = proxyRel
		detectKind = "media"
	case "thumb":
		wParam := strings.TrimSpace(r.URL.Query().Get("w"))
		switch wParam {
		case "", "400":
			rel = t400Rel
		case "1080":
			rel = t1080Rel
		default:
			setMediaSecurityHeaders()
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid width parameter"})
			return
		}
		detectKind = "media"
	case "words":
		rel = wordsRel
		detectKind = "words"
	case "vtt":
		rel = vttRel
		detectKind = "vtt"
	default:
		s.writeError(w, auth.ErrNotFound)
		return
	}

	if !rel.Valid || strings.TrimSpace(rel.String) == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	entryManifestAbs, err := archive.SafeJoinInside(filepath.Join(s.cfg.DataDir, "archives", archiveSlug), filepath.FromSlash(entryRel))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	entryDir := filepath.Dir(entryManifestAbs)
	targetAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(rel.String))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	f, err := os.Open(targetAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.writeError(w, auth.ErrNotFound)
			return
		}
		s.writeError(w, err)
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		s.writeError(w, auth.ErrNotFound)
		return
	}

	ct, disp, err := media.SafeContentTypeForPath(targetAbs, detectKind)
	if err != nil {
		s.writeError(w, err)
		return
	}
	setMediaSecurityHeaders()
	w.Header().Set("Content-Type", ct)
	if disp != "" {
		w.Header().Set("Content-Disposition", disp)
	}
	http.ServeContent(w, r, filepath.Base(targetAbs), fi.ModTime(), f)
}
