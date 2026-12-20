package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/notify"
	"github.com/homebrew-gh/timestamp/internal/secrets"
)

type notificationChannelView struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"`
	Label          string   `json:"label"`
	Events         []string `json:"events"`
	Enabled        bool     `json:"enabled"`
	NeedsReentry   bool     `json:"needs_reentry"`
	VerifiedUTC    *string  `json:"verified_utc"`
	LastSuccessUTC *string  `json:"last_success_utc"`
	LastError      *string  `json:"last_error"`
	CreatedUTC     string   `json:"created_utc"`
}

func (s *Server) handleListNotificationChannels(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	rows, err := s.db.QueryContext(r.Context(),
		`SELECT id, kind, label, config_json, events_json, enabled, verified_utc, last_success_utc, last_error, created_utc
		   FROM notification_channels WHERE user_id = ? ORDER BY created_utc DESC, id ASC`,
		p.UserID,
	)
	if err != nil {
		s.writeError(w, err)
		return
	}
	type rawChan struct {
		view    notificationChannelView
		cfgJSON string
	}
	var rawList []rawChan
	for rows.Next() {
		var rc rawChan
		var evJSON string
		var enabledInt int
		var verUTC, okUTC, lastErr sql.NullString
		if err := rows.Scan(&rc.view.ID, &rc.view.Kind, &rc.view.Label, &rc.cfgJSON, &evJSON, &enabledInt, &verUTC, &okUTC, &lastErr, &rc.view.CreatedUTC); err != nil {
			_ = rows.Close()
			s.writeError(w, err)
			return
		}
		rc.view.Enabled = enabledInt == 1
		if verUTC.Valid {
			rc.view.VerifiedUTC = &verUTC.String
		}
		if okUTC.Valid {
			rc.view.LastSuccessUTC = &okUTC.String
		}
		if lastErr.Valid {
			rc.view.LastError = &lastErr.String
		}
		_ = json.Unmarshal([]byte(evJSON), &rc.view.Events)
		if rc.view.Events == nil {
			rc.view.Events = []string{}
		}
		rawList = append(rawList, rc)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		s.writeError(w, err)
		return
	}
	_ = rows.Close()

	keys := s.currentDerivedKeys()
	out := make([]notificationChannelView, len(rawList))
	for i, rc := range rawList {
		aad := secrets.ChannelAAD(rc.view.ID, p.UserID, rc.view.Kind)
		pt, _, decErr := secrets.OpenChannelJSON(keys, aad, rc.cfgJSON)
		for j := range pt {
			pt[j] = 0
		}
		rc.view.NeedsReentry = decErr != nil
		out[i] = rc.view
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"channels": out})
}

func parseChannelRequest(body []byte) (kind, label string, cfg notify.ChannelConfig, events []string, enabled *bool, err error) {
	var raw struct {
		Kind    string                `json:"kind"`
		Label   string                `json:"label"`
		URL     string                `json:"url"`
		Address string                `json:"address"`
		Pubkey  string                `json:"pubkey"`
		Config  *notify.ChannelConfig `json:"config"`
		Events  []string              `json:"events"`
		Enabled *bool                 `json:"enabled"`
	}
	if err = decodeJSON(body, &raw); err != nil {
		return "", "", cfg, nil, nil, err
	}
	kind = strings.TrimSpace(raw.Kind)
	label = strings.TrimSpace(raw.Label)
	if label == "" {
		label = kind
	}
	if raw.Config != nil {
		cfg = *raw.Config
	}
	if strings.TrimSpace(raw.URL) != "" {
		cfg.URL = strings.TrimSpace(raw.URL)
	}
	if strings.TrimSpace(raw.Address) != "" {
		cfg.Address = strings.TrimSpace(raw.Address)
	}
	if strings.TrimSpace(raw.Pubkey) != "" {
		cfg.Pubkey = strings.TrimSpace(raw.Pubkey)
	}
	events = raw.Events
	if len(events) == 0 {
		events = []string{"legacy", "backup_failure"}
	}
	return kind, label, cfg, events, raw.Enabled, nil
}

