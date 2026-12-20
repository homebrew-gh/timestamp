package api

// SCHEMA §12.4: cards and links between TimeStamp's own records, links on
// entities and shared events, edits to people and events, and the link and
// edit proposals Approve writes. Every answer about a record the caller
// can't see is exactly the answer for one that doesn't exist (rule 31).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
)

const (
	refMaxBytes      = 300
	relationMaxRunes = 64
	cardSummaryMax   = 140
	cardsBatchMax    = 100
)

var errUnknownRecordRef = fmt.Errorf("%w: unknown record reference", auth.ErrValidation)

// splitRef returns the three parts of a well-formed ref (§12.4, Refs).
func splitRef(ref string) (app, typ, id string, ok bool) {
	if ref == "" || len(ref) > refMaxBytes || !utf8.ValidString(ref) {
		return "", "", "", false
	}
	for _, r := range ref {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", "", "", false
		}
	}
	parts := strings.SplitN(ref, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func tsRef(typ, id string) string { return "timestamp:" + typ + ":" + id }

// normalizeRelation trims a relation and applies its default and limits.
func normalizeRelation(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "related", nil
	}
	if utf8.RuneCountInString(rel) > relationMaxRunes {
		return "", fmt.Errorf("%w: relation is longer than %d characters", auth.ErrValidation, relationMaxRunes)
	}
	for _, r := range rel {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: relation contains a control character", auth.ErrValidation)
		}
	}
	return rel, nil
}

// refTarget is a TimeStamp record the caller sees, found by its ref.
type refTarget struct {
	acc     archiveAccess
	typ, id string
	entryID string // media: the entry it belongs to
}

func (t refTarget) ref() string { return tsRef(t.typ, t.id) }

// resolveRef finds the record a ref names when the caller sees it (§12.4,
// Who sees a record by ref). ok is false for every other ref, whatever the
// reason, so callers answer all of them alike.
func (s *Server) resolveRef(ctx context.Context, p *auth.Principal, ref string) (refTarget, bool, error) {
	app, typ, id, ok := splitRef(ref)
	if !ok || app != "timestamp" {
		return refTarget{}, false, nil
	}
	t := refTarget{typ: typ, id: id}
	var archiveID string
	var err error
	switch typ {
	case "entry":
		err = s.db.QueryRowContext(ctx, `SELECT archive_id FROM entries WHERE id = ?`, id).Scan(&archiveID)
	case "entity":
		err = s.db.QueryRowContext(ctx, `SELECT archive_id FROM entities WHERE id = ?`, id).Scan(&archiveID)
	case "event":
		err = s.db.QueryRowContext(ctx, `SELECT archive_id FROM shared_events WHERE id = ?`, id).Scan(&archiveID)
	case "media":
		err = s.db.QueryRowContext(ctx,
			`SELECT m.entry_id, e.archive_id FROM media_assets m JOIN entries e ON e.id = m.entry_id
			  WHERE m.id = ? AND e.encryption_mode = 'none'`, id).Scan(&t.entryID, &archiveID)
	default:
		return refTarget{}, false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return refTarget{}, false, nil
	}
	if err != nil {
		return refTarget{}, false, err
	}
	err = s.db.QueryRowContext(ctx,
		`SELECT a.id, a.slug, a.kind, a.title, m.role
		   FROM archives a JOIN archive_members m ON m.archive_id = a.id
		  WHERE a.id = ? AND m.user_id = ?`, archiveID, p.UserID,
	).Scan(&t.acc.ArchiveID, &t.acc.Slug, &t.acc.Kind, &t.acc.Title, &t.acc.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return refTarget{}, false, nil
	}
	if err != nil {
		return refTarget{}, false, err
	}
	if !p.AllowsArchive(archiveID) {
		return refTarget{}, false, nil
	}
	check := t.ref()
	if typ == "media" {
		check = tsRef("entry", t.entryID)
	}
	if !s.isRefCallerVisible(ctx, archiveID, p, check) {
		return refTarget{}, false, nil
	}
	return t, true, nil
}

type cardFigure struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type recordCard struct {
	Ref        string       `json:"ref"`
	Archive    string       `json:"archive"`
	Type       string       `json:"type"`
	Title      string       `json:"title"`
	Summary    *string      `json:"summary"`
	Icon       string       `json:"icon"`
	Date       *string      `json:"date"`
	Figures    []cardFigure `json:"figures"`
	URL        *string      `json:"url"`
	UpdatedUTC *string      `json:"updated_utc"`
}

func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *Server) readerURL(slug, entryID string) *string {
	u := strings.TrimRight(s.cfg.PublicURL, "/") + "/read/" + url.PathEscape(slug) + "/" + url.PathEscape(entryID)
	return &u
}

