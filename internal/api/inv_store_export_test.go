package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// invStoreExportDir returns the absolute export folder from an export response.
func (r *invStoreRig) exportDir(res map[string]any) string {
	rel, _ := res["export_dir"].(string)
	return filepath.Join(r.absData, filepath.FromSlash(rel))
}

// invStoreExportText concatenates every file in an export (for content checks).
func invStoreExportText(t *testing.T, dir string) string {
	t.Helper()
	var sb strings.Builder
	for _, f := range invStoreListFiles(dir) {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		sb.WriteString(f)
		sb.WriteByte('\n')
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// TestInvStoreExportSurvivesOddEntries: one hand-edited, pre-upgrade or torn
// entry must not abort the whole export; the export finishes and its manifest
// accounts for the odd entry: a parseable one is exported verbatim, a torn
// one is listed as skipped (R3-N14, R4-S1).
func TestInvStoreExportSurvivesOddEntries(t *testing.T) {
	odd := map[string]func(m map[string]any){
		"null-timezone": func(m map[string]any) {
			m["times"].(map[string]any)["date_about"].(map[string]any)["timezone"] = nil
		},
		"schema-version-2": func(m map[string]any) { m["schema_version"] = 2 },
		"1ce2e91-media-shape": func(m map[string]any) {
			m["media"] = []any{map[string]any{"id": "0195a8b3-1111-7000-8000-0000000000e9", "role": "primary", "origin": "immich", "external_ref": nil, "original_relpath": nil, "mime": "image/jpeg", "bytes": 1, "sha256": strings.Repeat("a", 64)}}
		},
		"future-type":      func(m map[string]any) { m["type"] = "letter" },
		"bad-recorded-utc": func(m map[string]any) { m["times"].(map[string]any)["recorded_utc"] = "yesterday" },
		"unknown-precision": func(m map[string]any) {
			m["times"].(map[string]any)["date_about"].(map[string]any)["precision"] = "circa"
		},
	}
	for name, f := range odd {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := invStoreNewRig(t)
			good := r.mustCreate(map[string]any{"visibility": "family", "title": "good one"})
			bad := r.mustCreate(map[string]any{"visibility": "family", "title": "odd one"})
			invStoreEditJSON(t, filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(bad))), f)
			code, res := r.do("POST", "/export/folder", map[string]any{})
			if code != 200 {
				t.Fatalf("[R3-N14] one %s entry aborted the whole export: %d %v", name, code, res)
			}
			dir := r.exportDir(res)
			text := invStoreExportText(t, dir)
			if !strings.Contains(text, good) {
				t.Errorf("[R3-N14] healthy entry %s missing from the export", good)
			}
			man, _ := os.ReadFile(filepath.Join(dir, "export.manifest.json"))
			if !strings.Contains(string(man), bad) {
				t.Errorf("[R3-N14] export.manifest.json does not account for the %s entry %s (neither exported nor listed as skipped)", name, bad)
			}
			// A parseable entry is indexed (read-only if needed) and exported
			// byte-for-byte, never rewritten (SCHEMA §6 case 2, R4-S1).
			rel := filepath.FromSlash(r.relOf(bad))
			want, _ := os.ReadFile(filepath.Join(r.archDir(), rel))
			if got, err := os.ReadFile(filepath.Join(dir, rel)); err != nil {
				t.Errorf("[R4-S1] parseable %s entry %s is not in the export: %v", name, bad, err)
			} else if string(got) != string(want) {
				t.Errorf("[R4-S1] parseable %s entry %s was rewritten in the export instead of copied verbatim", name, bad)
			}
		})
	}
	t.Run("torn-json", func(t *testing.T) {
		t.Parallel()
		r := invStoreNewRig(t)
		good := r.mustCreate(map[string]any{"visibility": "family", "title": "good one"})
		bad := r.mustCreate(map[string]any{"visibility": "family", "title": "torn one"})
		_ = os.WriteFile(filepath.Join(r.archDir(), filepath.FromSlash(r.relOf(bad))), []byte(`{"schema_version": 1, "id": "`+bad+`", "tit`), 0o644)
		code, res := r.do("POST", "/export/folder", map[string]any{})
		if code != 200 {
			t.Fatalf("[R3-N14] one torn entry.json aborted the whole export: %d %v", code, res)
		}
		dir := r.exportDir(res)
		if !strings.Contains(invStoreExportText(t, dir), good) {
			t.Errorf("[R3-N14] healthy entry missing from the export")
		}
		man, _ := os.ReadFile(filepath.Join(dir, "export.manifest.json"))
		if !strings.Contains(string(man), bad) {
			t.Errorf("[R3-N14] export.manifest.json does not list the skipped torn entry %s", bad)
		}
	})
}

