package semantic

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStorePruneNoOpDoesNotBumpGen(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "emb.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	key := "nomic-embed-text|search_document: "
	if err := st.PutVectors(ctx, key, map[string][]float32{"h1": {1, 0, 0}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutEntry(ctx, key, "e1", "s1", []string{"h1"}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	genBefore := st.gen
	st.mu.Unlock()

	if err := st.Prune(ctx, key, map[string]bool{"e1": true}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	genAfterNoOp := st.gen
	st.mu.Unlock()
	if genAfterNoOp != genBefore {
		t.Fatalf("no-op Prune incremented gen %d -> %d", genBefore, genAfterNoOp)
	}

	if err := st.Prune(ctx, key, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	genAfterDrop := st.gen
	st.mu.Unlock()
	if genAfterDrop == genBefore {
		t.Fatalf("Prune removing entry did not increment gen (stayed %d)", genAfterDrop)
	}
}
