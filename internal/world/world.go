package world

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/outbound"
)

const DefaultAdapterTimeout = 15 * time.Second

// Adapter fetches historical/world context items for a UTC date.
type Adapter interface {
	Name() string
	Capture(ctx context.Context, client *http.Client, cfg map[string]any, utcDate string) ([]archive.WorldItemManifest, error)
}

// AdapterResult records the isolated outcome of running one adapter.
type AdapterResult struct {
	Adapter string
	Items   []archive.WorldItemManifest
	Err     error
}

// Registry maps adapter names to built-in implementations.
func Registry() map[string]Adapter {
	return map[string]Adapter{
		"rss":         rssAdapter{},
		"openmeteo":   openMeteoAdapter{},
		"citadelwire": citadelWireAdapter{},
	}
}

// IsUserConfiguredAdapter reports whether adapter's outbound requests carry user-entered URLs.
func IsUserConfiguredAdapter(adapterName string) bool {
	return adapterName == "rss" || adapterName == "openmeteo"
}

// RunAdapterIsolated runs a single adapter with timeout and panic recovery so a
// failing or panicking adapter never stops sibling adapters or crashes the worker.
func RunAdapterIsolated(ctx context.Context, ad Adapter, client *http.Client, cfg map[string]any, utcDate string, timeout time.Duration) (res AdapterResult) {
	res.Adapter = ad.Name()
	if timeout <= 0 {
		timeout = DefaultAdapterTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			res.Err = fmt.Errorf("adapter %s panicked: %v", ad.Name(), r)
			res.Items = nil
		}
	}()
	items, err := ad.Capture(runCtx, client, cfg, utcDate)
	res.Items = items
	res.Err = err
	return res
}

type rssAdapter struct{}

func (rssAdapter) Name() string { return "rss" }

func (rssAdapter) Capture(ctx context.Context, client *http.Client, cfg map[string]any, utcDate string) ([]archive.WorldItemManifest, error) {
	return captureFeed(ctx, client, cfg, utcDate, "rss")
}

// feedItem is one RSS item or Atom entry, before it is turned into a world item.
type feedItem struct {
	title, link, summary, date, category string
}