// visibleEntryCount counts entries in the archive the caller can see that
// match cond (on entries aliased e).
func (s *Server) visibleEntryCount(ctx context.Context, archiveID string, p *auth.Principal, join, cond string, args ...any) (int, error) {
	visCond, visArgs := visibleEntryWhere("e", p, s.now().Format(time.RFC3339), "all")
	q := `SELECT COUNT(DISTINCT e.id) FROM entries e ` + join + ` WHERE e.archive_id = ? AND ` + visCond + ` AND ` + cond
	all := append([]any{archiveID}, visArgs...)
	all = append(all, args...)
	var n int
	err := s.db.QueryRowContext(ctx, q, all...).Scan(&n)
	return n, err
}

func (s *Server) entryCardFor(ctx context.Context, acc archiveAccess, p *auth.Principal, entryID string) (recordCard, bool, error) {
	items, _, err := s.queryViewEntries(ctx, acc, p, viewEntryFilter{Scope: "all", EntryID: entryID, Limit: 1})
	if err != nil || len(items) == 0 {
		return recordCard{}, false, err
	}
	it := items[0]
	c := recordCard{Ref: tsRef("entry", entryID), Archive: acc.Slug, Type: "entry", Icon: it.Type, Figures: []cardFigure{}, Date: it.Date.Sort, URL: s.readerURL(acc.Slug, entryID)}
	switch {
	case it.Title != nil && strings.TrimSpace(*it.Title) != "":
		c.Title = strings.TrimSpace(*it.Title)
	case it.Date.Label != nil && *it.Date.Label != "":
		c.Title = *it.Date.Label
	case it.Date.Sort != nil:
		c.Title = *it.Date.Sort
	}
	if it.Excerpt != nil {
		sum := cutRunes(*it.Excerpt, cardSummaryMax)
		c.Summary = &sum
	}
	var updated sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT rv.created_utc FROM entries e JOIN entry_revisions rv ON rv.entry_id = e.id AND rv.version = e.current_revision WHERE e.id = ?`,
		entryID).Scan(&updated); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return recordCard{}, false, err
	}
	c.UpdatedUTC = viewStr(updated)
	return c, true, nil
}

func lifeDate(sortV, label sql.NullString) string {
	if label.Valid && strings.TrimSpace(label.String) != "" {
		return label.String
	}
	if sortV.Valid {
		return sortV.String
	}
	return ""
}

func formatDuration(sec float64) string {
	total := int(math.Floor(sec))
	h, m, sx := total/3600, (total%3600)/60, total%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sx)
	}
	return fmt.Sprintf("%d:%02d", m, sx)
}

// cardFor builds the card of a record the caller sees (§12.4, Cards).
func (s *Server) cardFor(ctx context.Context, p *auth.Principal, t refTarget) (recordCard, bool, error) {
	switch t.typ {
	case "entry":
		return s.entryCardFor(ctx, t.acc, p, t.id)
	case "media":
		var mime string
		var dur sql.NullFloat64
		if err := s.db.QueryRowContext(ctx, `SELECT mime, duration_sec FROM media_assets WHERE id = ?`, t.id).Scan(&mime, &dur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return recordCard{}, false, nil
			}
			return recordCard{}, false, err
		}
		ec, ok, err := s.entryCardFor(ctx, t.acc, p, t.entryID)
		if err != nil || !ok {
			return recordCard{}, ok, err
		}
		kind := viewMediaKind(mime)
		sum := kind
		if (kind == "audio" || kind == "video") && dur.Valid && dur.Float64 > 0 {
			sum += " · " + formatDuration(dur.Float64)
		}
		return recordCard{Ref: t.ref(), Archive: t.acc.Slug, Type: "media", Title: ec.Title, Summary: &sum, Icon: kind,
			Date: ec.Date, Figures: []cardFigure{}, URL: ec.URL}, true, nil
	case "entity":
		var kind, name string
		var bSort, bLabel, dSort, dLabel sql.NullString
		if err := s.db.QueryRowContext(ctx,
			`SELECT kind, name, birth_date_sort, birth_date_label, death_date_sort, death_date_label FROM entities WHERE id = ?`,
			t.id).Scan(&kind, &name, &bSort, &bLabel, &dSort, &dLabel); err != nil {
			return recordCard{}, false, err
		}
		sum := kind
		b, d := lifeDate(bSort, bLabel), lifeDate(dSort, dLabel)
		switch {
		case b != "" && d != "":
			sum += " · " + b + " – " + d
		case b != "":
			sum += " · born " + b
		case d != "":
			sum += " · died " + d
		}
		n, err := s.visibleEntryCount(ctx, t.acc.ArchiveID, p, `JOIN entry_entities ee ON ee.entry_id = e.id`, `e.encryption_mode = 'none' AND ee.entity_id = ?`, t.id)
		if err != nil {
			return recordCard{}, false, err
		}
		return recordCard{Ref: t.ref(), Archive: t.acc.Slug, Type: "entity", Title: name, Summary: &sum, Icon: kind,
			Date: viewStr(bSort), Figures: []cardFigure{{Label: "Entries", Value: fmt.Sprint(n)}}}, true, nil
	case "event":
		var title, dSort, dStart, dEnd string
		if err := s.db.QueryRowContext(ctx, `SELECT title, date_sort, date_start, date_end FROM shared_events WHERE id = ?`, t.id).
			Scan(&title, &dSort, &dStart, &dEnd); err != nil {
			return recordCard{}, false, err
		}
		n, err := s.visibleEntryCount(ctx, t.acc.ArchiveID, p, "", `e.shared_event_id = ?`, t.id)
		if err != nil {
			return recordCard{}, false, err
		}
		when := dSort
		if dStart != dEnd {
			when = dStart + " – " + dEnd
		}
		if n == 1 {
			when += " · 1 entry"
		} else {
			when += fmt.Sprintf(" · %d entries", n)
		}
		date := dSort
		return recordCard{Ref: t.ref(), Archive: t.acc.Slug, Type: "event", Title: title, Summary: &when, Icon: "event",
			Date: &date, Figures: []cardFigure{{Label: "Entries", Value: fmt.Sprint(n)}}}, true, nil
	}
	return recordCard{}, false, nil
}

func (s *Server) writeInvalidRef(w http.ResponseWriter) {
	s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid ref"})
}

// handleGetCard is GET /api/v1/cards/{ref}.
func (s *Server) handleGetCard(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	ref := r.PathValue("ref")
	if _, _, _, ok := splitRef(ref); !ok {
		s.writeInvalidRef(w)
		return
	}
	t, ok, err := s.resolveRef(r.Context(), p, ref)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !ok {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	c, ok, err := s.cardFor(r.Context(), p, t)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !ok {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	s.writeJSON(w, http.StatusOK, c)
}

// handlePostCards is POST /api/v1/cards.
func (s *Server) handlePostCards(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	var req struct {
		Refs []string `json:"refs"`
	}
	if err := decodeJSON(body, &req); err != nil {
		s.writeError(w, err)
		return
	}
	if len(req.Refs) == 0 || len(req.Refs) > cardsBatchMax {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid refs"})
		return
	}
	out := []recordCard{}
	seen := map[string]bool{}
	for _, ref := range req.Refs {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		t, ok, err := s.resolveRef(r.Context(), p, ref)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if !ok {
			continue
		}
		c, ok, err := s.cardFor(r.Context(), p, t)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if ok {
			out = append(out, c)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"cards": out})
}

type linkView struct {
	Ref      string `json:"ref"`
	Relation string `json:"relation"`
}

func sortLinkViews(l []linkView) {
	sort.Slice(l, func(i, j int) bool {
		if l[i].Ref != l[j].Ref {
			return l[i].Ref < l[j].Ref
		}
		return l[i].Relation < l[j].Relation
	})
}

// handleGetLinks is GET /api/v1/links?ref=.
func (s *Server) handleGetLinks(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	ctx := r.Context()
	ref := r.URL.Query().Get("ref")
	if _, _, _, ok := splitRef(ref); !ok {
		s.writeInvalidRef(w)
		return
	}
	t, ok, err := s.resolveRef(ctx, p, ref)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if !ok {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	links := []linkView{}
	col := map[string]string{"entry": "from_entry_id", "entity": "from_entity_id", "event": "from_event_id"}[t.typ]
	if col != "" {
		rows, err := s.db.QueryContext(ctx, `SELECT to_ref, relation FROM record_links WHERE `+col+` = ?`, t.id)
		if err != nil {
			s.writeError(w, err)
			return
		}
		var raw []linkView
		for rows.Next() {
			var l linkView
			if err := rows.Scan(&l.Ref, &l.Relation); err != nil {
				_ = rows.Close()
				s.writeError(w, err)
				return
			}
			raw = append(raw, l)
		}
		_ = rows.Close()
		for _, l := range raw {
			if strings.HasPrefix(l.Ref, "timestamp:") && !s.isRefCallerVisible(ctx, t.acc.ArchiveID, p, l.Ref) {
				continue
			}
			links = append(links, l)
		}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT from_entry_id, from_entity_id, from_event_id, relation FROM record_links WHERE archive_id = ? AND to_ref = ?`,
		t.acc.ArchiveID, t.ref())
	if err != nil {
		s.writeError(w, err)
		return
	}
	var cand []linkView
	for rows.Next() {
		var fe, fn, fv sql.NullString
		var rel string
		if err := rows.Scan(&fe, &fn, &fv, &rel); err != nil {
			_ = rows.Close()
			s.writeError(w, err)
			return
		}
		switch {
		case fe.Valid:
			cand = append(cand, linkView{tsRef("entry", fe.String), rel})
		case fn.Valid:
			cand = append(cand, linkView{tsRef("entity", fn.String), rel})
		case fv.Valid:
			cand = append(cand, linkView{tsRef("event", fv.String), rel})
		}
	}
	_ = rows.Close()
	from := []linkView{}
	for _, l := range cand {
		if s.isRefCallerVisible(ctx, t.acc.ArchiveID, p, l.Ref) {
			from = append(from, l)
		}
	}
	sortLinkViews(links)
	sortLinkViews(from)
	s.writeJSON(w, http.StatusOK, map[string]any{"ref": t.ref(), "links": links, "linked_from": from})
}

