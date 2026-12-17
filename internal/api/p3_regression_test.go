package api

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

func TestP3TranscriptValidationPrecedenceAndDraftDone(t *testing.T) {
	e := invP3Setup(t, true)
	entryID, mediaID := e.audioEntry("P3-REG", e.r.tok, "family", "P3-REG-DUR", map[string]any{
		"duration_sec": 2.0,
	})

	// Exceeding duration + 1s slack must return 400 {"error":"invalid transcript"} and leave state untouched.
	resBad := e.putTranscript(e.r.tok, mediaID, map[string]any{
		"text":   "too long",
		"source": "hermes",
		"words":  invP3Words("too", 0.0, 0.5, "long", 0.5, 3.5),
	})
	if resBad.code != 400 || !invPrivExactError(string(resBad.body), "invalid transcript") {
		t.Fatalf("over-duration transcript -> %s, want 400 {\"error\":\"invalid transcript\"}", resBad)
	}

	// Valid supplied transcript that splits cues by 12 words and 7s boundaries.
	words := make([]any, 0, 14)
	wordList := make([]string, 0, 14)
	for i := 0; i < 14; i++ {
		w := "w" + string(rune('a'+i))
		wordList = append(wordList, w)
		start := float64(i) * 0.1
		end := start + 0.05
		words = append(words, map[string]any{"word": w, "start": start, "end": end})
	}
	resOK := e.putTranscript(e.r.tok, mediaID, map[string]any{
		"text":   strings.Join(wordList, " "),
		"source": "hermes/2.0",
		"words":  words,
	})
	if resOK.code != 200 {
		t.Fatalf("PUT supplied transcript -> %s", resOK)
	}
	vtt := e.send("GET", "/api/v1/media/"+mediaID+"/captions.vtt", e.r.tok, nil, nil)
	if vtt.code != 200 || strings.Count(string(vtt.body), "-->") != 2 {
		t.Fatalf("expected 2 VTT cues for 14 words (12-word cap), got %s", vtt)
	}

	// Human correction outranks supplied transcript in search and reindex.
	patchBody, _ := json.Marshal(map[string]any{
		"expected_revision":      1,
		"transcript_corrections": map[string]any{mediaID: "HumanCorrectedTerm"},
	})
	pRes := e.send("PATCH", "/api/v1/archives/family/entries/"+entryID, e.r.tok, map[string]string{"Content-Type": "application/json"}, patchBody)
	if pRes.code != 200 {
		t.Fatalf("PATCH correction -> %s", pRes)
	}
	if _, _, txt := e.indexRow(mediaID); txt != "HumanCorrectedTerm" {
		t.Fatalf("expected human correction in index, got %q", txt)
	}
	var hits int
	if err := e.r.db.QueryRow(`SELECT COUNT(*) FROM entries_fts WHERE entries_fts MATCH 'HumanCorrectedTerm'`).Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("expected FTS hit for HumanCorrectedTerm, hits=%d err=%v", hits, err)
	}

	// Simulate an uncancelled/in-flight whisper job committing AFTER a client transcript is already ready:
	// handleJobWhisper must respect precedence and finish done without overwriting client:hermes/2.0.
	nowStr := e.r.srv.now().UTC().Format("2006-01-02T15:04:05Z")
	if _, err := e.r.db.Exec(
		`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'whisper', ?, ?, 'queued', 0, 5, ?, ?)
		 ON CONFLICT DO NOTHING`,
		"late-whisper-"+mediaID, "late-whisper:"+entryID+":"+mediaID,
		`{"entry_id":"`+entryID+`","media_id":"`+mediaID+`"}`, nowStr, nowStr,
	); err != nil {
		t.Fatal(err)
	}
	e.sea.runIdle(t, "P3-REG-LATE-WHISPER")
	if _, model, _ := e.indexRow(mediaID); model != "client:hermes/2.0" {
		t.Fatalf("late whisper overwrote client transcript: model=%q", model)
	}
	for _, rq := range e.tx.all() {
		if bytes.Contains(rq.body, []byte("P3-REG-DUR")) {
			t.Fatalf("late whisper job sent audio despite existing client transcript")
		}
	}

	// Transcript at creation through draft Done.
	up := e.mustUpload("P3-REG-DRAFT", "family", e.r.tok, "draft.wav", invP2TxWAV("P3-DRAFT-DONE"))
	draftBody, _ := json.Marshal(map[string]any{
		"record_type": "entry",
		"upload_ids":  []string{up},
		"content": invStoreEntry(map[string]any{
			"type":       "audio",
			"visibility": "private",
			"title":      "draft with transcript",
			"media": []any{map[string]any{
				"upload_id": up,
				"role":      "primary",
				"transcript": map[string]any{
					"text":   "draft audio transcript",
					"source": "hermes",
				},
			}},
		}),
	})
	dRes := e.send("POST", "/api/v1/archives/family/drafts", e.r.tok, map[string]string{"Content-Type": "application/json"}, draftBody)
	if dRes.code != 201 {
		t.Fatalf("create draft -> %s", dRes)
	}
	var dr map[string]any
	_ = json.Unmarshal(dRes.body, &dr)
	draftID, _ := dr["id"].(string)
	doneRes := e.send("POST", "/api/v1/archives/family/drafts/"+draftID+"/done", e.r.tok, nil, nil)
	if doneRes.code != 200 {
		t.Fatalf("draft done -> %s", doneRes)
	}
	var doneEnt archive.EntryManifest
	_ = json.Unmarshal(doneRes.body, &doneEnt)
	if len(doneEnt.Media) != 1 {
		t.Fatalf("expected 1 media in done entry, got %d", len(doneEnt.Media))
	}
	draftMediaID := doneEnt.Media[0].ID
	if st, model, txt := e.indexRow(draftMediaID); st != "ready" || model != "client:hermes" || txt != "draft audio transcript" {
		t.Fatalf("draft done transcript index: st=%q model=%q txt=%q", st, model, txt)
	}
	if _, queued := e.whisperJobs(draftMediaID); queued != 0 {
		t.Fatalf("expected 0 whisper jobs for draft created with transcript, got %d", queued)
	}
	rawMan, _ := os.ReadFile(filepath.Join(e.r.entryDir(doneEnt.ID), "entry.json"))
	if bytes.Contains(rawMan, []byte("draft audio transcript")) {
		t.Fatalf("transcript leaked into entry.json")
	}

	if n := e.r.assertLiveEqualsRebuilt("P3-REG"); n != 0 {
		t.Fatalf("live != rebuilt after transcript regression tests (%d diffs)", n)
	}
}

