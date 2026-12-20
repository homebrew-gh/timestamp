package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/ots"
)

type otsJobPayload struct {
	EntryID        string `json:"entry_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

func (s *Server) handleJobOTSStamp(ctx context.Context, j jobs.Job) error {
	var p otsJobPayload
	if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil || p.EntryID == "" {
		return jobs.Permanent(errors.New("invalid ots_stamp payload"))
	}
	if !s.cfg.OTSEnabled {
		return nil
	}
	calendars := s.cfg.OTSCalendars
	if len(calendars) == 0 {
		return jobs.Permanent(errors.New("no OTS calendars configured"))
	}

	var archiveSlug, relpath, curSHA, encMode string
	var delUTC sql.NullString
	var readOnly int
	err := s.db.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath, e.manifest_sha256, e.encryption_mode, e.deleted_utc, e.read_only
		   FROM entries e
		   JOIN archives a ON a.id = e.archive_id
		  WHERE e.id = ?`,
		p.EntryID,
	).Scan(&archiveSlug, &relpath, &curSHA, &encMode, &delUTC, &readOnly)
	if errors.Is(err, sql.ErrNoRows) || delUTC.Valid || encMode != "none" || readOnly != 0 {
		return nil
	}
	if err != nil {
		return jobs.Transient(err)
	}
	if p.ManifestSHA256 != "" && curSHA != p.ManifestSHA256 {
		return nil
	}
	digBytes, err := hex.DecodeString(curSHA)
	if err != nil || len(digBytes) != sha256.Size {
		return jobs.Permanent(errors.New("invalid manifest sha256"))
	}
	var dig [32]byte
	copy(dig[:], digBytes)

	archDir := filepath.Join(s.cfg.DataDir, "archives", archiveSlug)
	entryManifestAbs, err := archive.SafeJoinInside(archDir, filepath.FromSlash(relpath))
	if err != nil {
		return jobs.Permanent(err)
	}
	entryDir := filepath.Dir(entryManifestAbs)

	_, rawOTS, err := ots.Stamp(ctx, s.OutboundClient(false), calendars, dig)
	if err != nil {
		return jobs.Transient(err)
	}

	return s.commitOTSState(ctx, j.ID, p.EntryID, archDir, entryDir, curSHA, "pending", nil, nil, rawOTS)
}

func (s *Server) handleJobOTSUpgrade(ctx context.Context, j jobs.Job) error {
	var p otsJobPayload
	if err := json.Unmarshal([]byte(j.PayloadJSON), &p); err != nil || p.EntryID == "" {
		return jobs.Permanent(errors.New("invalid ots_upgrade payload"))
	}
	if !s.cfg.OTSEnabled {
		return nil
	}

	var archiveSlug, relpath, curSHA, encMode, otsStatus string
	var delUTC sql.NullString
	var readOnly int
	err := s.db.QueryRowContext(ctx,
		`SELECT a.slug, e.manifest_relpath, e.manifest_sha256, e.encryption_mode, e.ots_status, e.deleted_utc, e.read_only
		   FROM entries e
		   JOIN archives a ON a.id = e.archive_id
		  WHERE e.id = ?`,
		p.EntryID,
	).Scan(&archiveSlug, &relpath, &curSHA, &encMode, &otsStatus, &delUTC, &readOnly)
	if errors.Is(err, sql.ErrNoRows) || delUTC.Valid || encMode != "none" || readOnly != 0 || otsStatus != "pending" {
		return nil
	}
	if err != nil {
		return jobs.Transient(err)
	}
	if p.ManifestSHA256 != "" && curSHA != p.ManifestSHA256 {
		return nil
	}

	archDir := filepath.Join(s.cfg.DataDir, "archives", archiveSlug)
	entryManifestAbs, err := archive.SafeJoinInside(archDir, filepath.FromSlash(relpath))
	if err != nil {
		return jobs.Permanent(err)
	}
	entryDir := filepath.Dir(entryManifestAbs)
	otsAbs := filepath.Join(entryDir, "entry.json.ots")
	rawOTS, err := os.ReadFile(otsAbs)
	if err != nil {
		return jobs.Permanent(err)
	}
	parsedOTS, pErr := ots.Parse(rawOTS)
	if pErr != nil {
		return jobs.Permanent(pErr)
	}
	if hex.EncodeToString(parsedOTS.Digest[:]) != curSHA {
		return jobs.Permanent(errors.New("ots proof digest does not match current manifest"))
	}

	upgraded, block, changed, err := ots.Upgrade(ctx, s.OutboundClient(false), rawOTS)
	if err != nil {
		if errors.Is(err, ots.ErrNotUpgradedYet) {
			if createdAt, pErr := time.Parse(time.RFC3339, j.CreatedUTC); pErr == nil {
				if s.now().UTC().Sub(createdAt) >= 7*24*time.Hour {
					return jobs.Permanent(errors.New("not anchored after 7 days"))
				}
			}
			return jobs.Defer(time.Hour, "waiting for Bitcoin confirmation")
		}
		if errors.Is(err, ots.ErrInvalidOTS) {
			return jobs.Permanent(err)
		}
		return jobs.Transient(err)
	}
	if block == nil && !changed {
		return jobs.Defer(time.Hour, "waiting for Bitcoin confirmation")
	}
	verStr := s.now().UTC().Format(time.RFC3339)
	return s.commitOTSState(ctx, j.ID, p.EntryID, archDir, entryDir, curSHA, "verified", block, &verStr, upgraded)
}

