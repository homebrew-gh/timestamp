package api

// SCHEMA §11.6 "This is me": a member links their own account to one person
// record per archive; the archive owner can undo a link.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestP36ClaimThisIsMe(t *testing.T) {
	e := invP3Setup(t, false)
	sam, alex, rita := e.r.tok, e.alex, e.rita
	archFile := filepath.Join(e.r.archDir(), "entities.json")
	samFile := filepath.Join(e.r.archDir(), "private", "sam", "entities.json")
	alexFile := filepath.Join(e.r.archDir(), "private", "alex", "entities.json")

	p := viewEntity(e, sam, "Sam Person", "archive")
	q := viewEntity(e, sam, "Another Sam", "archive")
	r := viewEntity(e, sam, "Rita Person", "archive")
	samPriv := viewEntity(e, sam, "Me, privately", "private")
	alexPriv := viewEntity(e, alex, "Alex's note on Sam", "private")
	code, m, body := p36Send(e, sam, "POST", "/entities", map[string]any{"kind": "place", "name": "The farm"})
	if code != 201 {
		t.Fatalf("create place -> %d %s", code, body)
	}
	place := m["id"].(string)
	p36EditDiskEntity(t, archFile, p, func(m map[string]any) { m["x_future"] = []any{"keep", 1} })
	e.r.restart()
	entry := viewEntry(e, sam, "1999-09-09", "family", "Sam's day", nil)

	claim := func(tok, id string) (int, map[string]any, []byte) {
		return p36Send(e, tok, "POST", "/entities/"+id+"/claim", nil)
	}
	unclaim := func(tok, id string) (int, map[string]any, []byte) {
		return p36Send(e, tok, "DELETE", "/entities/"+id+"/claim", nil)
	}
	linked := func(file, id string) any { return p36DiskEntity(t, file, id)["linked_username"] }
	unchanged := func(what, file string, fn func()) {
		t.Helper()
		before, _ := os.ReadFile(file)
		fn()
		if after, _ := os.ReadFile(file); !bytes.Equal(before, after) {
			t.Errorf("[§11.6] %s changed %s", what, filepath.Base(file))
		}
	}
	personOf := func(tok string) any {
		t.Helper()
		code, body := viewGet(e, tok, "/view/entries/"+entry)
		if code != 200 {
			t.Fatalf("view entry -> %d %s", code, body)
		}
		var x map[string]any
		_ = json.Unmarshal(body, &x)
		return x["owner"].(map[string]any)["person_id"]
	}
	cases := 0

	// Claim: writes linked_username, keeps unknown fields, feeds owner.person_id.
	if code, m, body := claim(sam, p); code != 200 || m["id"] != p || m["linked_username"] != "sam" {
		t.Fatalf("[§11.6] sam claims %s -> %d %s, want 200 {id, linked_username: sam}", p, code, body)
	}
	cases++
	if got := linked(archFile, p); got != "sam" {
		t.Errorf("[§11.6] disk linked_username = %v, want sam", got)
	}
	if fut := p36DiskEntity(t, archFile, p)["x_future"]; fut == nil {
		t.Errorf("[rule 4] unknown field lost on claim")
	}
	if got := personOf(alex); got != p {
		t.Errorf("[§11.6] owner.person_id after claim = %v, want %s", got, p)
	}
	if n := e.r.assertLiveEqualsRebuilt("P36-claim"); n > 0 {
		t.Errorf("[rule 1] live != rebuilt after claim (%d diffs)", n)
	}

	// Refusals write nothing.
	unchanged("re-claiming one's own person", archFile, func() {
		if code, _, body := claim(sam, p); code != 200 {
			t.Errorf("[§11.6] re-claim own person -> %d %s, want 200", code, body)
		}
		cases++
	})
	unchanged("a second claim", archFile, func() {
		if code, _, body := claim(sam, q); code != 409 {
			t.Errorf("[§11.6] sam claims a second person -> %d %s, want 409", code, body)
		}
		if code, _, body := claim(alex, p); code != 409 {
			t.Errorf("[§11.6] alex claims sam's person -> %d %s, want 409", code, body)
		}
		if code, _, body := claim(alex, place); code != 400 {
			t.Errorf("[§11.6] claim a place -> %d %s, want 400", code, body)
		}
		if code, _, body := unclaim(alex, p); code != 403 {
			t.Errorf("[§11.6] alex unlinks sam's claim -> %d %s, want 403", code, body)
		}
		if code, _, body := unclaim(rita, p); code != 403 {
			t.Errorf("[§11.6] a reader unlinks sam's claim -> %d %s, want 403", code, body)
		}
		cases += 5
	})
	unchanged("a second claim of a private person", samFile, func() {
		if code, _, body := claim(sam, samPriv); code != 409 {
			t.Errorf("[§11.6] sam claims his private person while linked -> %d %s, want 409", code, body)
		}
		cases++
	})

	// Hidden equals missing, for both routes.
	for _, method := range []string{"POST", "DELETE"} {
		c1, _, hidden := p36Send(e, alex, method, "/entities/"+samPriv+"/claim", nil)
		c2, _, missing := p36Send(e, alex, method, "/entities/"+invPrivNewUUID()+"/claim", nil)
		if c1 != 404 || c2 != 404 || !bytes.Equal(hidden, missing) {
			t.Errorf("[rule 8] %s claim on someone else's private person -> %d %s; missing -> %d %s", method, c1, hidden, c2, missing)
		}
		cases++
	}

	// Readers may claim themselves; the archive owner may undo it.
	if code, _, body := claim(rita, r); code != 200 || linked(archFile, r) != "rita" {
		t.Errorf("[§11.6] reader claims a person -> %d %s, want 200 and linked", code, body)
	}
	if code, m, body := unclaim(sam, r); code != 200 || m["linked_username"] != nil {
		t.Errorf("[§11.6] archive owner unlinks rita -> %d %s, want 200 null", code, body)
	}
	if v, ok := p36DiskEntity(t, archFile, r)["linked_username"]; !ok || v != nil {
		t.Errorf("[§11.6] disk after unlink = %v (present %v), want null", v, ok)
	}
	if code, _, body := claim(rita, r); code != 200 {
		t.Errorf("[§11.6] rita claims again -> %d %s", code, body)
	}
	if code, _, body := unclaim(rita, r); code != 200 {
		t.Errorf("[§11.6] rita unlinks herself -> %d %s, want 200", code, body)
	}
	unchanged("undoing a person with no link", archFile, func() {
		if code, _, body := unclaim(rita, r); code != 200 {
			t.Errorf("[§11.6] unlink an unlinked person -> %d %s, want 200", code, body)
		}
	})
	cases += 5

	// Sam moves his link: undo, then claim his private person.
	if code, _, body := unclaim(sam, p); code != 200 {
		t.Fatalf("[§11.6] sam unlinks himself -> %d %s", code, body)
	}
	if v := personOf(alex); v != nil {
		t.Errorf("[§11.6] owner.person_id after unlink = %v, want null", v)
	}
	if code, _, body := claim(sam, samPriv); code != 200 || linked(samFile, samPriv) != "sam" {
		t.Errorf("[§11.6] sam claims his private person -> %d %s", code, body)
	}
	if got := personOf(sam); got != samPriv {
		t.Errorf("[§11.6] sam's own view: owner.person_id = %v, want %s", got, samPriv)
	}
	if v := personOf(alex); v != nil {
		t.Errorf("[§11.6] alex sees owner.person_id %v for sam's private link, want null", v)
	}
	if code, _, body := unclaim(sam, samPriv); code != 200 {
		t.Errorf("[§11.6] unlink private -> %d %s", code, body)
	}
	cases += 4

	// A link on someone else's private record neither blocks nor shows.
	p36EditDiskEntity(t, alexFile, alexPriv, func(m map[string]any) { m["linked_username"] = "sam" })
	e.r.restart()
	if code, _, body := claim(sam, q); code != 200 {
		t.Errorf("[§11.6] a hidden link on alex's private record blocked sam's claim -> %d %s, want 200", code, body)
	}
	cases++

	if n := e.r.assertLiveEqualsRebuilt("P36-claim-final"); n > 0 {
		t.Errorf("[rule 1] live != rebuilt (%d diffs)", n)
	}
	if cases < 20 {
		t.Errorf("coverage guard: %d claim cases ran, want at least 20", cases)
	}
}
