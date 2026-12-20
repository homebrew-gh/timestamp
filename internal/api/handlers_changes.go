package api

// The sync feed (SCHEMA §12.2): GET /api/v1/archives/{slug}/changes.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
)

const (
	changesDefaultLimit = 500
	changesMaxLimit     = 1000

	syncCursorFormat   = 1
	syncCursorPlainLen = 1 + 8 + 8 + 16
	syncCursorNonceLen = 12
	syncCursorRawLen   = syncCursorNonceLen + syncCursorPlainLen + 16 // + GCM tag
)

var errResync = errors.New("resync")

type syncCursor struct {
	pos, floor int64
	fp         [16]byte
}

func syncCursorAEAD(epoch string) (cipher.AEAD, error) {
	key := sha256.Sum256([]byte("timestamp sync cursor v1|" + epoch))
	blk, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// syncFingerprint binds a cursor to one archive, person, set of allowed
// visibilities, and caller kind (person vs agent key), so a cursor made for
// other access answers 410.
func syncFingerprint(archiveID string, p *auth.Principal) [16]byte {
	vis := allowedVisibilitySet(p.AllowedVisibilities)
	sort.Strings(vis)
	kind := "person"
	if p.IsAgentKey() {
		kind = "agent"
	}
	sum := sha256.Sum256([]byte(archiveID + "|" + p.UserID + "|" + strings.Join(vis, ",") + "|" + kind))
	var fp [16]byte
	copy(fp[:], sum[:16])
	return fp
}

func encodeSyncCursor(epoch string, c syncCursor) (string, error) {
	aead, err := syncCursorAEAD(epoch)
	if err != nil {
		return "", err
	}
	plain := make([]byte, syncCursorPlainLen)
	plain[0] = syncCursorFormat
	binary.BigEndian.PutUint64(plain[1:9], uint64(c.pos))
	binary.BigEndian.PutUint64(plain[9:17], uint64(c.floor))
	copy(plain[17:], c.fp[:])
	nonce := make([]byte, syncCursorNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, nil)), nil
}

// decodeSyncCursor returns auth.ErrValidation-shaped "invalid cursor" for a
// malformed cursor and errResync for one that doesn't open.
func decodeSyncCursor(epoch, raw string) (syncCursor, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(b) != syncCursorRawLen {
		return syncCursor{}, errInvalidSyncCursor
	}
	aead, err := syncCursorAEAD(epoch)
	if err != nil {
		return syncCursor{}, err
	}
	plain, err := aead.Open(nil, b[:syncCursorNonceLen], b[syncCursorNonceLen:], nil)
	if err != nil || len(plain) != syncCursorPlainLen || plain[0] != syncCursorFormat {
		return syncCursor{}, errResync
	}
	var c syncCursor
	c.pos = int64(binary.BigEndian.Uint64(plain[1:9]))
	c.floor = int64(binary.BigEndian.Uint64(plain[9:17]))
	copy(c.fp[:], plain[17:])
	return c, nil
}

var errInvalidSyncCursor = errors.New("invalid cursor")

func parseChangesLimit(raw string) (int, bool) {
	if raw == "" {
		return changesDefaultLimit, true
	}
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > changesMaxLimit {
		return 0, false
	}
	return n, true
}

func (s *Server) serverMetaInt(ctx context.Context, key string) (int64, error) {
	var v sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT value FROM server_meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) || !v.Valid || v.String == "" {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v.String, 10, 64)
}

type syncItem struct {
	seq     int64
	id      string
	removed bool
	deleted bool
}

type syncChanged struct {
	viewEntrySummary
	Ref     string `json:"ref"`
	Pos     int    `json:"pos"`
	Deleted bool   `json:"deleted"`
}

type syncMarker struct {
	Ref     string `json:"ref"`
	ID      string `json:"id"`
	Pos     int    `json:"pos"`
	Deleted bool   `json:"deleted"`
}

type syncRemoved struct {
	Ref string `json:"ref"`
	ID  string `json:"id"`
	Pos int    `json:"pos"`
}

