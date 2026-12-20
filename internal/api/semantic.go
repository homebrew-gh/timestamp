package api

// Search by meaning (SCHEMA.md §11.10): configuration, the background sync
// that keeps the vector cache in step with entries_fts, and the scoring the
// list and related routes use. Scores are only ever computed for entries the
// caller already passed the visibility filter for.

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/semantic"
)

// embedConfig is one consistent view of the embedding settings.
type embedConfig struct {
	url, model, queryPrefix, docPrefix string
	minScore, margin                   float64
}

func (c embedConfig) modelKey() string { return c.model + "|" + c.docPrefix }

// embedDefaultPrefixes gives the built-in prefixes for known models (§11.10).
func embedDefaultPrefixes(model string) (query, doc string) {
	if strings.Contains(strings.ToLower(model), "nomic-embed-text") {
		return "search_query: ", "search_document: "
	}
	return "", ""
}

func embedConfigFrom(cfg config.Config) embedConfig {
	model := strings.TrimSpace(cfg.EmbedModel)
	if model == "" {
		model = config.DefaultEmbedModel
	}
	q, d := embedDefaultPrefixes(model)
	if cfg.EmbedQueryPrefix != nil {
		q = *cfg.EmbedQueryPrefix
	}
	if cfg.EmbedDocPrefix != nil {
		d = *cfg.EmbedDocPrefix
	}
	floor := config.DefaultEmbedMinScore
	if cfg.EmbedMinScore != nil {
		floor = *cfg.EmbedMinScore
	}
	margin := config.DefaultEmbedMargin
	if cfg.EmbedMargin != nil {
		margin = *cfg.EmbedMargin
	}
	return embedConfig{url: strings.TrimSpace(cfg.EmbedURL), model: model, queryPrefix: q, docPrefix: d, minScore: floor, margin: margin}
}

// SetEmbedding configures the embeddings service for tests (SCHEMA §11.10,
// §10.8): prefixes from the model name, default floor and margin.
func (s *Server) SetEmbedding(rawURL, model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		model = config.DefaultEmbedModel
	}
	q, d := embedDefaultPrefixes(model)
	s.seamMu.Lock()
	s.embed = embedConfig{url: strings.TrimSpace(rawURL), model: model, queryPrefix: q, docPrefix: d, minScore: config.DefaultEmbedMinScore, margin: config.DefaultEmbedMargin}
	s.seamMu.Unlock()
}

// currentEmbedConfig returns the settings and whether search by meaning is
// on: a URL is set and its host is on the admin allowlist (local only).
func (s *Server) currentEmbedConfig() (embedConfig, bool) {
	s.seamMu.RLock()
	c := s.embed
	extra := append([]string(nil), s.allowedLocalHosts...)
	s.seamMu.RUnlock()
	if c.url == "" {
		return c, false
	}
	u, err := semantic.Endpoint(c.url)
	if err != nil {
		return c, false
	}
	allowed := append(append([]string(nil), s.cfg.OutboundAllowedHosts...), extra...)
	return c, embedHostAllowed(u.Hostname(), allowed)
}

// embedHostAllowed: host is listed exactly, or is an IP equal to a listed IP
// or inside a listed CIDR.
func embedHostAllowed(host string, allowed []string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	ip, ipErr := netip.ParseAddr(host)
	for _, entry := range allowed {
		e := strings.ToLower(strings.TrimSpace(entry))
		if e == "" {
			continue
		}
		if e == host {
			return true
		}
		if ipErr != nil {
			continue
		}
		if pfx, err := netip.ParsePrefix(e); err == nil && pfx.Contains(ip.Unmap()) {
			return true
		}
		if a, err := netip.ParseAddr(e); err == nil && a.Unmap() == ip.Unmap() {
			return true
		}
	}
	return false
}

// embedWarnIfNotAllowed logs once at startup when EMBED_URL is set but its
// host isn't on the allowlist (§11.10).
func (s *Server) embedWarnIfNotAllowed() {
	c, ok := s.currentEmbedConfig()
	if c.url != "" && !ok {
		msg := "warning: --embed-url host is not listed in --outbound-allowed-hosts (or the URL is invalid); search by meaning is off"
		s.StartupWarnings = append(s.StartupWarnings, msg)
		fmt.Fprintln(os.Stderr, msg)
	}
}

func (s *Server) embedCachePath() string {
	return filepath.Join(s.cfg.DataDir, "index", "embeddings.db")
}

