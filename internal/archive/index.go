package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/db"
	"github.com/homebrew-gh/timestamp/internal/richtext"
)

// IndexEntryOptions controls shared disk -> SQLite entry indexing across live API
// handlers, startup reconciliation, and full reindex (Must-Fix B6, B7, C7).
type IndexEntryOptions struct {
	DataDir                string
	ArchiveID              string
	ArchDir                string
	EntryDir               string
	Manifest               EntryManifest
	State                  EntryState
	ManifestSHA            string
	EffectiveVisibility    string
	ReadOnly               bool
	OwnerUserID            string
	ActorUserID            string
	UserIDsByUsername      map[string]string
	KnownEntryIDs          map[string]bool
	KnownEntityIDs         map[string]bool
	KnownEventIDs          map[string]bool
	KnownWorldItemIDs      map[string]bool
	KnownMediaIDs          map[string]bool
	ChangeSeqOverride      int64
	FTSWorldText           *string
	Warnings               *[]string
	OrphanSharedFromNulled *int
	RevisionsIndexed       *int
	MediaAssetsIndexed     *int
	WorldPinsIndexed       *int
}

type indexedRevision struct {
	version   int
	relpath   string
	sha256    string
	otsRel    *string
	createdAt string
	createdBy string
	draftedBy *string
}

