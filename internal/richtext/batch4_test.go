package richtext

import "testing"

func TestPlainTextEmptyBlockquote(t *testing.T) {
	got := PlainText("<blockquote></blockquote>")
	if got != "" {
		t.Fatalf("empty blockquote plain text = %q, want empty string", got)
	}
}