// embedStoreGet opens the cache on first use. create=false returns nil when
// the file doesn't exist yet.
func (s *Server) embedStoreGet(create bool) (*semantic.Store, error) {
	s.embedStoreMu.Lock()
	defer s.embedStoreMu.Unlock()
	if s.embedStore != nil {
		return s.embedStore, nil
	}
	path := s.embedCachePath()
	if !create {
		if _, err := os.Stat(path); err != nil {
			return nil, nil
		}
	}
	st, err := semantic.OpenStore(path)
	if err != nil {
		return nil, err
	}
	s.embedStore = st
	return st, nil
}

func (s *Server) embedClient(c embedConfig) *semantic.Client {
	pol := s.outboundPolicy(false, semantic.RequestTimeout)
	key := strings.Join(pol.AllowLocalEntries, "\x00")
	s.embedHTTPMu.Lock()
	defer s.embedHTTPMu.Unlock()
	if s.embedHTTP == nil || s.embedHTTPKey != key {
		s.embedHTTP = s.outboundClientWithTimeout(false, semantic.RequestTimeout)
		s.embedHTTPKey = key
	}
	return &semantic.Client{URL: c.url, Model: c.model, HTTP: s.embedHTTP}
}

type embedWork struct {
	entryID, sourceSHA string
	hashes             []string
}

