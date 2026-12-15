package api

// Phase 3 target tests: transcripts from the server, from a client or agent,
// and at creation (SCHEMA §11.1). Findings E6 and E7 in PHASE3_PROPOSALS.md.
//
// The transcript is a derived layer: the seal covers the audio, so a
// supplied transcript never changes entry.json (rule 3), it is hidden like
// the entry it belongs to (rule 8), and live == rebuilt afterwards (rule 2).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const invP3Model = "Systran/faster-whisper-small"

type invP3TxModel interface{ SetTranscriptionModel(model string) }

type invP3Env struct {
	*invP2UpEnv
	tx  *invP2TxServer
	sea invP2TxSeams
}

// invP3Setup boots the upload rig (sam owns family; alex contributor, rita
// reader, carol outsider). withEndpoint points transcription at a local fake
// server with model invP3Model.
func invP3Setup(t *testing.T, withEndpoint bool) *invP3Env {
	t.Helper()
	e := &invP3Env{invP2UpEnv: invP2UpSetup(t)}
	e.sea = invP2TxSeamsOf(t, "P3-T", e.r.srv)
	if withEndpoint {
		e.tx = invP2TxNewServer(t)
		e.sea.configure(e.tx.localURL(), true, false)
		m, ok := any(e.r.srv).(invP3TxModel)
		if !ok {
			t.Fatalf("[E7] Server lacks test seam SetTranscriptionModel(model string) (SCHEMA §10.8, §11.1)")
		}
		m.SetTranscriptionModel(invP3Model)
	}
	return e
}

// audioEntry uploads a WAV carrying marker as tok and creates an audio entry
// with it. extra is merged into the media item (e.g. a transcript).
func (e *invP3Env) audioEntry(tag, tok, vis, marker string, extra map[string]any) (entryID, mediaID string) {
	e.t.Helper()
	up := e.mustUpload(tag, "family", tok, "memo.wav", invP2TxWAV(marker))
	item := map[string]any{"upload_id": up, "role": "primary"}
	for k, v := range extra {
		item[k] = v
	}
	b, _ := json.Marshal(invStoreEntry(map[string]any{"type": "audio", "visibility": vis, "title": "memo " + marker, "media": []any{item}}))
	res := e.send("POST", "/api/v1/archives/family/entries", tok, map[string]string{"Content-Type": "application/json"}, b)
	if res.code != 201 {
		e.t.Fatalf("%s create audio entry -> %s, want 201", tag, res)
	}
	var created map[string]any
	_ = json.Unmarshal(res.body, &created)
	entryID, _ = created["id"].(string)
	var man map[string]any
	_ = json.Unmarshal(invP2UpRead(e.t, filepath.Join(e.r.entryDir(entryID), "entry.json")), &man)
	media := invPrivList(man, "media")
	if len(media) != 1 {
		e.t.Fatalf("%s entry.json has %d media items, want 1", tag, len(media))
	}
	item0, _ := media[0].(map[string]any)
	mediaID, _ = item0["id"].(string)
	if mediaID == "" {
		e.t.Fatalf("%s entry.json media item has no id", tag)
	}
	return entryID, mediaID
}

// transcriptState reads entry.state.json media[mediaID].transcript.
func (e *invP3Env) transcriptState(entryID, mediaID string) map[string]any {
	e.t.Helper()
	var st map[string]any
	_ = json.Unmarshal(invP2UpRead(e.t, filepath.Join(e.r.entryDir(entryID), "entry.state.json")), &st)
	media, _ := st["media"].(map[string]any)
	ms, _ := media[mediaID].(map[string]any)
	tr, _ := ms["transcript"].(map[string]any)
	if tr == nil {
		return map[string]any{}
	}
	return tr
}

// indexRow reads the media_assets transcript columns.
func (e *invP3Env) indexRow(mediaID string) (status, model, text string) {
	_ = e.r.db.QueryRow(`SELECT COALESCE(transcript_status,''), COALESCE(transcript_model,''), COALESCE(transcript_text,'') FROM media_assets WHERE id = ?`, mediaID).Scan(&status, &model, &text)
	return
}

