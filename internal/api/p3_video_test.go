package api

// SCHEMA §11.7: a video's transcription gets only its sound. The server
// extracts the first audio stream to mono 16 kHz Opus and sends it as
// audio.ogg; it never sends the video or its proxy. A video with no sound
// sends nothing. The §10.5 checks still decide whether anything is sent.

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func p37NeedFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("[§11.7] %s not on PATH; this test needs real ffmpeg/ffprobe", bin)
		}
	}
}

// p37Video makes a small real MP4 (video, plus a sine tone when withAudio).
func p37Video(t *testing.T, withAudio bool) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "clip.mp4")
	args := []string{"-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=duration=2:size=160x120:rate=10"}
	if withAudio {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:a", "aac", "-shortest")
	}
	args = append(args, "-c:v", "mpeg4", "-pix_fmt", "yuv420p", out)
	if b, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("make test video: %v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *invP3Env) videoEntry(tag, vis string, data []byte) (entryID, mediaID string) {
	e.t.Helper()
	up := e.mustUpload(tag, "family", e.r.tok, "clip.mp4", data)
	b, _ := json.Marshal(invStoreEntry(map[string]any{"type": "video", "provenance": "recorded", "visibility": vis, "title": "VIDEO-SECRET-TITLE",
		"media": []any{map[string]any{"upload_id": up, "role": "primary"}}}))
	res := e.send("POST", "/api/v1/archives/family/entries", e.r.tok, map[string]string{"Content-Type": "application/json"}, b)
	if res.code != 201 {
		e.t.Fatalf("%s create video entry -> %s", tag, res)
	}
	var created map[string]any
	_ = json.Unmarshal(res.body, &created)
	entryID = created["id"].(string)
	media := invPrivList(created, "media")
	if len(media) != 1 {
		e.t.Fatalf("%s video entry has %d media", tag, len(media))
	}
	mediaID = media[0].(map[string]any)["id"].(string)
	return
}

// p37FilePart returns the uploaded file's name and bytes from a transcription request.
func p37FilePart(t *testing.T, rq invP2TxReq) (string, []byte) {
	t.Helper()
	_, params, err := mime.ParseMediaType(rq.contentType)
	if err != nil {
		t.Fatalf("request content type %q: %v", rq.contentType, err)
	}
	mr := multipart.NewReader(bytes.NewReader(rq.body), params["boundary"])
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read multipart: %v", err)
		}
		if part.FormName() == "file" {
			b, _ := io.ReadAll(part)
			return part.FileName(), b
		}
	}
	t.Fatalf("transcription request has no file part")
	return "", nil
}

func p37Streams(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sent.bin")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_streams", "-show_format", p).Output()
	if err != nil {
		t.Fatalf("ffprobe the sent file: %v", err)
	}
	var parsed struct {
		Streams []map[string]any `json:"streams"`
		Format  map[string]any   `json:"format"`
	}
	_ = json.Unmarshal(out, &parsed)
	if fn, _ := parsed.Format["format_name"].(string); fn != "ogg" {
		t.Errorf("[§11.7] the sent file's container is %q, want ogg", fn)
	}
	return parsed.Streams
}

