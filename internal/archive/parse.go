package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ParseCase classifies how a canonical JSON file should be treated per SCHEMA.md §6.
type ParseCase int

const (
	ParseCaseValid ParseCase = iota
	ParseCaseReadOnly
	ParseCaseNoIdentity
	ParseCaseUnparseable
)

// ParsedEntry holds the outcome of leniently parsing an entry.json manifest for
// indexing, reconciliation, or export without rejecting readable files.
type ParsedEntry struct {
	Case                ParseCase
	Manifest            EntryManifest
	ReadOnly            bool
	AccessFailClosed    bool
	EffectiveVisibility string
	Warnings            []string
}

func (p ParsedEntry) warnText() string {
	return strings.Join(p.Warnings, "; ")
}

// ParseEntryForIndex parses entry.json identically across reindex, startup reconcile,
// restore, export, and write-time read-only checks (SCHEMA.md §6).
func ParseEntryForIndex(raw []byte) ParsedEntry {
	var res ParsedEntry
	if !json.Valid(raw) {
		res.Case = ParseCaseUnparseable
		res.Warnings = append(res.Warnings, "invalid JSON")
		return res
	}
	var rawMap map[string]any
	if err := DecodeJSONUseNumber(raw, &rawMap); err != nil {
		// Valid non-object JSON (e.g. array/string/number) is parseable but lacks identity.
		res.Case = ParseCaseNoIdentity
		res.Warnings = append(res.Warnings, "entry JSON is not an object")
		return res
	}
	if rawMap == nil {
		res.Case = ParseCaseNoIdentity
		res.Warnings = append(res.Warnings, "entry JSON is null")
		return res
	}

	idStr, _ := rawMap["id"].(string)
	archStr, _ := rawMap["archive_id"].(string)
	ownerStr, _ := rawMap["owner_username"].(string)
	if strings.TrimSpace(idStr) == "" || strings.TrimSpace(archStr) == "" || strings.TrimSpace(ownerStr) == "" {
		res.Case = ParseCaseNoIdentity
		res.Warnings = append(res.Warnings, "missing usable entry identity (id, archive_id, or owner_username)")
		return res
	}

	var m EntryManifest
	if err := DecodeJSONUseNumber(raw, &m); err != nil {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("non-standard JSON field types (%v)", err))
		m = extractLenientEntryManifest(rawMap)
	}
	m.ID = idStr
	m.ArchiveID = archStr
	m.OwnerUsername = ownerStr
	normalizeEntryManifest(&m)

	// Access-relevant checks (INVARIANTS.md Rule 21 / SCHEMA.md §6):
	// schema_version, visibility, unlock, encryption.
	sv, hasSV := rawMap["schema_version"]
	if !hasSV || sv == nil {
		m.SchemaVersion = 1
	} else {
		svInt, ok := jsonAnyToInt(sv)
		if !ok || svInt < 1 || svInt > MaxSupportedSchemaVersion {
			res.AccessFailClosed = true
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("unsupported schema_version %v", sv))
			if ok {
				m.SchemaVersion = svInt
			}
		} else {
			m.SchemaVersion = svInt
		}
	}

	visRaw, hasVis := rawMap["visibility"]
	visStr, okVis := visRaw.(string)
	if !hasVis || !okVis || !validVisibility[visStr] {
		res.AccessFailClosed = true
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("unknown or invalid visibility %v", visRaw))
	} else {
		m.Visibility = visStr
	}

	if uRaw, hasUnlock := rawMap["unlock"]; hasUnlock && uRaw != nil {
		uObj, okObj := uRaw.(map[string]any)
		if !okObj {
			res.AccessFailClosed = true
			res.ReadOnly = true
			m.Unlock.AtUTC = nil
			res.Warnings = append(res.Warnings, "invalid unlock object")
		} else {
			for k, v := range uObj {
				if k != "at_utc" && v != nil {
					res.AccessFailClosed = true
					res.ReadOnly = true
					res.Warnings = append(res.Warnings, fmt.Sprintf("unsupported unlock field %q", k))
				}
			}
			if atRaw, hasAt := uObj["at_utc"]; hasAt && atRaw != nil {
				atStr, okStr := atRaw.(string)
				if !okStr {
					res.AccessFailClosed = true
					res.ReadOnly = true
					m.Unlock.AtUTC = nil
					res.Warnings = append(res.Warnings, "non-string unlock.at_utc")
				} else if atStr == "" {
					m.Unlock.AtUTC = nil
				} else if atStr != strings.TrimSpace(atStr) {
					res.AccessFailClosed = true
					res.ReadOnly = true
					m.Unlock.AtUTC = nil
					res.Warnings = append(res.Warnings, "whitespace around unlock.at_utc")
				} else if norm, err := ValidateTimestampUTC(atStr); err != nil {
					res.AccessFailClosed = true
					res.ReadOnly = true
					m.Unlock.AtUTC = nil
					res.Warnings = append(res.Warnings, fmt.Sprintf("invalid unlock.at_utc: %v", err))
				} else {
					m.Unlock.AtUTC = &norm
				}
			}
		}
	}

	if eRaw, hasEnc := rawMap["encryption"]; hasEnc && eRaw != nil {
		failEnc := func(warn string) {
			res.AccessFailClosed = true
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, warn)
			if m.Encryption == nil {
				m.Encryption = &EncryptionInfo{Mode: "invalid"}
			} else if m.Encryption.Mode == "" || m.Encryption.Mode == "none" {
				m.Encryption.Mode = "invalid"
			}
		}
		eObj, okObj := eRaw.(map[string]any)
		if !okObj {
			failEnc("invalid encryption object")
		} else {
			for k, v := range eObj {
				if k != "mode" && k != "payload_relpath" && k != "payload_sha256" && v != nil {
					failEnc(fmt.Sprintf("unsupported encryption field %q", k))
				}
			}
			modeStr, okMode := eObj["mode"].(string)
			modeStr = strings.TrimSpace(modeStr)
			if !okMode || modeStr == "" {
				failEnc("missing or invalid encryption.mode")
			} else if modeStr == "none" {
				if pr, ok := eObj["payload_relpath"]; ok && pr != nil && strings.TrimSpace(fmt.Sprint(pr)) != "" {
					failEnc("encryption.mode \"none\" must not specify payload_relpath")
				} else if ps, ok := eObj["payload_sha256"]; ok && ps != nil && strings.TrimSpace(fmt.Sprint(ps)) != "" {
					failEnc("encryption.mode \"none\" must not specify payload_sha256")
				}
			} else if modeStr != "age-scrypt-v1" {
				failEnc(fmt.Sprintf("unknown encryption mode %q", modeStr))
			} else {
				payloadRel, okPR := eObj["payload_relpath"].(string)
				if !okPR || strings.TrimSpace(payloadRel) == "" {
					failEnc("encrypted entry missing payload_relpath")
				} else if _, err := SafeJoinInside("/__entry__", payloadRel); err != nil {
					failEnc(fmt.Sprintf("unsafe encrypted payload_relpath: %v", err))
				}
				if shaRaw, hasSHA := eObj["payload_sha256"]; hasSHA && shaRaw != nil {
					if _, okSHA := shaRaw.(string); !okSHA {
						failEnc("invalid encrypted payload_sha256")
					}
				}
			}
		}
	}

	// Non-access validation (read-only if unknown/future; 1ce2e91 legacy shapes stay writable).
	if ValidateUUID(m.ID) != nil {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("non-UUID id %q", m.ID))
	}
	if ValidateUUID(m.ArchiveID) != nil {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("non-UUID archive_id %q", m.ArchiveID))
	}
	if ValidateUsernameSafe(m.OwnerUsername) != nil {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("non-standard owner_username %q", m.OwnerUsername))
	}
	if m.Revision.Version <= 0 {
		m.Revision.Version = 1
	}

	if strings.TrimSpace(m.Type) == "" {
		m.Type = "text"
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, "missing entry type")
	} else if !validEntryTypes[m.Type] {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("unknown type %q", m.Type))
	}

	if provRaw, hasProv := rawMap["provenance"]; hasProv && provRaw != nil {
		if !validProvenance[m.Provenance] {
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("unknown provenance %q", m.Provenance))
		}
	}

	timesRaw, hasTimes := rawMap["times"]
	if !hasTimes || timesRaw == nil {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, "missing or null times")
	} else if _, ok := timesRaw.(map[string]any); !ok {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, "times is not an object")
	}

	da := &m.Times.DateAbout
	if strings.TrimSpace(da.DateSort) == "" {
		res.ReadOnly = true
		da.DateSort = "0000-01-01"
		res.Warnings = append(res.Warnings, "missing date_about.date_sort")
	} else if ValidateDateYYYYMMDD(da.DateSort) != nil {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("non-standard date_sort %q", da.DateSort))
	}
	if strings.TrimSpace(da.DateStart) == "" {
		da.DateStart = da.DateSort
	}
	if strings.TrimSpace(da.DateEnd) == "" {
		da.DateEnd = da.DateSort
	}
	if ValidateDateYYYYMMDD(da.DateSort) == nil {
		if ValidateDateYYYYMMDD(da.DateStart) != nil || ValidateDateYYYYMMDD(da.DateEnd) != nil ||
			da.DateStart > da.DateEnd || da.DateSort < da.DateStart || da.DateSort > da.DateEnd {
			res.ReadOnly = true
			da.DateStart = da.DateSort
			da.DateEnd = da.DateSort
			res.Warnings = append(res.Warnings, "non-standard date_start/date_end")
		}
	}
	if strings.TrimSpace(da.Precision) == "" {
		da.Precision = "exact"
	} else if !validPrecisions[da.Precision] {
		res.ReadOnly = true
		res.Warnings = append(res.Warnings, fmt.Sprintf("unknown date precision %q", da.Precision))
	}
	if strings.TrimSpace(da.Timezone) == "" {
		da.Timezone = "UTC"
	}

	if strings.TrimSpace(m.Times.RecordedUTC) != "" {
		if normRec, err := ValidateTimestampUTC(m.Times.RecordedUTC); err == nil {
			m.Times.RecordedUTC = normRec
		} else {
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("non-standard recorded_utc %q", m.Times.RecordedUTC))
		}
	} else {
		if normRev, rErr := ValidateTimestampUTC(m.Revision.CreatedUTC); rErr == nil {
			m.Times.RecordedUTC = normRev
		} else {
			m.Times.RecordedUTC = da.DateSort + "T00:00:00Z"
		}
	}
	if strings.TrimSpace(m.Times.RecordedTimezone) == "" {
		m.Times.RecordedTimezone = "UTC"
	}

	for _, ln := range m.Links {
		if ValidateSuiteRef(ln.Ref) != nil {
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("non-standard link ref %q", ln.Ref))
			break
		}
	}

	for _, med := range m.Media {
		if med.OriginalRelpath != nil && strings.TrimSpace(*med.OriginalRelpath) != "" {
			if _, err := SafeJoinInside("/__entry__", *med.OriginalRelpath); err != nil {
				res.ReadOnly = true
				res.Warnings = append(res.Warnings, fmt.Sprintf("unsafe media relpath %q", *med.OriginalRelpath))
			}
		}
		if med.Role != "" && med.Role != "primary" && med.Role != "attachment" {
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("unknown media role %q", med.Role))
		}
		switch med.Origin {
		case "", "local", "immich", "nas", "gdrive":
		default:
			res.ReadOnly = true
			res.Warnings = append(res.Warnings, fmt.Sprintf("unknown media origin %q", med.Origin))
		}
	}

	if res.AccessFailClosed {
		res.EffectiveVisibility = "private"
	} else {
		res.EffectiveVisibility = m.Visibility
	}
	if res.ReadOnly {
		res.Case = ParseCaseReadOnly
	} else {
		res.Case = ParseCaseValid
	}
	res.Manifest = m
	return res
}

