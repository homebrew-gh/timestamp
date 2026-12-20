package api

// Ranked search and related entries (SCHEMA.md §11.10). Every candidate
// comes from the same visibility filter as the plain list (visibleEntryWhere),
// so a hidden entry is never scored, ranked or named.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/semantic"
)

// searchMode is how one list request searches.
type searchMode struct {
	query      string
	match      string // what was used: words, meaning or both
	meaningOn  bool
	sortBy     string // date or relevance
	ranked     bool
	queryVec   []float32
	embedCfg   embedConfig
	hasSection bool // q was given: the response carries "search"
}

var (
	errInvalidMatch = errors.New("invalid match")
	errInvalidSort  = errors.New("invalid sort")
)

// parseSearchMode reads q, match and sort, and embeds the query when meaning
// is asked for and available.
func (s *Server) parseSearchMode(ctx context.Context, q url.Values) (searchMode, error) {
	m := searchMode{query: strings.TrimSpace(q.Get("q"))}
	_, configured := s.currentEmbedConfig()
	match := q.Get("match")
	switch match {
	case "":
		match = "words"
		if configured {
			match = "both"
		}
	case "words", "meaning", "both":
	default:
		return m, errInvalidMatch
	}
	sortBy := q.Get("sort")
	switch sortBy {
	case "", "date", "relevance":
	default:
		return m, errInvalidSort
	}
	if m.query == "" {
		m.match, m.sortBy = "words", "date"
		return m, nil
	}
	m.hasSection = true
	if match != "words" {
		if c, vec, ok := s.embedQueryVector(ctx, m.query); ok {
			m.meaningOn, m.queryVec, m.embedCfg = true, vec, c
		}
	}
	if m.meaningOn {
		m.match = match
	} else {
		m.match = "words"
	}
	if sortBy == "" {
		sortBy = "date"
		if m.meaningOn {
			sortBy = "relevance"
		}
	}
	m.sortBy = sortBy
	m.ranked = m.meaningOn || sortBy == "relevance"
	return m, nil
}

func (m searchMode) section() map[string]any {
	meaning := "off"
	if m.meaningOn {
		meaning = "on"
	}
	return map[string]any{"match": m.match, "meaning": meaning}
}

// listFilter builds the FROM/WHERE of a list for p: the same joins and
// filters as handleListEntries (entity, archive, visibility, type, from, to),
// plus the FTS join and MATCH when withFTS.
func listFilter(q url.Values, archiveID string, p *auth.Principal, nowStr, scope string, withFTS bool, ftsQuery string) (string, []any) {
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, scope)
	var sb strings.Builder
	var args []any
	sb.WriteString(` FROM entries e`)
	if withFTS {
		sb.WriteString(` JOIN entries_fts f ON f.entry_id = e.id AND f.archive_id = e.archive_id`)
	}
	ent := strings.TrimSpace(q.Get("entity"))
	if ent != "" {
		sb.WriteString(` JOIN entry_entities ee ON ee.entry_id = e.id AND ee.entity_id = ?`)
		args = append(args, ent)
		sb.WriteString(` JOIN entities ent ON ent.id = ee.entity_id AND ent.archive_id = e.archive_id`)
	}
	sb.WriteString(` WHERE e.archive_id = ? AND `)
	args = append(args, archiveID)
	sb.WriteString(visCond)
	args = append(args, visArgs...)
	if ent != "" {
		visEntCond, visEntArgs := visibleEntitySQL(p)
		sb.WriteString(` AND e.encryption_mode = 'none' AND ` + visEntCond)
		args = append(args, visEntArgs...)
	}
	if withFTS {
		sb.WriteString(` AND entries_fts MATCH ?`)
		args = append(args, sanitizeFTSQuery(ftsQuery))
	}
	if typ := strings.TrimSpace(q.Get("type")); typ != "" {
		sb.WriteString(` AND e.entry_type = ?`)
		args = append(args, typ)
	}
	if from := strings.TrimSpace(q.Get("from")); from != "" {
		sb.WriteString(` AND e.date_sort >= ?`)
		args = append(args, from)
	}
	if to := strings.TrimSpace(q.Get("to")); to != "" {
		sb.WriteString(` AND e.date_sort <= ?`)
		args = append(args, to)
	}
	return sb.String(), args
}