// refHiddenFromKey: a key caller and an entry ref (or media of an entry)
// hidden from agents (SCHEMA §12.5). The archive-wide link rule checks what
// everyone may see; a key must still find such an entry missing.
func (s *Server) refHiddenFromKey(ctx context.Context, archiveID string, p *auth.Principal, ref string) bool {
	if !p.IsAgentKey() {
		return false
	}
	app, typ, id, ok := splitRef(ref)
	if !ok || app != "timestamp" {
		return false
	}
	var q string
	switch typ {
	case "entry":
		q = `SELECT hidden_from_agents FROM entries WHERE id = ? AND archive_id = ?`
	case "media":
		q = `SELECT e.hidden_from_agents FROM media_assets m JOIN entries e ON e.id = m.entry_id WHERE m.id = ? AND e.archive_id = ?`
	default:
		return false
	}
	var h int
	if err := s.db.QueryRowContext(ctx, q, id, archiveID).Scan(&h); err != nil {
		return false
	}
	return h != 0
}

// checkLinkTarget applies §12.4's link rule: wide is true when everyone in
// the archive can see the record the link is on.
func (s *Server) checkLinkTarget(ctx context.Context, archiveID string, p *auth.Principal, wide bool, fromRef, ref string) error {
	app, typ, _, ok := splitRef(ref)
	if !ok {
		return fmt.Errorf("%w: invalid ref", auth.ErrValidation)
	}
	if app != "timestamp" {
		return nil
	}
	if ref == fromRef || (typ != "entry" && typ != "entity" && typ != "event") {
		return errUnknownRecordRef
	}
	if wide {
		if !s.isRefArchiveVisible(ctx, archiveID, ref) || s.refHiddenFromKey(ctx, archiveID, p, ref) {
			return errUnknownRecordRef
		}
	} else if !s.isRefCallerVisible(ctx, archiveID, p, ref) {
		return errUnknownRecordRef
	}
	return nil
}