// ParseEntryStateForIndex classifies and extracts entry.state.json without aborting on
// unexpected JSON field shapes (SCHEMA.md §6).
func ParseEntryStateForIndex(raw []byte) (EntryState, ParseCase, error) {
	var st EntryState
	if !json.Valid(raw) {
		return st, ParseCaseUnparseable, fmt.Errorf("invalid entry.state.json")
	}
	var rawMap map[string]any
	if err := DecodeJSONUseNumber(raw, &rawMap); err != nil || rawMap == nil {
		return st, ParseCaseReadOnly, fmt.Errorf("non-object entry.state.json")
	}
	if err := DecodeJSONUseNumber(raw, &st); err != nil {
		if s, ok := rawMap["entry_id"].(string); ok {
			st.EntryID = s
		}
		if v, ok := jsonAnyToInt(rawMap["for_revision"]); ok {
			st.ForRevision = v
		}
		if d, ok := rawMap["deleted_utc"].(string); ok && d != "" {
			st.DeletedUTC = &d
		}
		if ots, ok := rawMap["ots"].(map[string]any); ok {
			if stStr, okS := ots["status"].(string); okS && stStr != "" {
				st.OTS.Status = stStr
			}
			if shaStr, okS := ots["stamped_sha256"].(string); okS {
				st.OTS.StampedSHA256 = shaStr
			}
		}
		return st, ParseCaseReadOnly, err
	}
	return st, ParseCaseValid, nil
}

