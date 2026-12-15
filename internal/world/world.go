package world

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	rawURL, _ := cfg["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("rss url missing")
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
		return nil, fmt.Errorf("rss status %d", resp.StatusCode)
	}

	var rss struct {
		Channel struct {
			Title string `xml:"title"`
			Items []struct {
				Title       string `xml:"title"`
				Link        string `xml:"link"`
				Description string `xml:"description"`
				PubDate     string `xml:"pubDate"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	var atom struct {
		Title   string `xml:"title"`
		Entries []struct {
			Title   string `xml:"title"`
			Summary string `xml:"summary"`
			Updated string `xml:"updated"`
			Link    struct {
				Href string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}

	var out []archive.WorldItemManifest
	if xml.Unmarshal(body, &rss) == nil && len(rss.Channel.Items) > 0 {
		srcName := strings.TrimSpace(rss.Channel.Title)
		if srcName == "" {
			srcName = "RSS"
		}
		for _, it := range rss.Channel.Items {
			hl := strings.TrimSpace(it.Title)
			if hl == "" {
				continue
			}
			var sumPtr, urlPtr *string
			if s := strings.TrimSpace(it.Description); s != "" {
				sumPtr = &s
			}
			if u := strings.TrimSpace(it.Link); u != "" {
				urlPtr = &u
			}
			out = append(out, archive.WorldItemManifest{
				ID:         deterministicWorldID("rss", utcDate, hl),
				Adapter:    "rss",
				Topic:      "news",
				Headline:   hl,
				Summary:    sumPtr,
				SourceName: srcName,
				SourceURL:  urlPtr,
			})
		}
		return out, nil
	}
	if xml.Unmarshal(body, &atom) == nil && len(atom.Entries) > 0 {
		srcName := strings.TrimSpace(atom.Title)
		if srcName == "" {
			srcName = "Atom"
		}
		for _, it := range atom.Entries {
			hl := strings.TrimSpace(it.Title)
			if hl == "" {
				continue
			}
			var sumPtr, urlPtr *string
			if s := strings.TrimSpace(it.Summary); s != "" {
				sumPtr = &s
			}
			if u := strings.TrimSpace(it.Link.Href); u != "" {
				urlPtr = &u
			}
			out = append(out, archive.WorldItemManifest{
				ID:         deterministicWorldID("rss", utcDate, hl),
				Adapter:    "rss",
				Topic:      "news",
				Headline:   hl,
				Summary:    sumPtr,
				SourceName: srcName,
				SourceURL:  urlPtr,
			})
		}
		return out, nil
	}
	return nil, errors.New("unrecognized feed XML")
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
			"timezone":  {"UTC"},
		}
		rawURL = "https://api.open-meteo.com/v1/forecast?" + q.Encode()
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
	body, err := outbound.ReadBodyLimited(resp.Body, outbound.MaxBodyWeatherBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("openmeteo status %d", resp.StatusCode)
	}
	label := "Local weather"
	if l, _ := cfg["label"].(string); strings.TrimSpace(l) != "" {
		label = strings.TrimSpace(l)
	}
	summary := strings.TrimSpace(string(body))
	if len(summary) > 512 {
		summary = summary[:512]
	}
	return []archive.WorldItemManifest{{
		ID:         deterministicWorldID("openmeteo", utcDate, label),
		Adapter:    "openmeteo",
		Topic:      "weather",
		Headline:   fmt.Sprintf("%s (%s)", label, utcDate),
		Summary:    &summary,
		SourceName: "Open-Meteo",
		SourceURL:  &rawURL,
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
	// Reuse RSS parsing when XML, or accept plain JSON item list.
	return rssAdapter{}.Capture(ctx, client, map[string]any{"url": rawURL}, utcDate)
}

func deterministicWorldID(adapter, utcDate, headline string) string {
	sum := sha256.Sum256([]byte(adapter + "\x00" + utcDate + "\x00" + headline))
	id, err := uuid.FromBytes(sum[:16])
	if err != nil {
		return hex.EncodeToString(sum[:16])
	}
	return id.String()
}
