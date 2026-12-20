package api

// View routes (SCHEMA §11.5): the stable read model behind the theme API.
// Every answer matches a shape in docs/theme-api-v1.schema.json and is built
// from the index with the same visibility rules as the route it mirrors.

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/richtext"
)

const viewExcerptMax = 280

type viewFuzzyDate struct {
	Sort      *string `json:"sort"`
	Start     *string `json:"start"`
	End       *string `json:"end"`
	Precision *string `json:"precision"`
	Label     *string `json:"label"`
}

type viewOwner struct {
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	PersonID    *string `json:"person_id"`
}

type viewTranscript struct {
	Status   string  `json:"status"`
	Origin   *string `json:"origin"`
	Language *string `json:"language"`
	Text     *string `json:"text"`
}

type viewMedia struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Role        string   `json:"role"`
	DurationSec *float64 `json:"duration_sec"`
	Width       *int64   `json:"width"`
	Height      *int64   `json:"height"`
	HasThumb    bool     `json:"has_thumb"`
	// Transcript is the status string in a summary and a viewTranscript in
	// an Entry.
	Transcript any     `json:"transcript"`
	Mime       *string `json:"mime,omitempty"`

	model    sql.NullString
	text     sql.NullString
	isAVKind bool
}

type viewEntrySummary struct {
	ID            string        `json:"id"`
	Type          string        `json:"type"`
	Title         *string       `json:"title"`
	Excerpt       *string       `json:"excerpt"`
	Date          viewFuzzyDate `json:"date"`
	RecordedUTC   string        `json:"recorded_utc"`
	Visibility    string        `json:"visibility"`
	Owner         viewOwner     `json:"owner"`
	Author        *string       `json:"author"`
	Mine          bool          `json:"mine"`
	People        []string      `json:"people"`
	Tags          []string      `json:"tags"`
	Place         *string       `json:"place"`
	Media         []viewMedia   `json:"media"`
	Seal          any           `json:"seal"`
	FiledByAgent  bool          `json:"filed_by_agent"`
	SharedEventID *string       `json:"shared_event_id"`

	// Internal, for building an Entry.
	ownerUID     string
	encrypted    bool
	readOnly     bool
	body         *string // plain text (the plain text of a rich body, SCHEMA §11.8)
	bodyHTML     *string // the stored rich body when valid rich text v1, else nil
	caption      *string
	lat, lon     *float64
	sourcesJSON  sql.NullString
	sealBlock    *int64
	sealVerified *string
	manifestRel  string
	authorID     sql.NullString
}

type viewSeal struct {
	Status      string  `json:"status"`
	BTCBlock    *int64  `json:"btc_block"`
	VerifiedUTC *string `json:"verified_utc"`
}

type viewWorldItem struct {
	ID          string  `json:"id"`
	Date        string  `json:"date"`
	Time        *string `json:"time"`
	Topic       string  `json:"topic"`
	Headline    string  `json:"headline"`
	Summary     *string `json:"summary"`
	AIGenerated bool    `json:"ai_generated"`
	Source      string  `json:"source"`
	SourceURL   *string `json:"source_url"`
	Edition     *string `json:"edition"`
}

type viewPerson struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	Name      string         `json:"name"`
	ShortName *string        `json:"short_name"`
	Birth     *viewFuzzyDate `json:"birth"`
	Death     *viewFuzzyDate `json:"death"`
	Shared    bool           `json:"shared"`
	Color     *string        `json:"color"`
}

// viewEntryFilter is the parsed query of GET .../view/entries.
type viewEntryFilter struct {
	Scope   string
	From    string
	To      string
	Q       string
	People  []string
	Owners  []string
	Types   []string
	Oldest  bool
	Limit   int
	After   *entriesCursor
	DateEq  string // set by the day route
	EntryID string // set by the entry route
}

var viewEntryTypes = map[string]bool{"text": true, "audio": true, "video": true, "photo": true}

func splitList(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseViewEntryFilter returns the filter or the exact error string for a 400.
func parseViewEntryFilter(r *http.Request) (viewEntryFilter, string) {
	q := r.URL.Query()
	f := viewEntryFilter{Scope: q.Get("scope")}
	switch f.Scope {
	case "":
		f.Scope = "all"
	case "all", "mine", "family":
	default:
		return f, "invalid filter"
	}
	switch q.Get("order") {
	case "", "newest":
	case "oldest":
		f.Oldest = true
	default:
		return f, "invalid filter"
	}
	for _, d := range []string{q.Get("from"), q.Get("to")} {
		if d == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return f, "invalid filter"
		}
	}
	f.From, f.To = q.Get("from"), q.Get("to")
	f.Q = strings.TrimSpace(q.Get("q"))
	f.People = splitList(q.Get("people"))
	if len(f.People) > 50 {
		return f, "invalid filter"
	}
	f.Owners = splitList(q.Get("owners"))
	if len(f.Owners) > 50 {
		return f, "invalid filter"
	}
	f.Types = splitList(q.Get("types"))
	for _, t := range f.Types {
		if !viewEntryTypes[t] {
			return f, "invalid filter"
		}
	}
	limit, ok := parseEntriesLimit(q.Get("limit"))
	if !ok {
		return f, "invalid limit"
	}
	f.Limit = limit
	if raw := q.Get("cursor"); raw != "" {
		c, ok := decodeEntriesCursor(raw)
		if !ok {
			return f, "invalid cursor"
		}
		f.After = &c
	}
	return f, ""
}