func TestVideoTranscriptionSendsOnlyTheSound(t *testing.T) {
	p37NeedFFmpeg(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	e := invP3Setup(t, true)
	const tag = "[§11.7]"
	video := p37Video(t, true)
	entryID, mediaID := e.videoEntry(tag, "family", video)
	if st, _ := e.transcriptState(entryID, mediaID)["status"].(string); st != "pending" {
		t.Fatalf("%s a new video's transcript status = %q, want pending", tag, st)
	}
	e.sea.runIdle(t, "§11.7")

	reqs := e.tx.all()
	if len(reqs) != 1 {
		t.Fatalf("%s the endpoint got %d requests for one video, want 1", tag, len(reqs))
	}
	name, sent := p37FilePart(t, reqs[0])
	if name != "audio.ogg" {
		t.Errorf("%s the file was sent as %q, want audio.ogg", tag, name)
	}
	if !bytes.HasPrefix(sent, []byte("OggS")) {
		t.Errorf("%s the sent file does not start with OggS", tag)
	}
	if bytes.Equal(sent, video) || bytes.Contains(sent, []byte("ftyp")) {
		t.Errorf("%s the video file itself was sent", tag)
	}
	proxy := filepath.Join(e.r.entryDir(entryID), "media", mediaID, "proxy.mp4")
	if pb, err := os.ReadFile(proxy); err == nil && bytes.Equal(pb, sent) {
		t.Errorf("%s the video's proxy was sent", tag)
	}
	streams := p37Streams(t, sent)
	if len(streams) != 1 {
		t.Fatalf("%s the sent file has %d streams, want 1 (audio only)", tag, len(streams))
	}
	s0 := streams[0]
	if s0["codec_type"] != "audio" || s0["codec_name"] != "opus" || s0["sample_rate"] != "48000" && s0["sample_rate"] != "16000" || s0["channels"] != float64(1) {
		t.Errorf("%s the sent stream is %v %v %v Hz %v channels, want mono Opus audio", tag, s0["codec_type"], s0["codec_name"], s0["sample_rate"], s0["channels"])
	}
	if bytes.Contains(reqs[0].body, []byte("VIDEO-SECRET-TITLE")) || bytes.Contains(reqs[0].body, []byte(entryID)) {
		t.Errorf("%s[§10.5] the request names the entry", tag)
	}
	if st, _, text := e.indexRow(mediaID); st != "ready" || text != "hello" {
		t.Errorf("%s video transcript after the job: %q %q, want ready \"hello\"", tag, st, text)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "ts-whisper-*")); len(left) != 0 {
		t.Errorf("%s extraction temp files left behind: %v", tag, left)
	}
	if n := e.r.assertLiveEqualsRebuilt(entryID); n != 0 {
		t.Errorf("%s[RULE-2] live != rebuilt after a video transcript (%d diffs)", tag, n)
	}
}

func TestVideoWithoutSoundSendsNothing(t *testing.T) {
	p37NeedFFmpeg(t)
	e := invP3Setup(t, true)
	const tag = "[§11.7]"
	entryID, mediaID := e.videoEntry(tag, "family", p37Video(t, false))
	e.sea.runIdle(t, "§11.7")
	if n := len(e.tx.all()); n != 0 {
		t.Errorf("%s a silent video sent %d requests, want 0", tag, n)
	}
	if st, _ := e.transcriptState(entryID, mediaID)["status"].(string); st != "none" {
		t.Errorf("%s a silent video's transcript status = %q, want none", tag, st)
	}
	if _, queued := e.whisperJobs(mediaID); queued != 0 {
		t.Errorf("%s the silent video's whisper job is still queued", tag)
	}
	var failed int
	_ = e.r.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = 'whisper' AND status <> 'done' AND dedupe_key LIKE ?`, "%"+mediaID+"%").Scan(&failed)
	if failed != 0 {
		t.Errorf("%s the silent video's whisper job did not end done", tag)
	}
}

// The §10.5 checks still decide for video: a private video sent to a remote
// endpoint without its owner's opt-in sends nothing, sound or no sound.
func TestVideoTranscriptionKeepsThePrivacyChecks(t *testing.T) {
	p37NeedFFmpeg(t)
	e := invP3Setup(t, false)
	e.tx = invP2TxNewServer(t)
	e.sea.configure(e.tx.remoteURL(), false, true)
	const tag = "[§11.7][§10.5]"
	entryID, mediaID := e.videoEntry(tag, "private", p37Video(t, true))
	e.sea.runIdle(t, "§11.7")
	if n := len(e.tx.all()); n != 0 {
		t.Errorf("%s a private video went to a remote endpoint without opt-in (%d requests)", tag, n)
	}
	if st, _ := e.transcriptState(entryID, mediaID)["status"].(string); st != "none" {
		t.Errorf("%s status = %q, want none", tag, st)
	}
}
