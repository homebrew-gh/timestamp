package semantic

import (
	"slices"
	"testing"
)

func unit(v ...float64) []float32 {
	out, ok := Normalize(v)
	if !ok {
		panic("bad vector")
	}
	return out
}

// TestBestPassageFloorAndMargin: a candidate is kept only at or above the
// absolute floor AND within margin of the best candidate (SCHEMA §11.10), so
// one strong match isn't followed by a tail of weak ones.
func TestBestPassageFloorAndMargin(t *testing.T) {
	q := unit(1, 0)
	vecs := map[string][][]float32{
		"strong": {unit(0, 1), unit(1, 0.1)}, // best passage ~0.995
		"close":  {unit(1, 0.4)},             // ~0.928
		"weak":   {unit(1, 1.2)},             // ~0.640
		"none":   {unit(0, 1)},               // 0
		"novecs": nil,
	}
	cands := []string{"none", "weak", "close", "strong", "novecs"}
	got := BestPassage(q, cands, vecs, 0.5, 0.1, 10)
	var ids []string
	for _, s := range got {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{"strong", "close"}) {
		t.Fatalf("floor 0.5, margin 0.1 -> %v, want [strong close]", ids)
	}
	// Margin 0 or below means no relative cut: the floor alone decides.
	got = BestPassage(q, cands, vecs, 0.5, 0, 10)
	if len(got) != 3 || got[2].ID != "weak" {
		t.Fatalf("floor 0.5, no margin -> %v, want strong, close, weak", got)
	}
	// The absolute floor still applies to the best one.
	if got := BestPassage(q, cands, vecs, 0.999, 0.5, 10); len(got) != 0 {
		t.Fatalf("floor above every score -> %v, want none", got)
	}
	if got := BestPassage(q, cands, vecs, 0, 0, 1); len(got) != 1 || got[0].ID != "strong" {
		t.Fatalf("max 1 -> %v, want [strong]", got)
	}
}

func TestPassagesWindows(t *testing.T) {
	if p := Passages("  a   b\n c "); !slices.Equal(p, []string{"a b c"}) {
		t.Fatalf("short text -> %q", p)
	}
	words := make([]byte, 0)
	for i := 0; i < 450; i++ {
		words = append(words, 'w', ' ')
	}
	p := Passages(string(words))
	// starts 0, 160, 320; the last runs to the end (130 words).
	if len(p) != 3 {
		t.Fatalf("450 words -> %d passages, want 3", len(p))
	}
	if Passages("   ") != nil {
		t.Fatalf("blank text has passages")
	}
}