// catalogKind describes the two kinds of catalog record that carry links.
type catalogKind struct {
	refType, list, table, linkCol string
	load                          func(s *Server, ctx context.Context, archiveID, id string, p *auth.Principal) (vis, owner string, err error)
}

var (
	entityKind = catalogKind{"entity", "entities", "entities", "from_entity_id", (*Server).loadVisibleEntity}
	eventKind  = catalogKind{"event", "shared_events", "shared_events", "from_event_id", (*Server).loadVisibleEvent}
)

// catalogWriteAccess loads a record the caller sees and checks they may
// change it: hidden or missing is 404, no write or a reader is 403.
func (s *Server) catalogWriteAccess(ctx context.Context, acc archiveAccess, p *auth.Principal, k catalogKind, id string) (vis string, err error) {
	vis, _, err = k.load(s, ctx, acc.ArchiveID, id, p)
	if err != nil {
		return "", err
	}
	if !p.HasScope("write") || acc.Role == "reader" {
		return "", auth.ErrForbidden
	}
	return vis, nil
}

func linkKey(m map[string]any) (string, string) {
	ref, _ := m["ref"].(string)
	rel, _ := m["relation"].(string)
	if strings.TrimSpace(rel) == "" {
		rel = "related"
	}
	return ref, rel
}