// IndexEntryInTx writes complete entry metadata, all historical revisions from
// revisions/*.json, entity mentions, links, media_assets, world pins, and FTS5
// into SQLite inside tx.
func IndexEntryInTx(ctx context.Context, tx *sql.Tx, opts IndexEntryOptions) error {
	m := opts.Manifest
	st := opts.State
	relManifest, err := RelSlash(opts.ArchDir, filepath.Join(opts.EntryDir, "entry.json"))
	if err != nil {
		return err
	}

	seq := opts.ChangeSeqOverride
	if seq <= 0 {
		seq, err = db.NextChangeSeq(ctx, tx)
		if err != nil {
			return err
		}
	}

	var sharedFromID, sharedFromSHA *string
	if m.SharedFrom != nil {
		if m.SharedFrom.EntryID != "" {
			s := m.SharedFrom.EntryID
			hasSrc := false
			if opts.KnownEntryIDs != nil {
				hasSrc = opts.KnownEntryIDs[s]
			} else {
				var cnt int
				if tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE id = ?`, s).Scan(&cnt) == nil && cnt > 0 {
					hasSrc = true
				}
			}
			if hasSrc {
				sharedFromID = &s
			} else {
				if opts.OrphanSharedFromNulled != nil {
					*opts.OrphanSharedFromNulled++
				}
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("nulled orphan shared_from_entry_id %s on %s", s, m.ID))
				}
			}
		}
		if m.SharedFrom.SHA256 != "" {
			sh := m.SharedFrom.SHA256
			sharedFromSHA = &sh
		}
	}

	encMode := "none"
	var encPayload *string
	if m.Encryption != nil {
		encMode = m.Encryption.Mode
		if strings.TrimSpace(encMode) == "" {
			encMode = "invalid"
		}
		p := m.Encryption.PayloadRelpath
		encPayload = &p
	}

	var tagsJ, sourcesJ *string
	if len(m.Tags) > 0 {
		b, err := json.Marshal(m.Tags)
		if err != nil {
			return err
		}
		s := string(b)
		tagsJ = &s
	}
	if len(m.Sources) > 0 {
		b, err := json.Marshal(m.Sources)
		if err != nil {
			return err
		}
		s := string(b)
		sourcesJ = &s
	}
	extB, err := json.Marshal(nonNilMap(m.Extensions))
	if err != nil {
		return err
	}

	var titleV, bodyV, captionV, locLabel, bodyFmtV *string
	var locLat, locLon *float64
	if encMode == "none" {
		titleV = m.Title
		bodyV = m.Body
		bodyFmtV = IndexedBodyFormat(m.BodyFormat)
		if m.BodyFormat != nil && bodyFmtV == nil && opts.Warnings != nil {
			*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("unknown body_format %q on %s: read as plain text", *m.BodyFormat, m.ID))
		}
		captionV = m.Caption
		locLabel = m.Location.Label
		locLat = m.Location.Lat
		locLon = m.Location.Lon
	}

	agentHidden, agentKnown := m.AgentHidden()
	if !agentKnown && opts.Warnings != nil {
		*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("unknown hidden_from_agents %s on %s: hidden from agents", string(m.HiddenFromAgents), m.ID))
	}

	otsStat := st.OTS.Status
	if otsStat == "" {
		otsStat = "none"
	}

	entityExists := func(eid string) bool {
		if opts.KnownEntityIDs != nil {
			return opts.KnownEntityIDs[eid]
		}
		var cnt int
		return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM entities WHERE id = ? AND archive_id = ?`, eid, opts.ArchiveID).Scan(&cnt) == nil && cnt > 0
	}
	eventExists := func(evID string) bool {
		if opts.KnownEventIDs != nil {
			return opts.KnownEventIDs[evID]
		}
		var cnt int
		return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM shared_events WHERE id = ? AND archive_id = ?`, evID, opts.ArchiveID).Scan(&cnt) == nil && cnt > 0
	}

	authorEntID := m.AuthorEntityID
	if authorEntID != nil && !entityExists(*authorEntID) {
		if opts.Warnings != nil {
			*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("nulled dangling author_entity_id %s on %s", *authorEntID, m.ID))
		}
		authorEntID = nil
	}
	sharedEvID := m.SharedEventID
	if sharedEvID != nil && !eventExists(*sharedEvID) {
		if opts.Warnings != nil {
			*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("nulled dangling shared_event_id %s on %s", *sharedEvID, m.ID))
		}
		sharedEvID = nil
	}

	effectiveVis := opts.EffectiveVisibility
	if !validVisibility[effectiveVis] {
		effectiveVis = m.Visibility
		if !validVisibility[effectiveVis] {
			effectiveVis = "private"
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (
			id, archive_id, owner_user_id, author_entity_id, shared_event_id,
			entry_type, provenance, visibility, shared_from_entry_id, shared_from_sha256,
			unlock_at_utc, encryption_mode, encrypted_payload_relpath,
			recorded_utc, recorded_timezone, date_sort, date_start, date_end,
			date_precision, date_timezone, date_display_label,
			title, body, caption, location_label, location_lat, location_lon,
			tags_json, sources_json, ots_status, ots_btc_block, ots_verified_utc,
			external_id, extensions_json, manifest_relpath, manifest_sha256,
			current_revision, read_only, deleted_utc, change_seq, body_format, hidden_from_agents
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			owner_user_id = excluded.owner_user_id,
			author_entity_id = excluded.author_entity_id,
			shared_event_id = excluded.shared_event_id,
			entry_type = excluded.entry_type,
			provenance = excluded.provenance,
			visibility = excluded.visibility,
			shared_from_entry_id = excluded.shared_from_entry_id,
			shared_from_sha256 = excluded.shared_from_sha256,
			unlock_at_utc = excluded.unlock_at_utc,
			encryption_mode = excluded.encryption_mode,
			encrypted_payload_relpath = excluded.encrypted_payload_relpath,
			recorded_utc = excluded.recorded_utc,
			recorded_timezone = excluded.recorded_timezone,
			date_sort = excluded.date_sort,
			date_start = excluded.date_start,
			date_end = excluded.date_end,
			date_precision = excluded.date_precision,
			date_timezone = excluded.date_timezone,
			date_display_label = excluded.date_display_label,
			title = excluded.title,
			body = excluded.body,
			caption = excluded.caption,
			location_label = excluded.location_label,
			location_lat = excluded.location_lat,
			location_lon = excluded.location_lon,
			tags_json = excluded.tags_json,
			sources_json = excluded.sources_json,
			ots_status = excluded.ots_status,
			ots_btc_block = excluded.ots_btc_block,
			ots_verified_utc = excluded.ots_verified_utc,
			external_id = excluded.external_id,
			extensions_json = excluded.extensions_json,
			manifest_relpath = excluded.manifest_relpath,
			manifest_sha256 = excluded.manifest_sha256,
			current_revision = excluded.current_revision,
			read_only = excluded.read_only,
			deleted_utc = excluded.deleted_utc,
			change_seq = excluded.change_seq,
			body_format = excluded.body_format,
			hidden_from_agents = excluded.hidden_from_agents`,
		m.ID, opts.ArchiveID, opts.OwnerUserID, authorEntID, sharedEvID,
		m.Type, m.Provenance, effectiveVis, sharedFromID, sharedFromSHA,
		m.Unlock.AtUTC, encMode, encPayload,
		m.Times.RecordedUTC, m.Times.RecordedTimezone,
		m.Times.DateAbout.DateSort, m.Times.DateAbout.DateStart, m.Times.DateAbout.DateEnd,
		m.Times.DateAbout.Precision, m.Times.DateAbout.Timezone, m.Times.DateAbout.DisplayLabel,
		titleV, bodyV, captionV, locLabel, locLat, locLon,
		tagsJ, sourcesJ, otsStat, st.OTS.BTCBlock, st.OTS.VerifiedUTC,
		m.ExternalID, string(extB), relManifest, opts.ManifestSHA,
		m.Revision.Version, boolToInt(opts.ReadOnly), st.DeletedUTC, seq, bodyFmtV, boolToInt(agentHidden),
	); err != nil {
		return err
	}

	// Collect all valid revisions from revisions/*.json so historical rows keep
	// pointing at revisions/vN_....json rather than current entry.json (C7, B7).
	revsByVersion := map[int]indexedRevision{}
	revDir := filepath.Join(opts.EntryDir, "revisions")
	if revFiles, err := os.ReadDir(revDir); err == nil {
		for _, rf := range revFiles {
			if rf.IsDir() || filepath.Ext(rf.Name()) != ".json" {
				continue
			}
			rPath := filepath.Join(revDir, rf.Name())
			rawR, err := os.ReadFile(rPath)
			if err != nil {
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("unreadable revision %s: %v", rPath, err))
				}
				continue
			}
			parsedRev := ParseEntryForIndex(rawR)
			if parsedRev.Case == ParseCaseUnparseable {
				if opts.DataDir != "" {
					_, _ = QuarantineFile(opts.DataDir, rPath)
				}
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("quarantined unparseable revision %s: %s", rPath, parsedRev.warnText()))
				}
				continue
			}
			rm := parsedRev.Manifest
			if parsedRev.Case == ParseCaseNoIdentity || rm.Revision.Version <= 0 {
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped undecodable revision %s", rPath))
				}
				continue
			}
			relR, err := RelSlash(opts.ArchDir, rPath)
			if err != nil {
				continue
			}
			var otsRel *string
			if _, err := os.Stat(rPath + ".ots"); err == nil {
				s, _ := RelSlash(opts.ArchDir, rPath+".ots")
				otsRel = &s
			}
			revsByVersion[rm.Revision.Version] = indexedRevision{
				version:   rm.Revision.Version,
				relpath:   relR,
				sha256:    SHA256Bytes(rawR),
				otsRel:    otsRel,
				createdAt: rm.Revision.CreatedUTC,
				createdBy: rm.Revision.CreatedByUsername,
				draftedBy: rm.Revision.DraftedBy,
			}
		}
	}

	var curOtsRel *string
	manifestPath := filepath.Join(opts.EntryDir, "entry.json")
	if _, err := os.Stat(manifestPath + ".ots"); err == nil {
		s, _ := RelSlash(opts.ArchDir, manifestPath+".ots")
		curOtsRel = &s
	} else if st.OTS.ProofRelpath != nil {
		curOtsRel = st.OTS.ProofRelpath
	}
	revsByVersion[m.Revision.Version] = indexedRevision{
		version:   m.Revision.Version,
		relpath:   relManifest,
		sha256:    opts.ManifestSHA,
		otsRel:    curOtsRel,
		createdAt: m.Revision.CreatedUTC,
		createdBy: m.Revision.CreatedByUsername,
		draftedBy: m.Revision.DraftedBy,
	}

	versions := make([]int, 0, len(revsByVersion))
	for v := range revsByVersion {
		versions = append(versions, v)
	}
	sort.Ints(versions)

	if _, err := tx.ExecContext(ctx, `DELETE FROM entry_revisions WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	for _, v := range versions {
		rv := revsByVersion[v]
		revUUID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		var revActor *string
		if opts.UserIDsByUsername != nil {
			if id, ok := opts.UserIDsByUsername[rv.createdBy]; ok {
				revActor = &id
			}
		}
		if revActor == nil && rv.createdBy != "" {
			var found string
			if tx.QueryRowContext(ctx, `SELECT id FROM users WHERE username = ?`, rv.createdBy).Scan(&found) == nil {
				revActor = &found
			}
		}
		if revActor == nil && opts.ActorUserID != "" {
			id := opts.ActorUserID
			revActor = &id
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO entry_revisions (id, entry_id, version, manifest_relpath, manifest_sha256, ots_proof_relpath, created_utc, created_by_user_id, drafted_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			revUUID.String(), m.ID, rv.version, rv.relpath, rv.sha256, rv.otsRel, rv.createdAt, revActor, rv.draftedBy,
		); err != nil {
			return fmt.Errorf("insert entry_revision %s v%d: %w", m.ID, rv.version, err)
		}
		if opts.RevisionsIndexed != nil {
			*opts.RevisionsIndexed++
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM entry_entities WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	for _, eid := range m.EntityIDs {
		if !entityExists(eid) {
			if opts.Warnings != nil {
				*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped dangling entry_entity %s on %s", eid, m.ID))
			}
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO entry_entities (entry_id, entity_id, role) VALUES (?, ?, 'mentioned')`,
			m.ID, eid,
		); err != nil {
			return fmt.Errorf("insert entry_entity %s -> %s: %w", m.ID, eid, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM record_links WHERE from_entry_id = ?`, m.ID); err != nil {
		return err
	}
	for _, ln := range m.Links {
		if ValidateSuiteRef(ln.Ref) != nil {
			if opts.Warnings != nil {
				*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped invalid link ref %q on %s", ln.Ref, m.ID))
			}
			continue
		}
		lid, _ := uuid.NewV7()
		rel := ln.Relation
		if rel == "" {
			rel = "related"
		}
		var linkActor *string
		if opts.ActorUserID != "" {
			id := opts.ActorUserID
			linkActor = &id
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO record_links (id, archive_id, from_entry_id, to_ref, relation, created_by_user_id, created_utc)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			lid.String(), opts.ArchiveID, m.ID, ln.Ref, rel, linkActor, m.Revision.CreatedUTC,
		); err != nil {
			return err
		}
	}

	// Sync media_assets (fixes C7 live indexing and B7 duplicate media tolerance).
	if _, err := tx.ExecContext(ctx, `DELETE FROM media_assets WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	var transcriptsSB strings.Builder
	for _, med := range m.Media {
		if med.ID == "" {
			continue
		}
		if med.OriginalRelpath != nil && strings.TrimSpace(*med.OriginalRelpath) != "" {
			if _, rErr := SafeJoinInside("/__entry__", *med.OriginalRelpath); rErr != nil {
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped media %s with unsafe relpath on %s: %v", med.ID, m.ID, rErr))
				}
				continue
			}
		}
		if opts.KnownMediaIDs != nil {
			if opts.KnownMediaIDs[med.ID] {
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped duplicate media ID %s on %s", med.ID, m.ID))
				}
				continue
			}
			opts.KnownMediaIDs[med.ID] = true
		}
		medRole, okRole := normalizeMediaRole(med.Role)
		if !okRole && opts.Warnings != nil {
			*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("unknown media role %q on %s/%s; indexing as %s", med.Role, m.ID, med.ID, medRole))
		}
		medOrigin := med.Origin
		if medOrigin == "" {
			medOrigin = "local"
		}
		mst := st.Media[med.ID]
		trStatus, okTr := normalizeTranscriptStatus(mst.Transcript.Status)
		if !okTr && opts.Warnings != nil {
			*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("unknown transcript_status %q on %s/%s; indexing as %s", mst.Transcript.Status, m.ID, med.ID, trStatus))
		}
		var trText *string
		if corr, ok := m.TranscriptCorrections[med.ID]; ok {
			c := corr
			trText = &c
		} else if mst.Transcript.Text != nil {
			trText = mst.Transcript.Text
		}
		origTrText := trText
		if encMode != "none" {
			trText = nil
		}
		dur := med.DurationSec
		width := med.Width
		height := med.Height
		if mst.Probe != nil {
			if mst.Probe.DurationSec != nil {
				dur = mst.Probe.DurationSec
			}
			if mst.Probe.Width != nil {
				width = mst.Probe.Width
			}
			if mst.Probe.Height != nil {
				height = mst.Probe.Height
			}
		}
		if spErr := withSavepoint(ctx, tx, "sp_media_asset", func() error {
			_, e := tx.ExecContext(ctx,
				`INSERT INTO media_assets (
					id, entry_id, role, origin, external_ref, original_relpath,
					proxy_relpath, thumb_400_relpath, thumb_1080_relpath, words_relpath, vtt_relpath,
					transcript_status, transcript_model, transcript_text, mime, bytes, sha256,
					duration_sec, width, height, capture_note
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				med.ID, m.ID, medRole, medOrigin, med.ExternalRef, med.OriginalRelpath,
				mst.ProxyRelpath, mst.Thumb400Relpath, mst.Thumb1080Relpath, mst.Transcript.WordsRelpath, mst.Transcript.VTTRelpath,
				trStatus, mst.Transcript.Model, trText, med.Mime, med.Bytes, med.SHA256,
				dur, width, height, med.CaptureNote,
			)
			return e
		}); spErr != nil {
			if opts.Warnings != nil {
				*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped media_asset %s on %s: %v", med.ID, m.ID, spErr))
			}
			continue
		}
		if encMode == "none" && origTrText != nil {
			transcriptsSB.WriteString(*origTrText)
			transcriptsSB.WriteByte(' ')
		}
		if opts.MediaAssetsIndexed != nil {
			*opts.MediaAssetsIndexed++
		}
	}

	// Sync entry_world_pins from entry.state.json.
	if _, err := tx.ExecContext(ctx, `DELETE FROM entry_world_pins WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	for _, pin := range st.WorldPins {
		if opts.KnownWorldItemIDs != nil {
			if !opts.KnownWorldItemIDs[pin.WorldItemID] {
				if opts.Warnings != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("skipped orphan world pin %s on %s", pin.WorldItemID, m.ID))
				}
				continue
			}
		} else {
			var found int
			if tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM world_items WHERE id = ? AND archive_id = ?`, pin.WorldItemID, opts.ArchiveID).Scan(&found) != nil || found == 0 {
				continue
			}
		}
		var pinBy *string
		if opts.UserIDsByUsername != nil {
			if id, ok := opts.UserIDsByUsername[pin.PinnedByUsername]; ok {
				pinBy = &id
			}
		}
		if pinBy == nil && pin.PinnedByUsername != "" {
			var found string
			if tx.QueryRowContext(ctx, `SELECT id FROM users WHERE username = ?`, pin.PinnedByUsername).Scan(&found) == nil {
				pinBy = &found
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO entry_world_pins (entry_id, world_item_id, pinned_by_user_id, created_utc)
			 VALUES (?, ?, ?, ?)`,
			m.ID, pin.WorldItemID, pinBy, pin.PinnedUTC,
		); err != nil {
			return fmt.Errorf("insert entry_world_pin %s: %w", pin.WorldItemID, err)
		}
		if opts.WorldPinsIndexed != nil {
			*opts.WorldPinsIndexed++
		}
	}

	// Refresh FTS5 row.
	if _, err := tx.ExecContext(ctx, `DELETE FROM entries_fts WHERE entry_id = ?`, m.ID); err != nil {
		return err
	}
	if encMode == "none" && st.DeletedUTC == nil {
		worldText := ""
		if opts.FTSWorldText != nil {
			worldText = *opts.FTSWorldText
		} else {
			var worldSB strings.Builder
			wRows, err := tx.QueryContext(ctx, `SELECT headline, summary FROM world_items WHERE archive_id = ? AND utc_date = ?`, opts.ArchiveID, m.Times.DateAbout.DateSort)
			if err == nil {
				for wRows.Next() {
					var hl string
					var sum sql.NullString
					if wRows.Scan(&hl, &sum) == nil {
						worldSB.WriteString(hl)
						worldSB.WriteByte(' ')
						if sum.Valid {
							worldSB.WriteString(sum.String)
							worldSB.WriteByte(' ')
						}
					}
				}
				_ = wRows.Close()
			}
			worldText = strings.TrimSpace(worldSB.String())
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO entries_fts (entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, opts.ArchiveID, deref(m.Title), SearchableBody(m.Body, m.BodyFormat), deref(m.Caption),
			strings.TrimSpace(transcriptsSB.String()), deref(m.Location.Label),
			strings.Join(m.Tags, " "), worldText,
		); err != nil {
			return fmt.Errorf("insert entries_fts %s: %w", m.ID, err)
		}
	}
	return nil
}

// IndexedBodyFormat is the entries.body_format value for a manifest's
// body_format (SCHEMA §11.8): "html" for rich text, else NULL. An unknown
// value is read as plain text.
func IndexedBodyFormat(f *string) *string {
	if f != nil && *f == richtext.FormatHTML {
		h := richtext.FormatHTML
		return &h
	}
	return nil
}

// SearchableBody is the text of a body for search and plain-text readers:
// the plain text of a rich body, never its markup (SCHEMA §11.8).
func SearchableBody(body, format *string) string {
	b := deref(body)
	if format != nil && *format == richtext.FormatHTML {
		return richtext.PlainText(b)
	}
	return b
}
