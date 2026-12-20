package archive

// Sync feed helpers shared by every write path (SCHEMA §12.2).

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/homebrew-gh/timestamp/internal/db"
)

// BumpEntryChangeTx gives entryID a fresh change number inside tx, so the
// sync feed delivers whatever this write changed. Call it in every
// transaction that changes something a client shows for the entry without
// re-indexing it (IndexEntryInTx takes its own number).
func BumpEntryChangeTx(ctx context.Context, tx *sql.Tx, entryID string) error {
	seq, err := db.NextChangeSeq(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE entries SET change_seq = ? WHERE id = ?`, seq, entryID); err != nil {
		return fmt.Errorf("bump change_seq: %w", err)
	}
	return nil
}

// OthersCouldSee reports whether members other than the owner can see an
// entry (SCHEMA §12.2): family or public, and not time-locked at the moment
// that counts, which is deletedUTC for a soft-deleted entry and nowUTC
// otherwise. Times are RFC 3339 UTC strings; "" means none.
func OthersCouldSee(visibility, unlockAtUTC, deletedUTC, nowUTC string) bool {
	if visibility != "family" && visibility != "public" {
		return false
	}
	at := nowUTC
	if deletedUTC != "" {
		at = deletedUTC
	}
	// The same string comparison as the visibility SQL (visibleEntryAccessWhere).
	return unlockAtUTC == "" || unlockAtUTC <= at
}

// RecordRemovalTx writes one entry_removals row with a fresh change number.
func RecordRemovalTx(ctx context.Context, tx *sql.Tx, entryID, archiveID string, ownerUID *string, wasVisibility, reason string, wasLocked, wasAgentHidden bool, removedUTC string) error {
	seq, err := db.NextChangeSeq(ctx, tx)
	if err != nil {
		return err
	}
	locked := 0
	if wasLocked {
		locked = 1
	}
	agentHidden := 0
	if wasAgentHidden {
		agentHidden = 1
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO entry_removals (change_seq, entry_id, archive_id, owner_user_id, was_visibility, reason, removed_utc, was_locked, was_agent_hidden)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		seq, entryID, archiveID, ownerUID, wasVisibility, reason, removedUTC, locked, agentHidden)
	return err
}