func (e *invP3Env) whisperJobs(mediaID string) (total, queued int) {
	total = e.r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'whisper' AND dedupe_key LIKE ?`, "%"+mediaID+"%")
	queued = e.r.count(`SELECT COUNT(*) FROM jobs WHERE kind = 'whisper' AND dedupe_key LIKE ? AND status IN ('queued','running')`, "%"+mediaID+"%")
	return
}

func (e *invP3Env) putTranscript(tok, mediaID string, body any) invP2UpResp {
	e.t.Helper()
	b, _ := json.Marshal(body)
	return e.send("PUT", "/api/v1/media/"+mediaID+"/transcript", tok, map[string]string{"Content-Type": "application/json"}, b)
}

func invP3FileSHA(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func invP3Words(ws ...any) []any {
	out := []any{}
	for i := 0; i+2 < len(ws); i += 3 {
		out = append(out, map[string]any{"word": ws[i], "start": ws[i+1], "end": ws[i+2]})
	}
	return out
}

// ---------------------------------------------------------------------------
// E6 + E7: new audio gets the server transcript, with the configured model
// ---------------------------------------------------------------------------

// TestInvP3NewAudioGetsServerTranscript: audio created through the API is
// marked pending and queued for transcription when an endpoint is set, the
// request names TRANSCRIBE_MODEL, and the transcript lands. With no endpoint
// the status is "none" and nothing is queued.
func TestInvP3NewAudioGetsServerTranscript(t *testing.T) {
	t.Run("endpoint_set", func(t *testing.T) {
		e := invP3Setup(t, true)
		const tag = "[E6][§11.1]"
		entryID, mediaID := e.audioEntry(tag, e.r.tok, "private", "P3-NEW-AUDIO", nil)
		if st, _ := e.transcriptState(entryID, mediaID)["status"].(string); st != "pending" {
			t.Errorf("%s transcript.status right after creating audio = %q, want \"pending\" (an endpoint is configured)", tag, st)
		}
		if total, _ := e.whisperJobs(mediaID); total != 1 {
			t.Fatalf("%s %d whisper jobs queued for new audio, want 1: new audio is never transcribed", tag, total)
		}
		e.sea.runIdle(t, "E6")
		var sent []invP2TxReq
		for _, rq := range e.tx.all() {
			if bytes.Contains(rq.body, []byte("P3-NEW-AUDIO")) {
				sent = append(sent, rq)
			}
		}
		if len(sent) != 1 {
			t.Fatalf("%s the endpoint received this audio %d times, want 1", tag, len(sent))
		}
		want := "name=\"model\"\r\n\r\n" + invP3Model + "\r\n"
		if !bytes.Contains(sent[0].body, []byte(want)) {
			t.Errorf("[E7][§11.1] the transcription request does not name model %q (TRANSCRIBE_MODEL); local servers such as Speaches reject whisper-1", invP3Model)
		}
		if st, model, text := e.indexRow(mediaID); st != "ready" || text != "hello" {
			t.Errorf("%s index after the job: status %q model %q text %q, want ready and \"hello\"", tag, st, model, text)
		}
		if n := e.r.assertLiveEqualsRebuilt(entryID); n != 0 {
			t.Errorf("%s[RULE-2] live != rebuilt after server transcription (%d diffs)", tag, n)
		}
	})

	t.Run("no_endpoint", func(t *testing.T) {
		e := invP3Setup(t, false)
		const tag = "[E6][§11.1]"
		entryID, mediaID := e.audioEntry(tag, e.r.tok, "private", "P3-NO-ENDPOINT", nil)
		if st, _ := e.transcriptState(entryID, mediaID)["status"].(string); st != "none" {
			t.Errorf("%s transcript.status with no endpoint = %q, want \"none\"", tag, st)
		}
		if total, _ := e.whisperJobs(mediaID); total != 0 {
			t.Errorf("%s %d whisper jobs queued with no endpoint, want 0", tag, total)
		}
		if n := e.r.assertLiveEqualsRebuilt(entryID); n != 0 {
			t.Errorf("%s[RULE-2] live != rebuilt (%d diffs)", tag, n)
		}
	})
}

// ---------------------------------------------------------------------------
// Supplied transcripts
// ---------------------------------------------------------------------------

// TestInvP3SuppliedTranscript: PUT /api/v1/media/{id}/transcript stores a
// client's transcript and word timings, never touches entry.json, cancels a
// queued server transcription, can be replaced, and rejects bad input
// without changing anything.
func TestInvP3SuppliedTranscript(t *testing.T) {
	e := invP3Setup(t, true)
	const tag = "[P3-1][§11.1]"
	entryID, mediaID := e.audioEntry(tag, e.r.tok, "family", "P3-SUPPLIED", nil)
	dir := e.r.entryDir(entryID)
	manSHA := invP3FileSHA(t, filepath.Join(dir, "entry.json"))
	if _, queued := e.whisperJobs(mediaID); queued != 1 {
		t.Fatalf("%s setup: %d queued whisper jobs before supplying, want 1 (see E6)", tag, queued)
	}

	body := map[string]any{
		"text": "hello there world", "source": "hermes/1.0", "language": "en",
		"words": invP3Words("hello", 0.0, 0.01, "there", 0.01, 0.02, "world", 0.02, 0.03),
	}
	res := e.putTranscript(e.r.tok, mediaID, body)
	if res.code != 200 {
		t.Fatalf("%s PUT transcript -> %s, want 200", tag, res)
	}
	if got := invP3FileSHA(t, filepath.Join(dir, "entry.json")); got != manSHA {
		t.Errorf("%s[RULE-3] supplying a transcript changed entry.json: the seal covers the audio, not the transcript", tag)
	}
	tr := e.transcriptState(entryID, mediaID)
	if tr["status"] != "ready" || tr["model"] != "client:hermes/1.0" || tr["text"] != "hello there world" {
		t.Errorf("%s entry.state.json transcript = %v, want status ready, model client:hermes/1.0, text \"hello there world\"", tag, tr)
	}
	if tr["supplied_by_username"] != "sam" || tr["supplied_utc"] == nil {
		t.Errorf("%s transcript lacks supplied_by_username \"sam\" and supplied_utc: %v", tag, tr)
	}
	if st, model, text := e.indexRow(mediaID); st != "ready" || model != "client:hermes/1.0" || text != "hello there world" {
		t.Errorf("%s index: status %q model %q text %q", tag, st, model, text)
	}
	wres := e.send("GET", "/api/v1/media/"+mediaID+"/words.json", e.r.tok, nil, nil)
	var words []map[string]any
	if wres.code != 200 || json.Unmarshal(wres.body, &words) != nil || len(words) != 3 || words[2]["word"] != "world" {
		t.Errorf("%s GET words.json -> %s, want the 3 supplied words", tag, wres)
	}
	vres := e.send("GET", "/api/v1/media/"+mediaID+"/captions.vtt", e.r.tok, nil, nil)
	if vres.code != 200 || !strings.HasPrefix(string(vres.body), "WEBVTT") || !strings.Contains(string(vres.body), "hello there world") {
		t.Errorf("%s GET captions.vtt -> %s, want WEBVTT built from the words", tag, vres)
	}

	// The queued server transcription is cancelled and sends nothing.
	if _, queued := e.whisperJobs(mediaID); queued != 0 {
		t.Errorf("%s the queued whisper job was not cancelled by the supplied transcript", tag)
	}
	e.sea.runIdle(t, "P3-1")
	for _, rq := range e.tx.all() {
		if bytes.Contains(rq.body, []byte("P3-SUPPLIED")) {
			t.Errorf("%s the server still sent the audio for transcription after a transcript was supplied", tag)
		}
	}
	if tr := e.transcriptState(entryID, mediaID); tr["model"] != "client:hermes/1.0" {
		t.Errorf("%s after the worker ran, transcript model = %v, want the supplied one to win", tag, tr["model"])
	}

	// Supplying again replaces it; text without words is fine.
	res = e.putTranscript(e.r.tok, mediaID, map[string]any{"text": "a better version", "source": "openclaw"})
	if res.code != 200 {
		t.Fatalf("%s second PUT -> %s, want 200", tag, res)
	}
	if _, model, text := e.indexRow(mediaID); model != "client:openclaw" || text != "a better version" {
		t.Errorf("%s after replacing: model %q text %q", tag, model, text)
	}

	// Bad input: 400 {"error":"invalid transcript"} and nothing changes.
	wordsPath := filepath.Join(dir, "media", mediaID, "transcript.words.json")
	before := invP3FileSHA(t, filepath.Join(dir, "entry.state.json"))
	beforeWords := invP3FileSHA(t, wordsPath)
	bad := map[string]map[string]any{
		"empty text":         {"text": "  ", "source": "x"},
		"no source":          {"text": "hi"},
		"source with spaces": {"text": "hi", "source": "my agent"},
		"source too long":    {"text": "hi", "source": strings.Repeat("a", 65)},
		"words differ":       {"text": "hello world", "source": "x", "words": invP3Words("hello", 0.0, 0.01, "there", 0.01, 0.02)},
		"start after end":    {"text": "hi", "source": "x", "words": invP3Words("hi", 0.02, 0.01)},
		"negative start":     {"text": "hi", "source": "x", "words": invP3Words("hi", -1.0, 0.01)},
		"starts go back":     {"text": "a b", "source": "x", "words": invP3Words("a", 0.02, 0.03, "b", 0.01, 0.03)},
	}
	for name, b := range bad {
		res := e.putTranscript(e.r.tok, mediaID, b)
		if res.code != 400 || !invPrivExactError(string(res.body), "invalid transcript") {
			t.Errorf("%s %s -> %s, want 400 {\"error\":\"invalid transcript\"}", tag, name, res)
		}
	}
	if invP3FileSHA(t, filepath.Join(dir, "entry.state.json")) != before || invP3FileSHA(t, wordsPath) != beforeWords {
		t.Errorf("%s a rejected transcript changed entry.state.json or words.json", tag)
	}
	if n := e.r.assertLiveEqualsRebuilt(entryID); n != 0 {
		t.Errorf("%s[RULE-2] live != rebuilt after supplied transcripts (%d diffs)", tag, n)
	}
}

// TestInvP3SuppliedTranscriptAccess: who may supply, hidden == missing, and
// tokens need write.
func TestInvP3SuppliedTranscriptAccess(t *testing.T) {
	e := invP3Setup(t, false)
	const tag = "[P3-1][§11.1]"
	_, famMedia := e.audioEntry(tag, e.r.tok, "family", "P3-ACC-FAM", nil)
	_, privMedia := e.audioEntry(tag, e.r.tok, "private", "P3-ACC-PRIV", nil)
	body := map[string]any{"text": "hi", "source": "x"}
	missing := e.putTranscript(e.alex, "0195a8b3-7a00-7000-8000-00000000dead", body)
	if missing.code != 404 {
		t.Fatalf("%s setup: PUT on a missing media id -> %s, want 404", tag, missing)
	}

	// A contributor who can see the entry may supply (as for corrections).
	if res := e.putTranscript(e.alex, famMedia, body); res.code != 200 {
		t.Errorf("%s contributor alex on a family entry -> %s, want 200", tag, res)
	}
	// A reader who can see it may not.
	if res := e.putTranscript(e.rita, famMedia, body); res.code != 403 {
		t.Errorf("%s reader rita on a family entry -> %s, want 403", tag, res)
	}
	// Hidden is byte-identical to missing (rule 8).
	hidden := []struct {
		who, tok, media string
	}{
		{"alex on sam's private entry", e.alex, privMedia},
		{"rita on sam's private entry", e.rita, privMedia},
		{"carol (outsider) on a family entry", e.carol, famMedia},
	}
	for _, h := range hidden {
		missingAs := e.putTranscript(h.tok, "0195a8b3-7a00-7000-8000-00000000dead", body)
		res := e.putTranscript(h.tok, h.media, body)
		if same, why := invP2UpSame(res, missingAs); !same {
			t.Errorf("%s[RULE-8] %s -> %s, not identical to a missing media id (%s)", tag, h.who, res, why)
		}
	}
	// Tokens: read-only is refused; write is allowed.
	mint := func(scopes []string) string {
		code, res := invStoreHTTP(t, e.r.ts.Client(), "POST", e.r.ts.URL+"/api/v1/auth/tokens", e.r.tok, map[string]any{
			"kind": "api", "label": "p3", "scopes": scopes, "allowed_visibilities": []string{"private", "family"},
		})
		tok, _ := res["token"].(string)
		if code != 201 || tok == "" {
			t.Fatalf("%s setup: mint token %v -> %d %v", tag, scopes, code, res)
		}
		return tok
	}
	if res := e.putTranscript(mint([]string{"read"}), privMedia, body); res.code != 403 {
		t.Errorf("%s read-only token -> %s, want 403", tag, res)
	}
	if res := e.putTranscript(mint([]string{"read", "write"}), privMedia, body); res.code != 200 {
		t.Errorf("%s write token -> %s, want 200", tag, res)
	}
}

// TestInvP3TranscriptAtCreation: a media item may carry its transcript in
// the create call. It is ready at once, the server never transcribes it, and
// the transcript is derived data: it is not stamped into entry.json.
func TestInvP3TranscriptAtCreation(t *testing.T) {
	e := invP3Setup(t, true)
	const tag = "[P3-1][§11.1]"
	entryID, mediaID := e.audioEntry(tag, e.r.tok, "private", "P3-AT-CREATE", map[string]any{
		"transcript": map[string]any{"text": "made by my agent", "source": "hermes", "words": invP3Words("made", 0.0, 0.01, "by", 0.01, 0.02, "my", 0.02, 0.03, "agent", 0.03, 0.04)},
	})
	if st, model, text := e.indexRow(mediaID); st != "ready" || model != "client:hermes" || text != "made by my agent" {
		t.Errorf("%s index right after create: status %q model %q text %q, want ready, client:hermes, the supplied text", tag, st, model, text)
	}
	if total, _ := e.whisperJobs(mediaID); total != 0 {
		t.Errorf("%s %d whisper jobs for media created with a transcript, want 0", tag, total)
	}
	raw := invP2UpRead(t, filepath.Join(e.r.entryDir(entryID), "entry.json"))
	if bytes.Contains(raw, []byte("made by my agent")) || bytes.Contains(raw, []byte("\"transcript\"")) {
		t.Errorf("%s[RULE-3] the transcript was stamped into entry.json; it is derived data in entry.state.json", tag)
	}
	bad := e.mustUpload(tag, "family", e.r.tok, "bad.wav", invP2TxWAV("P3-AT-CREATE-BAD"))
	b, _ := json.Marshal(invStoreEntry(map[string]any{"type": "audio", "visibility": "private", "title": "bad", "media": []any{
		map[string]any{"upload_id": bad, "role": "primary", "transcript": map[string]any{"text": "", "source": "x"}},
	}}))
	before := e.r.count(`SELECT COUNT(*) FROM entries`)
	res := e.send("POST", "/api/v1/archives/family/entries", e.r.tok, map[string]string{"Content-Type": "application/json"}, b)
	if res.code != 400 || !invPrivExactError(string(res.body), "invalid transcript") {
		t.Errorf("%s create with an empty transcript -> %s, want 400 {\"error\":\"invalid transcript\"}", tag, res)
	}
	if after := e.r.count(`SELECT COUNT(*) FROM entries`); after != before {
		t.Errorf("%s a refused create still made an entry", tag)
	}
	e.sea.runIdle(t, "P3-1")
	for _, rq := range e.tx.all() {
		if bytes.Contains(rq.body, []byte("P3-AT-CREATE")) {
			t.Errorf("%s the server transcribed audio that arrived with its own transcript", tag)
		}
	}
	if n := e.r.assertLiveEqualsRebuilt(entryID); n != 0 {
		t.Errorf("%s[RULE-2] live != rebuilt (%d diffs)", tag, n)
	}
}