func (s *Server) commitOTSState(
	ctx context.Context,
	jobID, entryID, archDir, entryDir, expectedSHA, status string,
	btcBlock *int64,
	verifiedUTC *string,
	otsBytes []byte,
) error {
	defer s.locker.Lock(entryID)()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return jobs.Transient(err)
	}
	defer func() { _ = tx.Rollback() }()

	if !s.worker.VerifyLeaseTx(ctx, tx, jobID) {
		return jobs.ErrLeaseLost
	}

	var curSHA, encMode string
	var delUTC sql.NullString
	var readOnly, curRev int
	err = tx.QueryRowContext(ctx,
		`SELECT manifest_sha256, encryption_mode, deleted_utc, read_only, current_revision FROM entries WHERE id = ?`,
		entryID,
	).Scan(&curSHA, &encMode, &delUTC, &readOnly, &curRev)
	if err != nil || delUTC.Valid || encMode != "none" || readOnly != 0 || curSHA != expectedSHA {
		if fErr := s.worker.FinishFencedDoneTx(ctx, tx, jobID); fErr != nil {
			return fErr
		}
		return tx.Commit()
	}

	otsPath := filepath.Join(entryDir, "entry.json.ots")
	statePath := filepath.Join(entryDir, "entry.state.json")
	prevOTS, prevOTSErr := os.ReadFile(otsPath)
	hadPrevOTS := prevOTSErr == nil
	prevState, prevStateErr := os.ReadFile(statePath)
	hadPrevState := prevStateErr == nil

	rollbackDisk := func() {
		if hadPrevOTS {
			_ = archive.WriteFileAtomic(otsPath, prevOTS, 0o644)
		} else {
			_ = os.Remove(otsPath)
		}
		if hadPrevState {
			_ = archive.WriteFileAtomic(statePath, prevState, 0o644)
		}
	}

	if err := archive.WriteFileAtomic(otsPath, otsBytes, 0o644); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	proofRel := "entry.json.ots"
	if err := archive.UpdateEntryStateAtomic(nil, entryDir, entryID, func(st *archive.EntryState) error {
		st.OTS = archive.OTSState{
			Status:        status,
			StampedSHA256: expectedSHA,
			ProofRelpath:  &proofRel,
			BTCBlock:      btcBlock,
			VerifiedUTC:   verifiedUTC,
		}
		return nil
	}); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE entries SET ots_status = ?, ots_btc_block = ?, ots_verified_utc = ? WHERE id = ?`,
		status, btcBlock, verifiedUTC, entryID,
	); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	dbOTSRel, rErr := archive.RelSlash(archDir, otsPath)
	if rErr != nil || dbOTSRel == "" {
		dbOTSRel = proofRel
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE entry_revisions SET ots_proof_relpath = ? WHERE entry_id = ? AND version = ?`,
		dbOTSRel, entryID, curRev,
	); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	if err := archive.BumpEntryChangeTx(ctx, tx, entryID); err != nil { // the seal shows in the feed (SCHEMA §12.2)
		rollbackDisk()
		return jobs.Transient(err)
	}
	if status == "pending" {
		nowStr := s.now().UTC().Format(time.RFC3339)
		_, _ = tx.ExecContext(ctx,
			`INSERT INTO jobs (id, kind, dedupe_key, payload_json, status, attempts, max_attempts, run_after_utc, created_utc)
			 VALUES (?, 'ots_upgrade', ?, ?, 'queued', 0, 10, ?, ?) ON CONFLICT DO NOTHING`,
			uuid.NewString(), "ots_upgrade:"+entryID+":"+expectedSHA, fmt.Sprintf(`{"entry_id":%q,"manifest_sha256":%q}`, entryID, expectedSHA), nowStr, nowStr,
		)
	}
	if err := s.worker.FinishFencedDoneTx(ctx, tx, jobID); err != nil {
		rollbackDisk()
		return err
	}
	if err := tx.Commit(); err != nil {
		rollbackDisk()
		return jobs.Transient(err)
	}
	return nil
}