// ParseCatalogJSON distinguishes invalid JSON syntax (Case 1 -> quarantine copy)
// from parseable-but-undecodable JSON (Case 2 -> leave in place, keep DB, 409 writes).
func ParseCatalogJSON(raw []byte, dst any) (ParseCase, error) {
	if !json.Valid(raw) {
		return ParseCaseUnparseable, fmt.Errorf("invalid JSON syntax")
	}
	var rawMap map[string]any
	if err := DecodeJSONUseNumber(raw, &rawMap); err != nil {
		return ParseCaseReadOnly, err
	}
	if rawMap == nil {
		return ParseCaseReadOnly, fmt.Errorf("catalog JSON is not an object")
	}
	if err := DecodeJSONUseNumber(raw, dst); err != nil {
		return ParseCaseReadOnly, err
	}
	return ParseCaseValid, nil
}

func jsonAnyToInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case float64:
		if float64(int(x)) != x {
			return 0, false
		}
		return int(x), true
	case int:
		return x, true
	case string:
		n, err := strconv.Atoi(x)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func extractLenientEntryManifest(m map[string]any) EntryManifest {
	var out EntryManifest
	if v, ok := m["id"].(string); ok {
		out.ID = v
	}
	if v, ok := m["archive_id"].(string); ok {
		out.ArchiveID = v
	}
	if v, ok := jsonAnyToInt(m["schema_version"]); ok {
		out.SchemaVersion = v
	}
	if v, ok := m["type"].(string); ok {
		out.Type = v
	}
	if v, ok := m["provenance"].(string); ok {
		out.Provenance = v
	}
	if v, ok := m["owner_username"].(string); ok {
		out.OwnerUsername = v
	}
	if v, ok := m["visibility"].(string); ok {
		out.Visibility = v
	}
	if v, ok := m["author_entity_id"].(string); ok && v != "" {
		out.AuthorEntityID = &v
	}
	if v, ok := m["shared_event_id"].(string); ok && v != "" {
		out.SharedEventID = &v
	}
	if v, ok := m["external_id"].(string); ok && v != "" {
		out.ExternalID = &v
	}
	if v, ok := m["title"].(string); ok {
		out.Title = &v
	}
	if v, ok := m["body"].(string); ok {
		out.Body = &v
	}
	if v, ok := m["body_format"].(string); ok {
		out.BodyFormat = &v
	}
	if v, ok := m["hidden_from_agents"]; ok {
		if b, err := json.Marshal(v); err == nil {
			out.HiddenFromAgents = b
		}
	}
	if v, ok := m["caption"].(string); ok {
		out.Caption = &v
	}
	if ext, ok := m["extensions"].(map[string]any); ok {
		out.Extensions = ext
	}
	if rev, ok := m["revision"].(map[string]any); ok {
		if ver, okV := jsonAnyToInt(rev["version"]); okV {
			out.Revision.Version = ver
		}
		if cu, okC := rev["created_utc"].(string); okC {
			out.Revision.CreatedUTC = cu
		}
		if cbu, okU := rev["created_by_username"].(string); okU {
			out.Revision.CreatedByUsername = cbu
		}
		if db, okD := rev["drafted_by"].(string); okD && db != "" {
			out.Revision.DraftedBy = &db
		}
	}
	if sf, ok := m["shared_from"].(map[string]any); ok {
		var s SharedFrom
		s.EntryID, _ = sf["entry_id"].(string)
		s.SHA256, _ = sf["sha256"].(string)
		if s.EntryID != "" || s.SHA256 != "" {
			out.SharedFrom = &s
		}
	}
	if rawEnc, hasEnc := m["encryption"]; hasEnc && rawEnc != nil {
		var e EncryptionInfo
		if enc, ok := rawEnc.(map[string]any); ok {
			e.Mode, _ = enc["mode"].(string)
			e.PayloadRelpath, _ = enc["payload_relpath"].(string)
			e.PayloadSHA256, _ = enc["payload_sha256"].(string)
		}
		if strings.TrimSpace(e.Mode) == "" {
			e.Mode = "invalid"
		}
		out.Encryption = &e
	}
	if t, ok := m["times"].(map[string]any); ok {
		out.Times.RecordedUTC, _ = t["recorded_utc"].(string)
		out.Times.RecordedTimezone, _ = t["recorded_timezone"].(string)
		if da, okDA := t["date_about"].(map[string]any); okDA {
			out.Times.DateAbout.DateSort, _ = da["date_sort"].(string)
			out.Times.DateAbout.DateStart, _ = da["date_start"].(string)
			out.Times.DateAbout.DateEnd, _ = da["date_end"].(string)
			out.Times.DateAbout.Precision, _ = da["precision"].(string)
			out.Times.DateAbout.Timezone, _ = da["timezone"].(string)
			if dl, okDL := da["display_label"].(string); okDL {
				out.Times.DateAbout.DisplayLabel = &dl
			}
		}
	}
	if loc, ok := m["location"].(map[string]any); ok {
		if lbl, okL := loc["label"].(string); okL {
			out.Location.Label = &lbl
		}
	}
	if rawArr, ok := m["entity_ids"].([]any); ok {
		for _, item := range rawArr {
			if s, okS := item.(string); okS && s != "" {
				out.EntityIDs = append(out.EntityIDs, s)
			}
		}
	}
	if rawLinks, ok := m["links"].([]any); ok {
		for _, item := range rawLinks {
			if lm, okL := item.(map[string]any); okL {
				ref, _ := lm["ref"].(string)
				rel, _ := lm["relation"].(string)
				if ref != "" {
					out.Links = append(out.Links, RecordLink{Ref: ref, Relation: rel})
				}
			}
		}
	}
	if rawCorr, ok := m["transcript_corrections"].(map[string]any); ok {
		out.TranscriptCorrections = map[string]string{}
		for k, v := range rawCorr {
			if s, okS := v.(string); okS {
				out.TranscriptCorrections[k] = s
			}
		}
	}
	if rawMedia, ok := m["media"].([]any); ok {
		b, err := json.Marshal(rawMedia)
		if err == nil {
			var meds []MediaManifest
			if json.Unmarshal(b, &meds) == nil {
				out.Media = meds
			}
		}
	}
	return out
}