// queryViewEntries returns the visible entries matching f (at most f.Limit)
// and the cursor for the next page ("" when there is none).
func (s *Server) queryViewEntries(ctx context.Context, acc archiveAccess, p *auth.Principal, f viewEntryFilter) ([]viewEntrySummary, string, error) {
	var sb strings.Builder
	sb.WriteString(viewEntrySelect)
	from, args := s.viewEntryFrom(acc, p, f)
	sb.WriteString(from)
	cmp, dir := "<", "DESC"
	if f.Oldest {
		cmp, dir = ">", "ASC"
	}
	if f.After != nil {
		sb.WriteString(fmt.Sprintf(` AND (e.date_sort %s ? OR (e.date_sort = ? AND e.id %s ?))`, cmp, cmp))
		args = append(args, f.After.DateSort, f.After.DateSort, f.After.ID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = entriesMaxLimit
	}
	sb.WriteString(fmt.Sprintf(` ORDER BY e.date_sort %s, e.id %s LIMIT ?`, dir, dir))
	args = append(args, limit+1)
	return s.scanViewEntries(ctx, acc, p, sb.String(), args, limit)
}

// viewEntrySelect is the column list scanViewEntries reads; follow it with viewEntryFrom.
const viewEntrySelect = `SELECT e.id, e.owner_user_id, COALESCE(u.username, ''), COALESCE(u.display_name, u.username, ''),
	                       e.entry_type, e.visibility, e.encryption_mode, e.read_only,
	                       e.date_sort, e.date_start, e.date_end, e.date_precision, e.date_display_label,
	                       e.recorded_utc, e.title, e.body, e.caption, e.location_label, e.location_lat, e.location_lon,
	                       e.tags_json, e.sources_json, e.shared_event_id, e.ots_status, e.ots_btc_block, e.ots_verified_utc,
	                       e.manifest_relpath,
	                       (SELECT r.drafted_by FROM entry_revisions r WHERE r.entry_id = e.id ORDER BY r.version ASC LIMIT 1),
	                       e.author_entity_id, e.body_format`

// viewEntryFrom is the FROM and WHERE shared by the entries list and the
// summary: the caller's visible entries matching f, without paging.
func (s *Server) viewEntryFrom(acc archiveAccess, p *auth.Principal, f viewEntryFilter) (string, []any) {
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, f.Scope)
	var sb strings.Builder
	args := []any{}
	sb.WriteString(` FROM entries e
	                  LEFT JOIN users u ON u.id = e.owner_user_id`)
	if f.Q != "" {
		sb.WriteString(` JOIN entries_fts fts ON fts.entry_id = e.id AND fts.archive_id = e.archive_id`)
	}
	sb.WriteString(` WHERE e.archive_id = ? AND `)
	args = append(args, acc.ArchiveID)
	sb.WriteString(visCond)
	args = append(args, visArgs...)
	if f.EntryID != "" {
		sb.WriteString(` AND e.id = ?`)
		args = append(args, f.EntryID)
	}
	if f.DateEq != "" {
		sb.WriteString(` AND e.date_sort = ?`)
		args = append(args, f.DateEq)
	}
	if f.Q != "" {
		sb.WriteString(` AND entries_fts MATCH ?`)
		args = append(args, sanitizeFTSQuery(f.Q))
	}
	if len(f.Types) > 0 {
		sb.WriteString(` AND e.entry_type IN (` + placeholders(len(f.Types)) + `)`)
		for _, t := range f.Types {
			args = append(args, t)
		}
	}
	if len(f.People) > 0 {
		visEntCond, visEntArgs := visibleEntitySQL(p)
		sb.WriteString(` AND e.encryption_mode = 'none' AND e.id IN (SELECT ee.entry_id FROM entry_entities ee JOIN entities ent ON ent.id = ee.entity_id AND ent.archive_id = e.archive_id WHERE ee.entity_id IN (` + placeholders(len(f.People)) + `) AND ` + visEntCond + `)`)
		for _, id := range f.People {
			args = append(args, id)
		}
		args = append(args, visEntArgs...)
	}
	if f.From != "" {
		sb.WriteString(` AND e.date_sort >= ?`)
		args = append(args, f.From)
	}
	if f.To != "" {
		sb.WriteString(` AND e.date_sort <= ?`)
		args = append(args, f.To)
	}
	if len(f.Owners) > 0 {
		sb.WriteString(` AND u.username IN (` + placeholders(len(f.Owners)) + `)`)
		for _, o := range f.Owners {
			args = append(args, o)
		}
	}
	return sb.String(), args
}