// TestInvStoreExportManifestHashes: every exported file is listed in
// export.manifest.json with its exact SHA-256 and size, and nothing listed is
// missing (R1 should-fix "export manifest and hashes"; done-check 3).
func TestInvStoreExportManifestHashes(t *testing.T) {
	r := invStoreNewRig(t)
	r.mustCreate(map[string]any{"visibility": "family", "title": "a", "media": []any{invStoreMedia("0195a8b3-1111-7000-8000-0000000000e1", "immich:asset:e1")}})
	id := r.mustCreate(map[string]any{"visibility": "family", "title": "b"})
	code, res := r.do("PATCH", "/entries/"+id, map[string]any{"expected_revision": 1, "title": "b2"})
	r.mustOK("patch", code, res, 200)
	r.mustCreate(map[string]any{"visibility": "private", "title": "c"})
	for _, body := range []map[string]any{{}, {"include_own_private": true}, {"scope": "private"}} {
		code, res := r.do("POST", "/export/folder", body)
		if code != 200 {
			t.Errorf("[R1-SF-export] export %v -> %d %v", body, code, res)
			continue
		}
		dir := r.exportDir(res)
		raw, err := os.ReadFile(filepath.Join(dir, "export.manifest.json"))
		if err != nil {
			t.Errorf("[R1-SF-export] export %v has no export.manifest.json", body)
			continue
		}
		var man struct {
			SchemaVersion int `json:"schema_version"`
			EntryCount    int `json:"entry_count"`
			Files         []struct {
				Path   string `json:"path"`
				SHA256 string `json:"sha256"`
				Bytes  int64  `json:"bytes"`
			} `json:"files"`
		}
		if err := json.Unmarshal(raw, &man); err != nil || man.SchemaVersion < 1 {
			t.Errorf("[R1-SF-export] export.manifest.json unreadable or unversioned: %v", err)
			continue
		}
		listed := map[string]bool{}
		for _, f := range man.Files {
			listed[f.Path] = true
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
			if err != nil {
				t.Errorf("[R1-SF-export] manifest lists %s but the file is missing", f.Path)
				continue
			}
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != f.SHA256 || int64(len(b)) != f.Bytes {
				t.Errorf("[R1-SF-export] manifest hash/size wrong for %s", f.Path)
			}
		}
		entries := 0
		for _, f := range invStoreListFiles(dir) {
			if f == "export.manifest.json" {
				continue
			}
			if !listed[f] {
				t.Errorf("[R1-SF-export] exported file %s is not listed in export.manifest.json", f)
			}
			if strings.HasSuffix(f, "/entry.json") {
				entries++
			}
		}
		if entries != man.EntryCount {
			t.Errorf("[R1-SF-export] manifest entry_count=%d but the export holds %d entry.json files", man.EntryCount, entries)
		}
	}
}