// DiscoverEntryDirs scans <archiveDir> at the exact bucket/year/<date>_<id> depths
// defined in SCHEMA.md §6 so wrong-depth decoys are ignored and layout-name users
// (like private/revisions/ or private/exports/) are still discovered cleanly.
func DiscoverEntryDirs(archDir string, warnings *[]string, cleaned *int) []string {
	var dirs []string
	checkEntryLeaf := func(entryDir string) {
		if _, err := os.Stat(filepath.Join(entryDir, "entry.json")); err == nil {
			dirs = append(dirs, entryDir)
			return
		}
		if _, err := os.Stat(filepath.Join(entryDir, "revisions")); err == nil {
			if cleanIfEmptyRevisionsLeftover(entryDir) {
				if cleaned != nil {
					*cleaned++
				}
				return
			}
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("entry folder missing entry.json: %s", entryDir))
			}
		}
	}

	scanYearRoot := func(bucketRoot string) {
		years, err := os.ReadDir(bucketRoot)
		if err != nil {
			return
		}
		for _, y := range years {
			if !y.IsDir() || strings.HasPrefix(y.Name(), ".") {
				continue
			}
			yearPath := filepath.Join(bucketRoot, y.Name())
			entries, err := os.ReadDir(yearPath)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				checkEntryLeaf(filepath.Join(yearPath, e.Name()))
			}
		}
	}

	// family/<YYYY>/<date>_<id>/
	scanYearRoot(filepath.Join(archDir, "family"))

	// private/<username>/<YYYY>/<date>_<id>/ and legacy/<username>/<YYYY>/<date>_<id>/
	for _, top := range []string{"private", "legacy"} {
		topPath := filepath.Join(archDir, top)
		users, err := os.ReadDir(topPath)
		if err != nil {
			continue
		}
		for _, u := range users {
			if !u.IsDir() || strings.HasPrefix(u.Name(), ".") {
				continue
			}
			scanYearRoot(filepath.Join(topPath, u.Name()))
		}
	}

	sort.Strings(dirs)
	return dirs
}

// withSavepoint executes fn inside a named SQLite SAVEPOINT inside tx; if fn fails,
// only that savepoint is rolled back so a single malformed record cannot abort reindex/reconcile (R4-S2).
func withSavepoint(ctx context.Context, tx *sql.Tx, spName string, fn func() error) error {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT "+spName); err != nil {
		return fn()
	}
	if err := fn(); err != nil {
		_, _ = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+spName)
		_, _ = tx.ExecContext(ctx, "RELEASE SAVEPOINT "+spName)
		return err
	}
	if _, err := tx.ExecContext(ctx, "RELEASE SAVEPOINT "+spName); err != nil {
		return err
	}
	return nil
}
