package archive

// Round-4 storage invariants at the archive layer (INVARIANTS.md §1.1, §1.6,
// §1.7; SCHEMA.md §6 "Reading files the server doesn't fully understand").
//
// Every canonical file kind (entry.json, a revision, entry.state.json,
// archive-wide and private entities.json, archive.json, legacy.json) is pushed
// through startup reconcile, reindex over an existing DB (what restore does)
// and a fresh reindex, in each of the three §6 cases.
//
// All top-level identifiers start with invStore / TestInvStore.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	invStoreR4PrivID    = "0195a8b2-0000-7000-8000-0000000000a1"
	invStoreR4MentionID = "0195a8b2-0000-7000-8000-0000000000a2"
	invStoreR4E1        = "0195a8b3-4444-7000-8000-000000000001" // healthy, mentioned
	invStoreR4E2        = "0195a8b3-4444-7000-8000-000000000002"
	invStoreR4E3        = "0195a8b3-4444-7000-8000-000000000003"
	invStoreR4P1        = "0195a8b3-4444-7000-8000-000000000004" // sam's private entity
	invStoreR4EV1       = "0195a8b3-4444-7000-8000-000000000005"
	invStoreR4EV2       = "0195a8b3-4444-7000-8000-000000000006" // always healthy
	invStoreR4Link      = "0195a8b3-4444-7000-8000-000000000007"
)

// invStoreR4Fx is a small but complete archive: two-revision family entry, a
// private entry, an entry mentioning an archive-wide entity, archive-wide and
// private entities, two shared events, an entity link and a legacy config.
type invStoreR4Fx struct {
	data, arch string
	goodDir    string // invStoreGoodID (family, 2 revisions)
	mentionP   string // entry.json of invStoreR4MentionID
	privP      string // entry.json of invStoreR4PrivID
}

func (fx invStoreR4Fx) revisionPath(t *testing.T) string {
	t.Helper()
	revs, _ := filepath.Glob(filepath.Join(fx.goodDir, "revisions", "v1_*.json"))
	if len(revs) != 1 {
		t.Fatalf("fixture: want one v1 revision, got %v", revs)
	}
	return revs[0]
}

