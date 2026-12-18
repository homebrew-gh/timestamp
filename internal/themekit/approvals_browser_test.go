package themekit

// SCHEMA §12.1: the shell's Approvals list. Proposals from agents wait there
// with who made them and why; Approve writes them and Discard drops them.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestShellApprovalsList(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	var inst *Instance
	ctx, consoleErrs := shellPage(t, "", "empty", 1280, 800, func(in *Instance) {
		inst = in
		_, tok, err := in.do("POST", "/api/v1/auth/tokens", map[string]any{
			"kind": "mcp", "label": "Hermes", "archive_ids": []string{"*"},
			"allowed_visibilities": []string{"private", "family"}, "scopes": []string{"read", "draft"},
		})
		if err != nil {
			t.Fatal(err)
		}
		human := in.token
		in.token = tok["token"].(string)
		defer func() { in.token = human }()
		for _, d := range []map[string]any{
			{"record_type": "entry", "note": "From the scanned letter", "content": map[string]any{"type": "text", "visibility": "family", "title": "Rose's letter", "body": "Dear all, the wedding was lovely.",
				"times": map[string]any{"date_about": map[string]any{"date_sort": "1955-06-20"}}}},
			{"record_type": "entity", "note": "Named in the letter", "content": map[string]any{"kind": "person", "name": "Aunt Rose"}},
		} {
			if _, _, err := in.do("POST", "/api/v1/archives/family/drafts", d); err != nil {
				t.Fatal(err)
			}
		}
	})
	btn := `document.getElementById("btn-approvals")`
	if got := evalT[string](t, ctx, btn+`.classList.contains("hidden") ? "hidden" : `+btn+`.textContent`); got != "Approvals (2)" {
		t.Fatalf("Approvals button shows %q, want \"Approvals (2)\"", got)
	}
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-approvals")), chromedp.WaitVisible(chromedp.CSS(`#action-modal .approval-card`))); err != nil {
		t.Fatal(err)
	}
	text := evalT[string](t, ctx, `document.getElementById("action-fields").innerText`)
	for _, want := range []string{"Hermes, an agent", "From the scanned letter", "Rose's letter", "1955-06-20", "Dear all", "Named in the letter", "Aunt Rose"} {
		if !strings.Contains(text, want) {
			t.Errorf("the Approvals list lacks %q:\n%s", want, text)
		}
	}

	// Approve the person, discard the entry.
	click := func(card, action string) {
		t.Helper()
		ok := evalT[bool](t, ctx, `(() => {
			const card = [...document.querySelectorAll("#action-modal .approval-card")].find((c) => c.innerText.includes(`+jsString(card)+`));
			const b = card && [...card.querySelectorAll("button")].find((x) => x.textContent === `+jsString(action)+`);
			if (!b) return false;
			b.click();
			return true;
		})()`)
		if !ok {
			t.Fatalf("no %s button on the %q card", action, card)
		}
		if err := chromedp.Do(ctx, chromedp.Sleep(800*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	click("Aunt Rose", "Approve")
	click("Rose's letter", "Discard")

	_, ents, err := inst.do("GET", "/api/v1/archives/family/entities", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonText(ents), "Aunt Rose") {
		t.Errorf("approving the person didn't create it: %v", ents)
	}
	_, list, err := inst.do("GET", "/api/v1/archives/family/entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := list["entries"].([]any); len(entries) != 0 {
		t.Errorf("discarding the proposed entry wrote %d entries", len(entries))
	}
	_, drafts, err := inst.do("GET", "/api/v1/archives/family/drafts?drafted_by=any", nil)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := drafts["drafts"].([]any); len(d) != 0 {
		t.Errorf("%d proposals still waiting", len(d))
	}
	if n := evalT[int](t, ctx, `document.querySelectorAll("#action-modal .approval-card").length`); n != 0 {
		t.Errorf("%d cards still shown after both were handled", n)
	}
	if !evalT[bool](t, ctx, btn+`.classList.contains("hidden")`) {
		t.Errorf("the Approvals button still shows %q with nothing waiting", evalT[string](t, ctx, btn+`.textContent`))
	}
	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
