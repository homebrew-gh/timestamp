// Package themekit runs a throwaway TimeStamp server on demo data so a theme
// can be built and checked against the real shell and the real theme API
// (docs/THEME_API.md §9). Nothing it does touches a real archive: every
// instance lives in its own temporary data folder, deleted on Close.
package themekit

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/homebrew-gh/timestamp/internal/api"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/db"
)

// DefaultListen is where `timestamp theme serve` listens unless told
// otherwise. When it is busy, serve moves on to the next free port.
const DefaultListen = "127.0.0.1:18480"

var errPortInUse = errors.New("address in use")

// Datasets the kit can seed. "family" is the built-in demo family. Every
// dataset's archive has the slug "family" and a title that names the dataset.
var Datasets = []string{"empty", "one", "family", "large", "odd"}

// DemoUser and DemoPassword sign in to every kit instance. The instance only
// listens on the address it was given (127.0.0.1 by default) and holds only
// made-up data.
const (
	DemoUser     = "demo"
	DemoPassword = "demo-theme-kit"
)

// Instance is one running kit server.
type Instance struct {
	URL     string
	Dataset string

	dataDir string
	db      *sql.DB
	srv     *http.Server
	api     *api.Server
	token   string
	archID  string
	cancel  context.CancelFunc
	client  *http.Client
}

// Start boots a server on listen (for example "127.0.0.1:0") and seeds dataset.
func Start(ctx context.Context, listen, dataset string) (*Instance, error) {
	known := false
	for _, d := range Datasets {
		known = known || d == dataset
	}
	if !known {
		return nil, fmt.Errorf("unknown dataset %q (choose from %s)", dataset, strings.Join(Datasets, ", "))
	}
	dataDir, err := os.MkdirTemp("", "timestamp-theme-kit-")
	if err != nil {
		return nil, err
	}
	in := &Instance{Dataset: dataset, dataDir: dataDir, client: &http.Client{Timeout: 2 * time.Minute}}
	fail := func(err error) (*Instance, error) {
		in.Close()
		return nil, err
	}
	if err := config.EnsureLayout(dataDir); err != nil {
		return fail(err)
	}
	if _, err := config.EnsureServerKey(dataDir); err != nil {
		return fail(err)
	}
	cfg := config.Config{DataDir: dataDir}
	if in.db, err = db.Open(cfg.DBPath()); err != nil {
		return fail(err)
	}
	authSvc := auth.NewService(in.db)
	in.api = api.NewServer(cfg, in.db, authSvc)
	in.api.SetRateLimits(1_000_000, 1_000_000)

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			err = fmt.Errorf("%s is already in use (another theme kit may be running there): stop it, or pass --listen 127.0.0.1:<another port>: %w", listen, errPortInUse)
		}
		return fail(err)
	}
	in.URL = "http://" + ln.Addr().String()
	in.api.SetPublicURL(in.URL)
	in.srv = &http.Server{Handler: in.api, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = in.srv.Serve(ln) }()
	wctx, cancel := context.WithCancel(context.Background())
	in.cancel = cancel
	in.api.StartWorker(wctx)

	sess, err := authSvc.BootstrapAdmin(ctx, DemoUser, "Demo Person", "", DemoPassword, "")
	if err != nil {
		return fail(err)
	}
	in.token = sess.Token
	if in.archID, err = in.api.CreateArchive(ctx, "family", "Demo: "+dataset+" dataset", "family", true, sess.User.ID, sess.User.Username); err != nil {
		return fail(err)
	}
	if err := in.seed(ctx); err != nil {
		return fail(fmt.Errorf("seeding %s: %w", dataset, err))
	}
	return in, nil
}

// Close stops the server and deletes its data folder.
func (in *Instance) Close() {
	if in.cancel != nil {
		in.cancel()
	}
	if in.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = in.srv.Shutdown(ctx)
		cancel()
	}
	if in.api != nil {
		_ = in.api.Close()
	}
	if in.db != nil {
		_ = in.db.Close()
	}
	if in.dataDir != "" {
		_ = os.RemoveAll(in.dataDir)
	}
}

