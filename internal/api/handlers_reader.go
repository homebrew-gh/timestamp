package api

import (
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/richtext"
)

const (
	readerCSP     = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'self'"
	reader404HTML = "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>Not Found</title></head><body><h1>Not Found</h1><p>Not found.</p><p><a href=\"/\">Return to TimeStamp</a></p></body></html>"
	readerPageCap = 50
)

var (
	readerListTmpl = template.Must(template.New("readerList").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.ArchiveTitle}} — TimeStamp Reader</title>
  <style>
    body{font-family:system-ui,-apple-system,sans-serif;max-width:820px;margin:24px auto;padding:0 16px;line-height:1.5;color:#1a1a1a;background:#fff}
    header{display:flex;justify-content:space-between;align-items:baseline;border-bottom:1px solid #d4d4d4;padding-bottom:10px;margin-bottom:18px}
    article{border:1px solid #e0e0e0;border-radius:6px;padding:12px 14px;margin-bottom:12px;background:#fafafa}
    .meta{color:#555;font-size:0.9em}
    a{color:#1d4ed8}
  </style>
</head>
<body>
  <header>
    <div><h1>{{.ArchiveTitle}}</h1><div class="meta">Fallback Reader (no script)</div></div>
    <nav><a href="/">Shell</a></nav>
  </header>
  {{if not .Entries}}<p class="meta">No visible entries.</p>{{end}}
  {{range .Entries}}
  <article>
    <h2><a href="/read/{{$.Slug}}/{{.ID}}">{{.Heading}}</a></h2>
    <div class="meta">{{.DateSort}} · {{.Visibility}} · {{.Type}} · seal: {{.OTSStatus}}</div>
    {{if .Excerpt}}<p>{{.Excerpt}}</p>{{end}}
  </article>
  {{end}}
  {{if .NextBefore}}
  <p><a href="/read/{{.Slug}}/?before={{.NextBefore}}">Older entries &rarr;</a></p>
  {{end}}
</body>
</html>`))

	readerDetailTmpl = template.Must(template.New("readerDetail").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.Heading}} — TimeStamp Reader</title>
  <style>
    body{font-family:system-ui,-apple-system,sans-serif;max-width:820px;margin:24px auto;padding:0 16px;line-height:1.5;color:#1a1a1a;background:#fff}
    header{display:flex;justify-content:space-between;align-items:baseline;border-bottom:1px solid #d4d4d4;padding-bottom:10px;margin-bottom:18px}
    .box{border:1px solid #e0e0e0;border-radius:6px;padding:12px 14px;margin:14px 0;background:#fafafa}
    .meta{color:#555;font-size:0.9em}
    pre{white-space:pre-wrap;background:#fff;padding:8px;border:1px solid #e0e0e0;border-radius:4px}
    img{max-width:100%;height:auto}
    audio,video{width:100%;margin-top:8px}
    a{color:#1d4ed8}
    .plain{white-space:pre-wrap}
    .rich [data-size="small"]{font-size:.85em}
    .rich [data-size="large"]{font-size:1.25em}
    .rich [data-size="x-large"]{font-size:1.6em}
    .rich blockquote{border-left:3px solid #d4d4d4;margin:8px 0;padding-left:12px;color:#444}
  </style>
</head>
<body>
  <header>
    <div><a href="/read/{{.Slug}}/">&larr; {{.ArchiveTitle}}</a></div>
    <nav><a href="/">Shell</a></nav>
  </header>
  <h1>{{.Heading}}</h1>
  <div class="meta">{{.DateSort}} · {{.Visibility}} · revision {{.Revision}} · author {{.OwnerUsername}}</div>
  <div class="box">
    <strong>Seal:</strong> {{.OTSStatus}}{{if .BTCBlock}} (Bitcoin block {{.BTCBlock}}){{end}}{{if .VerifiedUTC}} · verified {{.VerifiedUTC}}{{end}}
  </div>
  {{if .Encrypted}}
  <div class="box">Client-encrypted entry (ciphertext only).</div>
  {{else}}
  {{if .BodyHTML}}<div class="box rich">{{.BodyHTML}}</div>{{else if .Body}}<div class="box plain">{{.Body}}</div>{{end}}
  {{if .Caption}}<p class="meta">{{.Caption}}</p>{{end}}
  {{range .Media}}
  <div class="box">
    <div class="meta">{{.Kind}} · {{.MIME}}</div>
    {{if eq .Kind "image"}}
      <img src="/api/v1/media/{{.ID}}/{{.ImgKind}}" alt="image">
    {{else if eq .Kind "audio"}}
      <audio controls src="/api/v1/media/{{.ID}}/{{.StreamKind}}">
        {{if .HasVTT}}<track kind="captions" src="/api/v1/media/{{.ID}}/captions.vtt" default>{{end}}
      </audio>
    {{else if eq .Kind "video"}}
      <video controls src="/api/v1/media/{{.ID}}/{{.StreamKind}}">
        {{if .HasVTT}}<track kind="captions" src="/api/v1/media/{{.ID}}/captions.vtt" default>{{end}}
      </video>
    {{else}}
      <a href="/api/v1/media/{{.ID}}/original">Download original</a>
    {{end}}
    {{if .Transcript}}<h3>Transcript</h3><pre>{{.Transcript}}</pre>{{end}}
  </div>
  {{end}}
  {{if .WorldItems}}
  <div class="box">
    <h2>The World That Day ({{.DateSort}})</h2>
    {{range .WorldItems}}
      <p><strong>{{.Headline}}</strong>{{if .Summary}}<br>{{.Summary}}{{end}}</p>
    {{end}}
  </div>
  {{end}}
  {{end}}
</body>
</html>`))
)

func setReaderHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", readerCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Vary", "Authorization, Cookie")
}