func TestP3ThemeContrastReindexAndReaderPagination(t *testing.T) {
	// 1. Contrast guard preserves valid high-contrast dark tokens and resets unsafe ones.
	darkValid := sanitizeThemeTokens(map[string]any{
		"mode":            "dark",
		"color.bg":        "#111111",
		"color.surface":   "#1e1e1e",
		"color.text":      "#f4f4f5",
		"color.accent":    "#60a5fa",
		"color.on_accent": "#0f172a",
		"color.danger":    "#fca5a5",
		"radius":          12,
		"space":           10,
	})
	if darkValid["color.bg"] != "#111111" || darkValid["color.text"] != "#f4f4f5" || darkValid["color.danger"] != "#fca5a5" {
		t.Fatalf("valid dark theme tokens wrongly altered: %v", darkValid)
	}
	badDanger := sanitizeThemeTokens(map[string]any{
		"color.bg":      "#111111",
		"color.surface": "#222222",
		"color.text":    "#eeeeee",
		"color.muted":   "#aaaaaa", // readable, so only the danger pair is under test
		"color.danger":  "#330000", // low contrast on #222222 -> resets danger + surface, then text
	})
	if badDanger["color.danger"] != "#b91c1c" || badDanger["color.surface"] != "#f5f5f5" {
		t.Fatalf("unsafe danger/surface pair did not fall back: %v", badDanger)
	}

	// 2. Upload personal theme, run reindex, and verify theme stays intact + live == rebuilt.
	e := invP3Setup(t, false)
	up := e.uploadTheme(e.r.tok, "dark-book", invP3Zip(t, invP3ThemeFiles("dark-book", map[string]any{
		"color.bg":        "#111111",
		"color.surface":   "#1e1e1e",
		"color.text":      "#f4f4f5",
		"color.danger":    "#fca5a5",
		"color.accent":    "#60a5fa",
		"color.on_accent": "#0f172a",
	})))
	if up.code != 200 {
		t.Fatalf("upload personal theme -> %s", up)
	}
	if n := e.r.assertLiveEqualsRebuilt("P3-THEME"); n != 0 {
		t.Fatalf("live != rebuilt after theme upload (%d diffs)", n)
	}
	if _, err := os.Stat(filepath.Join(e.r.absData, "themes", "user")); err != nil {
		t.Fatalf("themes dir vanished after reindex: %v", err)
	}

	// 3. Fallback reader lists 50 per page with ?before= pagination and renders transcript + world.
	entryID, _ := e.audioEntry("P3-READER-MEDIA", e.r.tok, "family", "READER-AUDIO", map[string]any{
		"transcript": map[string]any{"text": "unique-reader-transcript-phrase", "source": "hermes"},
	})
	// Check detail page shows transcript and no <script.
	det := e.get(e.r.tok, "/read/family/"+entryID)
	if det.code != 200 || !bytes.Contains(det.body, []byte("unique-reader-transcript-phrase")) || bytes.Contains(bytes.ToLower(det.body), []byte("<script")) {
		t.Fatalf("reader detail missing transcript or has script: code=%d", det.code)
	}
	for i := 0; i < 52; i++ {
		e.r.mustCreate(map[string]any{"visibility": "family", "title": "PageEntry"})
	}
	p1 := e.get(e.r.tok, "/read/family/")
	if p1.code != 200 || bytes.Count(p1.body, []byte("<article>")) != 50 {
		t.Fatalf("expected 50 articles on reader page 1, got %d (code %d)", bytes.Count(p1.body, []byte("<article>")), p1.code)
	}
	marker := []byte(`?before=`)
	idx := bytes.Index(p1.body, marker)
	if idx < 0 {
		t.Fatalf("expected Older entries ?before= pagination link on page 1")
	}
	rest := p1.body[idx+len(marker):]
	end := bytes.IndexByte(rest, '"')
	cursor := string(rest[:end])
	p2 := e.get(e.r.tok, "/read/family/?before="+cursor)
	if p2.code != 200 || bytes.Count(p2.body, []byte("<article>")) != 3 {
		t.Fatalf("expected 3 remaining articles on reader page 2, got %d (code %d)", bytes.Count(p2.body, []byte("<article>")), p2.code)
	}
}
