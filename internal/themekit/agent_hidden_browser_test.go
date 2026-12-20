package themekit

// SCHEMA §12.5: the New entry and Edit Entry screens offer the owner a
// "Hide from AI agents" checkbox, and what it says is what gets saved.

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestShellHideFromAgentsCheckbox(t *testing.T) {
	if testing.Short() {
		t.Skip("browser check skipped in -short mode")
	}
	dir := writeTheme(t, map[string]string{
		"theme.json": `{"id": "acts", "name": "Acts", "version": "1.0.0", "api": 1, "entry": "index.html"}`,
		"index.html": `<!doctype html><p>acts</p>`,
	})
	var inst *Instance
	ctx, consoleErrs := shellPageWith(t, dir, "empty", 1280, 800, func(in *Instance) { inst = in }, inProcessFrames...)
	action := func(args string) {
		t.Helper()
		frameEval[bool](t, ctx, `(parent.postMessage({v: 1, id: "a", op: "action", args: `+args+`}, "*"), true)`)
		if err := chromedp.Do(ctx, chromedp.WaitVisible(chromedp.ID("agent-hidden"))); err != nil {
			t.Fatal(err)
		}
	}
	saved := func(id string) any {
		t.Helper()
		_, ent, err := inst.do("GET", "/api/v1/archives/family/entries/"+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		m, _ := ent["entry"].(map[string]any)
		if m == nil {
			m = ent
		}
		if v, ok := m["hidden_from_agents"]; ok {
			return v
		}
		return "absent"
	}

	action(`{kind: "new"}`)
	if evalT[bool](t, ctx, `document.getElementById("agent-hidden").checked`) {
		t.Error("[§12.5] Hide from AI agents starts checked on a new entry")
	}
	evalT[bool](t, ctx, `(() => {
		document.querySelector("#action-fields input").value = "Therapy notes";
		document.getElementById("agent-hidden").click();
		return true;
	})()`)
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, list, err := inst.do("GET", "/api/v1/archives/family/entries", nil)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := list["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("[§12.5] %d entries after saving one", len(entries))
	}
	id, _ := entries[0].(map[string]any)["id"].(string)
	if v := saved(id); v != true {
		t.Fatalf("[§12.5] checked on New entry, saved hidden_from_agents %v", v)
	}

	action(`{kind: "edit", entryId: ` + jsString(id) + `}`)
	if !evalT[bool](t, ctx, `document.getElementById("agent-hidden").checked`) {
		t.Error("[§12.5] Edit Entry doesn't show the entry as hidden from agents")
	}
	evalT[bool](t, ctx, `(document.getElementById("agent-hidden").click(), true)`)
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID("action-submit")), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if v := saved(id); v != "absent" {
		t.Errorf("[§12.5] unchecked on Edit Entry, entry.json still has hidden_from_agents %v", v)
	}
	if errs := editorConsoleErrs(consoleErrs()); len(errs) > 0 {
		t.Errorf("console errors: %v", errs)
	}
}
