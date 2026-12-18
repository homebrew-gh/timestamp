package semantic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Limits from SCHEMA §11.10.
const (
	MaxBatch       = 16
	MaxDimensions  = 8192
	MaxBodyBytes   = 16 << 20
	RequestTimeout = 60 * time.Second
)

// ErrUnavailable is the only error text people ever see (SCHEMA §11.10, §10.4).
var ErrUnavailable = errors.New("search by meaning unavailable")

// Client calls an OpenAI-compatible POST /v1/embeddings.
type Client struct {
	URL   string
	Model string
	HTTP  *http.Client
}

// Endpoint is the URL requests go to: the base URL, with /v1/embeddings when
// it has no path.
func Endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("embed url must be http(s) with a host")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/embeddings"
	}
	return u, nil
}

// Embed returns one unit-length vector per text, in order. Any malformed
// answer fails the whole batch.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if len(texts) > MaxBatch {
		return nil, fmt.Errorf("batch of %d exceeds %d", len(texts), MaxBatch)
	}
	u, err := Endpoint(c.URL)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"model": c.Model, "input": texts})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBodyBytes {
		return nil, fmt.Errorf("embeddings response over %d bytes", MaxBodyBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embeddings status %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Index     *int      `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("embeddings response: %w", err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, fmt.Errorf("embeddings response has %d vectors for %d inputs", len(parsed.Data), len(texts))
	}
	out := make([][]float32, len(texts))
	dim := -1
	for i, d := range parsed.Data {
		idx := i
		if d.Index != nil {
			idx = *d.Index
		}
		if idx < 0 || idx >= len(texts) || out[idx] != nil {
			return nil, fmt.Errorf("embeddings response index %d invalid or repeated", idx)
		}
		n := len(d.Embedding)
		if n < 1 || n > MaxDimensions || (dim >= 0 && n != dim) {
			return nil, fmt.Errorf("embeddings response vector of %d numbers", n)
		}
		dim = n
		v, ok := Normalize(d.Embedding)
		if !ok {
			return nil, fmt.Errorf("embeddings response vector is not finite or is zero")
		}
		out[idx] = v
	}
	return out, nil
}

// Normalize scales v to unit length as float32. It fails on non-finite
// numbers or a zero vector.
func Normalize(v []float64) ([]float32, bool) {
	var sum float64
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		sum += x * x
	}
	if sum == 0 || math.IsInf(sum, 0) {
		return nil, false
	}
	norm := math.Sqrt(sum)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(x / norm)
	}
	return out, true
}

// Dot is the dot product of two vectors of the same length (cosine for unit
// vectors). Mismatched lengths score 0.
func Dot(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}