func invStoreR4Fixture(t *testing.T) invStoreR4Fx {
	t.Helper()
	data, arch := invStoreFixture(t)
	fx := invStoreR4Fx{data: data, arch: arch}
	fx.goodDir = invStoreTwoRevisionEntry(t, arch)
	fx.privP = invStoreWriteManifest(t, arch, "private/sam", invStoreManifestMap(invStoreR4PrivID, "private", "sam", "private one"))
	mention := invStoreManifestMap(invStoreR4MentionID, "family", "sam", "mentions E1")
	mention["entity_ids"] = []any{invStoreR4E1}
	mention["shared_event_id"] = invStoreR4EV2
	fx.mentionP = invStoreWriteManifest(t, arch, "family", mention)

	sam := "sam"
	for _, e := range []EntityManifest{
		{ID: invStoreR4E1, Kind: "person", Visibility: "archive", Name: "E1", CreatedUTC: "2026-01-01T00:00:00Z", CreatedByUsername: &sam},
		{ID: invStoreR4E2, Kind: "person", Visibility: "archive", Name: "E2", CreatedUTC: "2026-01-01T00:00:00Z", CreatedByUsername: &sam},
		{ID: invStoreR4E3, Kind: "person", Visibility: "archive", Name: "E3", CreatedUTC: "2026-01-01T00:00:00Z", CreatedByUsername: &sam},
		{ID: invStoreR4P1, Kind: "person", Visibility: "private", OwnerUsername: &sam, Name: "P1", CreatedUTC: "2026-01-01T00:00:00Z", CreatedByUsername: &sam},
	} {
		if err := AddEntityOnDisk(nil, arch, e); err != nil {
			t.Fatalf("fixture entity: %v", err)
		}
	}
	for _, ev := range []SharedEventManifest{
		{ID: invStoreR4EV1, Visibility: "archive", Title: "EV1", DateSort: "2020-01-01", DateStart: "2020-01-01", DateEnd: "2020-01-01", DatePrecision: "exact", CreatedByUsername: &sam},
		{ID: invStoreR4EV2, Visibility: "archive", Title: "EV2", DateSort: "2020-01-01", DateStart: "2020-01-01", DateEnd: "2020-01-01", DatePrecision: "exact", CreatedByUsername: &sam},
	} {
		if err := AddSharedEventOnDisk(nil, arch, ev); err != nil {
			t.Fatalf("fixture event: %v", err)
		}
	}
	if err := AddEntityLinkOnDisk(nil, arch, "", EntityLinkManifest{ID: invStoreR4Link, FromEntityID: invStoreR4E1, ToEntityID: invStoreR4E2, Relation: "spouse_of"}); err != nil {
		t.Fatalf("fixture link: %v", err)
	}
	leg := map[string]any{
		"configs": []any{map[string]any{"username": "sam", "veto_window_days": 30, "required_approvals": 1, "release_to_visibility": "family",
			"steward_usernames": []any{"alex"}, "updated_utc": "2026-01-01T00:00:00Z"}},
		"requests": []any{},
	}
	b, _ := json.MarshalIndent(leg, "", "  ")
	if err := os.WriteFile(filepath.Join(arch, "legacy.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return fx
}

// invStoreR4BuiltDB returns a DB rebuilt from the (still healthy) fixture and
// checks the fixture itself indexes completely.
func invStoreR4BuiltDB(t *testing.T, fx invStoreR4Fx) *sql.DB {
	t.Helper()
	d := invStoreOpenDB(t)
	rep, err := Reindex(context.Background(), fx.data, d)
	if err != nil {
		t.Fatalf("fixture: reindex of a healthy archive failed: %v", err)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM entries`:                             3,
		`SELECT count(*) FROM entities`:                            4,
		`SELECT count(*) FROM shared_events`:                       2,
		`SELECT count(*) FROM entity_links`:                        1,
		`SELECT count(*) FROM archive_members`:                     2,
		`SELECT count(*) FROM legacy_config`:                       1,
		`SELECT count(*) FROM entry_entities`:                      1,
		`SELECT count(*) FROM entry_revisions`:                     4,
		`SELECT count(*) FROM legacy_stewards`:                     1,
		`SELECT count(*) FROM archives`:                            1,
		`SELECT count(*) FROM entities WHERE visibility='private'`: 1,
	} {
		if n := invStoreR4Count(t, d, q); n != want {
			t.Fatalf("[RULE-23] fixture coverage: %s = %d, want %d (warnings=%v)", q, n, want, rep.Warnings)
		}
	}
	return d
}

func invStoreR4Count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", q, err)
	}
	return n
}

// invStoreR4QuarantineCopies returns every file under data/quarantine whose
// bytes equal want, and reports permission problems of the folder and files.
func invStoreR4QuarantineCopies(t *testing.T, data string, want []byte, id, stage string) int {
	t.Helper()
	q := filepath.Join(data, "quarantine")
	n := 0
	_ = filepath.WalkDir(q, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, e := de.Info()
		if e != nil {
			return nil
		}
		if de.IsDir() {
			if fi.Mode().Perm() != 0o700 {
				t.Errorf("[%s] %s: quarantine folder %s has mode %v, want 0700", id, stage, p, fi.Mode().Perm())
			}
			return nil
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("[%s] %s: quarantined file %s has mode %v, want 0600", id, stage, p, fi.Mode().Perm())
		}
		if b, _ := os.ReadFile(p); bytes.Equal(b, want) {
			n++
		}
		return nil
	})
	return n
}

func invStoreR4QuarantineFiles(data string) []string {
	var out []string
	_ = filepath.WalkDir(filepath.Join(data, "quarantine"), func(p string, de fs.DirEntry, err error) error {
		if err == nil && !de.IsDir() {
			out = append(out, filepath.Base(p))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

type invStoreR4Kind struct {
	name string
	path func(t *testing.T, fx invStoreR4Fx) string
	// undecodable rewrites the file into valid JSON that does not decode into
	// the server's struct (a field of an unexpected type).
	undecodable func(t *testing.T, p string)
	warnKey     func(fx invStoreR4Fx) string // a warning must mention this
	// keptRows are counts that must not change in an existing DB while the
	// file can't be read (catalog files: "existing database rows are kept").
	keptRows []string
	// selfEntry is the entry this file belongs to: for (b) it must stay
	// indexed (read-only); for (a) it must not stop the others.
	selfEntry string
	isEntry   bool // the file is the entry's own entry.json
}

func invStoreR4Kinds() []invStoreR4Kind {
	set := func(f func(m map[string]any)) func(t *testing.T, p string) {
		return func(t *testing.T, p string) { invStoreEditJSONFile(t, p, f) }
	}
	return []invStoreR4Kind{
		{name: "entry.json", isEntry: true, selfEntry: invStoreR4MentionID,
			path:        func(t *testing.T, fx invStoreR4Fx) string { return fx.mentionP },
			undecodable: set(func(m map[string]any) { m["tags"] = "not-a-list" }),
			warnKey:     func(fx invStoreR4Fx) string { return invStoreR4MentionID }},
		{name: "revision", selfEntry: invStoreGoodID,
			path:        func(t *testing.T, fx invStoreR4Fx) string { return fx.revisionPath(t) },
			undecodable: set(func(m map[string]any) { m["tags"] = "not-a-list" }),
			warnKey:     func(fx invStoreR4Fx) string { return "v1_" }},
		{name: "entry.state.json", selfEntry: invStoreGoodID,
			path:        func(t *testing.T, fx invStoreR4Fx) string { return filepath.Join(fx.goodDir, "entry.state.json") },
			undecodable: set(func(m map[string]any) { m["world_pins"] = "not-a-list" }),
			warnKey:     func(fx invStoreR4Fx) string { return invStoreGoodID }},
		{name: "entities.json-archive",
			path: func(t *testing.T, fx invStoreR4Fx) string { return filepath.Join(fx.arch, "entities.json") },
			undecodable: set(func(m map[string]any) {
				for _, e := range m["entities"].([]any) {
					if e.(map[string]any)["id"] == invStoreR4E2 {
						e.(map[string]any)["birth"] = "c. 1900"
					}
				}
			}),
			warnKey: func(fx invStoreR4Fx) string { return "entities.json" },
			keptRows: []string{`SELECT count(*) FROM entities WHERE visibility='archive'`, `SELECT count(*) FROM shared_events`,
				`SELECT count(*) FROM entity_links`, `SELECT count(*) FROM entry_entities`}},
		{name: "entities.json-private",
			path: func(t *testing.T, fx invStoreR4Fx) string {
				return filepath.Join(fx.arch, "private", "sam", "entities.json")
			},
			undecodable: set(func(m map[string]any) {
				m["entities"].([]any)[0].(map[string]any)["birth"] = "c. 1900"
			}),
			warnKey:  func(fx invStoreR4Fx) string { return "entities.json" },
			keptRows: []string{`SELECT count(*) FROM entities WHERE visibility='private'`}},
		{name: "archive.json",
			path: func(t *testing.T, fx invStoreR4Fx) string { return filepath.Join(fx.arch, "archive.json") },
			undecodable: set(func(m map[string]any) {
				m["members"] = map[string]any{"sam": "owner", "alex": "contributor"}
			}),
			warnKey:  func(fx invStoreR4Fx) string { return "archive.json" },
			keptRows: []string{`SELECT count(*) FROM archive_members`, `SELECT count(*) FROM archives`}},
		{name: "legacy.json",
			path: func(t *testing.T, fx invStoreR4Fx) string { return filepath.Join(fx.arch, "legacy.json") },
			undecodable: set(func(m map[string]any) {
				m["configs"] = map[string]any{"sam": m["configs"].([]any)[0]}
			}),
			warnKey:  func(fx invStoreR4Fx) string { return "legacy.json" },
			keptRows: []string{`SELECT count(*) FROM legacy_config`, `SELECT count(*) FROM legacy_stewards`}},
	}
}

// invStoreR4Stages runs the three readers over the fixture: startup reconcile
// on the live DB, reindex over the live DB (what `timestamp restore` does
// after copying the backup back), and a reindex into a brand-new DB.
func invStoreR4Stages(t *testing.T, fx invStoreR4Fx, live *sql.DB, check func(stage string, d *sql.DB, existing bool, warnings []string)) {
	t.Helper()
	rrep, err := ReconcileStartup(context.Background(), fx.data, live, NewEntryLocker())
	if err != nil {
		t.Errorf("[R4-S1] startup reconcile failed outright: %v", err)
	} else {
		check("startup-reconcile", live, true, rrep.Warnings)
	}
	rep, err := Reindex(context.Background(), fx.data, live)
	if err != nil {
		t.Errorf("[R4-S2] reindex over the existing DB (restore) failed: %v", err)
	} else {
		check("restore-reindex", live, true, rep.Warnings)
	}
	fresh := invStoreOpenDB(t)
	rep, err = Reindex(context.Background(), fx.data, fresh)
	if err != nil {
		t.Errorf("[R4-S2] reindex into a fresh DB failed: %v", err)
	} else {
		check("fresh-reindex", fresh, false, rep.Warnings)
	}
}

// TestInvStoreUnparseableCanonicalFilesQuarantineCopies: SCHEMA §6 case 1 for
// every canonical file kind. A file that can't be parsed is COPIED to
// data/quarantine (0700 / 0600), the original stays byte-identical where it
// was, the warning is reported, and nothing else is lost (rule 1, R4-S1).
func TestInvStoreUnparseableCanonicalFilesQuarantineCopies(t *testing.T) {
	for _, k := range invStoreR4Kinds() {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			fx := invStoreR4Fixture(t)
			live := invStoreR4BuiltDB(t, fx)
			p := k.path(t, fx)
			before := map[string]int{}
			for _, q := range k.keptRows {
				before[q] = invStoreR4Count(t, live, q)
			}
			orig, _ := os.ReadFile(p)
			torn := orig[:len(orig)/2]
			if err := os.WriteFile(p, torn, 0o644); err != nil {
				t.Fatal(err)
			}
			invStoreR4Stages(t, fx, live, func(stage string, d *sql.DB, existing bool, warnings []string) {
				got, err := os.ReadFile(p)
				if err != nil {
					t.Errorf("[R4-S1] %s: unparseable %s left its place (%v); quarantine must copy, not move", stage, k.name, err)
				} else if !bytes.Equal(got, torn) {
					t.Errorf("[R4-S1] %s: unparseable %s was rewritten in place", stage, k.name)
				}
				if n := invStoreR4QuarantineCopies(t, fx.data, torn, "R4-S1", stage); n == 0 {
					t.Errorf("[R4-S1] %s: no byte-identical copy of the unparseable %s in data/quarantine (has %v)", stage, k.name, invStoreR4QuarantineFiles(fx.data))
				}
				if !invStoreWarned(warnings, k.warnKey(fx)) {
					t.Errorf("[R4-S1] %s: unparseable %s was not reported as a warning mentioning %q; warnings=%v", stage, k.name, k.warnKey(fx), warnings)
				}
				for _, id := range []string{invStoreGoodID, invStoreR4PrivID, invStoreR4MentionID} {
					if k.isEntry && id == k.selfEntry {
						continue
					}
					if k.name == "archive.json" && !existing {
						continue // a fresh rebuild can't know the archive's identity from a torn archive.json
					}
					if !invStoreHasEntry(t, d, id) {
						t.Errorf("[R4-S1] %s: entry %s not indexed next to an unparseable %s", stage, id, k.name)
					}
				}
				if existing {
					for _, q := range k.keptRows {
						if n := invStoreR4Count(t, d, q); n != before[q] {
							t.Errorf("[R4-S1] %s: unparseable %s changed DB rows (%s: %d -> %d); its sync must be skipped and rows kept", stage, k.name, q, before[q], n)
						}
					}
				}
			})
		})
	}
}

// TestInvStoreUndecodableCanonicalFilesLeftInPlace: SCHEMA §6 case 2 for every
// canonical file kind. Valid JSON that doesn't decode (a field of an
// unexpected type, e.g. birth:"c. 1900", members as an object) is never moved,
// never quarantined and never rewritten; an entry is still indexed
// (read-only); a catalog file's existing rows are kept (rule 1, R4-S1).
func TestInvStoreUndecodableCanonicalFilesLeftInPlace(t *testing.T) {
	for _, k := range invStoreR4Kinds() {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			fx := invStoreR4Fixture(t)
			live := invStoreR4BuiltDB(t, fx)
			p := k.path(t, fx)
			before := map[string]int{}
			for _, q := range k.keptRows {
				before[q] = invStoreR4Count(t, live, q)
			}
			k.undecodable(t, p)
			want, _ := os.ReadFile(p)
			if !json.Valid(want) {
				t.Fatalf("fixture: %s is not valid JSON", p)
			}
			invStoreR4Stages(t, fx, live, func(stage string, d *sql.DB, existing bool, warnings []string) {
				got, err := os.ReadFile(p)
				if err != nil {
					t.Errorf("[R4-S1] %s: parseable %s left archives/ (%v); quarantine=%v", stage, k.name, err, invStoreR4QuarantineFiles(fx.data))
				} else if !bytes.Equal(got, want) {
					t.Errorf("[R4-S1] %s: parseable %s was rewritten in place", stage, k.name)
				}
				if q := invStoreR4QuarantineFiles(fx.data); len(q) > 0 {
					t.Errorf("[R4-S1] %s: quarantine is only for files that can't be parsed; it holds %v after a parseable %s", stage, q, k.name)
				}
				for _, id := range []string{invStoreGoodID, invStoreR4PrivID, invStoreR4MentionID} {
					if k.name == "archive.json" && !existing {
						continue
					}
					if !invStoreHasEntry(t, d, id) {
						what := "next to"
						if id == k.selfEntry {
							what = "itself (must be indexed read-only) with"
						}
						t.Errorf("[R4-S1] %s: entry %s not indexed %s a parseable-but-undecodable %s; warnings=%v", stage, id, what, k.name, warnings)
					}
				}
				if existing {
					for _, q := range k.keptRows {
						if n := invStoreR4Count(t, d, q); n != before[q] {
							t.Errorf("[R4-S1] %s: undecodable %s changed DB rows (%s: %d -> %d); rows must be kept and its sync skipped", stage, k.name, q, before[q], n)
						}
					}
				}
			})
		})
	}
}

// invStoreR4Future is one value from a future version, per record kind.
type invStoreR4Future struct {
	name   string
	file   func(fx invStoreR4Fx) string // file that is modified
	apply  func(t *testing.T, fx invStoreR4Fx)
	oddID  string // for entries: the odd entry must itself be indexed
	entity string // entity that carries the odd value (may be skipped)
	event  string
}

func invStoreR4Futures() []invStoreR4Future {
	entryCase := func(name, id, bucket, vis, owner string, f func(m map[string]any)) invStoreR4Future {
		var written string
		return invStoreR4Future{name: name, oddID: id,
			file: func(fx invStoreR4Fx) string { return written },
			apply: func(t *testing.T, fx invStoreR4Fx) {
				m := invStoreManifestMap(id, vis, owner, "future "+name)
				f(m)
				written = invStoreWriteManifest(t, fx.arch, bucket, m)
			}}
	}
	da := func(m map[string]any) map[string]any {
		return m["times"].(map[string]any)["date_about"].(map[string]any)
	}
	editEntities := func(fx invStoreR4Fx, t *testing.T, id string, f func(e map[string]any)) {
		invStoreEditJSONFile(t, filepath.Join(fx.arch, "entities.json"), func(m map[string]any) {
			for _, key := range []string{"entities", "shared_events"} {
				for _, e := range m[key].([]any) {
					if e.(map[string]any)["id"] == id {
						f(e.(map[string]any))
					}
				}
			}
		})
	}
	return []invStoreR4Future{
		entryCase("entry-encryption-mode", "0195a8b2-0000-7000-8000-0000000000f1", "private/sam", "private", "sam", func(m map[string]any) {
			m["encryption"] = map[string]any{"mode": "age-x25519-v2", "payload_relpath": "payload.json.age", "payload_sha256": strings.Repeat("c", 64)}
			m["body"] = nil
		}),
		entryCase("entry-ulid-id", "01HZY3J5Q6Z4G5X8Y9ABCDEFGH", "family", "family", "sam", func(m map[string]any) {}),
		entryCase("entry-date-1066", "0195a8b2-0000-7000-8000-0000000000f3", "family", "family", "sam", func(m map[string]any) {
			da(m)["date_sort"], da(m)["date_start"], da(m)["date_end"], da(m)["precision"] = "1066", "1066", "1066", "year"
		}),
		entryCase("entry-date-bce", "0195a8b2-0000-7000-8000-0000000000f4", "family", "family", "sam", func(m map[string]any) {
			da(m)["date_sort"], da(m)["date_start"], da(m)["date_end"] = "-0044-03-15", "-0044-03-15", "-0044-03-15"
		}),
		entryCase("entry-uppercase-owner", "0195a8b2-0000-7000-8000-0000000000f5", "family", "family", "Sam", func(m map[string]any) {
			m["revision"].(map[string]any)["created_by_username"] = "Sam"
		}),
		entryCase("entry-times-null", "0195a8b2-0000-7000-8000-0000000000f6", "family", "family", "sam", func(m map[string]any) { m["times"] = nil }),
		{name: "entity-kind-pet", entity: invStoreR4E2, file: func(fx invStoreR4Fx) string { return filepath.Join(fx.arch, "entities.json") },
			apply: func(t *testing.T, fx invStoreR4Fx) {
				editEntities(fx, t, invStoreR4E2, func(e map[string]any) { e["kind"] = "pet" })
			}},
		{name: "entity-precision-decade", entity: invStoreR4E3, file: func(fx invStoreR4Fx) string { return filepath.Join(fx.arch, "entities.json") },
			apply: func(t *testing.T, fx invStoreR4Fx) {
				editEntities(fx, t, invStoreR4E3, func(e map[string]any) {
					e["birth"] = map[string]any{"date_sort": "1900-01-01", "date_start": "1895-01-01", "date_end": "1905-12-31", "precision": "decade", "display_label": "1900s"}
				})
			}},
		{name: "shared-event-precision", event: invStoreR4EV1, file: func(fx invStoreR4Fx) string { return filepath.Join(fx.arch, "entities.json") },
			apply: func(t *testing.T, fx invStoreR4Fx) {
				editEntities(fx, t, invStoreR4EV1, func(e map[string]any) { e["date_precision"] = "decade" })
			}},
		{name: "legacy-release-visibility", file: func(fx invStoreR4Fx) string { return filepath.Join(fx.arch, "legacy.json") },
			apply: func(t *testing.T, fx invStoreR4Fx) {
				invStoreEditJSONFile(t, filepath.Join(fx.arch, "legacy.json"), func(m map[string]any) {
					m["configs"].([]any)[0].(map[string]any)["release_to_visibility"] = "household"
				})
			}},
		{name: "archive-member-role", file: func(fx invStoreR4Fx) string { return filepath.Join(fx.arch, "archive.json") },
			apply: func(t *testing.T, fx invStoreR4Fx) {
				invStoreEditJSONFile(t, filepath.Join(fx.arch, "archive.json"), func(m map[string]any) {
					m["members"] = append(m["members"].([]any), map[string]any{"username": "carol", "role": "steward"})
				})
			}},
	}
}

// TestInvStoreFutureValuesNeverAbortReindex: one value from a future version
// per record kind (an unknown encryption mode, entity kind "pet", precision
// "decade" on an entity and on a shared event, a ULID id, dates "1066" and
// "-0044-03-15", an uppercase owner, times:null, an unknown legacy release
// visibility, an unknown member role). Reindex and startup reconcile always
// finish, index everything else, and never move or quarantine the file; an
// entry with a usable identity is itself indexed read-only (R4-S2, R4-S10,
// rule 1 "No single record can stop recovery").
func TestInvStoreFutureValuesNeverAbortReindex(t *testing.T) {
	futures := invStoreR4Futures()
	run := func(t *testing.T, cases []invStoreR4Future) {
		fx := invStoreR4Fixture(t)
		live := invStoreR4BuiltDB(t, fx)
		files := map[string][]byte{}
		for _, c := range cases {
			c.apply(t, fx)
		}
		for _, c := range cases {
			files[c.file(fx)], _ = os.ReadFile(c.file(fx))
		}
		check := func(stage string, d *sql.DB, warnings []string) {
			t.Helper()
			for p, want := range files {
				if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, want) {
					t.Errorf("[R4-S10] %s: parseable file with a future value was moved or rewritten: %s (err=%v)", stage, p, err)
				}
			}
			if q := invStoreR4QuarantineFiles(fx.data); len(q) > 0 {
				t.Errorf("[R4-S10] %s: future values sent parseable files to quarantine: %v", stage, q)
			}
			odd := map[string]bool{}
			for _, c := range cases {
				odd[c.entity], odd[c.event] = true, true
				if c.oddID != "" && !invStoreHasEntry(t, d, c.oddID) {
					t.Errorf("[R4-S2] %s: entry with a future value (%s) is not indexed read-only; warnings=%v", stage, c.name, warnings)
				}
			}
			for _, id := range []string{invStoreGoodID, invStoreR4PrivID, invStoreR4MentionID} {
				if !invStoreHasEntry(t, d, id) {
					t.Errorf("[R4-S2] %s: healthy entry %s not indexed next to future values; warnings=%v", stage, id, warnings)
				}
			}
			for _, id := range []string{invStoreR4E1, invStoreR4E2, invStoreR4E3, invStoreR4P1} {
				if !odd[id] && invStoreR4Count(t, d, `SELECT count(*) FROM entities WHERE id=?`, id) != 1 {
					t.Errorf("[R4-S2] %s: healthy entity %s not indexed next to future values; warnings=%v", stage, id, warnings)
				}
			}
			for _, id := range []string{invStoreR4EV1, invStoreR4EV2} {
				if !odd[id] && invStoreR4Count(t, d, `SELECT count(*) FROM shared_events WHERE id=?`, id) != 1 {
					t.Errorf("[R4-S2] %s: healthy shared event %s not indexed next to future values; warnings=%v", stage, id, warnings)
				}
			}
			if n := invStoreR4Count(t, d, `SELECT count(*) FROM archive_members m JOIN users u ON u.id=m.user_id WHERE u.username IN ('sam','alex')`); n != 2 {
				t.Errorf("[R4-S2] %s: known members sam and alex not both indexed (%d) next to future values", stage, n)
			}
		}
		for pass := 1; pass <= 2; pass++ {
			rrep, err := ReconcileStartup(context.Background(), fx.data, live, NewEntryLocker())
			if err != nil {
				t.Errorf("[R4-S2] startup reconcile pass %d failed on a future value: %v", pass, err)
			} else {
				check(fmt.Sprintf("startup-reconcile-%d", pass), live, rrep.Warnings)
			}
		}
		rep, err := Reindex(context.Background(), fx.data, live)
		if err != nil {
			t.Errorf("[R4-S2] reindex over the existing DB aborted on a future value: %v", err)
		} else {
			check("restore-reindex", live, rep.Warnings)
		}
		fresh := invStoreOpenDB(t)
		rep, err = Reindex(context.Background(), fx.data, fresh)
		if err != nil {
			t.Errorf("[R4-S2] reindex into a fresh DB aborted on a future value: %v", err)
		} else {
			check("fresh-reindex", fresh, rep.Warnings)
		}
	}
	for _, c := range futures {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run(t, []invStoreR4Future{c})
		})
	}
	t.Run("all-at-once", func(t *testing.T) {
		t.Parallel()
		run(t, invStoreR4Futures())
	})
}

// TestInvStoreEntryFoldersOnlyAtExactDepth: entry folders are recognised only
// at <bucket>/<YYYY>/<date>_<id>/ (bucket = family/, private/<user>/,
// legacy/<user>/). Decoy entry.json files at any other depth, including
// under users named like layout folders (written straight to disk by an
// older build), are never indexed and never moved; every real entry is
// indexed, including the private entries of every other member (R4-S7, rule 7).
func TestInvStoreEntryFoldersOnlyAtExactDepth(t *testing.T) {
	fx := invStoreR4Fixture(t)
	for _, u := range []string{"revisions", "media", "family"} {
		if err := UpdateArchiveMemberOnDisk(nil, fx.arch, u, "contributor"); err != nil {
			t.Fatal(err)
		}
	}
	id := func(n int) string { return fmt.Sprintf("0195a8b2-0000-7000-8000-%012d", 900+n) }
	write := func(rel string, m map[string]any) string {
		dir := filepath.Join(fx.arch, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _ := json.MarshalIndent(m, "", "  ")
		p := filepath.Join(dir, "entry.json")
		if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	real := map[string]string{ // id -> relative folder at exact depth
		id(1): "private/revisions/2020/2020-01-01_" + id(1),
		id(2): "legacy/media/2020/2020-01-01_" + id(2),
		id(3): "private/family/2020/2020-01-01_" + id(3),
	}
	owners := map[string][2]string{id(1): {"revisions", "private"}, id(2): {"media", "after_death"}, id(3): {"family", "private"}}
	for eid, rel := range real {
		write(rel, invStoreManifestMap(eid, owners[eid][1], owners[eid][0], "real "+eid))
	}
	decoys := map[string]string{ // id -> relative folder at a wrong depth
		id(10): "family",                                                           // bucket root
		id(11): "family/2020",                                                      // year level
		id(12): "family/2020/x/2020-01-01_" + id(12),                               // one level too deep
		id(13): "private/revisions",                                                // root of a user named like a layout folder
		id(14): "private/revisions/2020",                                           // year level under that user
		id(15): "legacy/media/2020/2020-01-01_" + id(2) + "/media/" + id(15),       // inside a real entry's media folder
		id(16): "private/sam/2020/2020-01-01_" + invStoreR4PrivID + "/revisions/x", // inside a real entry
		id(17): "private",                                                          // private/ itself is not a bucket
	}
	decoyBytes := map[string][]byte{}
	for did, rel := range decoys {
		vis, owner := "family", "sam"
		if strings.HasPrefix(rel, "private/revisions") {
			vis, owner = "private", "revisions"
		} else if strings.HasPrefix(rel, "private") {
			vis = "private"
		} else if strings.HasPrefix(rel, "legacy/media") {
			vis, owner = "after_death", "media"
		}
		p := write(rel, invStoreManifestMap(did, vis, owner, "DECOY "+did))
		decoyBytes[p], _ = os.ReadFile(p)
	}
	check := func(stage string, d *sql.DB) {
		t.Helper()
		for _, rid := range []string{invStoreGoodID, invStoreR4PrivID, invStoreR4MentionID, id(1), id(2), id(3)} {
			if !invStoreHasEntry(t, d, rid) {
				t.Errorf("[R4-S7] %s: real entry %s at exact depth is not indexed (a decoy or a layout-named user hid it)", stage, rid)
			}
		}
		for did, rel := range decoys {
			if invStoreHasEntry(t, d, did) {
				t.Errorf("[R4-S7] %s: decoy entry.json at wrong depth %s/ was indexed", stage, rel)
			}
		}
		for p, want := range decoyBytes {
			if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, want) {
				t.Errorf("[RULE-1] %s: parseable decoy %s was moved or rewritten (err=%v)", stage, p, err)
			}
		}
	}
	d := invStoreOpenDB(t)
	rep, err := Reindex(context.Background(), fx.data, d)
	if err != nil {
		t.Fatalf("[R4-S7] reindex: %v", err)
	}
	check("fresh-reindex", d)
	if t.Failed() {
		t.Logf("reindex warnings: %v", rep.Warnings)
	}
	for pass := 1; pass <= 2; pass++ {
		if _, err := ReconcileStartup(context.Background(), fx.data, d, NewEntryLocker()); err != nil {
			t.Fatalf("[R4-S7] reconcile: %v", err)
		}
		check(fmt.Sprintf("startup-reconcile-%d", pass), d)
	}
	d2 := invStoreOpenDB(t)
	invStoreSeedArchiveRow(t, d2)
	if _, err := ReconcileStartup(context.Background(), fx.data, d2, NewEntryLocker()); err != nil {
		t.Fatalf("[R4-S7] reconcile from an empty DB: %v", err)
	}
	check("reconcile-from-empty-db", d2)
}

// TestInvStoreDuplicateTieNarrowestWins: two folders hold one entry ID at the
// same revision.version. Reindex and reconcile both keep the NARROWEST
// visibility (then the latest revision.created_utc), whatever the DB points
// at, and neither copy leaves archives/ (R4-S8, rule 6).
func TestInvStoreDuplicateTieNarrowestWins(t *testing.T) {
	type tie struct {
		wantVis string
		write   func(t *testing.T, fx invStoreR4Fx) (winner, loser string)
	}
	cases := map[string]tie{
		"private-vs-family": {"private", func(t *testing.T, fx invStoreR4Fx) (string, string) {
			w := invStoreWriteManifest(t, fx.arch, "private/sam", invStoreManifestMap(invStoreOddID, "private", "sam", "PRIVATE diary"))
			l := invStoreWriteManifest(t, fx.arch, "family", invStoreManifestMap(invStoreOddID, "family", "sam", "same id, wider"))
			return w, l
		}},
		"after-death-vs-public": {"after_death", func(t *testing.T, fx invStoreR4Fx) (string, string) {
			w := invStoreWriteManifest(t, fx.arch, "legacy/sam", invStoreManifestMap(invStoreOddID, "after_death", "sam", "for later"))
			l := invStoreWriteManifest(t, fx.arch, "family", invStoreManifestMap(invStoreOddID, "public", "sam", "same id, public"))
			return w, l
		}},
		"same-visibility-latest-created": {"family", func(t *testing.T, fx invStoreR4Fx) (string, string) {
			newer := invStoreManifestMap(invStoreOddID, "family", "sam", "newer")
			newer["revision"].(map[string]any)["created_utc"] = "2026-06-01T00:00:00Z"
			newer["times"].(map[string]any)["date_about"] = map[string]any{"date_sort": "2021-01-01", "date_start": "2021-01-01", "date_end": "2021-01-01", "precision": "exact", "timezone": "UTC", "display_label": nil}
			w := invStoreWriteManifest(t, fx.arch, "family", newer)
			l := invStoreWriteManifest(t, fx.arch, "family", invStoreManifestMap(invStoreOddID, "family", "sam", "older"))
			return w, l
		}},
	}
	names := make([]string, 0, len(cases))
	for k := range cases {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		c := cases[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := invStoreR4Fixture(t)
			wp, lp := c.write(t, fx)
			wb, _ := os.ReadFile(wp)
			lb, _ := os.ReadFile(lp)
			wantRel, _ := RelSlash(fx.arch, wp)
			loserRel, _ := RelSlash(fx.arch, lp)
			verify := func(stage string, d *sql.DB, warnings []string) {
				t.Helper()
				var vis, rel string
				if err := d.QueryRow(`SELECT visibility, manifest_relpath FROM entries WHERE id=?`, invStoreOddID).Scan(&vis, &rel); err != nil {
					t.Errorf("[R4-S8] %s: tied entry not indexed: %v; warnings=%v", stage, err, warnings)
					return
				}
				if rel != wantRel || vis != c.wantVis {
					t.Errorf("[R4-S8] %s: equal-version duplicates resolved to %s (%s), want the narrowest/latest %s (%s)", stage, rel, vis, wantRel, c.wantVis)
				}
				if got, err := os.ReadFile(wp); err != nil || !bytes.Equal(got, wb) {
					t.Errorf("[R4-S8] %s: winning copy moved/rewritten (err=%v)", stage, err)
				}
				if got, err := os.ReadFile(lp); err != nil || !bytes.Equal(got, lb) {
					t.Errorf("[RULE-1] %s: losing duplicate %s left archives/ or was rewritten (err=%v); quarantine=%v", stage, loserRel, err, invStoreR4QuarantineFiles(fx.data))
				}
			}
			d := invStoreOpenDB(t)
			rep, err := Reindex(context.Background(), fx.data, d)
			if err != nil {
				t.Fatalf("[R4-S8] reindex: %v", err)
			}
			verify("fresh-reindex", d, rep.Warnings)
			if !invStoreWarned(rep.Warnings, invStoreOddID) {
				t.Errorf("[R4-S8] reindex resolved a duplicate ID without a warning")
			}
			for _, start := range []string{"empty-db", "db-points-at-wider"} {
				d2 := invStoreOpenDB(t)
				if start == "empty-db" {
					invStoreSeedArchiveRow(t, d2)
				} else {
					if _, err := Reindex(context.Background(), fx.data, d2); err != nil {
						t.Fatal(err)
					}
					var lm struct {
						V string `json:"visibility"`
					}
					_ = json.Unmarshal(lb, &lm)
					if _, err := d2.Exec(`UPDATE entries SET manifest_relpath=?, visibility=? WHERE id=?`, loserRel, lm.V, invStoreOddID); err != nil {
						t.Logf("could not point the DB at the losing copy (%v); testing from the rebuilt DB", err)
					}
				}
				for pass := 1; pass <= 2; pass++ {
					rrep, err := ReconcileStartup(context.Background(), fx.data, d2, NewEntryLocker())
					if err != nil {
						t.Fatalf("[R4-S8] reconcile: %v", err)
					}
					verify(fmt.Sprintf("reconcile-%s-pass%d", start, pass), d2, rrep.Warnings)
					if pass == 2 && rrep.EntriesSynced != 0 {
						t.Errorf("[R4-S8] reconcile (%s) re-synced %d entries on the second restart; duplicates flip", start, rrep.EntriesSynced)
					}
				}
			}
		})
	}
}
