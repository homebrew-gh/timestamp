package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/nbd-wtf/go-nostr"
)

func TestRound6_R5A7b_NostrSignInDoesNotAutoAcceptExistingMemberInvite(t *testing.T) {
	dataDir, h, ts, sess := setupReviewServer(t)
	samTok := sess.Token
	client := ts.Client()
	sqlDB := h.db.(*sql.DB)

	// Invite alex as contributor to family and accept with password.
	alexTok := inviteAlexToFamily(t, client, ts.URL, samTok)

	// Attach a Nostr keypair to alex using step-up proof (current_password) + add_key challenge.
	alexSK := nostr.GeneratePrivateKey()
	alexPK, _ := nostr.GetPublicKey(alexSK)
	alexNpub, err := auth.EncodeNpub(alexPK)
	if err != nil {
		t.Fatalf("EncodeNpub: %v", err)
	}
	cCh, chRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", alexTok, map[string]any{"purpose": "add_key"})
	if cCh != 200 {
		t.Fatalf("add_key challenge: %d %+v", cCh, chRes)
	}
	addEv := signEventForURL(t, alexSK, ts.URL+"/api/v1/me/nostr-keys", "POST", chRes["challenge"].(string))
	cAdd, addRes := doJSON(t, client, "POST", ts.URL+"/api/v1/me/nostr-keys", alexTok, map[string]any{
		"label":            "Alex Nostr",
		"event":            addEv,
		"current_password": "alex-secret-pass",
	})
	if cAdd != 201 {
		t.Fatalf("add nostr key: %d %+v", cAdd, addRes)
	}

	var familyArchID, alexUID string
	if err := sqlDB.QueryRow(`SELECT id FROM archives WHERE slug = 'family'`).Scan(&familyArchID); err != nil {
		t.Fatalf("select family archive id: %v", err)
	}
	if err := sqlDB.QueryRow(`SELECT id FROM users WHERE username = 'alex'`).Scan(&alexUID); err != nil {
		t.Fatalf("select alex user id: %v", err)
	}

	// Owner creates a pending npub invitation on family for alex's npub with a different role ("reader").
	cInv, invRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/family/invitations", samTok, map[string]any{
		"role": "reader",
		"npub": alexNpub,
	})
	if cInv != 201 {
		t.Fatalf("create npub invite for existing member: %d %+v", cInv, invRes)
	}
	famInvID := invRes["id"].(string)

	// Sign in as alex via Nostr.
	cSignCh, signCh := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	if cSignCh != 200 {
		t.Fatalf("sign_in challenge: %d %+v", cSignCh, signCh)
	}
	signEv := signEventForURL(t, alexSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", signCh["challenge"].(string))
	cVer, verRes := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEv)
	if cVer != 200 {
		t.Fatalf("nostr verify: %d %+v", cVer, verRes)
	}
	if joinedRaw, ok := verRes["joined_archives"].([]any); ok {
		for _, item := range joinedRaw {
			if m, ok := item.(map[string]any); ok && m["archive_id"] == familyArchID {
				t.Fatalf("[R5-A7b] Nostr sign-in auto-accepted invitation for existing member on family: %+v", verRes["joined_archives"])
			}
		}
	}

	// Pending invitation must still be unaccepted.
	var acceptedUTC sql.NullString
	if err := sqlDB.QueryRow(`SELECT accepted_utc FROM invitations WHERE id = ?`, famInvID).Scan(&acceptedUTC); err != nil {
		t.Fatalf("query invitation: %v", err)
	}
	if acceptedUTC.Valid {
		t.Fatalf("[R5-A7b] invitation %s for existing member was marked accepted at %s", famInvID, acceptedUTC.String)
	}

	// DB role must remain "contributor".
	var dbRole string
	if err := sqlDB.QueryRow(`SELECT role FROM archive_members WHERE archive_id = ? AND user_id = ?`, familyArchID, alexUID).Scan(&dbRole); err != nil {
		t.Fatalf("query archive_members: %v", err)
	}
	if dbRole != "contributor" {
		t.Fatalf("[R5-A7b] DB role changed to %q; want contributor", dbRole)
	}

	// archive.json on disk must also still say "contributor".
	archManifest, err := archive.ReadArchiveManifest(filepath.Join(dataDir, "archives", "family"))
	if err != nil {
		t.Fatalf("ReadArchiveManifest: %v", err)
	}
	diskRole := ""
	for _, mem := range archManifest.Members {
		if mem.Username == "alex" {
			diskRole = mem.Role
		}
	}
	if diskRole != "contributor" {
		t.Fatalf("[R5-A7b] archive.json role for alex = %q; want contributor (matches DB)", diskRole)
	}

	// Fresh rebuild from disk must agree with DB.
	freshDB, _ := invStoreFreshReindex(t, dataDir)
	var rebuiltRole string
	if err := freshDB.QueryRow(`SELECT m.role FROM archive_members m JOIN users u ON u.id = m.user_id JOIN archives a ON a.id = m.archive_id WHERE a.slug = 'family' AND u.username = 'alex'`).Scan(&rebuiltRole); err != nil {
		t.Fatalf("rebuilt archive_members query: %v", err)
	}
	if rebuiltRole != "contributor" {
		t.Fatalf("[R5-A7b] rebuilt role = %q; want contributor", rebuiltRole)
	}

	// Sibling case: create second archive "other", create TWO pending npub invites for alex,
	// and sign in via Nostr: alex joins "other" once, DB == archive.json, only one invite accepted.
	cArch, archRes := doJSON(t, client, "POST", ts.URL+"/api/v1/archives", samTok, map[string]any{
		"slug": "other", "name": "Other Archive",
	})
	if cArch != 201 {
		t.Fatalf("create archive other: %d %+v", cArch, archRes)
	}
	otherID := archRes["id"].(string)

	cI1, i1Res := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/other/invitations", samTok, map[string]any{
		"role": "contributor", "npub": alexNpub,
	})
	if cI1 != 201 {
		t.Fatalf("invite 1 on other: %d %+v", cI1, i1Res)
	}
	cI2, i2Res := doJSON(t, client, "POST", ts.URL+"/api/v1/archives/other/invitations", samTok, map[string]any{
		"role": "reader", "npub": alexNpub,
	})
	if cI2 != 201 {
		t.Fatalf("invite 2 on other: %d %+v", cI2, i2Res)
	}

	cSign2Ch, sign2Ch := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/challenge", "", map[string]any{"purpose": "sign_in"})
	if cSign2Ch != 200 {
		t.Fatalf("sign_in challenge 2: %d", cSign2Ch)
	}
	signEv2 := signEventForURL(t, alexSK, ts.URL+"/api/v1/auth/nostr/verify", "POST", sign2Ch["challenge"].(string))
	cVer2, ver2Res := doJSON(t, client, "POST", ts.URL+"/api/v1/auth/nostr/verify", "", signEv2)
	if cVer2 != 200 {
		t.Fatalf("nostr verify 2: %d %+v", cVer2, ver2Res)
	}

	var accCount int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM invitations WHERE archive_id = ? AND accepted_utc IS NOT NULL`, otherID).Scan(&accCount); err != nil {
		t.Fatalf("count accepted: %v", err)
	}
	if accCount != 1 {
		t.Fatalf("[R5-A7b] expected exactly 1 accepted invite on other archive, got %d", accCount)
	}
	var otherDBRole string
	if err := sqlDB.QueryRow(`SELECT role FROM archive_members WHERE archive_id = ? AND user_id = ?`, otherID, alexUID).Scan(&otherDBRole); err != nil {
		t.Fatalf("query other archive_members: %v", err)
	}
	otherManifest, err := archive.ReadArchiveManifest(filepath.Join(dataDir, "archives", "other"))
	if err != nil {
		t.Fatalf("ReadArchiveManifest other: %v", err)
	}
	otherDiskRole := ""
	for _, mem := range otherManifest.Members {
		if mem.Username == "alex" {
			otherDiskRole = mem.Role
		}
	}
	if otherDiskRole != otherDBRole {
		t.Fatalf("[R5-A7b] other archive.json role %q != DB role %q", otherDiskRole, otherDBRole)
	}
}

func TestRound6_R5C1_ConcurrentAllCatalogWritePaths(t *testing.T) {
	t.Run("private-entity-parallel-retry", func(t *testing.T) {
		e := invPrivSetup(t)
		const imports = 20
		type ack struct {
			code int
			id   string
			ext  string
		}
		var (
			mu   sync.Mutex
			acks []ack
			wg   sync.WaitGroup
		)
		for i := 0; i < imports; i++ {
			for retry := 0; retry < 2; retry++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					ext := fmt.Sprintf("priv-gedcom:@I%d@", i)
					code, body := e.raw("POST", "/entities", e.sam, map[string]any{
						"kind": "person", "visibility": "private", "name": fmt.Sprintf("PrivPerson %d", i), "external_id": ext,
					})
					var res map[string]any
					_ = json.Unmarshal([]byte(body), &res)
					id, _ := res["id"].(string)
					mu.Lock()
					acks = append(acks, ack{code, id, ext})
					mu.Unlock()
				}(i)
			}
		}
		wg.Wait()

		acked := map[string]bool{}
		byExt := map[string]map[string]bool{}
		for _, a := range acks {
			if a.code != 200 && a.code != 201 {
				t.Fatalf("[R5-C1] private retry unexpected status %d", a.code)
			}
			if a.id == "" {
				t.Fatalf("[R5-C1] private retry empty id")
			}
			acked[a.id] = true
			if byExt[a.ext] == nil {
				byExt[a.ext] = map[string]bool{}
			}
			byExt[a.ext][a.id] = true
		}
		for ext, ids := range byExt {
			if len(ids) != 1 {
				t.Fatalf("[R5-C1] private import ID %s diverged into %d IDs", ext, len(ids))
			}
		}

		privPath := filepath.Join(e.dataDir, "archives", "family", "private", "sam", "entities.json")
		disk := invStoreR5DiskEntityIDs(t, privPath)
		for id := range acked {
			if !disk[id] {
				t.Fatalf("[R5-C1] private entity %s missing from %s", id, privPath)
			}
		}
		fresh, _ := invStoreFreshReindex(t, e.dataDir)
		rows, err := fresh.Query(`SELECT id FROM entities WHERE visibility = 'private'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		rebuilt := map[string]bool{}
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			rebuilt[id] = true
		}
		for id := range acked {
			if !rebuilt[id] {
				t.Fatalf("[R5-C1] private entity %s missing after fresh rebuild", id)
			}
		}
	})

	t.Run("mixed-catalog-writes-and-promotions", func(t *testing.T) {
		e := invPrivSetup(t)
		// Seed archive entity with ext_id to collide with a private entity promotion,
		// plus clean private entities, links, and shared events to promote concurrently.
		a1 := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"kind": "person", "visibility": "archive", "name": "A1", "external_id": "collide:1"})
		a2 := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"kind": "person", "visibility": "archive", "name": "A2"})
		pCollide := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"kind": "person", "visibility": "private", "name": "PCollide", "external_id": "collide:1"})

		const nPriv = 6
		privEnts := make([]string, nPriv)
		privEvents := make([]string, nPriv)
		privLinks := make([]string, nPriv)
		for i := 0; i < nPriv; i++ {
			pe := e.mustOK(201, "POST", "/entities", e.sam, map[string]any{"kind": "person", "visibility": "private", "name": fmt.Sprintf("PromEnt%d", i)})
			privEnts[i] = pe["id"].(string)
			ev := e.mustOK(201, "POST", "/shared-events", e.sam, map[string]any{"visibility": "private", "title": fmt.Sprintf("PromEv%d", i), "date_sort": "2020-01-01"})
			privEvents[i] = ev["id"].(string)
			// Links whose endpoints are already archive-wide (a1, a2), created while private-tagged or created between private entities?
			// Private link requires at least one private endpoint; keep two already-seeded archive endpoints for post-entity promotion,
			// or create private link between privEnts[i] and a1 and promote privEnts[i] before promoting link in phase 2.
			pl := e.mustOK(201, "POST", "/entity-links", e.sam, map[string]any{"from_entity_id": privEnts[i], "to_entity_id": a2["id"].(string), "relation": "knows"})
			privLinks[i] = pl["id"].(string)
		}

		// Promote all privEnts synchronously first? Wait: test concurrent entity promotion + colliding promotion + creates + link/event creates & promotions.
		var wg sync.WaitGroup
		var mu sync.Mutex
		createdArchEnts := map[string]bool{a1["id"].(string): true, a2["id"].(string): true}
		createdEvents := map[string]bool{}
		createdLinks := map[string]bool{}

		for i := 0; i < 10; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/entities", e.alex, map[string]any{"kind": "place", "visibility": "archive", "name": fmt.Sprintf("Place%d", i), "external_id": fmt.Sprintf("pl:%d", i%5)})
				if c != 200 && c != 201 {
					t.Errorf("concurrent place create: %d %s", c, body)
					return
				}
				var res map[string]any
				_ = json.Unmarshal([]byte(body), &res)
				mu.Lock()
				createdArchEnts[res["id"].(string)] = true
				mu.Unlock()
			}()
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/shared-events", e.sam, map[string]any{"visibility": "archive", "title": fmt.Sprintf("ConcurrentEv%d", i), "date_sort": "2021-02-02"})
				if c != 201 {
					t.Errorf("concurrent event create: %d %s", c, body)
					return
				}
				var res map[string]any
				_ = json.Unmarshal([]byte(body), &res)
				mu.Lock()
				createdEvents[res["id"].(string)] = true
				mu.Unlock()
			}()
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/entity-links", e.alex, map[string]any{"from_entity_id": a1["id"].(string), "to_entity_id": a2["id"].(string), "relation": fmt.Sprintf("rel_%d", i)})
				if c != 201 {
					t.Errorf("concurrent link create: %d %s", c, body)
					return
				}
				var res map[string]any
				_ = json.Unmarshal([]byte(body), &res)
				mu.Lock()
				createdLinks[res["id"].(string)] = true
				mu.Unlock()
			}()
		}

		// Concurrently trigger colliding promotion (must return 409) and valid promotions.
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, body := e.raw("POST", "/entities/"+pCollide["id"].(string)+"/make-archive-wide", e.sam, nil)
			if c != http.StatusConflict {
				t.Errorf("colliding promotion expected 409, got %d %s", c, body)
			}
		}()
		for i := 0; i < nPriv; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/entities/"+privEnts[i]+"/make-archive-wide", e.sam, nil)
				if c != 200 {
					t.Errorf("promote entity %d: %d %s", i, c, body)
					return
				}
				mu.Lock()
				createdArchEnts[privEnts[i]] = true
				mu.Unlock()
			}()
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/shared-events/"+privEvents[i]+"/make-archive-wide", e.sam, nil)
				if c != 200 {
					t.Errorf("promote event %d: %d %s", i, c, body)
					return
				}
				mu.Lock()
				createdEvents[privEvents[i]] = true
				mu.Unlock()
			}()
		}
		wg.Wait()

		// Now promote the private links concurrently with more entity creates.
		for i := 0; i < nPriv; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/entity-links/"+privLinks[i]+"/make-archive-wide", e.sam, nil)
				if c != 200 {
					t.Errorf("promote link %d: %d %s", i, c, body)
					return
				}
				mu.Lock()
				createdLinks[privLinks[i]] = true
				mu.Unlock()
			}()
		}
		for i := 0; i < 6; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, body := e.raw("POST", "/entities", e.sam, map[string]any{"kind": "person", "visibility": "archive", "name": fmt.Sprintf("Extra%d", i)})
				if c != 201 {
					t.Errorf("extra entity create: %d %s", c, body)
					return
				}
				var res map[string]any
				_ = json.Unmarshal([]byte(body), &res)
				mu.Lock()
				createdArchEnts[res["id"].(string)] = true
				mu.Unlock()
			}()
		}
		wg.Wait()

		raw, err := os.ReadFile(filepath.Join(e.dataDir, "archives", "family", "entities.json"))
		if err != nil {
			t.Fatal(err)
		}
		var ef archive.EntitiesFile
		if err := json.Unmarshal(raw, &ef); err != nil {
			t.Fatal(err)
		}
		diskEnts := map[string]bool{}
		for _, item := range ef.Entities {
			diskEnts[item.ID] = true
		}
		diskEvs := map[string]bool{}
		for _, item := range ef.SharedEvents {
			diskEvs[item.ID] = true
		}
		diskLinks := map[string]bool{}
		for _, item := range ef.EntityLinks {
			diskLinks[item.ID] = true
		}
		for id := range createdArchEnts {
			if !diskEnts[id] {
				t.Fatalf("[R5-C1] acknowledged archive entity %s missing from entities.json", id)
			}
		}
		for id := range createdEvents {
			if !diskEvs[id] {
				t.Fatalf("[R5-C1] acknowledged shared event %s missing from entities.json", id)
			}
		}
		for id := range createdLinks {
			if !diskLinks[id] {
				t.Fatalf("[R5-C1] acknowledged entity link %s missing from entities.json", id)
			}
		}

		// Reconcile and verify fresh rebuild matches live DB.
		if _, err := archive.ReconcileStartup(context.Background(), e.dataDir, e.db, e.srv.locker); err != nil {
			t.Fatalf("ReconcileStartup: %v", err)
		}
		fresh, _ := invStoreFreshReindex(t, e.dataDir)
		for id := range createdArchEnts {
			var got string
			if err := fresh.QueryRow(`SELECT id FROM entities WHERE id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("[R5-C1] entity %s missing in fresh rebuild: %v", id, err)
			}
		}
		for id := range createdEvents {
			var got string
			if err := fresh.QueryRow(`SELECT id FROM shared_events WHERE id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("[R5-C1] shared event %s missing in fresh rebuild: %v", id, err)
			}
		}
		for id := range createdLinks {
			var vis string
			var owner sql.NullString
			if err := fresh.QueryRow(`SELECT visibility, owner_user_id FROM entity_links WHERE id = ?`, id).Scan(&vis, &owner); err != nil {
				t.Fatalf("[R5-C1] entity link %s missing in fresh rebuild: %v", id, err)
			}
			if vis != "archive" || owner.Valid {
				t.Fatalf("[R5-C2] entity link %s rebuilt vis=%s owner=%v; want archive/NULL", id, vis, owner)
			}
			var liveVis string
			var liveOwner sql.NullString
			if err := e.db.QueryRow(`SELECT visibility, owner_user_id FROM entity_links WHERE id = ?`, id).Scan(&liveVis, &liveOwner); err != nil {
				t.Fatal(err)
			}
			if liveVis != vis || liveOwner.Valid != owner.Valid {
				t.Fatalf("[R5-C2] live vs rebuilt mismatch for link %s: live=(%s,%v) rebuilt=(%s,%v)", id, liveVis, liveOwner, vis, owner)
			}
		}
	})
}

func TestRound6_R5A5_StepUpDoesNotAcceptRawPasswordInService(t *testing.T) {
	_, h, _, sess := setupReviewServer(t)
	sqlDB := h.db.(*sql.DB)
	svc := auth.NewService(sqlDB)
	err := svc.VerifyStepUp(context.Background(), sess.User.ID, auth.StepUpProof{})
	if !errors.Is(err, auth.ErrStepUpRequired) {
		t.Fatalf("expected ErrStepUpRequired, got %v", err)
	}
}
