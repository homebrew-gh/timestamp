package api

// SCHEMA §11.3: the capture scope. A capture token files new entries into
// the archives and visibilities it was explicitly given, tagged
// agent:<label>, and does nothing else. Each token may file at most
// captureLimitPerDay entries per rolling 24 hours.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/auth"
)

const captureLimitPerDay = 200

var errCaptureLimit = errors.New("capture limit reached")

// isCaptureOnly reports whether p may file only through the capture scope.
func isCaptureOnly(p *auth.Principal) bool {
	return p != nil && !p.HasScope("write") && p.HasScope("capture")
}

// validateCaptureBody refuses fields a capture filing may never set
// (encryption, a time lock), before anything touches disk.
func validateCaptureBody(body []byte, req createEntryPayload) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return auth.ErrInvalidBody
	}
	for _, k := range []string{"encryption", "encryption_mode"} {
		if v, ok := raw[k]; ok && string(v) != "null" && string(v) != `"none"` {
			return fmt.Errorf("%w: capture cannot file encrypted entries", auth.ErrValidation)
		}
	}
	if rawUnlock, ok := raw["unlock"]; ok && strings.TrimSpace(string(rawUnlock)) != "null" {
		var uMap map[string]any
		if err := json.Unmarshal(rawUnlock, &uMap); err != nil || len(uMap) > 0 {
			return fmt.Errorf("%w: capture cannot file time-locked entries", auth.ErrValidation)
		}
	}
	if req.Unlock.AtUTC != nil {
		return fmt.Errorf("%w: capture cannot file time-locked entries", auth.ErrValidation)
	}
	for _, med := range req.Media {
		if med.UploadID == nil || strings.TrimSpace(*med.UploadID) == "" {
			return fmt.Errorf("%w: capture media must be attached by upload_id", auth.ErrValidation)
		}
		if (med.Origin != "" && med.Origin != "local") || med.OriginalRelpath != nil || med.ExternalRef != nil {
			return fmt.Errorf("%w: capture media must be attached by upload_id", auth.ErrValidation)
		}
	}
	if req.Visibility == "after_death" {
		return auth.ErrForbidden
	}
	return nil
}

// reserveCapture holds the capture lock and checks the 24-hour limit for the
// token. The caller files the entry, then calls record (on success) and
// always release.
func (s *Server) reserveCapture(ctx context.Context, tokenID string) (record func(entryID string) error, release func(), err error) {
	s.captureMu.Lock()
	release = s.captureMu.Unlock
	since := s.now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM capture_filings WHERE token_id = ? AND created_utc > ?`, tokenID, since,
	).Scan(&n); err != nil {
		release()
		return nil, nil, err
	}
	if n >= captureLimitPerDay {
		release()
		return nil, nil, errCaptureLimit
	}
	record = func(entryID string) error {
		_, err := s.db.ExecContext(ctx,
			`INSERT INTO capture_filings (token_id, entry_id, created_utc) VALUES (?, ?, ?)`,
			tokenID, entryID, s.now().UTC().Format(time.RFC3339))
		return err
	}
	return record, release, nil
}
