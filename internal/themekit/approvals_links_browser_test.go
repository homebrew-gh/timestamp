package themekit

// SCHEMA §12.4: link and edit proposals in the shell's Approvals list show
// the records by their titles, from the person's own cards.

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestShellApprovalsShowLinksAndEdits(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	var inst *Instance
	var entID, evID string
	ctx, consoleErrs := shellPage(t, "", "empty", 1280, 800, func(in *Instance) {
		inst = in
		_, ent, err := in.do("POST", "/api/v1/archives/family/entities", map[string]any{"kind": "person", "name": "Grandpa Arthur"})
		if err != nil {
			t.Fatal(err)
		}
		_, ev, err := in.do("POST", "/api/v1/archives/family/shared-events", map[string]any{"title": "Landing night", "date_sort": "1969-07-20"})
		if err != nil {
			t.Fatal(err)
		}
		entID, evID = ent["id"].(string), ev["id"].(string)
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
			{"record_type": "link", "note": "He watched it", "content": map[string]any{"from_ref": "timestamp:entity:" + entID, "to_ref": "timestamp:event:" + evID, "relation": "about"}},
			{"record_type": "entity", "target_id": entID, "note": "Full name from the census", "content": map[string]any{"name": "Arthur Doyle"}},
		} {
			if code, res, err := in.do("POST", "/api/v1/archives/family/drafts", d); err != nil || code != 201 {
				t.Fatalf("propose %v -> %d %v %v", d["record_type"], code, res, err)
			}
		}
	})
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("btn-approvals")), chromedp.WaitVisible(chromedp.CSS(`#action-modal .approval-card`))); err != nil {
		t.Fatal(err)
	}
	text := evalT[string](t, ctx, `document.getElementById("action-fields").innerText`)
	for _, want := range []string{"Link: Grandpa Arthur → Landing night (about)", "He watched it", "Change to Grandpa Arthur: name", "Arthur Doyle", "Full name from the census"} {
		if !strings.Contains(text, want) {
			t.Errorf("[§12.4] the Approvals list lacks %q:\n%s", want, text)
		}
	}
	ok := evalT[bool](t, ctx, `(() => {
		const card = [...document.querySelectorAll("#action-modal .approval-card")].find((c) => c.innerText.includes("Link: "));
		const b = card && [...card.querySelectorAll("button")].find((x) => x.textContent === "Approve");
		if (!b) return false;
		b.click();
		return true;
	})()`)
	if !ok {
		t.Fatal("no Approve button on the link card")
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(800*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, links, err := inst.do("GET", "/api/v1/links?"+url.Values{"ref": {"timestamp:entity:" + entID}}.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonText(links), "timestamp:event:"+evID) {
		t.Errorf("[§12.4] approving the link didn't write it: %v", links)
	}
	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}