func (s *Server) handleCreateNotificationChannel(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	kind, label, cfg, events, enabledPtr, err := parseChannelRequest(body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := notify.ValidateChannel(kind, cfg); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if s.keyRing == nil || s.keyRing.Current == nil {
		s.writeError(w, errors.New("server key unavailable"))
		return
	}

	id := uuid.NewString()
	nowStr := s.now().UTC().Format(time.RFC3339)
	plainCfg, _ := json.Marshal(cfg)
	sealedCfg, err := secrets.SealChannelJSON(s.keyRing.Current, secrets.ChannelAAD(id, p.UserID, kind), plainCfg)
	for i := range plainCfg {
		plainCfg[i] = 0
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	eventsJSON, _ := json.Marshal(events)
	enabled := true
	if enabledPtr != nil {
		enabled = *enabledPtr
	}
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO notification_channels (id, user_id, kind, label, config_json, events_json, enabled, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, p.UserID, kind, label, sealedCfg, string(eventsJSON), enabledInt, nowStr,
	); err != nil {
		s.writeError(w, err)
		return
	}
	if err := enqueueNotifyJobTx(r.Context(), tx, id, p.UserID, "TimeStamp verification", "Your TimeStamp notification channel has been verified.", nowStr); err != nil {
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}

	s.writeJSON(w, http.StatusCreated, notificationChannelView{
		ID:         id,
		Kind:       kind,
		Label:      label,
		Events:     events,
		Enabled:    enabled,
		CreatedUTC: nowStr,
	})
}

func (s *Server) handleUpdateNotificationChannel(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	kindReq, labelReq, cfgReq, eventsReq, enabledPtr, err := parseChannelRequest(body)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if s.keyRing == nil || s.keyRing.Current == nil {
		s.writeError(w, errors.New("server key unavailable"))
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		s.writeError(w, err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var curKind, curLabel, curCfg, curEvents, createdUTC string
	var enabledInt int
	var verUTC, okUTC, lastErr sql.NullString
	err = tx.QueryRowContext(r.Context(),
		`SELECT kind, label, config_json, events_json, enabled, verified_utc, last_success_utc, last_error, created_utc
		   FROM notification_channels WHERE id = ? AND user_id = ?`,
		id, p.UserID,
	).Scan(&curKind, &curLabel, &curCfg, &curEvents, &enabledInt, &verUTC, &okUTC, &lastErr, &createdUTC)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}

	newKind := curKind
	if kindReq != "" {
		newKind = kindReq
	}
	newLabel := curLabel
	if labelReq != "" {
		newLabel = labelReq
	}
	hasCfgInput := cfgReq.URL != "" || cfgReq.Address != "" || cfgReq.Pubkey != ""
	var newCfgSealed string
	needsReentry := false
	if hasCfgInput {
		if err := notify.ValidateChannel(newKind, cfgReq); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		plainCfg, _ := json.Marshal(cfgReq)
		newCfgSealed, err = secrets.SealChannelJSON(s.keyRing.Current, secrets.ChannelAAD(id, p.UserID, newKind), plainCfg)
		for i := range plainCfg {
			plainCfg[i] = 0
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
	} else {
		oldAAD := secrets.ChannelAAD(id, p.UserID, curKind)
		pt, _, decErr := secrets.OpenChannelJSON(s.currentDerivedKeys(), oldAAD, curCfg)
		if decErr != nil {
			if newKind != curKind {
				s.writeJSON(w, http.StatusConflict, map[string]any{"error": "channel needs re-entry before changing kind"})
				return
			}
			newCfgSealed = curCfg
			needsReentry = true
		} else {
			if newKind != curKind {
				var oldCfg notify.ChannelConfig
				if err := json.Unmarshal(pt, &oldCfg); err != nil {
					for i := range pt {
						pt[i] = 0
					}
					s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": "existing channel config is incompatible with new kind"})
					return
				}
				if err := notify.ValidateChannel(newKind, oldCfg); err != nil {
					for i := range pt {
						pt[i] = 0
					}
					s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
					return
				}
			}
			newCfgSealed, err = secrets.SealChannelJSON(s.keyRing.Current, secrets.ChannelAAD(id, p.UserID, newKind), pt)
			for i := range pt {
				pt[i] = 0
			}
			if err != nil {
				s.writeError(w, err)
				return
			}
		}
	}

	resetVerified := hasCfgInput || newKind != curKind
	events := eventsReq
	eventsJSON := curEvents
	if len(eventsReq) > 0 {
		b, _ := json.Marshal(eventsReq)
		eventsJSON = string(b)
	} else {
		_ = json.Unmarshal([]byte(curEvents), &events)
	}
	if enabledPtr != nil {
		if *enabledPtr {
			enabledInt = 1
		} else {
			enabledInt = 0
		}
	}

	if resetVerified {
		_, err = tx.ExecContext(r.Context(),
			`UPDATE notification_channels
			    SET kind = ?, label = ?, config_json = ?, events_json = ?, enabled = ?, verified_utc = NULL
			  WHERE id = ? AND user_id = ?`,
			newKind, newLabel, newCfgSealed, eventsJSON, enabledInt, id, p.UserID,
		)
		verUTC = sql.NullString{}
	} else {
		_, err = tx.ExecContext(r.Context(),
			`UPDATE notification_channels
			    SET kind = ?, label = ?, config_json = ?, events_json = ?, enabled = ?
			  WHERE id = ? AND user_id = ?`,
			newKind, newLabel, newCfgSealed, eventsJSON, enabledInt, id, p.UserID,
		)
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.writeError(w, err)
		return
	}

	view := notificationChannelView{
		ID:           id,
		Kind:         newKind,
		Label:        newLabel,
		Events:       events,
		Enabled:      enabledInt == 1,
		NeedsReentry: needsReentry,
		CreatedUTC:   createdUTC,
	}
	if verUTC.Valid {
		view.VerifiedUTC = &verUTC.String
	}
	if okUTC.Valid {
		view.LastSuccessUTC = &okUTC.String
	}
	if lastErr.Valid {
		view.LastError = &lastErr.String
	}
	s.writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleDeleteNotificationChannel(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM notification_channels WHERE id = ? AND user_id = ?`, id, p.UserID)
	if err != nil {
		s.writeError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTestNotificationChannel(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	var exists int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM notification_channels WHERE id = ? AND user_id = ?`, id, p.UserID).Scan(&exists); err != nil || exists == 0 {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	nowStr := s.now().UTC().Format(time.RFC3339)
	if err := enqueueNotifyJobDB(r.Context(), s.db, id, p.UserID, "TimeStamp test notification", "This is a test notification from TimeStamp.", nowStr); err != nil {
		s.writeError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued"})
}

type notifyJobPayload struct {
	ChannelID string `json:"channel_id"`
	UserID    string `json:"user_id"`
	Subject   string `json:"subject"`
	Body      string `json:"body"`
}

func enqueueNotifyJobTx(ctx context.Context, tx *sql.Tx, channelID, userID, subject, body, nowStr string) error {
	p, _ := json.Marshal(notifyJobPayload{ChannelID: channelID, UserID: userID, Subject: subject, Body: body})
	_, err := tx.ExecContext(ctx,
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'notify', ?, 'queued', 0, 1, ?, ?)`,
		uuid.NewString(), string(p), nowStr, nowStr,
	)
	return err
}

func enqueueNotifyJobDB(ctx context.Context, db *sql.DB, channelID, userID, subject, body, nowStr string) error {
	p, _ := json.Marshal(notifyJobPayload{ChannelID: channelID, UserID: userID, Subject: subject, Body: body})
	_, err := db.ExecContext(ctx,
		`INSERT INTO jobs (id, kind, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
		 VALUES (?, 'notify', ?, 'queued', 0, 1, ?, ?)`,
		uuid.NewString(), string(p), nowStr, nowStr,
	)
	return err
}

func (s *Server) handleJobNotify(ctx context.Context, j jobs.Job) error {
	var p notifyJobPayload
	if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil || p.ChannelID == "" || p.UserID == "" {
		return jobs.Permanent(errors.New("invalid notify payload"))
	}

	var kind, cfgSealed string
	var enabled int
	err := s.db.QueryRowContext(ctx,
		`SELECT kind, config_json, enabled FROM notification_channels WHERE id = ? AND user_id = ?`,
		p.ChannelID, p.UserID,
	).Scan(&kind, &cfgSealed, &enabled)
	if errors.Is(err, sql.ErrNoRows) || enabled == 0 {
		return nil
	}
	if err != nil {
		return jobs.Transient(err)
	}

	failChannel := func(internalErr error) error {
		fmt.Fprintf(os.Stderr, "notification delivery error (channel=%s kind=%s): %s\n", p.ChannelID, kind, sanitizeOutboundErr(internalErr))
		_, _ = s.db.ExecContext(ctx,
			`UPDATE notification_channels SET last_error = ? WHERE id = ? AND user_id = ?`,
			notify.DeliveryFailedMessage, p.ChannelID, p.UserID,
		)
		return jobs.Permanent(errors.New(notify.DeliveryFailedMessage))
	}

	pt, _, decErr := secrets.OpenChannelJSON(s.currentDerivedKeys(), secrets.ChannelAAD(p.ChannelID, p.UserID, kind), cfgSealed)
	if decErr != nil {
		return failChannel(decErr)
	}
	var cfg notify.ChannelConfig
	unmErr := json.Unmarshal(pt, &cfg)
	for i := range pt {
		pt[i] = 0
	}
	if unmErr != nil {
		return failChannel(unmErr)
	}

	var deliverErr error
	switch kind {
	case "email":
		_, capped, err := s.sendEmailWithCap(cfg.Address, p.Subject, p.Body)
		if err != nil {
			deliverErr = err
		} else if capped {
			deliverErr = errors.New("email send cap exceeded")
		}
	case "webhook", "shoutrrr":
		deliverErr = notify.DeliverHTTP(ctx, s.OutboundClient(true), kind, cfg, p.Subject, p.Body)
	case "nostr_dm":
		deliverErr = errors.New("nostr relay delivery unavailable")
	default:
		deliverErr = errors.New("unknown channel kind")
	}

	if deliverErr != nil {
		return failChannel(deliverErr)
	}

	nowStr := s.now().UTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx,
		`UPDATE notification_channels
		    SET verified_utc = COALESCE(verified_utc, ?),
		        last_success_utc = ?,
		        last_error = NULL
		  WHERE id = ? AND user_id = ?`,
		nowStr, nowStr, p.ChannelID, p.UserID,
	)
	return err
}

// sanitizeOutboundErr strips URLs from *url.Error so bot tokens, query tokens,
// and webhook secrets embedded in request URLs are never written to logs (Rule 24).
func sanitizeOutboundErr(err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Sprintf("%s: %v", ue.Op, ue.Err)
	}
	return err.Error()
}

// disableEncryptedNostrDMChannelsTx decrypts and disables any enabled nostr_dm
// notification channels targeting a removed Nostr key (SCHEMA §7).
func (s *Server) disableEncryptedNostrDMChannelsTx(ctx context.Context, tx *sql.Tx, userID, pubkeyHex, npub string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, config_json FROM notification_channels WHERE user_id = ? AND kind = 'nostr_dm' AND enabled = 1`,
		userID,
	)
	if err != nil {
		return err
	}
	type chRow struct {
		id, cfg string
	}
	var list []chRow
	for rows.Next() {
		var r chRow
		if err := rows.Scan(&r.id, &r.cfg); err != nil {
			_ = rows.Close()
			return err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	keys := s.currentDerivedKeys()
	targetHex := strings.ToLower(strings.TrimSpace(pubkeyHex))
	targetNpub := strings.ToLower(strings.TrimSpace(npub))
	matchesTarget := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return false
		}
		if norm, err := auth.NormalizePubkey(raw); err == nil && norm == targetHex {
			return true
		}
		low := strings.ToLower(raw)
		return low == targetHex || (targetNpub != "" && low == targetNpub)
	}
	for _, r := range list {
		var plain []byte
		if pt, _, decErr := secrets.OpenChannelJSON(keys, secrets.ChannelAAD(r.id, userID, "nostr_dm"), r.cfg); decErr == nil {
			plain = pt
		} else {
			plain = []byte(r.cfg)
		}
		var cfg notify.ChannelConfig
		err := json.Unmarshal(plain, &cfg)
		for i := range plain {
			if len(plain) != len(r.cfg) || plain[i] != r.cfg[i] {
				plain[i] = 0
			}
		}
		if err != nil {
			continue
		}
		if matchesTarget(cfg.Pubkey) || matchesTarget(cfg.Address) {
			if _, err := tx.ExecContext(ctx,
				`UPDATE notification_channels SET enabled = 0 WHERE id = ? AND user_id = ?`,
				r.id, userID,
			); err != nil {
				return err
			}
		}
	}
	return nil
}