func queryIDs(ctx context.Context, d *sql.DB, query string, args ...any) ([]string, error) {
	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// summariesByID loads the list items for ids that p may list, keyed by id.
func (s *Server) summariesByID(ctx context.Context, p *auth.Principal, archiveID, nowStr, scope string, ids []string) (map[string]entrySummary, error) {
	out := map[string]entrySummary{}
	if len(ids) == 0 {
		return out, nil
	}
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, scope)
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := []any{archiveID}
	args = append(args, visArgs...)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, entrySummarySelect+` WHERE e.archive_id = ? AND `+visCond+` AND e.id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		it, err := scanEntrySummary(rows, p, nowStr)
		if err != nil {
			return nil, err
		}
		out[it.ID] = it
	}
	return out, rows.Err()
}

// rankedEntryIDs returns the ranked set (at most rankedMax ids, best first)
// for a ranked list, and its summaries.
func (s *Server) rankedEntryIDs(ctx context.Context, q url.Values, p *auth.Principal, archiveID, nowStr, scope string, m searchMode) ([]string, map[string]entrySummary, error) {
	var lists [][]string
	if m.match == "words" || m.match == "both" {
		from, args := listFilter(q, archiveID, p, nowStr, scope, true, m.query)
		ids, err := queryIDs(ctx, s.db, `SELECT e.id`+from+` ORDER BY f.rank, e.date_sort DESC, e.id DESC LIMIT ?`, append(args, rankedPerHalf)...)
		if err != nil {
			return nil, nil, err
		}
		lists = append(lists, ids)
	}
	if m.meaningOn {
		from, args := listFilter(q, archiveID, p, nowStr, scope, false, "")
		candidates, err := queryIDs(ctx, s.db, `SELECT e.id`+from, args...)
		if err != nil {
			return nil, nil, err
		}
		scored := semantic.BestPassage(m.queryVec, candidates, s.entryVectors(ctx, m.embedCfg), m.embedCfg.minScore, m.embedCfg.margin, rankedPerHalf)
		ids := make([]string, len(scored))
		for i, sc := range scored {
			ids[i] = sc.ID
		}
		lists = append(lists, ids)
	}
	scores := semantic.Fuse(lists...)
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sums, err := s.summariesByID(ctx, p, archiveID, nowStr, scope, ids)
	if err != nil {
		return nil, nil, err
	}
	kept := ids[:0]
	for _, id := range ids {
		if _, ok := sums[id]; ok {
			kept = append(kept, id)
		}
	}
	ids = kept
	byDate := func(a, b string) bool {
		if sums[a].DateSort != sums[b].DateSort {
			return sums[a].DateSort > sums[b].DateSort
		}
		return a > b
	}
	sort.Slice(ids, func(i, j int) bool {
		if scores[ids[i]] != scores[ids[j]] {
			return scores[ids[i]] > scores[ids[j]]
		}
		return byDate(ids[i], ids[j])
	})
	if len(ids) > rankedMax {
		ids = ids[:rankedMax]
	}
	if m.sortBy == "date" {
		sort.Slice(ids, func(i, j int) bool { return byDate(ids[i], ids[j]) })
	}
	return ids, sums, nil
}

// writeRankedList answers a ranked list request (§11.10).
func (s *Server) writeRankedList(w http.ResponseWriter, r *http.Request, p *auth.Principal, archiveID, scope string, limit int, m searchMode) {
	q := r.URL.Query()
	offset := 0
	if raw := q.Get("cursor"); raw != "" {
		n, ok := decodeRankedCursor(raw)
		if !ok {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid cursor"})
			return
		}
		offset = n
	}
	nowStr := s.now().Format(time.RFC3339)
	ids, sums, err := s.rankedEntryIDs(r.Context(), q, p, archiveID, nowStr, scope, m)
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := []entrySummary{}
	for i := offset; i < len(ids) && len(out) < limit; i++ {
		out = append(out, sums[ids[i]])
	}
	var next any
	if offset+len(out) < len(ids) {
		next = encodeRankedCursor(offset + len(out))
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entries": out, "next_cursor": next, "search": m.section()})
}

// handleRelatedEntries answers GET .../entries/{id}/related (§11.10).
func (s *Server) handleRelatedEntries(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	limit := 10
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 50 {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid limit"})
			return
		}
		limit = n
	}
	entryID := r.PathValue("id")
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var sharedFrom sql.NullString
	err = s.db.QueryRowContext(r.Context(),
		`SELECT e.shared_from_entry_id FROM entries e WHERE e.archive_id = ? AND e.id = ? AND `+visCond,
		append([]any{acc.ArchiveID, entryID}, visArgs...)...).Scan(&sharedFrom)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	c, on := s.currentEmbedConfig()
	section := map[string]any{"meaning": "off"}
	if !on {
		s.writeJSON(w, http.StatusOK, map[string]any{"entries": []entrySummary{}, "search": section})
		return
	}
	section["meaning"] = "on"
	vecs := s.entryVectors(r.Context(), c)
	center, ok := semantic.Mean(vecs[entryID])
	if !ok {
		s.writeJSON(w, http.StatusOK, map[string]any{"entries": []entrySummary{}, "search": section})
		return
	}
	// Leave out the entry, its source and its shared copies.
	skip := map[string]bool{entryID: true}
	if sharedFrom.Valid {
		skip[sharedFrom.String] = true
	}
	copies, err := queryIDs(r.Context(), s.db, `SELECT id FROM entries WHERE shared_from_entry_id = ?`, entryID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	for _, id := range copies {
		skip[id] = true
	}
	candidates, err := queryIDs(r.Context(), s.db, `SELECT e.id FROM entries e WHERE e.archive_id = ? AND `+visCond,
		append([]any{acc.ArchiveID}, visArgs...)...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	kept := candidates[:0]
	for _, id := range candidates {
		if !skip[id] {
			kept = append(kept, id)
		}
	}
	scored := semantic.BestPassage(center, kept, vecs, c.minScore, c.margin, limit)
	ids := make([]string, len(scored))
	for i, sc := range scored {
		ids[i] = sc.ID
	}
	sums, err := s.summariesByID(r.Context(), p, acc.ArchiveID, nowStr, "all", ids)
	if err != nil {
		s.writeError(w, err)
		return
	}
	out := []entrySummary{}
	for _, id := range ids {
		if it, ok := sums[id]; ok {
			out = append(out, it)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entries": out, "search": section})
}