func (s *Server) scanViewEntries(ctx context.Context, acc archiveAccess, p *auth.Principal, query string, args []any, limit int) ([]viewEntrySummary, string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	out := []viewEntrySummary{}
	for rows.Next() {
		var it viewEntrySummary
		var ownerUID, label, title, body, caption, place, tagsJ, sharedEv, verified, firstDraftedBy, bodyFmt sql.NullString
		var lat, lon sql.NullFloat64
		var block sql.NullInt64
		var encMode, ots string
		var readOnly int
		var dSort, dStart, dEnd, dPrec string
		if err := rows.Scan(&it.ID, &ownerUID, &it.Owner.Username, &it.Owner.DisplayName,
			&it.Type, &it.Visibility, &encMode, &readOnly,
			&dSort, &dStart, &dEnd, &dPrec, &label,
			&it.RecordedUTC, &title, &body, &caption, &place, &lat, &lon,
			&tagsJ, &it.sourcesJSON, &sharedEv, &ots, &block, &verified,
			&it.manifestRel, &firstDraftedBy, &it.authorID, &bodyFmt); err != nil {
			_ = rows.Close()
			return nil, "", err
		}
		it.ownerUID = ownerUID.String
		it.Mine = ownerUID.Valid && ownerUID.String == p.UserID
		it.encrypted = encMode != "none"
		it.readOnly = readOnly != 0
		it.Date = viewFuzzyDate{Sort: &dSort, Start: &dStart, End: &dEnd, Precision: &dPrec, Label: viewStr(label)}
		it.Seal = ots
		if block.Valid {
			b := block.Int64
			it.sealBlock = &b
		}
		it.sealVerified = viewStr(verified)
		it.SharedEventID = viewStr(sharedEv)
		it.FiledByAgent = it.Mine && firstDraftedBy.Valid && strings.HasPrefix(firstDraftedBy.String, "agent:")
		it.People = []string{}
		it.Tags = []string{}
		it.Media = []viewMedia{}
		if !it.encrypted {
			it.Title = viewStr(title)
			it.body, it.caption = viewStr(body), viewStr(caption)
			if bodyFmt.Valid && bodyFmt.String == richtext.FormatHTML && it.body != nil {
				if richtext.Validate(*it.body) == nil {
					raw := *it.body
					it.bodyHTML = &raw
					plain := richtext.PlainText(raw)
					it.body = &plain
				}
			}
			it.Place = viewStr(place)
			if lat.Valid {
				v := lat.Float64
				it.lat = &v
			}
			if lon.Valid {
				v := lon.Float64
				it.lon = &v
			}
			if tagsJ.Valid {
				_ = json.Unmarshal([]byte(tagsJ.String), &it.Tags)
				if it.Tags == nil {
					it.Tags = []string{}
				}
			}
			it.Excerpt = viewExcerpt(it.caption, it.body)
		} else {
			it.sourcesJSON = sql.NullString{}
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, "", err
	}
	_ = rows.Close()

	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeEntriesCursor(entriesCursor{DateSort: *last.Date.Sort, ID: last.ID})
	}
	if err := s.fillViewMediaAndPeople(ctx, acc, p, out); err != nil {
		return nil, "", err
	}
	if err := s.fillViewOwnerAndAuthor(ctx, acc, p, out); err != nil {
		return nil, "", err
	}
	return out, next, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func viewStr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// viewExcerpt is the caption, else the body, trimmed to viewExcerptMax runes.
func viewExcerpt(caption, body *string) *string {
	for _, c := range []*string{caption, body} {
		if c == nil {
			continue
		}
		t := strings.TrimSpace(*c)
		if t == "" {
			continue
		}
		if r := []rune(t); len(r) > viewExcerptMax {
			t = string(r[:viewExcerptMax])
		}
		return &t
	}
	return nil
}

func viewMediaKind(mime string) string {
	switch {
	case strings.HasPrefix(mime, "audio/"):
		return "audio"
	case strings.HasPrefix(mime, "video/"):
		return "video"
	case strings.HasPrefix(mime, "image/"):
		return "photo"
	}
	return "file"
}

// fillViewMediaAndPeople adds media and visible people to unencrypted entries.
func (s *Server) fillViewMediaAndPeople(ctx context.Context, acc archiveAccess, p *auth.Principal, items []viewEntrySummary) error {
	idx := map[string]int{}
	var ids []any
	for i, it := range items {
		if it.encrypted {
			continue
		}
		idx[it.ID] = i
		ids = append(ids, it.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT entry_id, id, role, mime, duration_sec, width, height, thumb_400_relpath IS NOT NULL,
		        transcript_status, transcript_model, transcript_text
		   FROM media_assets WHERE entry_id IN (`+placeholders(len(ids))+`) ORDER BY rowid ASC`, ids...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var entryID, mime, status string
		var m viewMedia
		var dur sql.NullFloat64
		var w, h sql.NullInt64
		var hasThumb int
		if err := rows.Scan(&entryID, &m.ID, &m.Role, &mime, &dur, &w, &h, &hasThumb, &status, &m.model, &m.text); err != nil {
			_ = rows.Close()
			return err
		}
		m.Kind = viewMediaKind(mime)
		m.isAVKind = m.Kind == "audio" || m.Kind == "video"
		mm := mime
		m.Mime = &mm
		if dur.Valid {
			v := dur.Float64
			m.DurationSec = &v
		}
		if w.Valid {
			v := w.Int64
			m.Width = &v
		}
		if h.Valid {
			v := h.Int64
			m.Height = &v
		}
		m.HasThumb = hasThumb == 1
		if status == "skipped_encrypted" {
			status = "none"
		}
		m.Transcript = status
		i := idx[entryID]
		items[i].Media = append(items[i].Media, m)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	// People: only entities the caller can see (archive-wide, or their own
	// private ones when their credential allows private).
	q := `SELECT DISTINCT ee.entry_id, ent.id
	        FROM entry_entities ee
	        JOIN entities ent ON ent.id = ee.entity_id AND ent.archive_id = ?
	       WHERE ee.entry_id IN (` + placeholders(len(ids)) + `)
	         AND (ent.visibility = 'archive'`
	args := append([]any{acc.ArchiveID}, ids...)
	if p.AllowsVisibility("private") {
		q += ` OR (ent.visibility = 'private' AND ent.owner_user_id = ?)`
		args = append(args, p.UserID)
	}
	q += `) ORDER BY ee.entry_id, ent.name, ent.id`
	prow, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer prow.Close()
	for prow.Next() {
		var entryID, entID string
		if err := prow.Scan(&entryID, &entID); err != nil {
			return err
		}
		i := idx[entryID]
		items[i].People = append(items[i].People, entID)
	}
	return prow.Err()
}

// summaryMediaOnly strips the Entry-only media fields for a summary.
func summaryMediaOnly(items []viewEntrySummary) {
	for i := range items {
		for j := range items[i].Media {
			items[i].Media[j].Mime = nil
		}
	}
}

func (s *Server) viewError(w http.ResponseWriter, msg string) {
	s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
}

func (s *Server) handleViewEntries(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	f, bad := parseViewEntryFilter(r)
	if bad != "" {
		s.viewError(w, bad)
		return
	}
	items, next, err := s.queryViewEntries(r.Context(), acc, p, f)
	if err != nil {
		s.writeError(w, err)
		return
	}
	summaryMediaOnly(items)
	var nc any
	if next != "" {
		nc = next
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"entries": items, "next_cursor": nc})
}

func (s *Server) handleViewDay(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	date := r.PathValue("date")
	if _, err := time.Parse("2006-01-02", date); err != nil {
		s.viewError(w, "invalid filter")
		return
	}
	items, _, err := s.queryViewEntries(r.Context(), acc, p, viewEntryFilter{Scope: "all", DateEq: date, Limit: entriesMaxLimit})
	if err != nil {
		s.writeError(w, err)
		return
	}
	summaryMediaOnly(items)
	world := []viewWorldItem{}
	// Rule 10, as GET .../world/{date}: only when an entry that day is visible.
	if len(items) > 0 {
		if world, err = s.viewWorld(r.Context(), acc.ArchiveID, date); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"date": date, "world": world, "entries": items})
}

func (s *Server) viewWorld(ctx context.Context, archiveID, date string) ([]viewWorldItem, error) {
	raw, err := s.loadWorldItemsForDate(ctx, archiveID, date)
	if err != nil {
		return nil, err
	}
	out := make([]viewWorldItem, 0, len(raw))
	for _, it := range raw {
		out = append(out, viewWorldItem{
			ID: it.ID, Date: date, Time: it.ItemTime, Topic: it.Topic, Headline: it.Headline,
			Summary: it.Summary, AIGenerated: it.AIGenerated, Source: it.SourceName,
			SourceURL: it.SourceURL, Edition: it.Edition,
		})
	}
	return out, nil
}

func (s *Server) handleViewEntry(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	id := r.PathValue("id")
	items, _, err := s.queryViewEntries(r.Context(), acc, p, viewEntryFilter{Scope: "all", EntryID: id, Limit: 1})
	if err != nil {
		s.writeError(w, err)
		return
	}
	if len(items) == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	it := items[0]
	ctx := r.Context()

	// Transcript corrections live in the current entry.json (§2).
	corrected := map[string]bool{}
	if !it.encrypted {
		if raw, err := os.ReadFile(filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(it.manifestRel))); err == nil {
			var m struct {
				TranscriptCorrections map[string]any `json:"transcript_corrections"`
			}
			if json.Unmarshal(raw, &m) == nil {
				for k := range m.TranscriptCorrections {
					corrected[k] = true
				}
			}
		}
	}
	hasAV := false
	for j := range it.Media {
		m := &it.Media[j]
		status, _ := m.Transcript.(string)
		t := viewTranscript{Status: status}
		var origin string
		switch {
		case corrected[m.ID]:
			origin, t.Status = "corrected", "ready"
		case m.model.Valid && strings.HasPrefix(m.model.String, "client:"):
			origin = "supplied"
		case status == "ready":
			origin = "server"
		}
		if origin != "" {
			t.Origin = &origin
		}
		if t.Status == "ready" {
			t.Text = viewStr(m.text)
		}
		m.Transcript = t
		if m.isAVKind {
			hasAV = true
		}
	}

	type source struct {
		URL      *string `json:"url"`
		Citation *string `json:"citation"`
		Note     *string `json:"note"`
	}
	sources := []source{}
	if it.sourcesJSON.Valid {
		_ = json.Unmarshal([]byte(it.sourcesJSON.String), &sources)
		if sources == nil {
			sources = []source{}
		}
	}

	type revision struct {
		Version      int     `json:"version"`
		CreatedUTC   string  `json:"created_utc"`
		By           *string `json:"by"`
		FiledByAgent bool    `json:"filed_by_agent"`
	}
	revs := []revision{}
	rrows, err := s.db.QueryContext(ctx,
		`SELECT r.version, r.created_utc, u.username, r.drafted_by
		   FROM entry_revisions r LEFT JOIN users u ON u.id = r.created_by_user_id
		  WHERE r.entry_id = ? ORDER BY r.version ASC`, it.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	for rrows.Next() {
		var rv revision
		var by, drafted sql.NullString
		if err := rrows.Scan(&rv.Version, &rv.CreatedUTC, &by, &drafted); err != nil {
			_ = rrows.Close()
			s.writeError(w, err)
			return
		}
		rv.By = viewStr(by)
		rv.FiledByAgent = it.Mine && drafted.Valid && strings.HasPrefix(drafted.String, "agent:")
		revs = append(revs, rv)
	}
	_ = rrows.Close()

	pins := []string{}
	prows, err := s.db.QueryContext(ctx, `SELECT world_item_id FROM entry_world_pins WHERE entry_id = ? ORDER BY world_item_id`, it.ID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	for prows.Next() {
		var wid string
		if err := prows.Scan(&wid); err != nil {
			_ = prows.Close()
			s.writeError(w, err)
			return
		}
		pins = append(pins, wid)
	}
	_ = prows.Close()

	world, err := s.viewWorld(ctx, acc.ArchiveID, *it.Date.Sort)
	if err != nil {
		s.writeError(w, err)
		return
	}

	canWrite := p.HasScope("write")
	writable := !it.encrypted && !it.readOnly
	memberWriter := acc.Role == "owner" || acc.Role == "contributor"
	can := map[string]bool{
		"edit":               canWrite && it.Mine && writable,
		"share":              canWrite && it.Mine && writable && (it.Visibility == "private" || it.Visibility == "after_death"),
		"delete":             canWrite && it.Mine,
		"correct_transcript": canWrite && writable && hasAV && (it.Mine || memberWriter),
	}

	// SCHEMA §12.5: always false for a key, which never sees a hidden entry.
	var agentHidden int
	if err := s.db.QueryRowContext(ctx, `SELECT hidden_from_agents FROM entries WHERE id = ?`, it.ID).Scan(&agentHidden); err != nil {
		s.writeError(w, err)
		return
	}
	location := map[string]any{"label": it.Place, "lat": it.lat, "lon": it.lon}
	s.writeJSON(w, http.StatusOK, struct {
		viewEntrySummary
		Text      *string         `json:"text"`
		BodyHTML  *string         `json:"body_html"`
		AgentHide bool            `json:"hidden_from_agents"`
		Caption   *string         `json:"caption"`
		Location  map[string]any  `json:"location"`
		Sources   []source        `json:"sources"`
		Seal      viewSeal        `json:"seal"`
		Revisions []revision      `json:"revisions"`
		WorldPins []string        `json:"world_pins"`
		World     []viewWorldItem `json:"world"`
		Can       map[string]bool `json:"can"`
	}{
		viewEntrySummary: it,
		Text:             it.body,
		BodyHTML:         it.bodyHTML,
		AgentHide:        agentHidden == 1,
		Caption:          it.caption,
		Location:         location,
		Sources:          sources,
		Seal:             viewSeal{Status: it.Seal.(string), BTCBlock: it.sealBlock, VerifiedUTC: it.sealVerified},
		Revisions:        revs,
		WorldPins:        pins,
		World:            world,
		Can:              can,
	})
}

func (s *Server) handleViewCalendar(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	year, err := strconv.Atoi(r.PathValue("year"))
	if err != nil || year < 1 || year > 9999 {
		s.viewError(w, "invalid filter")
		return
	}
	ys := fmt.Sprintf("%04d", year)
	nowStr := s.now().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	// Same counts as GET .../timeline/wall.
	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(
		`SELECT e.date_sort, count(*) FROM entries e
		  WHERE e.archive_id = ? AND e.date_sort BETWEEN ? AND ? AND %s
		  GROUP BY e.date_sort ORDER BY e.date_sort ASC`, visCond),
		append([]any{acc.ArchiveID, ys + "-01-01", ys + "-12-31"}, visArgs...)...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()
	type day struct {
		Date  string `json:"date"`
		Count int    `json:"count"`
	}
	days := []day{}
	for rows.Next() {
		var d day
		if err := rows.Scan(&d.Date, &d.Count); err != nil {
			s.writeError(w, err)
			return
		}
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"year": year, "days": days})
}

func (s *Server) handleViewPeople(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	// Same rows as GET .../entities.
	q := `SELECT id, kind, visibility, name, short_name,
	             birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
	             death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label, color
	        FROM entities WHERE archive_id = ? AND (visibility = 'archive'`
	args := []any{acc.ArchiveID}
	if p.AllowsVisibility("private") {
		q += ` OR (visibility = 'private' AND owner_user_id = ?)`
		args = append(args, p.UserID)
	}
	q += `) ORDER BY name ASC, id ASC`
	rows, err := s.db.QueryContext(r.Context(), q, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()
	people := []viewPerson{}
	for rows.Next() {
		var pr viewPerson
		var vis string
		var short, color sql.NullString
		var b, d [5]sql.NullString
		if err := rows.Scan(&pr.ID, &pr.Kind, &vis, &pr.Name, &short,
			&b[0], &b[1], &b[2], &b[3], &b[4], &d[0], &d[1], &d[2], &d[3], &d[4], &color); err != nil {
			s.writeError(w, err)
			return
		}
		pr.ShortName = viewStr(short)
		pr.Color = viewStr(color)
		pr.Shared = vis == "archive"
		pr.Birth = viewDateOrNil(b)
		pr.Death = viewDateOrNil(d)
		people = append(people, pr)
	}
	if err := rows.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"people": people})
}

func viewDateOrNil(v [5]sql.NullString) *viewFuzzyDate {
	if !v[0].Valid && !v[1].Valid && !v[2].Valid && !v[3].Valid && !v[4].Valid {
		return nil
	}
	return &viewFuzzyDate{Sort: viewStr(v[0]), Start: viewStr(v[1]), End: viewStr(v[2]), Precision: viewStr(v[3]), Label: viewStr(v[4])}
}

func (s *Server) handleViewCapabilities(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	var worldOn int
	if err := s.db.QueryRowContext(r.Context(), `SELECT world_context_enabled FROM archives WHERE id = ?`, acc.ArchiveID).Scan(&worldOn); err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, err)
		return
	}
	txURL, _, _, _ := s.currentTranscriptionConfig()
	canWrite := p.HasScope("write")
	memberWriter := acc.Role == "owner" || acc.Role == "contributor"
	s.writeJSON(w, http.StatusOK, map[string]any{
		"api":            1,
		"server_version": MCPVersion,
		"limits": map[string]any{
			"timeline_max_limit": entriesMaxLimit,
			"prefs_max_bytes":    64 << 10,
			"excerpt_max_chars":  viewExcerptMax,
			"thumb_sizes":        []int{400, 1080},
		},
		"features": map[string]bool{
			"transcription": txURL != "",
			"world_context": worldOn == 1,
			"sealing":       true,
		},
		"can": map[string]bool{
			"record":             canWrite && memberWriter,
			"new":                canWrite && memberWriter,
			"share":              canWrite && memberWriter,
			"correct_transcript": canWrite && memberWriter,
		},
	})
}

// visibleEntitySQL is the condition for entities the caller can see, as
// GET .../entities lists them, on the entities table aliased ent.
func visibleEntitySQL(p *auth.Principal) (string, []any) {
	if p.AllowsVisibility("private") {
		return `(ent.visibility = 'archive' OR (ent.visibility = 'private' AND ent.owner_user_id = ?))`, []any{p.UserID}
	}
	return `ent.visibility = 'archive'`, nil
}

// fillViewOwnerAndAuthor sets owner.person_id and author (SCHEMA §11.6).
func (s *Server) fillViewOwnerAndAuthor(ctx context.Context, acc archiveAccess, p *auth.Principal, items []viewEntrySummary) error {
	visCond, visArgs := visibleEntitySQL(p)
	owners := map[string]*string{}
	authors := map[string]bool{}
	var ownerIDs, authorIDs []string
	for _, it := range items {
		if it.ownerUID != "" {
			if _, seen := owners[it.ownerUID]; !seen {
				owners[it.ownerUID] = nil
				ownerIDs = append(ownerIDs, it.ownerUID)
			}
		}
		if !it.encrypted && it.authorID.Valid {
			if _, seen := authors[it.authorID.String]; !seen {
				authors[it.authorID.String] = false
				authorIDs = append(authorIDs, it.authorID.String)
			}
		}
	}
	if len(ownerIDs) > 0 {
		qArgs := make([]any, 0, 1+len(ownerIDs)+len(visArgs))
		qArgs = append(qArgs, acc.ArchiveID)
		for _, uid := range ownerIDs {
			qArgs = append(qArgs, uid)
		}
		qArgs = append(qArgs, visArgs...)
		rows, err := s.db.QueryContext(ctx,
			`SELECT ent.linked_user_id, ent.id FROM entities ent
			  WHERE ent.archive_id = ? AND ent.kind = 'person' AND ent.linked_user_id IN (`+placeholders(len(ownerIDs))+`) AND `+visCond+`
			  ORDER BY ent.visibility = 'archive' DESC, ent.created_utc ASC, ent.id ASC`,
			qArgs...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var uid, id string
			if err := rows.Scan(&uid, &id); err != nil {
				_ = rows.Close()
				return err
			}
			if owners[uid] == nil {
				v := id
				owners[uid] = &v
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}
	if len(authorIDs) > 0 {
		qArgs := make([]any, 0, 1+len(authorIDs)+len(visArgs))
		qArgs = append(qArgs, acc.ArchiveID)
		for _, id := range authorIDs {
			qArgs = append(qArgs, id)
		}
		qArgs = append(qArgs, visArgs...)
		rows, err := s.db.QueryContext(ctx,
			`SELECT ent.id FROM entities ent
			  WHERE ent.archive_id = ? AND ent.id IN (`+placeholders(len(authorIDs))+`) AND `+visCond,
			qArgs...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			authors[id] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		_ = rows.Close()
	}
	for i := range items {
		items[i].Owner.PersonID = owners[items[i].ownerUID]
		if !items[i].encrypted && items[i].authorID.Valid && authors[items[i].authorID.String] {
			a := items[i].authorID.String
			items[i].Author = &a
		}
	}
	return nil
}

var viewTypeOrder = map[string]int{"text": 0, "audio": 1, "video": 2, "photo": 3}

// handleViewSummary answers GET .../view/summary (SCHEMA §11.6).
func (s *Server) handleViewSummary(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	q := r.URL.Query()
	q.Del("order")
	q.Del("limit")
	q.Del("cursor")
	r.URL.RawQuery = q.Encode()
	f, bad := parseViewEntryFilter(r)
	if bad != "" {
		s.viewError(w, bad)
		return
	}
	from, args := s.viewEntryFrom(acc, p, f)
	ctx := r.Context()

	type yearCount struct {
		Year  int `json:"year"`
		Count int `json:"count"`
	}
	type typeCount struct {
		Type  string `json:"type"`
		Count int    `json:"count"`
	}
	type personCount struct {
		ID    string `json:"id"`
		Count int    `json:"count"`
	}
	total := 0
	years := []yearCount{}
	types := []typeCount{}
	people := []personCount{}

	rows, err := s.db.QueryContext(ctx, `SELECT e.date_sort, e.entry_type`+from, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	yc := map[int]int{}
	tc := map[string]int{}
	for rows.Next() {
		var ds, typ string
		if err := rows.Scan(&ds, &typ); err != nil {
			_ = rows.Close()
			s.writeError(w, err)
			return
		}
		total++
		if y, ok := viewYearOf(ds); ok {
			yc[y]++
		}
		tc[typ]++
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		s.writeError(w, err)
		return
	}
	_ = rows.Close()
	for y, n := range yc {
		years = append(years, yearCount{y, n})
	}
	sort.Slice(years, func(i, j int) bool { return years[i].Year < years[j].Year })
	for t, n := range tc {
		types = append(types, typeCount{t, n})
	}
	sort.Slice(types, func(i, j int) bool {
		oi, okI := viewTypeOrder[types[i].Type]
		oj, okJ := viewTypeOrder[types[j].Type]
		switch {
		case okI && okJ:
			return oi < oj
		case okI != okJ:
			return okI
		}
		return types[i].Type < types[j].Type
	})

	visCond, visArgs := visibleEntitySQL(p)
	// The shared FROM ends in WHERE conditions, so the people join goes in a subquery.
	peopleQ := `SELECT ent.id, COUNT(DISTINCT m.entry_id) AS n
	              FROM (SELECT e.id AS entry_id` + from + ` AND e.encryption_mode = 'none') m
	              JOIN entry_entities ee ON ee.entry_id = m.entry_id
	              JOIN entities ent ON ent.id = ee.entity_id AND ent.archive_id = ?
	             WHERE ` + visCond + `
	             GROUP BY ent.id
	             ORDER BY n DESC, ent.name ASC, ent.id ASC`
	pargs := append(append(append([]any{}, args...), acc.ArchiveID), visArgs...)
	prow, err := s.db.QueryContext(ctx, peopleQ, pargs...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer prow.Close()
	for prow.Next() {
		var pc personCount
		if err := prow.Scan(&pc.ID, &pc.Count); err != nil {
			s.writeError(w, err)
			return
		}
		people = append(people, pc)
	}
	if err := prow.Err(); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"total": total, "years": years, "types": types, "people": people})
}

// viewYearOf is the year of a YYYY-MM-DD date_sort (a leading '-' allowed).
func viewYearOf(ds string) (int, bool) {
	i := strings.Index(ds[min(1, len(ds)):], "-")
	if i < 0 {
		return 0, false
	}
	y, err := strconv.Atoi(ds[:i+min(1, len(ds))])
	return y, err == nil
}

// Group by day (SCHEMA §11.11).
const (
	viewDaysDefaultLimit   = 20
	viewDaysMaxLimit       = 50
	viewDaysDefaultPreview = 3
	viewDaysMaxPreview     = 50
	viewDaysCursorPrefix   = "day|"
	viewDaysMaxPhotos      = 8
)

type viewDayPhoto struct {
	EntryID string `json:"entry_id"`
	MediaID string `json:"media_id"`
}

// parseViewDaysInt accepts "" (def) or a whole number in [lo, hi].
func parseViewDaysInt(raw string, def, lo, hi int) (int, bool) {
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

// decodeViewDaysCursor reads a day cursor: base64url of "day|<YYYY-MM-DD>".
func decodeViewDaysCursor(raw string) (string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", false
	}
	date, found := strings.CutPrefix(string(b), viewDaysCursorPrefix)
	if !found {
		return "", false
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return "", false
	}
	return date, true
}

type viewDayGroup struct {
	Date    string             `json:"date"`
	Count   int                `json:"count"`
	World   []viewWorldItem    `json:"world"`
	Entries []viewEntrySummary `json:"entries"`
	Photos  []viewDayPhoto     `json:"photos"`
}

// handleViewDays answers GET .../view/days: what view/entries lists with the
// same filters, grouped by date_sort, one page of days at a time.
func (s *Server) handleViewDays(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	q := r.URL.Query()
	limit, okL := parseViewDaysInt(q.Get("limit"), viewDaysDefaultLimit, 1, viewDaysMaxLimit)
	preview, okP := parseViewDaysInt(q.Get("preview"), viewDaysDefaultPreview, 0, viewDaysMaxPreview)
	rawCursor := q.Get("cursor")
	// The shared parser knows only entries limits and cursors.
	q.Del("limit")
	q.Del("preview")
	q.Del("cursor")
	r.URL.RawQuery = q.Encode()
	f, bad := parseViewEntryFilter(r)
	if bad != "" {
		s.viewError(w, bad)
		return
	}
	if !okL || !okP {
		s.viewError(w, "invalid limit")
		return
	}
	after := ""
	if rawCursor != "" {
		d, ok := decodeViewDaysCursor(rawCursor)
		if !ok {
			s.viewError(w, "invalid cursor")
			return
		}
		after = d
	}
	ctx := r.Context()
	from, args := s.viewEntryFrom(acc, p, f)
	cmp, dir := "<", "DESC"
	if f.Oldest {
		cmp, dir = ">", "ASC"
	}
	query := `SELECT e.date_sort, COUNT(*)` + from
	if after != "" {
		query += ` AND e.date_sort ` + cmp + ` ?`
		args = append(args, after)
	}
	query += ` GROUP BY e.date_sort ORDER BY e.date_sort ` + dir + ` LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	days := []viewDayGroup{}
	for rows.Next() {
		var g viewDayGroup
		if err := rows.Scan(&g.Date, &g.Count); err != nil {
			_ = rows.Close()
			s.writeError(w, err)
			return
		}
		days = append(days, g)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		s.writeError(w, err)
		return
	}
	_ = rows.Close() // one connection (MaxOpenConns 1): close before the next queries

	var next any
	if len(days) > limit {
		days = days[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(viewDaysCursorPrefix + days[len(days)-1].Date))
	}
	for i := range days {
		g := &days[i]
		g.Entries = []viewEntrySummary{}
		if preview > 0 {
			df := f
			df.After = nil
			df.DateEq = g.Date
			df.Limit = preview
			items, _, err := s.queryViewEntries(ctx, acc, p, df)
			if err != nil {
				s.writeError(w, err)
				return
			}
			summaryMediaOnly(items)
			g.Entries = items
		}
		// Up to 8 of the day's photos with thumbnails, from the matching
		// unencrypted entries, in timeline order (SCHEMA §11.11).
		pf := f
		pf.After = nil
		pf.DateEq = g.Date
		pfrom, pargs := s.viewEntryFrom(acc, p, pf)
		prow, err := s.db.QueryContext(ctx,
			`SELECT m.entry_id, m.id FROM media_assets m
			  WHERE m.entry_id IN (SELECT e.id`+pfrom+` AND e.encryption_mode = 'none')
			    AND m.mime LIKE 'image/%' AND m.thumb_400_relpath IS NOT NULL
			  ORDER BY m.entry_id `+dir+`, m.rowid ASC LIMIT ?`,
			append(pargs, viewDaysMaxPhotos)...)
		if err != nil {
			s.writeError(w, err)
			return
		}
		g.Photos = []viewDayPhoto{}
		for prow.Next() {
			var ph viewDayPhoto
			if err := prow.Scan(&ph.EntryID, &ph.MediaID); err != nil {
				_ = prow.Close()
				s.writeError(w, err)
				return
			}
			g.Photos = append(g.Photos, ph)
		}
		err = prow.Err()
		_ = prow.Close()
		if err != nil {
			s.writeError(w, err)
			return
		}
		// Rule 10: every listed day has an entry the caller can see.
		if g.World, err = s.viewWorld(ctx, acc.ArchiveID, g.Date); err != nil {
			s.writeError(w, err)
			return
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"days": days, "next_cursor": next})
}