// captureFeed fetches an RSS or Atom feed and keeps only the items published on
// utcDate (SCHEMA.md §10.9 "Feeds keep only the captured day", E9). A feed
// carries many days at once. An item with no parseable date can't be placed,
// so it is kept as "current" for the day being captured, with no item_time.
func captureFeed(ctx context.Context, client *http.Client, cfg map[string]any, utcDate, adapter string) ([]archive.WorldItemManifest, error) {
	rawURL, _ := cfg["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, fmt.Errorf("%s url missing", adapter)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyFeedBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s status %d", adapter, resp.StatusCode)
	}

	var rss struct {
		Channel struct {
			Title string `xml:"title"`
			Items []struct {
				Title       string `xml:"title"`
				Link        string `xml:"link"`
				Description string `xml:"description"`
				PubDate     string `xml:"pubDate"`
				Category    string `xml:"category"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	var atom struct {
		Title   string `xml:"title"`
		Entries []struct {
			Title     string `xml:"title"`
			Summary   string `xml:"summary"`
			Updated   string `xml:"updated"`
			Published string `xml:"published"`
			Link      struct {
				Href string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}

	var srcName string
	var items []feedItem
	switch {
	case xml.Unmarshal(body, &rss) == nil && len(rss.Channel.Items) > 0:
		srcName = strings.TrimSpace(rss.Channel.Title)
		if srcName == "" {
			srcName = "RSS"
		}
		for _, it := range rss.Channel.Items {
			items = append(items, feedItem{it.Title, it.Link, it.Description, it.PubDate, it.Category})
		}
	case xml.Unmarshal(body, &atom) == nil && len(atom.Entries) > 0:
		srcName = strings.TrimSpace(atom.Title)
		if srcName == "" {
			srcName = "Atom"
		}
		for _, it := range atom.Entries {
			d := it.Published
			if strings.TrimSpace(d) == "" {
				d = it.Updated
			}
			items = append(items, feedItem{it.Title, it.Link.Href, it.Summary, d, ""})
		}
	default:
		return nil, errors.New("unrecognized feed XML")
	}

	loc := LocationFrom(ctx)
	var out []archive.WorldItemManifest
	for _, it := range items {
		hl := strings.TrimSpace(it.title)
		if hl == "" {
			continue
		}
		var timePtr *string
		if when, ok := parseFeedTime(it.date); ok {
			// The captured day is a day in the server's zone (P4-1); item_time stays UTC.
			if when.In(loc).Format("2006-01-02") != utcDate {
				continue
			}
			t := when.Format(time.RFC3339)
			timePtr = &t
		}
		var sumPtr, urlPtr, edPtr *string
		if s := strings.TrimSpace(it.summary); s != "" {
			sumPtr = &s
		}
		if u := strings.TrimSpace(it.link); u != "" {
			urlPtr = &u
		}
		if adapter == "citadelwire" {
			// The source's own label: "DAILY WIRE" -> "daily".
			if f := strings.Fields(strings.ToLower(it.category)); len(f) > 0 {
				ed := f[0]
				edPtr = &ed
			}
		}
		out = append(out, archive.WorldItemManifest{
			ID:         deterministicWorldID(adapter, utcDate, hl),
			ItemTime:   timePtr,
			Adapter:    adapter,
			Edition:    edPtr,
			Topic:      "news",
			Headline:   hl,
			Summary:    sumPtr,
			SourceName: srcName,
			SourceURL:  urlPtr,
		})
	}
	return out, nil
}

var feedZoneOffsets = map[string]int{
	"UTC":  0,
	"GMT":  0,
	"EST":  -5 * 3600,
	"EDT":  -4 * 3600,
	"CST":  -6 * 3600,
	"CDT":  -5 * 3600,
	"MST":  -7 * 3600,
	"MDT":  -6 * 3600,
	"PST":  -8 * 3600,
	"PDT":  -7 * 3600,
	"CET":  1 * 3600,
	"CEST": 2 * 3600,
	"BST":  1 * 3600,
}

// parseFeedTime reads the date formats feeds use (RFC 822/1123 for RSS, RFC 3339
// for Atom) and returns the time in UTC. Common RFC 822 named zones use fixed
// offsets so UTC containers do not misinterpret EST/PST as UTC.
func parseFeedTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC1123Z, time.RFC3339, time.RFC3339Nano,
		"Mon, 2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	if sp := strings.LastIndexByte(s, ' '); sp > 0 {
		zone := s[sp+1:]
		if off, ok := feedZoneOffsets[zone]; ok {
			base := strings.TrimSpace(s[:sp])
			loc := time.FixedZone(zone, off)
			for _, layout := range []string{"Mon, 02 Jan 2006 15:04:05", "Mon, 2 Jan 2006 15:04:05", "02 Jan 2006 15:04:05", "2 Jan 2006 15:04:05"} {
				if t, err := time.ParseInLocation(layout, base, loc); err == nil {
					return t.UTC(), true
				}
			}
		}
	}
	for _, layout := range []string{time.RFC1123, "Mon, 2 Jan 2006 15:04:05 MST"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

type openMeteoAdapter struct{}

func (openMeteoAdapter) Name() string { return "openmeteo" }

func (openMeteoAdapter) Capture(ctx context.Context, client *http.Client, cfg map[string]any, utcDate string) ([]archive.WorldItemManifest, error) {
	rawURL, _ := cfg["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		lat := fmt.Sprint(cfg["latitude"])
		lon := fmt.Sprint(cfg["longitude"])
		if lat == "" || lat == "<nil>" || lon == "" || lon == "<nil>" {
			return nil, errors.New("openmeteo latitude/longitude missing")
		}
		q := url.Values{
			"latitude":  {lat},
			"longitude": {lon},
			"daily":     {"temperature_2m_max,temperature_2m_min,precipitation_sum"},
			"timezone":  {LocationFrom(ctx).String()},
		}
		rawURL = "https://api.open-meteo.com/v1/forecast?" + q.Encode()
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("start_date", utcDate)
	q.Set("end_date", utcDate)
	if q.Get("daily") == "" {
		q.Set("daily", "temperature_2m_max,temperature_2m_min,precipitation_sum")
	}
	if q.Get("timezone") == "" {
		// The local day's high, low and rain (P4-1); a URL that names its own zone keeps it.
		q.Set("timezone", LocationFrom(ctx).String())
	}
	u.RawQuery = q.Encode()
	reqURL := u.String()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyWeatherBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("openmeteo status %d", resp.StatusCode)
	}

	var parsed struct {
		DailyUnits struct {
			TempMax string `json:"temperature_2m_max"`
			TempMin string `json:"temperature_2m_min"`
			Precip  string `json:"precipitation_sum"`
		} `json:"daily_units"`
		Daily struct {
			Time    []string   `json:"time"`
			TempMax []*float64 `json:"temperature_2m_max"`
			TempMin []*float64 `json:"temperature_2m_min"`
			Precip  []*float64 `json:"precipitation_sum"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode openmeteo JSON: %w", err)
	}
	if len(parsed.Daily.Time) == 0 {
		return nil, fmt.Errorf("openmeteo response missing daily time series for %s", utcDate)
	}
	idx := -1
	for i, d := range parsed.Daily.Time {
		if strings.TrimSpace(d) == utcDate {
			idx = i
			break
		}
	}
	if idx < 0 {
		if len(parsed.Daily.Time) == 1 {
			idx = 0
		} else {
			return nil, fmt.Errorf("openmeteo date %s not present in response", utcDate)
		}
	}

	maxUnit := strings.TrimSpace(parsed.DailyUnits.TempMax)
	if maxUnit == "" {
		maxUnit = "°C"
	}
	minUnit := strings.TrimSpace(parsed.DailyUnits.TempMin)
	if minUnit == "" {
		minUnit = maxUnit
	}
	precipUnit := strings.TrimSpace(parsed.DailyUnits.Precip)
	if precipUnit == "" {
		precipUnit = "mm"
	}

	var parts []string
	if idx < len(parsed.Daily.TempMax) && parsed.Daily.TempMax[idx] != nil {
		parts = append(parts, fmt.Sprintf("High %.1f%s", *parsed.Daily.TempMax[idx], maxUnit))
	}
	if idx < len(parsed.Daily.TempMin) && parsed.Daily.TempMin[idx] != nil {
		prefix := "low"
		if len(parts) == 0 {
			prefix = "Low"
		}
		parts = append(parts, fmt.Sprintf("%s %.1f%s", prefix, *parsed.Daily.TempMin[idx], minUnit))
	}
	if idx < len(parsed.Daily.Precip) && parsed.Daily.Precip[idx] != nil {
		prefix := "precipitation"
		if len(parts) == 0 {
			prefix = "Precipitation"
		}
		parts = append(parts, fmt.Sprintf("%s %.1f %s", prefix, *parsed.Daily.Precip[idx], precipUnit))
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("openmeteo response had no daily metrics for %s", utcDate)
	}
	summary := strings.Join(parts, ", ")

	label := "Local weather"
	if l, _ := cfg["label"].(string); strings.TrimSpace(l) != "" {
		label = strings.TrimSpace(l)
	}
	return []archive.WorldItemManifest{{
		ID:         deterministicWorldID("openmeteo", utcDate, label),
		Adapter:    "openmeteo",
		Topic:      "weather",
		Headline:   fmt.Sprintf("%s (%s)", label, utcDate),
		Summary:    &summary,
		SourceName: "Open-Meteo",
		SourceURL:  &reqURL,
	}}, nil
}

type citadelWireAdapter struct{}

func (citadelWireAdapter) Name() string { return "citadelwire" }

func (citadelWireAdapter) Capture(ctx context.Context, client *http.Client, cfg map[string]any, utcDate string) ([]archive.WorldItemManifest, error) {
	rawURL, _ := cfg["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("citadelwire url missing")
	}
	return captureFeed(ctx, client, map[string]any{"url": rawURL}, utcDate, "citadelwire")
}

func deterministicWorldID(adapter, utcDate, headline string) string {
	sum := sha256.Sum256([]byte(adapter + "\x00" + utcDate + "\x00" + headline))
	id, err := uuid.FromBytes(sum[:16])
	if err != nil {
		return hex.EncodeToString(sum[:16])
	}
	return id.String()
}

type locationKey struct{}

// WithLocation returns ctx carrying the time zone a captured day is in
// (PHASE4_PROPOSALS.md P4-1). Without one, a day is a UTC day.
func WithLocation(ctx context.Context, loc *time.Location) context.Context {
	return context.WithValue(ctx, locationKey{}, loc)
}

// LocationFrom returns the zone WithLocation set, or UTC.
func LocationFrom(ctx context.Context) *time.Location {
	if loc, ok := ctx.Value(locationKey{}).(*time.Location); ok && loc != nil {
		return loc
	}
	return time.UTC
}
