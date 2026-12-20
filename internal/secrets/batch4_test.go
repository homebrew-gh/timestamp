package secrets

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestCollectUsedKIDsPropagatesDBError(t *testing.T) {
	d, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := collectUsedKIDs(d); err == nil {
		t.Fatalf("expected collectUsedKIDs to return error when credentials table is missing")
	}
}