func readerWriteNotFound(w http.ResponseWriter) {
	setReaderHeaders(w)
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(reader404HTML))
}

func (s *Server) authenticateReader(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	p, err := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), nil)
	if err != nil {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Vary", "Authorization, Cookie")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return nil, false
	}
	if !p.HasScope("read") {
		setReaderHeaders(w)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><title>Forbidden</title></head><body><p>Forbidden.</p></body></html>"))
		return nil, false
	}
	return p, true
}

func (s *Server) handleReaderList(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateReader(w, r)
	if !ok {
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	acc, err := s.requireArchiveAccess(r.Context(), p, slug)
	if err != nil {
		if errors.Is(err, auth.ErrForbidden) {
			setReaderHeaders(w)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><title>Forbidden</title></head><body><p>Forbidden.</p></body></html>"))
			return
		}
		readerWriteNotFound(w)
		return
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	var sb strings.Builder
	args := make([]any, 0, len(visArgs)+4)
	sb.WriteString(`SELECT e.id, e.entry_type, e.visibility, e.date_sort, e.title, e.body, e.caption, e.ots_status, e.encryption_mode, e.body_format
	                  FROM entries e
	                 WHERE e.archive_id = ? AND `)
	args = append(args, acc.ArchiveID)
	sb.WriteString(visCond)
	args = append(args, visArgs...)

	if before := strings.TrimSpace(r.URL.Query().Get("before")); before != "" {
		if bDate, bID, hasSep := strings.Cut(before, "|"); hasSep && bDate != "" && bID != "" {
			sb.WriteString(` AND (e.date_sort < ? OR (e.date_sort = ? AND e.id < ?))`)
			args = append(args, bDate, bDate, bID)
		} else {
			sb.WriteString(` AND e.date_sort < ?`)
			args = append(args, before)
		}
	}
	sb.WriteString(fmt.Sprintf(` ORDER BY e.date_sort DESC, e.id DESC LIMIT %d`, readerPageCap+1))

	rows, err := s.db.QueryContext(r.Context(), sb.String(), args...)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer rows.Close()

	type rowItem struct {
		ID, Heading, DateSort, Visibility, Type, OTSStatus, Excerpt string
	}
	var items []rowItem
	for rows.Next() {
		var id, typ, vis, dSort, ots, encMode string
		var title, body, caption, bodyFmt sql.NullString
		if rows.Scan(&id, &typ, &vis, &dSort, &title, &body, &caption, &ots, &encMode, &bodyFmt) != nil {
			continue
		}
		heading := dSort
		if encMode != "none" {
			heading = dSort + " (encrypted)"
		} else if title.Valid && strings.TrimSpace(title.String) != "" {
			heading = title.String
		}
		excerpt := ""
		if encMode == "none" {
			plain := archive.SearchableBody(&body.String, viewStr(bodyFmt))
			if body.Valid && strings.TrimSpace(plain) != "" {
				excerpt = strings.TrimSpace(plain)
			} else if caption.Valid && strings.TrimSpace(caption.String) != "" {
				excerpt = strings.TrimSpace(caption.String)
			}
			if r := []rune(excerpt); len(r) > 200 {
				excerpt = string(r[:200]) + "..."
			}
		}
		items = append(items, rowItem{
			ID:         id,
			Heading:    heading,
			DateSort:   dSort,
			Visibility: vis,
			Type:       typ,
			OTSStatus:  ots,
			Excerpt:    excerpt,
		})
	}
	_ = rows.Close()

	nextBefore := ""
	if len(items) > readerPageCap {
		items = items[:readerPageCap]
		last := items[len(items)-1]
		nextBefore = last.DateSort + "|" + last.ID
	}

	setReaderHeaders(w)
	w.WriteHeader(http.StatusOK)
	_ = readerListTmpl.Execute(w, map[string]any{
		"ArchiveTitle": acc.Title,
		"Slug":         acc.Slug,
		"Entries":      items,
		"NextBefore":   nextBefore,
	})
}

func (s *Server) handleReaderEntry(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateReader(w, r)
	if !ok {
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	entryID := strings.TrimSpace(r.PathValue("entryId"))
	acc, err := s.requireArchiveAccess(r.Context(), p, slug)
	if err != nil {
		if errors.Is(err, auth.ErrForbidden) {
			setReaderHeaders(w)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><title>Forbidden</title></head><body><p>Forbidden.</p></body></html>"))
			return
		}
		readerWriteNotFound(w)
		return
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	visCond, visArgs := visibleEntryWhere("e", p, nowStr, "all")
	query := fmt.Sprintf(
		`SELECT e.manifest_relpath, u.username, e.visibility, e.encryption_mode,
		        e.ots_status, e.ots_btc_block, e.ots_verified_utc,
		        e.date_sort, e.title, e.body, e.caption, e.current_revision, e.body_format
		   FROM entries e
		   LEFT JOIN users u ON u.id = e.owner_user_id
		  WHERE e.archive_id = ? AND e.id = ? AND %s`,
		visCond,
	)
	args := append([]any{acc.ArchiveID, entryID}, visArgs...)

	var relpath, vis, encMode, otsStatus, dSort string
	var ownerName, title, body, caption, verifiedUTC, bodyFmt sql.NullString
	var btcBlock sql.NullInt64
	var curRev int
	err = s.db.QueryRowContext(r.Context(), query, args...).Scan(
		&relpath, &ownerName, &vis, &encMode,
		&otsStatus, &btcBlock, &verifiedUTC,
		&dSort, &title, &body, &caption, &curRev, &bodyFmt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		readerWriteNotFound(w)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	type mediaView struct {
		ID, Kind, MIME, ImgKind, StreamKind, Transcript string
		HasVTT                                          bool
	}
	var mediaViews []mediaView

	type worldView struct {
		Headline, Summary string
	}
	var worldViews []worldView

	if encMode == "none" {
		var corrections map[string]string
		absPath := filepath.Join(s.cfg.DataDir, "archives", acc.Slug, filepath.FromSlash(relpath))
		if raw, rErr := os.ReadFile(absPath); rErr == nil {
			var em archive.EntryManifest
			if archive.DecodeJSONUseNumber(raw, &em) == nil {
				corrections = em.TranscriptCorrections
			}
		}

		mRows, mErr := s.db.QueryContext(r.Context(),
			`SELECT id, mime, original_relpath, proxy_relpath, thumb_400_relpath, vtt_relpath, transcript_text
			   FROM media_assets
			  WHERE entry_id = ? ORDER BY rowid ASC`,
			entryID,
		)
		if mErr == nil {
			for mRows.Next() {
				var mid, mimeStr string
				var origRel, proxyRel, t400, vttRel, trText sql.NullString
				if mRows.Scan(&mid, &mimeStr, &origRel, &proxyRel, &t400, &vttRel, &trText) != nil {
					continue
				}
				mk := classifyJobMediaKind(mimeStr, origRel.String)
				if mk == "" {
					mk = "file"
				}
				imgKind := "original"
				if t400.Valid && strings.TrimSpace(t400.String) != "" {
					imgKind = "thumb"
				}
				streamKind := "original"
				if proxyRel.Valid && strings.TrimSpace(proxyRel.String) != "" {
					streamKind = "proxy"
				}
				tr := ""
				if c, ok := corrections[mid]; ok {
					tr = c
				} else if trText.Valid {
					tr = trText.String
				}
				mediaViews = append(mediaViews, mediaView{
					ID:         mid,
					Kind:       mk,
					MIME:       mimeStr,
					ImgKind:    imgKind,
					StreamKind: streamKind,
					Transcript: tr,
					HasVTT:     vttRel.Valid && strings.TrimSpace(vttRel.String) != "",
				})
			}
			_ = mRows.Close()
		}

		wRows, wErr := s.db.QueryContext(r.Context(),
			`SELECT headline, summary FROM world_items WHERE archive_id = ? AND utc_date = ? ORDER BY id ASC`,
			acc.ArchiveID, dSort,
		)
		if wErr == nil {
			for wRows.Next() {
				var hl string
				var sum sql.NullString
				if wRows.Scan(&hl, &sum) == nil {
					worldViews = append(worldViews, worldView{Headline: hl, Summary: sum.String})
				}
			}
			_ = wRows.Close()
		}
	}

	heading := dSort
	if encMode == "none" && title.Valid && strings.TrimSpace(title.String) != "" {
		heading = title.String
	}
	var btcPtr *int64
	if btcBlock.Valid {
		v := btcBlock.Int64
		btcPtr = &v
	}

	// SCHEMA §11.8: a rich body is shown as HTML only when it is valid rich
	// text v1 (the grammar admits nothing executable); anything else, a
	// hand-edited invalid body included, is escaped plain text.
	plainBody := body.String
	var bodyHTML template.HTML
	if bodyFmt.Valid && bodyFmt.String == richtext.FormatHTML && richtext.Validate(body.String) == nil {
		bodyHTML = template.HTML(body.String) // #nosec G203 -- checked against the rich text v1 grammar just above
		plainBody = ""
	}

	setReaderHeaders(w)
	w.WriteHeader(http.StatusOK)
	_ = readerDetailTmpl.Execute(w, map[string]any{
		"Slug":          acc.Slug,
		"ArchiveTitle":  acc.Title,
		"Heading":       heading,
		"DateSort":      dSort,
		"Visibility":    vis,
		"Revision":      curRev,
		"OwnerUsername": ownerName.String,
		"OTSStatus":     otsStatus,
		"BTCBlock":      btcPtr,
		"VerifiedUTC":   verifiedUTC.String,
		"Encrypted":     encMode != "none",
		"Body":          plainBody,
		"BodyHTML":      bodyHTML,
		"Caption":       caption.String,
		"Media":         mediaViews,
		"WorldItems":    worldViews,
	})
}