// do sends a JSON request as the demo user.
func (in *Instance) do(method, path string, body any) (int, map[string]any, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, in.URL+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+in.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := in.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode >= 300 {
		return resp.StatusCode, out, fmt.Errorf("%s %s -> %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp.StatusCode, out, nil
}

// InstallTheme zips folder, uploads it as the demo user's personal theme and
// selects it, exactly as an agent with a `theme` key would (SCHEMA §11.2).
func (in *Instance) InstallTheme(folder string) error {
	id, zipBytes, err := ZipTheme(folder)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("PUT", in.URL+"/api/v1/me/themes/"+id, bytes.NewReader(zipBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+in.token)
	req.Header.Set("Content-Type", "application/zip")
	resp, err := in.client.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("the server refused the theme: %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	_, prefs, err := in.do("GET", "/api/v1/archives/family/preferences", nil)
	if err != nil {
		return err
	}
	prefs["theme"] = id
	_, _, err = in.do("PUT", "/api/v1/archives/family/preferences", prefs)
	return err
}

// ZipTheme packs a theme folder (theme.json at its top) into a zip.
func ZipTheme(folder string) (string, []byte, error) {
	man, err := readManifest(folder)
	if err != nil {
		return "", nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err = filepath.WalkDir(folder, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(folder, path)
		if d.IsDir() {
			if rel != "." && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	if err := zw.Close(); err != nil {
		return "", nil, err
	}
	return man.ID, buf.Bytes(), nil
}

type manifest struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Version    string         `json:"version"`
	API        int            `json:"api"`
	Entry      string         `json:"entry"`
	Tokens     map[string]any `json:"tokens"`
	Wall       any            `json:"wall"`
	GroupByDay any            `json:"group_by_day"`
}

func readManifest(folder string) (manifest, error) {
	var m manifest
	raw, err := os.ReadFile(filepath.Join(folder, "theme.json"))
	if err != nil {
		return m, errors.New("theme.json is missing from the top of the theme folder")
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("theme.json is not valid JSON: %v", err)
	}
	return m, nil
}

// ---- seeding ----

func day(s string) map[string]any {
	return map[string]any{"date_about": map[string]any{"date_sort": s, "date_start": s, "date_end": s, "precision": "exact"}}
}

func fuzzy(sortD, start, end, precision, label string) map[string]any {
	d := map[string]any{"date_sort": sortD, "date_start": start, "date_end": end, "precision": precision}
	if label != "" {
		d["display_label"] = label
	}
	return map[string]any{"date_about": d}
}

func (in *Instance) entry(body map[string]any) (string, error) {
	if body["type"] == nil {
		body["type"] = "text"
	}
	if body["visibility"] == nil {
		body["visibility"] = "family"
	}
	_, res, err := in.do("POST", "/api/v1/archives/family/entries", body)
	if err != nil {
		return "", err
	}
	id, _ := res["id"].(string)
	return id, nil
}

func (in *Instance) person(name, short, birth string) (string, error) {
	body := map[string]any{"kind": "person", "name": name, "visibility": "archive"}
	if short != "" {
		body["short_name"] = short
	}
	if birth != "" {
		body["birth"] = map[string]any{"date_sort": birth + "-01-01", "date_start": birth + "-01-01", "date_end": birth + "-12-31", "precision": "year"}
	}
	_, res, err := in.do("POST", "/api/v1/archives/family/entities", body)
	if err != nil {
		return "", err
	}
	id, _ := res["id"].(string)
	return id, nil
}

// upload sends data through the tus upload route and returns the upload id.
func (in *Instance) upload(filename string, data []byte) (string, error) {
	req, _ := http.NewRequest("POST", in.URL+"/api/v1/archives/family/uploads", nil)
	req.Header.Set("Authorization", "Bearer "+in.token)
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Length", fmt.Sprint(len(data)))
	req.Header.Set("Upload-Metadata", "filename "+base64.StdEncoding.EncodeToString([]byte(filename)))
	resp, err := in.client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		return "", fmt.Errorf("upload create -> %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "http") {
		loc = in.URL + loc
	}
	req, _ = http.NewRequest("PATCH", loc, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+in.token)
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Offset", "0")
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	resp, err = in.client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		return "", fmt.Errorf("upload patch -> %d", resp.StatusCode)
	}
	return loc[strings.LastIndex(loc, "/")+1:], nil
}

func (in *Instance) world(date, topic, headline, summary, source, url string) error {
	if _, err := in.db.Exec(`INSERT OR IGNORE INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?,?,?,?)`,
		in.archID, date, "world/"+date[:4]+"/"+date+".json", time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	_, err := in.db.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, summary, source_name, source_url) VALUES (?,?,?,?,?,?,?,?,?)`,
		fmt.Sprintf("kit-%s-%d", date, time.Now().UnixNano()), in.archID, date, "demo", topic, headline, summary, source, url)
	return err
}

// demoPNG is a small gradient picture.
func demoPNG(seed int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 96, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 96; x++ {
			img.Set(x, y, color.RGBA{uint8((x*2 + seed*40) % 256), uint8((y*3 + seed*70) % 256), uint8(120 + seed*30%120), 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// demoWAV is seconds of quiet tone, 8 kHz mono 16-bit.
func demoWAV(seconds int) []byte {
	n := 8000 * seconds
	var buf bytes.Buffer
	w := func(v any) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	buf.WriteString("RIFF")
	w(uint32(36 + n*2))
	buf.WriteString("WAVEfmt ")
	w(uint32(16))
	w(uint16(1))
	w(uint16(1))
	w(uint32(8000))
	w(uint32(16000))
	w(uint16(2))
	w(uint16(16))
	buf.WriteString("data")
	w(uint32(n * 2))
	for i := 0; i < n; i++ {
		v := int16(0)
		if (i/20)%2 == 0 {
			v = 600
		}
		w(v)
	}
	return buf.Bytes()
}

// words spreads text evenly over seconds for a supplied transcript.
func words(text string, seconds float64) []any {
	fields := strings.Fields(text)
	step := seconds / float64(len(fields)+1)
	out := make([]any, 0, len(fields))
	for i, f := range fields {
		start := step * float64(i)
		out = append(out, map[string]any{"word": f, "start": start, "end": start + step*0.9})
	}
	return out
}

func (in *Instance) seed(ctx context.Context) error {
	switch in.Dataset {
	case "empty":
		return nil
	case "one":
		_, err := in.entry(map[string]any{"title": "A first memory", "body": "The only entry in this archive.", "times": day(time.Now().Format("2006-01-02"))})
		return err
	case "large":
		start := time.Date(1950, 1, 1, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 1000; i++ {
			d := start.AddDate(0, 0, i*27).Format("2006-01-02")
			if _, err := in.entry(map[string]any{"title": fmt.Sprintf("Memory %d", i+1), "body": strings.Repeat("Something happened. ", 1+i%5), "times": day(d)}); err != nil {
				return err
			}
		}
		return nil
	case "odd":
		return in.seedOdd()
	}
	return in.seedFamily()
}

func (in *Instance) seedFamily() error {
	arthur, err := in.person("Arthur Demo", "Grandpa Arthur", "1931")
	if err != nil {
		return err
	}
	clara, err := in.person("Clara Demo", "Grandma Clara", "1934")
	if err != nil {
		return err
	}
	elena, err := in.person("Elena Demo", "Elena", "1962")
	if err != nil {
		return err
	}
	if _, _, err := in.do("POST", "/api/v1/archives/family/entities", map[string]any{"kind": "place", "name": "Oak Ridge House", "visibility": "archive"}); err != nil {
		return err
	}
	type e = map[string]any
	entries := []e{
		{"title": "The night of the landing", "caption": "Grandpa Arthur remembers watching Apollo 11 at the neighbors' house.", "times": day("1969-07-20"), "entity_ids": []string{arthur, clara}, "tags": []string{"apollo-11", "television"},
			"sources": []any{e{"url": "https://www.nasa.gov/mission/apollo-11/", "citation": "NASA Apollo 11 mission page"}}},
		{"title": "Wedding day", "body": "A small church, a big party after.", "times": day("1956-06-09"), "entity_ids": []string{arthur, clara}},
		{"title": "Elena is born", "times": day("1962-03-14"), "entity_ids": []string{elena, clara}},
		{"title": "Summers at the lake", "body": "Every summer the whole family packed into one car.", "times": fuzzy("1975-07-01", "1972-06-01", "1979-08-31", "range", "Summers in the 70s"), "entity_ids": []string{elena}},
		{"title": "The big snow", "times": fuzzy("1978-02-07", "1978-02-06", "1978-02-08", "exact", ""), "body": "School was closed for a week."},
		{"title": "First computer", "times": fuzzy("1984-06-01", "1984-01-01", "1984-12-31", "year", ""), "entity_ids": []string{elena}},
		{"title": "A note to myself", "body": "Only I can see this one.", "visibility": "private", "times": day("2001-09-12")},
		{"title": "Moving day", "times": day("1999-08-21"), "body": "Boxes everywhere."},
		{"title": "Christmas, around 1958", "times": fuzzy("1958-12-25", "1957-12-25", "1959-12-25", "approx", "Christmas, around 1958"), "entity_ids": []string{arthur, clara}},
	}
	for i := 0; i < 20; i++ {
		y := 1960 + i*3
		entries = append(entries, e{"title": fmt.Sprintf("Letter from %d", y), "body": "Dear all, the garden is doing well this year.", "times": day(fmt.Sprintf("%d-%02d-%02d", y, 1+i%12, 1+i%27))})
	}
	for _, b := range entries {
		if _, err := in.entry(b); err != nil {
			return err
		}
	}
	for i, title := range []string{"The old house", "Elena's graduation", "Grandma's garden"} {
		up, err := in.upload(fmt.Sprintf("photo%d.png", i), demoPNG(i))
		if err != nil {
			return err
		}
		d := []string{"1965-05-01", "1984-06-15", "1990-07-04"}[i]
		if _, err := in.entry(e{"type": "photo", "title": title, "times": day(d), "media": []any{e{"upload_id": up, "role": "primary"}}, "entity_ids": []string{[]string{arthur, elena, clara}[i]}}); err != nil {
			return err
		}
	}
	for i, text := range []string{
		"I remember the whole street came out to watch the sky that night",
		"We drove to the lake every summer and Elena always got car sick",
	} {
		up, err := in.upload(fmt.Sprintf("memo%d.wav", i), demoWAV(8))
		if err != nil {
			return err
		}
		d := []string{"1969-07-20", "1975-07-01"}[i]
		media := e{"upload_id": up, "role": "primary", "transcript": e{"text": text, "source": "demo/kit", "words": words(text, 8)}}
		if _, err := in.entry(e{"type": "audio", "provenance": "recorded", "title": []string{"Grandpa on the landing", "Lake trips"}[i], "times": day(d), "media": []any{media}, "entity_ids": []string{arthur}}); err != nil {
			return err
		}
	}
	// One entry filed by the demo person's own agent (SCHEMA §11.3).
	_, tok, err := in.do("POST", "/api/v1/auth/tokens", e{"kind": "api", "label": "Demo agent", "scopes": []string{"capture"}, "archive_ids": []string{in.archID}, "allowed_visibilities": []string{"family"}})
	if err != nil {
		return err
	}
	saved := in.token
	in.token, _ = tok["token"].(string)
	_, err = in.entry(e{"title": "Voice note from the drive home", "body": "Filed by the demo agent.", "times": day("2026-12-01")})
	in.token = saved
	if err != nil {
		return err
	}
	for _, w := range []struct{ date, topic, headline, summary, source, url string }{
		{"1969-07-20", "Tech", "Eagle has landed", "Apollo 11 touches down on the Moon.", "Demo Wire", "https://www.nasa.gov/mission/apollo-11/"},
		{"1969-07-20", "Weather", "Clear and warm", "Clear skies across the East Coast.", "Demo Weather", ""},
		{"1978-02-07", "Weather", "Blizzard closes schools", "Record snowfall across the Northeast.", "Demo Wire", ""},
		{"1999-08-21", "Culture", "Summer box office", "A quiet weekend at the movies.", "Demo Wire", ""},
	} {
		if err := in.world(w.date, w.topic, w.headline, w.summary, w.source, w.url); err != nil {
			return err
		}
	}
	return nil
}

func (in *Instance) seedOdd() error {
	type e = map[string]any
	long := strings.Repeat("A very long title that keeps going ", 15)
	for _, b := range []e{
		{"times": day("2020-01-01")}, // no title, no text
		{"title": long, "body": strings.Repeat("Long text. ", 400), "times": day("2020-01-02")},
		{"title": "Émojis 🎉 and ελληνικά and עברית", "body": "Mixed scripts → still fine?", "times": day("2020-01-03")},
		{"title": "Some winter", "times": fuzzy("1950-01-15", "1949-12-01", "1950-02-28", "season", "Winter, 1950")},
		{"title": "Before records", "times": fuzzy("0950-06-01", "0900-01-01", "0999-12-31", "range", "Sometime in the 900s")},
		{"title": "Far future capsule", "times": day("2099-12-31")},
		{"type": "photo", "title": "A photo kept elsewhere", "times": day("2020-01-04"),
			"media": []any{e{"role": "primary", "origin": "immich", "external_ref": "immich:asset:demo", "mime": "image/jpeg", "bytes": 1, "sha256": strings.Repeat("a", 64)}}},
	} {
		if _, err := in.entry(b); err != nil {
			return err
		}
	}
	up, err := in.upload("silent.wav", demoWAV(3))
	if err != nil {
		return err
	}
	_, err = in.entry(e{"type": "audio", "title": "Audio with no transcript", "times": day("2020-01-05"), "media": []any{e{"upload_id": up, "role": "primary"}}})
	return err
}