// TestInvStoreExportPerPersonRules: an export contains exactly what its
// caller may see: family entries for the owner, never another person's
// private, after-death, soft-deleted or still-locked entries, and a member's
// private export holds only their own records (R1 export rules, R2-B12).
func TestInvStoreExportPerPersonRules(t *testing.T) {
	r := invStoreNewRig(t)
	code, alexTok := r.inviteMember("alex")
	r.mustOK("invite alex", code, nil, 201)
	mk := func(tok, vis, title string, extra map[string]any) string {
		b := map[string]any{"visibility": vis, "title": title}
		for k, v := range extra {
			b[k] = v
		}
		code, res := r.doAs(tok, "POST", "/entries", invStoreEntry(b))
		r.mustOK("create "+title, code, res, 201)
		return res["id"].(string)
	}
	samFam := mk(r.tok, "family", "SAM-FAMILY", nil)
	samPriv := mk(r.tok, "private", "SAM-PRIVATE", nil)
	samLegacy := mk(r.tok, "after_death", "SAM-AFTERDEATH", nil)
	samLocked := mk(r.tok, "family", "SAM-LOCKED", map[string]any{"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	samDeleted := mk(r.tok, "family", "SAM-DELETED", nil)
	code, res := r.do("DELETE", "/entries/"+samDeleted, nil)
	r.mustOK("soft delete", code, res, 204)
	alexFam := mk(alexTok, "family", "ALEX-FAMILY", nil)
	alexPriv := mk(alexTok, "private", "ALEX-PRIVATE", nil)
	alexLocked := mk(alexTok, "family", "ALEX-LOCKED", map[string]any{"unlock": map[string]any{"at_utc": "2099-01-01T00:00:00Z"}})
	code, res = r.do("POST", "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "SAM-SECRET-ENTITY"})
	r.mustOK("sam private entity", code, res, 201)
	_ = samLegacy

	type expect struct {
		who, label string
		tok        string
		body       map[string]any
		want, deny []string
	}
	all := []string{"SAM-FAMILY", "SAM-PRIVATE", "SAM-AFTERDEATH", "SAM-LOCKED", "SAM-DELETED", "ALEX-FAMILY", "ALEX-PRIVATE", "ALEX-LOCKED", "SAM-SECRET-ENTITY"}
	cases := []expect{
		{"sam", "family export", r.tok, map[string]any{}, []string{"SAM-FAMILY", "SAM-LOCKED", "ALEX-FAMILY"}, nil},
		{"sam", "full export", r.tok, map[string]any{"include_own_private": true}, []string{"SAM-FAMILY", "SAM-PRIVATE", "SAM-LOCKED", "ALEX-FAMILY", "SAM-SECRET-ENTITY"}, nil},
		{"alex", "own private export", alexTok, map[string]any{"include_own_private": true}, []string{"ALEX-PRIVATE"}, nil},
	}
	for i := range cases {
		c := &cases[i]
		for _, s := range all {
			found := false
			for _, w := range c.want {
				if w == s {
					found = true
				}
			}
			if !found {
				c.deny = append(c.deny, s)
			}
		}
	}
	// The owner's own time-locked entries are theirs to export; after-death needs include_own_legacy.
	for _, c := range cases {
		code, res := r.doAs(c.tok, "POST", "/export/folder", c.body)
		if code != 200 {
			t.Errorf("[R1-SF-export] %s %s -> %d %v", c.who, c.label, code, res)
			continue
		}
		text := invStoreExportText(t, r.exportDir(res))
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("[R1-SF-export] %s %s is missing %s", c.who, c.label, w)
			}
		}
		for _, d := range c.deny {
			if strings.Contains(text, d) {
				t.Errorf("[R1-SF-export] %s %s contains %s, which it must not", c.who, c.label, d)
			}
		}
	}
	if code, res := r.doAs(alexTok, "POST", "/export/folder", map[string]any{}); code != 403 {
		t.Errorf("[R1-SF-export] non-owner family export -> %d %v, want 403", code, res)
	}
	_ = []string{samFam, samPriv, samLocked, alexFam, alexPriv, alexLocked}
}
