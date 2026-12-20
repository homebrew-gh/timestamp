package themekit

// Browser test for the shell's Agent keys screen: Edit access (SCHEMA §11.9)
// opens the key's current access, and saving changes the same key in place.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestShellEditAgentKeyAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	var keyID string
	var in *Instance
	ctx, consoleErrs := shellPage(t, plainTheme, "family", 1280, 800, func(i *Instance) {
		in = i
		code, res, err := in.do("POST", "/api/v1/auth/tokens", map[string]any{
			"kind": "mcp", "label": "Hermes", "scopes": []string{"read"},
			"archive_ids": []string{in.archID}, "allowed_visibilities": []string{"family"},
		})
		if err != nil || code != 201 {
			t.Fatalf("setup: mint key -> %d %v %v", code, res, err)
		}
		keyID, _ = res["id"].(string)
	})
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID("btn-menu")),
		chromedp.WaitVisible(chromedp.ID("btn-agent-keys")),
		chromedp.Click(chromedp.ID("btn-agent-keys")),
		chromedp.WaitVisible(chromedp.CSS(`#action-modal .key-list`)),
	); err != nil {
		t.Fatal(err)
	}
	// The key is listed with an Edit access button.
	clicked := evalT[bool](t, ctx, `(() => { const b = [...document.querySelectorAll("#action-modal .key-list button")].find((x) => x.textContent === "Edit access"); if (!b) return false; b.click(); return true; })()`)
	if !clicked {
		t.Fatal("no Edit access button on the listed key")
	}
	if err := chromedp.Do(ctx, chromedp.Sleep(300*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if title := evalT[string](t, ctx, `document.getElementById("action-title").textContent`); !strings.Contains(title, "Hermes") {
		t.Fatalf("edit modal title = %q, want it to name the key", title)
	}
	// Filled in with the key's current access.
	state := evalT[map[string]bool](t, ctx, `Object.fromEntries([...document.querySelectorAll("#action-fields input[type=checkbox]")].map((c) => [c.value, c.checked]))`)
	if !state["read"] || state["draft"] || state["capture"] || !state["family"] || state["private"] || state["public"] {
		t.Errorf("edit modal does not show the key's current access: %v", state)
	}
	// Grant private and draft, rename, save.
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#action-fields input[value="private"]`)),
		chromedp.Click(chromedp.CSS(`#action-fields input[value="draft"]`)),
		chromedp.SetValue(chromedp.CSS(`#action-fields input:not([type=checkbox])`), "Hermes 2"),
		chromedp.Click(chromedp.ID("action-submit")),
		chromedp.Sleep(800*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if e := evalT[string](t, ctx, `document.getElementById("action-error").textContent`); e != "" {
		t.Fatalf("saving the edit showed an error: %s", e)
	}
	code, list, err := in.do("GET", "/api/v1/auth/tokens", nil)
	if err != nil || code != 200 {
		t.Fatalf("list tokens -> %d %v", code, err)
	}
	b, _ := json.Marshal(list["tokens"])
	var toks []struct {
		ID                  string   `json:"id"`
		Label               string   `json:"label"`
		Scopes              []string `json:"scopes"`
		AllowedVisibilities []string `json:"allowed_visibilities"`
	}
	_ = json.Unmarshal(b, &toks)
	found := false
	for _, tk := range toks {
		if tk.ID != keyID {
			continue
		}
		found = true
		if tk.Label != "Hermes 2" || strings.Join(tk.Scopes, ",") != "read,draft" || strings.Join(tk.AllowedVisibilities, ",") != "private,family" {
			t.Errorf("after saving, the key is %+v; want label Hermes 2, scopes read,draft, visibilities private,family", tk)
		}
	}
	if !found {
		t.Fatal("the edited key is gone: Edit access must change the key in place, not re-issue it")
	}
	// The screen reopens on the list, showing the new name.
	if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.CSS(`#action-modal .key-list`))); err != nil {
		t.Fatal(err)
	}
	if txt := evalT[string](t, ctx, `document.querySelector("#action-modal .key-list").textContent`); !strings.Contains(txt, "Hermes 2") {
		t.Errorf("the key list after saving does not show the new name: %q", txt)
	}
	// The signed-out page's profile check answers 401 before sign-in; anything
	// else on the console is this screen's fault.
	for _, e := range consoleErrs() {
		if strings.Contains(e, "401") && strings.Contains(e, "/api/v1/me/profile") {
			continue
		}
		t.Errorf("console error: %s", e)
	}
}