// recordLinkCore adds or removes one link on an entity or shared event
// (§12.4). It answers 201 when added, 200 when it was already there, 204
// when removed. Removing a link that isn't there is 404, or 200 with no
// change when absentOK (an approved proposal to remove it).
func (s *Server) recordLinkCore(ctx context.Context, acc archiveAccess, p *auth.Principal, k catalogKind, id, ref, relation string, remove, absentOK bool) (int, map[string]any, error) {
	vis, err := s.catalogWriteAccess(ctx, acc, p, k, id)
	if err != nil {
		return 0, nil, err
	}
	rel, err := normalizeRelation(relation)
	if err != nil {
		return 0, nil, err
	}
	if remove {
		if _, _, _, ok := splitRef(ref); !ok {
			return 0, nil, fmt.Errorf("%w: invalid ref", auth.ErrValidation)
		}
	} else if err := s.checkLinkTarget(ctx, acc.ArchiveID, p, vis == "archive", tsRef(k.refType, id), ref); err != nil {
		return 0, nil, err
	}
	owner := ""
	if vis == "private" {
		owner = p.Username
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	defer s.locker.LockArchive(archDir)()
	rec, err := archive.CatalogRecordOnDisk(archDir, vis, owner, k.list, id)
	if err != nil {
		return 0, nil, err
	}
	cur, _ := rec["links"].([]any)
	next := make([]any, 0, len(cur)+1)
	found := false
	for _, it := range cur {
		m, ok := it.(map[string]any)
		if ok {
			if r0, rel0 := linkKey(m); r0 == ref && rel0 == rel {
				found = true
				if remove {
					continue
				}
			}
		}
		next = append(next, it)
	}
	out := map[string]any{"ref": ref, "relation": rel}
	switch {
	case remove && !found && absentOK:
		return http.StatusOK, out, nil
	case remove && !found:
		return 0, nil, auth.ErrNotFound
	case !remove && found:
		return http.StatusOK, out, nil
	case !remove:
		next = append(next, map[string]any{"ref": ref, "relation": rel})
	}
	undo, err := archive.SetCatalogFieldsOnDisk(nil, archDir, vis, owner, k.list, id, map[string]any{"links": next})
	if err != nil {
		return 0, nil, err
	}
	if remove {
		_, err = s.db.ExecContext(ctx, `DELETE FROM record_links WHERE `+k.linkCol+` = ? AND to_ref = ? AND relation = ?`, id, ref, rel)
	} else {
		// The row carries what a rebuild derives from the record (live ==
		// rebuilt): its creator, and the entity's or the archive's creation time.
		q := `SELECT created_by_user_id, created_utc FROM entities WHERE id = ?`
		if k.refType == "event" {
			q = `SELECT ev.created_by_user_id, a.created_utc FROM shared_events ev JOIN archives a ON a.id = ev.archive_id WHERE ev.id = ?`
		}
		var by sql.NullString
		var at string
		var lid uuid.UUID
		if err = s.db.QueryRowContext(ctx, q, id).Scan(&by, &at); err == nil {
			if lid, err = uuid.NewV7(); err == nil {
				_, err = s.db.ExecContext(ctx,
					`INSERT OR IGNORE INTO record_links (id, archive_id, `+k.linkCol+`, to_ref, relation, created_by_user_id, created_utc) VALUES (?, ?, ?, ?, ?, ?, ?)`,
					lid.String(), acc.ArchiveID, id, ref, rel, by, at)
			}
		}
	}
	if err != nil {
		return 0, nil, errors.Join(err, undo())
	}
	if remove {
		return http.StatusNoContent, nil, nil
	}
	return http.StatusCreated, out, nil
}

func (s *Server) handleRecordLink(k catalogKind, remove bool) authedHandler {
	return func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
		acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
		if err != nil {
			s.writeError(w, err)
			return
		}
		var ref, rel string
		if remove {
			ref, rel = r.URL.Query().Get("ref"), r.URL.Query().Get("relation")
		} else {
			var req struct {
				Ref      string `json:"ref"`
				Relation string `json:"relation"`
			}
			if err := decodeJSON(body, &req); err != nil {
				s.writeError(w, err)
				return
			}
			ref, rel = req.Ref, req.Relation
		}
		code, out, err := s.recordLinkCore(r.Context(), acc, p, k, r.PathValue("id"), ref, rel, remove, false)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if code == http.StatusNoContent {
			w.WriteHeader(code)
			return
		}
		s.writeJSON(w, code, out)
	}
}

// ---- Edits to people and events (§12.4) ----

var (
	entityPatchFields = map[string]bool{"name": true, "short_name": true, "birth": true, "death": true, "notes": true, "color": true}
	eventPatchFields  = map[string]bool{"title": true, "date_sort": true, "date_start": true, "date_end": true, "date_precision": true, "summary": true}
)

// checkPatchFields refuses a body with no fields or a field PATCH doesn't take.
func checkPatchFields(body []byte, allowed map[string]bool) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := decodeJSON(body, &fields); err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("%w: nothing to change", auth.ErrValidation)
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !allowed[k] {
			return nil, fmt.Errorf("%w: %s can't be changed", auth.ErrValidation, k)
		}
	}
	return fields, nil
}

func optString(raw json.RawMessage) (*string, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, auth.ErrInvalidBody
	}
	return &s, nil
}

func optFuzzy(raw json.RawMessage) (*archive.FuzzyDate, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var d archive.FuzzyDate
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, auth.ErrInvalidBody
	}
	return &d, nil
}

func fuzzyCols(d *archive.FuzzyDate) [5]*string {
	if d == nil {
		return [5]*string{}
	}
	return [5]*string{d.Sort, d.Start, d.End, d.Precision, d.Label}
}