func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	ctx := r.Context()
	acc, err := s.requireArchiveAccess(ctx, p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	q := r.URL.Query()
	limit, ok := parseChangesLimit(q.Get("limit"))
	if !ok {
		s.viewError(w, "invalid limit")
		return
	}

	// S first: every number up to it is committed (writes number inside serialized transactions).
	top, err := s.serverMetaInt(ctx, "change_seq")
	if err != nil {
		s.writeError(w, err)
		return
	}
	var epoch string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM server_meta WHERE key = 'sync_epoch'`).Scan(&epoch); err != nil {
		s.writeError(w, err)
		return
	}
	pruned, err := s.serverMetaInt(ctx, "removals_pruned_seq")
	if err != nil {
		s.writeError(w, err)
		return
	}
	fp := syncFingerprint(acc.ArchiveID, p)
	cur := syncCursor{pos: 0, floor: top, fp: fp}
	if q.Has("start") {
		// Starting from now: the cursor a full listing would end with.
		if q.Get("start") != "now" || q.Has("cursor") {
			s.viewError(w, "invalid start")
			return
		}
		nc, err := encodeSyncCursor(epoch, syncCursor{pos: top, floor: top, fp: fp})
		if err != nil {
			s.writeError(w, err)
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"changed": []any{}, "removed": []syncRemoved{}, "next_cursor": nc, "more": false})
		return
	}
	if raw := q.Get("cursor"); raw != "" {
		c, err := decodeSyncCursor(epoch, raw)
		switch {
		case errors.Is(err, errInvalidSyncCursor):
			s.viewError(w, "invalid cursor")
			return
		case err != nil:
			s.writeJSON(w, http.StatusGone, map[string]any{"error": "resync"})
			return
		}
		if c.fp != fp || c.pos > top || max(c.pos, c.floor) < pruned {
			s.writeJSON(w, http.StatusGone, map[string]any{"error": "resync"})
			return
		}
		cur = c
	}

	items, more, err := s.syncCandidates(ctx, acc, p, cur, top, limit)
	if err != nil {
		s.writeError(w, err)
		return
	}

	// Summaries for the live entries on the page.
	var liveIDs []string
	for _, it := range items {
		if !it.removed && !it.deleted {
			liveIDs = append(liveIDs, it.id)
		}
	}
	summaries := map[string]viewEntrySummary{}
	if len(liveIDs) > 0 {
		from, args := s.viewEntryFrom(acc, p, viewEntryFilter{Scope: "all"})
		query := viewEntrySelect + from + ` AND e.id IN (` + placeholders(len(liveIDs)) + `)`
		for _, id := range liveIDs {
			args = append(args, id)
		}
		list, _, err := s.scanViewEntries(ctx, acc, p, query, args, len(liveIDs))
		if err != nil {
			s.writeError(w, err)
			return
		}
		for _, sm := range list {
			summaries[sm.ID] = sm
		}
	}

	changed := []any{}
	removed := []syncRemoved{}
	pos := 0
	for _, it := range items {
		ref := "timestamp:entry:" + it.id
		switch {
		case it.removed:
			pos++
			removed = append(removed, syncRemoved{Ref: ref, ID: it.id, Pos: pos})
		case it.deleted:
			pos++
			changed = append(changed, syncMarker{Ref: ref, ID: it.id, Pos: pos, Deleted: true})
		default:
			sm, ok := summaries[it.id]
			if !ok {
				// Hidden since the page was chosen: its removal has a later number.
				continue
			}
			pos++
			changed = append(changed, syncChanged{viewEntrySummary: sm, Ref: ref, Pos: pos})
		}
	}

	next := syncCursor{pos: top, floor: cur.floor, fp: fp}
	if more {
		next.pos = items[len(items)-1].seq
	}
	nc, err := encodeSyncCursor(epoch, next)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"changed": changed, "removed": removed, "next_cursor": nc, "more": more})
}

// syncCandidates returns up to limit items numbered in (cur.pos, top] that
// the caller may be told about, in change_seq order, and whether more remain.
func (s *Server) syncCandidates(ctx context.Context, acc archiveAccess, p *auth.Principal, cur syncCursor, top int64, limit int) ([]syncItem, bool, error) {
	nowStr := s.now().Format(time.RFC3339)
	vis := allowedVisibilitySet(p.AllowedVisibilities)
	if len(vis) == 0 {
		return nil, false, nil
	}
	visPH := placeholders(len(vis))
	visArgs := make([]any, len(vis))
	for i, v := range vis {
		visArgs[i] = v
	}

	activeCond, activeArgs := visibleEntryWhere("e", p, nowStr, "all")
	// SCHEMA §12.5: a key gets no deleted marker for an entry hidden from agents.
	agentCond := "1=1"
	if p.IsAgentKey() {
		agentCond = "e.hidden_from_agents = 0"
	}
	q := fmt.Sprintf(`SELECT e.id, e.change_seq, CASE WHEN e.deleted_utc IS NULL THEN 0 ELSE 1 END
	        FROM entries e
	       WHERE e.archive_id = ? AND e.change_seq > ? AND e.change_seq <= ?
	         AND ((%s)
	           OR (e.deleted_utc IS NOT NULL AND e.change_seq > ? AND e.visibility IN (%s) AND %s
	               AND (e.owner_user_id = ?
	                    OR (e.visibility IN ('family', 'public') AND (e.unlock_at_utc IS NULL OR e.unlock_at_utc <= e.deleted_utc)))))
	       ORDER BY e.change_seq LIMIT ?`, activeCond, visPH, agentCond)
	args := []any{acc.ArchiveID, cur.pos, top}
	args = append(args, activeArgs...)
	args = append(args, cur.floor)
	args = append(args, visArgs...)
	args = append(args, p.UserID, limit+1)
	var items []syncItem
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	for rows.Next() {
		var it syncItem
		var del int
		if err := rows.Scan(&it.id, &it.seq, &del); err != nil {
			_ = rows.Close()
			return nil, false, err
		}
		it.deleted = del == 1
		items = append(items, it)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	// A narrowed row goes only to callers who can't see the entry now: never to an owner
	// who still sees it, but to the owner's own key whose visibilities no longer cover it.
	// SCHEMA §12.5: a removal for an entry already hidden from agents never goes to a key.
	rAgentCond := "1=1"
	if p.IsAgentKey() {
		rAgentCond = "r.was_agent_hidden = 0"
	}
	stillCond, stillArgs := visibleEntryWhere("e2", p, nowStr, "all")
	rq := fmt.Sprintf(`SELECT r.entry_id, r.change_seq FROM entry_removals r
	       WHERE r.archive_id = ? AND r.change_seq > ? AND r.change_seq <= ? AND r.change_seq > ?
	         AND r.was_visibility IN (%s) AND %s
	         AND (r.owner_user_id = ?
	           OR (r.was_visibility IN ('family', 'public') AND r.was_locked = 0))
	         AND (r.reason = 'hard_delete'
	           OR NOT EXISTS (SELECT 1 FROM entries e2 WHERE e2.id = r.entry_id AND %s))
	       ORDER BY r.change_seq LIMIT ?`, visPH, rAgentCond, stillCond)
	rargs := []any{acc.ArchiveID, cur.pos, top, cur.floor}
	rargs = append(rargs, visArgs...)
	rargs = append(rargs, p.UserID)
	rargs = append(rargs, stillArgs...)
	rargs = append(rargs, limit+1)
	rrows, err := s.db.QueryContext(ctx, rq, rargs...)
	if err != nil {
		return nil, false, err
	}
	for rrows.Next() {
		it := syncItem{removed: true}
		if err := rrows.Scan(&it.id, &it.seq); err != nil {
			_ = rrows.Close()
			return nil, false, err
		}
		items = append(items, it)
	}
	_ = rrows.Close()
	if err := rrows.Err(); err != nil {
		return nil, false, err
	}

	sort.Slice(items, func(i, j int) bool { return items[i].seq < items[j].seq })
	if len(items) > limit {
		return items[:limit], true, nil
	}
	return items, false, nil
}