// SyncEmbeddings runs one sync round (SCHEMA §11.10). With search by meaning
// off it does nothing. A failed request ends the round with the fixed error.
func (s *Server) SyncEmbeddings(ctx context.Context) error {
	c, ok := s.currentEmbedConfig()
	if !ok {
		return nil
	}
	s.embedSyncMu.Lock()
	defer s.embedSyncMu.Unlock()

	store, err := s.embedStoreGet(true)
	if err != nil {
		return err
	}
	key := c.modelKey()

	// Eligible text: an entries_fts row (never encrypted, deleted or draft)
	// of an entry that isn't fail-closed. Read it all, then close the rows.
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.entry_id, COALESCE(f.title,''), COALESCE(f.caption,''), COALESCE(f.body,''),
		       COALESCE(f.transcript_text,''), COALESCE(f.location_label,''), COALESCE(f.tags_text,'')
		  FROM entries_fts f
		  JOIN entries e ON e.id = f.entry_id
		 WHERE e.read_only = 0 AND e.deleted_utc IS NULL AND e.encryption_mode = 'none'`)
	if err != nil {
		return err
	}
	texts := map[string]string{}
	var order []string
	for rows.Next() {
		var id, title, caption, body, tr, loc, tags string
		if err := rows.Scan(&id, &title, &caption, &body, &tr, &loc, &tags); err != nil {
			_ = rows.Close()
			return err
		}
		if _, dup := texts[id]; !dup {
			order = append(order, id)
		}
		texts[id] = semantic.SourceText(title, caption, body, tr, loc, tags)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	keep := make(map[string]bool, len(texts))
	for id := range texts {
		keep[id] = true
	}
	if err := store.Prune(ctx, key, keep); err != nil {
		return err
	}
	sources, err := store.Sources(ctx, key)
	if err != nil {
		return err
	}

	client := s.embedClient(c)
	var pending []embedWork
	var batchTexts, batchHashes []string
	queued := map[string]bool{}
	flush := func() error {
		var put map[string][]float32
		if len(batchTexts) > 0 {
			vecs, err := client.Embed(ctx, batchTexts)
			if err != nil {
				fmt.Fprintf(os.Stderr, "embedding error: %v\n", err)
				return semantic.ErrUnavailable
			}
			put = make(map[string][]float32, len(vecs))
			for i, v := range vecs {
				put[batchHashes[i]] = v
			}
			batchTexts, batchHashes = batchTexts[:0], batchHashes[:0]
		}
		if len(pending) == 0 && len(put) == 0 {
			return nil
		}
		// Hold embedWriteMu only for DB re-check + embeddings store write (never across HTTP).
		s.embedWriteMu.Lock()
		defer s.embedWriteMu.Unlock()
		live := make(map[string]bool, len(pending))
		if len(pending) > 0 {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(pending)), ",")
			args := make([]any, len(pending))
			for i, w := range pending {
				args[i] = w.entryID
			}
			lRows, lErr := s.db.QueryContext(ctx,
				`SELECT id FROM entries WHERE id IN (`+placeholders+`) AND read_only = 0 AND deleted_utc IS NULL AND encryption_mode = 'none'`,
				args...,
			)
			if lErr != nil {
				return lErr
			}
			for lRows.Next() {
				var id string
				if lRows.Scan(&id) == nil {
					live[id] = true
				}
			}
			if err := lRows.Err(); err != nil {
				_ = lRows.Close()
				return err
			}
			_ = lRows.Close()
		}
		liveHashes := map[string]bool{}
		var livePending []embedWork
		for _, w := range pending {
			if !live[w.entryID] {
				continue
			}
			livePending = append(livePending, w)
			for _, h := range w.hashes {
				liveHashes[h] = true
			}
		}
		if len(put) > 0 {
			filtered := make(map[string][]float32, len(put))
			for h, v := range put {
				if liveHashes[h] {
					filtered[h] = v
				}
			}
			if len(filtered) > 0 {
				if err := store.PutVectors(ctx, key, filtered); err != nil {
					return err
				}
			}
		}
		for _, w := range livePending {
			if err := store.PutEntry(ctx, key, w.entryID, w.sourceSHA, w.hashes); err != nil {
				return err
			}
		}
		pending = pending[:0]
		return nil
	}

	for _, id := range order {
		text := texts[id]
		sha := semantic.SHA256Hex(text)
		if sources[id] == sha {
			continue
		}
		passages := semantic.Passages(text)
		w := embedWork{entryID: id, sourceSHA: sha}
		for _, p := range passages {
			w.hashes = append(w.hashes, semantic.SHA256Hex(p))
		}
		missing, err := store.Missing(ctx, key, w.hashes)
		if err != nil {
			return err
		}
		missingSet := map[string]bool{}
		for _, h := range missing {
			missingSet[h] = true
		}
		for i, p := range passages {
			h := w.hashes[i]
			if !missingSet[h] || queued[h] {
				continue
			}
			queued[h] = true
			batchTexts = append(batchTexts, c.docPrefix+p)
			batchHashes = append(batchHashes, h)
			if len(batchTexts) == semantic.MaxBatch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		pending = append(pending, w)
	}
	return flush()
}

// StartEmbedder runs a sync round every 10 s until ctx ends (serve only).
func (s *Server) StartEmbedder(ctx context.Context) {
	s.bgWg.Add(1)
	go func() {
		defer s.bgWg.Done()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		failing := false
		for {
			if err := s.SyncEmbeddings(ctx); err != nil {
				if !failing {
					fmt.Fprintf(os.Stderr, "search by meaning: sync failed, will retry: %v\n", err)
				}
				failing = true
			} else {
				failing = false
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// forgetEmbeddings removes an entry's passages and the vectors only it used
// (hard delete, §11.10). Errors are logged; the next sync prunes anyway.
func (s *Server) forgetEmbeddings(ctx context.Context, entryID string) {
	s.embedWriteMu.Lock()
	defer s.embedWriteMu.Unlock()
	store, err := s.embedStoreGet(false)
	if err != nil || store == nil {
		return
	}
	if err := store.Forget(context.WithoutCancel(ctx), []string{entryID}); err != nil {
		fmt.Fprintf(os.Stderr, "search by meaning: forget %s: %v\n", entryID, err)
	}
}

// embedQueryVector embeds a search query with the query prefix. ok is false
// when search by meaning is off or the service fails.
func (s *Server) embedQueryVector(ctx context.Context, query string) (embedConfig, []float32, bool) {
	c, on := s.currentEmbedConfig()
	if !on {
		return c, nil, false
	}
	vecs, err := s.embedClient(c).Embed(ctx, []string{c.queryPrefix + query})
	if err != nil || len(vecs) != 1 {
		if err != nil {
			fmt.Fprintf(os.Stderr, "embedding query error: %v\n", err)
		}
		return c, nil, false
	}
	return c, vecs[0], true
}

// entryVectors returns the cached passage vectors for the current model, or
// nil when there is no cache.
func (s *Server) entryVectors(ctx context.Context, c embedConfig) map[string][][]float32 {
	store, err := s.embedStoreGet(false)
	if err != nil || store == nil {
		return nil
	}
	m, err := store.EntryVectors(ctx, c.modelKey())
	if err != nil {
		fmt.Fprintf(os.Stderr, "search by meaning: read cache: %v\n", err)
		return nil
	}
	return m
}

// Ranked list cursors: base64url of "r:<offset>" (§11.10).
func encodeRankedCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("r:" + strconv.Itoa(offset)))
}

func decodeRankedCursor(raw string) (int, bool) {
	raw2, err := base64.RawURLEncoding.DecodeString(raw)
	b := string(raw2)
	if err != nil || !strings.HasPrefix(b, "r:") {
		return 0, false
	}
	n, err := strconv.Atoi(b[2:])
	if err != nil || n < 0 || n > rankedMax {
		return 0, false
	}
	return n, true
}

// Ranking limits (§11.10).
const (
	rankedPerHalf = 100
	rankedMax     = 200
)