// patchEntityCore changes a person's (or other entity's) fields.
func (s *Server) patchEntityCore(ctx context.Context, acc archiveAccess, p *auth.Principal, id string, body []byte) (map[string]any, error) {
	vis, err := s.catalogWriteAccess(ctx, acc, p, entityKind, id)
	if err != nil {
		return nil, err
	}
	fields, err := checkPatchFields(body, entityPatchFields)
	if err != nil {
		return nil, err
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	defer s.locker.LockArchive(archDir)()

	var kind, name string
	var shortName, notes, color sql.NullString
	var b, d [5]sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT kind, name, short_name, notes, color,
		        birth_date_sort, birth_date_start, birth_date_end, birth_date_precision, birth_date_label,
		        death_date_sort, death_date_start, death_date_end, death_date_precision, death_date_label
		   FROM entities WHERE id = ? AND archive_id = ?`, id, acc.ArchiveID,
	).Scan(&kind, &name, &shortName, &notes, &color, &b[0], &b[1], &b[2], &b[3], &b[4], &d[0], &d[1], &d[2], &d[3], &d[4]); err != nil {
		return nil, err
	}
	st := struct {
		short, notes, color *string
		birth, death        *archive.FuzzyDate
	}{viewStr(shortName), viewStr(notes), viewStr(color), nullFuzzyDate(b[0], b[1], b[2], b[3], b[4]), nullFuzzyDate(d[0], d[1], d[2], d[3], d[4])}
	disk := map[string]any{}
	for k, raw := range fields {
		switch k {
		case "name":
			v, err := optString(raw)
			if err != nil {
				return nil, err
			}
			if v == nil || strings.TrimSpace(*v) == "" {
				return nil, fmt.Errorf("%w: entity name is required", auth.ErrValidation)
			}
			name = *v
			disk[k] = name
		case "short_name", "notes":
			v, err := optString(raw)
			if err != nil {
				return nil, err
			}
			if k == "notes" {
				st.notes = v
			} else {
				st.short = v
			}
			disk[k] = v
		case "birth", "death":
			v, err := optFuzzy(raw)
			if err != nil {
				return nil, err
			}
			if k == "birth" {
				st.birth = v
			} else {
				st.death = v
			}
			disk[k] = v
		case "color":
			v, err := parseEntityColorArg(raw)
			if err != nil {
				return nil, err
			}
			st.color = v
			disk[k] = v
		}
	}
	if err := archive.ValidateEntityInput(kind, vis, st.birth, st.death, nil); err != nil {
		return nil, err
	}
	owner := ""
	if vis == "private" {
		owner = p.Username
	}
	undo, err := archive.SetCatalogFieldsOnDisk(nil, archDir, vis, owner, "entities", id, disk)
	if err != nil {
		return nil, err
	}
	bc, dc := fuzzyCols(st.birth), fuzzyCols(st.death)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE entities SET name = ?, short_name = ?, notes = ?, color = ?,
		        birth_date_sort = ?, birth_date_start = ?, birth_date_end = ?, birth_date_precision = ?, birth_date_label = ?,
		        death_date_sort = ?, death_date_start = ?, death_date_end = ?, death_date_precision = ?, death_date_label = ?
		  WHERE id = ? AND archive_id = ?`,
		name, st.short, st.notes, st.color, bc[0], bc[1], bc[2], bc[3], bc[4], dc[0], dc[1], dc[2], dc[3], dc[4], id, acc.ArchiveID,
	); err != nil {
		return nil, errors.Join(err, undo())
	}
	return map[string]any{"id": id, "kind": kind, "visibility": vis, "name": name, "short_name": st.short,
		"birth": st.birth, "death": st.death, "notes": st.notes, "color": st.color}, nil
}

// patchEventCore changes a shared event's fields, checked as on create.
func (s *Server) patchEventCore(ctx context.Context, acc archiveAccess, p *auth.Principal, id string, body []byte) (map[string]any, error) {
	vis, err := s.catalogWriteAccess(ctx, acc, p, eventKind, id)
	if err != nil {
		return nil, err
	}
	fields, err := checkPatchFields(body, eventPatchFields)
	if err != nil {
		return nil, err
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	defer s.locker.LockArchive(archDir)()
	var ev struct{ title, sortD, start, end, prec string }
	var summary sql.NullString
	if err := s.db.QueryRowContext(ctx,
		`SELECT title, date_sort, date_start, date_end, date_precision, summary FROM shared_events WHERE id = ? AND archive_id = ?`, id, acc.ArchiveID,
	).Scan(&ev.title, &ev.sortD, &ev.start, &ev.end, &ev.prec, &summary); err != nil {
		return nil, err
	}
	sum := viewStr(summary)
	disk := map[string]any{}
	for k, raw := range fields {
		v, err := optString(raw)
		if err != nil {
			return nil, err
		}
		if k == "summary" {
			sum = v
			disk[k] = v
			continue
		}
		if v == nil {
			return nil, fmt.Errorf("%w: %s can't be empty", auth.ErrValidation, k)
		}
		disk[k] = *v
		switch k {
		case "title":
			ev.title = *v
		case "date_sort":
			ev.sortD = *v
		case "date_start":
			ev.start = *v
		case "date_end":
			ev.end = *v
		case "date_precision":
			ev.prec = *v
		}
	}
	if strings.TrimSpace(ev.title) == "" {
		return nil, fmt.Errorf("%w: title and date_sort required", auth.ErrValidation)
	}
	for _, ds := range []string{ev.sortD, ev.start, ev.end} {
		if err := archive.ValidateDateYYYYMMDD(ds); err != nil {
			return nil, err
		}
	}
	if ev.start > ev.end || ev.sortD < ev.start || ev.sortD > ev.end {
		return nil, fmt.Errorf("%w: shared_event requires date_start <= date_sort <= date_end", auth.ErrValidation)
	}
	switch ev.prec {
	case "exact", "month", "season", "year", "range", "approx":
	default:
		return nil, fmt.Errorf("%w: invalid date_precision %q", auth.ErrValidation, ev.prec)
	}
	owner := ""
	if vis == "private" {
		owner = p.Username
	}
	undo, err := archive.SetCatalogFieldsOnDisk(nil, archDir, vis, owner, "shared_events", id, disk)
	if err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE shared_events SET title = ?, date_sort = ?, date_start = ?, date_end = ?, date_precision = ?, summary = ? WHERE id = ? AND archive_id = ?`,
		ev.title, ev.sortD, ev.start, ev.end, ev.prec, sum, id, acc.ArchiveID,
	); err != nil {
		return nil, errors.Join(err, undo())
	}
	return map[string]any{"id": id, "visibility": vis, "title": ev.title, "date_sort": ev.sortD, "date_start": ev.start,
		"date_end": ev.end, "date_precision": ev.prec, "summary": sum}, nil
}

func (s *Server) handlePatchSharedEvent(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	out, err := s.patchEventCore(r.Context(), acc, p, r.PathValue("id"), body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// ---- Link and edit proposals (§12.4, Proposals) ----

type linkDraft struct {
	FromRef  string `json:"from_ref"`
	ToRef    string `json:"to_ref"`
	Relation string `json:"relation"`
	Remove   bool   `json:"remove"`
}

// linkDraftFrom checks a link proposal's from record: a timestamp entry,
// entity or event in this archive that the caller sees, an entry only if
// the caller owns it, and one whose visibility the key allows. Anything else
// is the same 400 a missing record gets. It returns the record and whether
// everyone in the archive sees it.
func (s *Server) linkDraftFrom(ctx context.Context, acc archiveAccess, p *auth.Principal, d linkDraft) (typ, id string, wide bool, err error) {
	app, typ, id, ok := splitRef(d.FromRef)
	if !ok || app != "timestamp" || !s.isRefCallerVisible(ctx, acc.ArchiveID, p, d.FromRef) {
		return "", "", false, errUnknownRecordRef
	}
	switch typ {
	case "entry":
		meta, err := s.loadVisibleEntry(ctx, acc.ArchiveID, id, p, false)
		if err != nil || meta.OwnerUID != p.UserID || !p.AllowsVisibility(meta.Visibility) {
			return "", "", false, errUnknownRecordRef
		}
		return typ, id, meta.Visibility == "family" || meta.Visibility == "public", nil
	case "entity", "event":
		k := entityKind
		if typ == "event" {
			k = eventKind
		}
		vis, _, err := k.load(s, ctx, acc.ArchiveID, id, p)
		if err != nil || !p.AllowsVisibility(catalogAudience(vis)) {
			return "", "", false, errUnknownRecordRef
		}
		return typ, id, vis == "archive", nil
	}
	return "", "", false, errUnknownRecordRef
}

func catalogAudience(vis string) string {
	if vis == "private" {
		return "private"
	}
	return "family"
}

// checkLinkDraft is the check a link proposal passes when made and again
// when approved.
func (s *Server) checkLinkDraft(ctx context.Context, acc archiveAccess, p *auth.Principal, content []byte) (linkDraft, string, string, error) {
	var d linkDraft
	if err := json.Unmarshal(content, &d); err != nil {
		return d, "", "", auth.ErrInvalidBody
	}
	typ, id, wide, err := s.linkDraftFrom(ctx, acc, p, d)
	if err != nil {
		return d, "", "", err
	}
	if d.Relation, err = normalizeRelation(d.Relation); err != nil {
		return d, "", "", err
	}
	if d.Remove {
		if _, _, _, ok := splitRef(d.ToRef); !ok {
			return d, "", "", fmt.Errorf("%w: invalid ref", auth.ErrValidation)
		}
	} else if err := s.checkLinkTarget(ctx, acc.ArchiveID, p, wide, d.FromRef, d.ToRef); err != nil {
		return d, "", "", err
	}
	return d, typ, id, nil
}

// checkEditDraft is the check an edit proposal passes when made.
func (s *Server) checkEditDraft(ctx context.Context, acc archiveAccess, p *auth.Principal, recordType, targetID string, content []byte) error {
	k, allowed := entityKind, entityPatchFields
	if recordType == "shared_event" {
		k, allowed = eventKind, eventPatchFields
	}
	if _, _, err := k.load(s, ctx, acc.ArchiveID, targetID, p); err != nil {
		return err
	}
	_, err := checkPatchFields(content, allowed)
	return err
}

// draftAudience is the visibility a key must allow to make, see or change a
// draft: an entry's as before, an entity's or shared event's audience
// (archive-wide counts as family), and a link's from record's.
func (s *Server) draftAudience(ctx context.Context, archiveID, recordType string, targetID sql.NullString, contentJSON string, targetVis sql.NullString) string {
	catalogVis := func(table, id string) string {
		var vis string
		if err := s.db.QueryRowContext(ctx, `SELECT visibility FROM `+table+` WHERE id = ? AND archive_id = ?`, id, archiveID).Scan(&vis); err != nil {
			return "private"
		}
		return catalogAudience(vis)
	}
	switch recordType {
	case "entity", "shared_event":
		table := "entities"
		if recordType == "shared_event" {
			table = "shared_events"
		}
		if targetID.Valid {
			return catalogVis(table, targetID.String)
		}
		var c struct {
			Visibility string `json:"visibility"`
		}
		_ = json.Unmarshal([]byte(contentJSON), &c)
		return catalogAudience(c.Visibility)
	case "link":
		var d linkDraft
		_ = json.Unmarshal([]byte(contentJSON), &d)
		app, typ, id, ok := splitRef(d.FromRef)
		if !ok || app != "timestamp" {
			return "private"
		}
		switch typ {
		case "entry":
			var vis string
			if err := s.db.QueryRowContext(ctx, `SELECT visibility FROM entries WHERE id = ? AND archive_id = ?`, id, archiveID).Scan(&vis); err != nil {
				return "private"
			}
			return vis
		case "entity":
			return catalogVis("entities", id)
		case "event":
			return catalogVis("shared_events", id)
		}
		return "private"
	}
	return draftEffectiveVisibility(contentJSON, targetVis)
}

// approveLinkDraft writes an approved link proposal and deletes the draft.
func (s *Server) approveLinkDraft(ctx context.Context, acc archiveAccess, p *auth.Principal, draftID string, content []byte, draftedBy *string) (int, any, error) {
	d, typ, id, err := s.checkLinkDraft(ctx, acc, p, content)
	if err != nil {
		return 0, nil, err
	}
	if typ == "entity" || typ == "event" {
		k := entityKind
		if typ == "event" {
			k = eventKind
		}
		if _, _, err := s.recordLinkCore(ctx, acc, p, k, id, d.ToRef, d.Relation, d.Remove, true); err != nil {
			return 0, nil, err
		}
		if err := s.deleteDraft(ctx, draftID, p.UserID); err != nil {
			return 0, nil, err
		}
		return http.StatusOK, map[string]any{"from_ref": d.FromRef, "ref": d.ToRef, "relation": d.Relation, "removed": d.Remove}, nil
	}

	// An entry: the next revision with the link added or removed.
	defer s.locker.Lock(id)()
	meta, err := s.loadVisibleEntry(ctx, acc.ArchiveID, id, p, false)
	if err != nil {
		return 0, nil, errUnknownRecordRef
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(meta.Relpath)))
	if err != nil {
		return 0, nil, err
	}
	parsed := archive.ParseEntryForIndex(raw)
	if parsed.Case == archive.ParseCaseUnparseable || parsed.ReadOnly {
		return 0, nil, archive.ErrReadOnlyEntry
	}
	next := make([]archive.RecordLink, 0, len(parsed.Manifest.Links)+1)
	found := false
	for _, ln := range parsed.Manifest.Links {
		rel := ln.Relation
		if strings.TrimSpace(rel) == "" {
			rel = "related"
		}
		if ln.Ref == d.ToRef && rel == d.Relation {
			found = true
			if d.Remove {
				continue
			}
		}
		next = append(next, ln)
	}
	if found != d.Remove {
		// Nothing to change: already there, or already gone.
		if err := s.deleteDraft(ctx, draftID, p.UserID); err != nil {
			return 0, nil, err
		}
		return http.StatusOK, map[string]any{"from_ref": d.FromRef, "ref": d.ToRef, "relation": d.Relation, "removed": d.Remove}, nil
	}
	if !d.Remove {
		next = append(next, archive.RecordLink{Ref: d.ToRef, Relation: d.Relation})
	}
	linksJSON, _ := json.Marshal(next)
	body, _ := json.Marshal(map[string]json.RawMessage{"links": linksJSON})
	m, err := s.reviseEntryCore(ctx, acc, p, id, meta.CurrentRev, "", body, map[string]json.RawMessage{"links": linksJSON}, draftedBy, draftID)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, m, nil
}

func (s *Server) deleteDraft(ctx context.Context, draftID, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM drafts WHERE id = ? AND user_id = ?`, draftID, userID)
	return err
}
