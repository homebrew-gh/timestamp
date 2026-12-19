package api

// INVARIANTS.md 12-13: every route is gated by its class, and tokens can't become people.
//
// invAuthRouteTable is the classification of EVERY route the server registers.
// When you add a route to server.go (or any file in this package), add a row here
// with its class. TestInvAuthRouteTableCoversEveryRegisteredRoute fails until you do,
// and TestInvAuthRouteClassSweep then checks the route against every token kind.

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nbd-wtf/go-nostr"
)

// Route classes.
const (
	invAuthClassPublic     = "public"     // no credential needed (sign-in, health)
	invAuthClassHuman      = "human"      // session or per-request NIP-98 only; every token refused
	invAuthClassAccept     = "accept"     // invitation accept: a token must never be counted as the caller (R3-N4)
	invAuthClassRead       = "read"       // needs read scope
	invAuthClassDraftRead  = "draftread"  // needs read or draft scope
	invAuthClassWrite      = "write"      // needs write scope
	invAuthClassDraft      = "draft"      // needs draft or write scope
	invAuthClassCreateArch = "createarch" // needs write scope and an all-archives token
	invAuthClassPrivRead   = "privread"   // read scope + private visibility (hidden = 404 is a denial)
	invAuthClassPrivWrite  = "privwrite"  // write scope + private visibility (hidden = 404 is a denial)
	invAuthClassTheme      = "theme"      // needs theme scope (or human session/NIP-98)
	invAuthClassReader     = "reader"     // HTML fallback reader: 303 to / when unauthenticated, read scope otherwise
	invAuthClassMCP        = "mcp"        // /mcp: only an mcp-kind key passes (SCHEMA §11.4); sessions and other tokens get 403
	// logout works with an expired or revoked cookie (SCHEMA §8): anonymous may get 2xx
	// (it just clears cookies) or 401; a token calling it may be refused or end only
	// itself, never the user's sessions (R4-A8).
	invAuthClassLogout = "logout"
)

// invAuthFixture holds the ids each sweep request targets.
type invAuthFixture struct {
	privEntity, privEvent, privEntry, famEntry, deletedEntry, draft string
	privLink                                                        string // private link whose ends are both archive-wide
	otherArch, inviteToken, foreignPK, tag                          string
}

type invAuthRouteRow struct {
	pattern string // exactly as registered, e.g. "GET /api/v1/archives/{slug}/entries"
	name    string
	class   string
	build   func(fx *invAuthFixture) (path string, body any)
	// ctrlSkip: the session positive-control can't use this request to show the
	// gate lets humans through (the body is deliberately unusable, or a step-up
	// proof is legitimately required). Skipped cells are excluded from the
	// [RULE-23] coverage count by rule, not by accident.
	ctrlSkip bool
}

func invAuthP(path string) func(*invAuthFixture) (string, any) {
	return func(*invAuthFixture) (string, any) { return path, nil }
}

const invAuthF = "/api/v1/archives/family"

// invAuthWorldItem is a world item seeded on 2026-12-03 so pin requests are valid.
const invAuthWorldItem = "inv-auth-world-item"

var invAuthDate = map[string]any{"date_about": map[string]any{"date_sort": "2026-12-03"}}

// invAuthRouteTable: order matters only in that destructive rows come last and
// logout is the very last row (the session control spec logs itself out).
var invAuthRouteTable = []invAuthRouteRow{
	{"GET /api/v1/health", "health", invAuthClassPublic, invAuthP("/api/v1/health"), false},
	{"POST /api/v1/auth/nostr/challenge", "challenge sign_in", invAuthClassPublic, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/nostr/challenge", map[string]any{"purpose": "sign_in"}
	}, false},
	{"POST /api/v1/auth/nostr/challenge", "challenge add_key", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/nostr/challenge", map[string]any{"purpose": "add_key"}
	}, false},
	{"POST /api/v1/auth/nostr/challenge", "challenge step_up", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/nostr/challenge", map[string]any{"purpose": "step_up"}
	}, false},
	{"POST /api/v1/auth/nostr/verify", "nostr verify", invAuthClassPublic, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/nostr/verify", map[string]any{"kind": 27235}
	}, false},
	{"POST /api/v1/auth/login", "password login", invAuthClassPublic, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/login", map[string]any{"identifier": "nobody", "password": "x"}
	}, false},
	{"POST /api/v1/auth/password-reset", "password reset request", invAuthClassPublic, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/password-reset", map[string]any{"email": "nobody@example.invalid"}
	}, false},
	{"POST /api/v1/auth/password-reset/confirm", "password reset confirm", invAuthClassPublic, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/password-reset/confirm", map[string]any{"token": "nonexistent", "new_password": "new-password-1234"}
	}, false},
	{"POST /api/v1/auth/email-verify/confirm", "email verify confirm", invAuthClassPublic, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/email-verify/confirm", map[string]any{"token": "nonexistent"}
	}, false},
	{"POST /api/v1/invitations/accept", "accept email invite as caller", invAuthClassAccept, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/invitations/accept", map[string]any{"token": fx.inviteToken}
	}, false},

	{"GET /api/v1/me/profile", "get profile", invAuthClassHuman, invAuthP("/api/v1/me/profile"), false},
	{"PATCH /api/v1/me/profile", "patch display name", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/me/profile", map[string]any{"display_name": "pwned"}
	}, false},
	{"GET /api/v1/me/notifications/channels", "list notification channels", invAuthClassHuman, invAuthP("/api/v1/me/notifications/channels"), false},
	{"POST /api/v1/me/notifications/channels", "create notification channel", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/me/notifications/channels", map[string]any{"kind": "webhook", "label": "x", "url": "https://example.invalid/hook"}
	}, false},
	{"PUT /api/v1/me/notifications/channels/{id}", "update notification channel", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/me/notifications/channels/nonexistent", map[string]any{"label": "y"}
	}, false},
	{"DELETE /api/v1/me/notifications/channels/{id}", "delete notification channel", invAuthClassHuman, invAuthP("/api/v1/me/notifications/channels/nonexistent"), false},
	{"POST /api/v1/me/notifications/channels/{id}/test", "test notification channel", invAuthClassHuman, invAuthP("/api/v1/me/notifications/channels/nonexistent/test"), false},
	{"GET /api/v1/me/nostr-keys", "list keys", invAuthClassHuman, invAuthP("/api/v1/me/nostr-keys"), false},
	{"GET /api/v1/me/devices", "list trusted devices", invAuthClassHuman, invAuthP("/api/v1/me/devices"), false},
	{"DELETE /api/v1/me/devices/{id}", "revoke trusted device", invAuthClassHuman, invAuthP("/api/v1/me/devices/nonexistent"), false},
	{"POST /api/v1/me/nostr-keys", "add key", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/me/nostr-keys", map[string]any{"label": "x", "event": map[string]any{}}
	}, true},
	{"DELETE /api/v1/me/nostr-keys/{pubkey}", "remove key", invAuthClassHuman, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/me/nostr-keys/" + fx.foreignPK, nil
	}, true},
	{"GET /api/v1/auth/tokens", "list tokens", invAuthClassHuman, invAuthP("/api/v1/auth/tokens"), false},
	{"POST /api/v1/auth/tokens", "mint token", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/tokens", map[string]any{"kind": "api", "label": "x", "scopes": []string{"read"}}
	}, false},
	{"PATCH /api/v1/auth/tokens/{id}", "edit token access", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/auth/tokens/nonexistent", map[string]any{"label": "x"}
	}, false},
	{"DELETE /api/v1/auth/tokens/{id}", "revoke token", invAuthClassHuman, invAuthP("/api/v1/auth/tokens/nonexistent"), false},
	// Admin credential routes need the acting admin's own step-up (R4-A3), so the
	// session control can't pass them with a session alone.
	{"POST /api/v1/admin/users/{id}/reset-password", "admin reset password", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/admin/users/nonexistent/reset-password", map[string]any{"password": "abcdefghijkl"}
	}, true},
	{"POST /api/v1/admin/users/{id}/nostr-keys", "admin attach key", invAuthClassHuman, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/admin/users/nonexistent/nostr-keys", map[string]any{"npub": fx.foreignPK}
	}, true},
	{"GET /api/v1/admin/credentials", "list credentials", invAuthClassHuman, invAuthP("/api/v1/admin/credentials"), false},
	{"POST /api/v1/admin/credentials", "create credential", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/admin/credentials", map[string]any{"kind": "transcription", "label": "x", "secret": "s"}
	}, false},
	{"PUT /api/v1/admin/credentials/{id}", "update credential", invAuthClassHuman, func(*invAuthFixture) (string, any) {
		return "/api/v1/admin/credentials/nonexistent", map[string]any{"secret": "s2"}
	}, false},
	{"DELETE /api/v1/admin/credentials/{id}", "delete credential", invAuthClassHuman, invAuthP("/api/v1/admin/credentials/nonexistent"), false},

	{"GET /api/v1/archives", "list archives", invAuthClassRead, invAuthP("/api/v1/archives"), false},
	{"POST /api/v1/archives", "create archive", invAuthClassCreateArch, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/archives", map[string]any{"slug": "rogue-" + fx.tag, "title": "R", "kind": "family"}
	}, false},
	{"GET /api/v1/archives/{slug}/preferences", "get prefs", invAuthClassRead, invAuthP(invAuthF + "/preferences"), false},
	{"PUT /api/v1/archives/{slug}/preferences", "put prefs", invAuthClassWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/preferences", map[string]any{"theme": "x"}
	}, false},
	{"GET /api/v1/archives/{slug}/display-defaults", "get display defaults", invAuthClassRead, invAuthP(invAuthF + "/display-defaults"), false},
	{"PUT /api/v1/archives/{slug}/display-defaults", "put display defaults", invAuthClassWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/display-defaults", map[string]any{"theme": "x"}
	}, false},
	{"POST /api/v1/archives/{slug}/export/folder", "export family", invAuthClassWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/export/folder", map[string]any{}
	}, false},
	{"POST /api/v1/archives/{slug}/export/folder", "export private", invAuthClassPrivWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/export/folder", map[string]any{"scope": "private", "include_own_private": true}
	}, false},
	{"GET /api/v1/archives/{slug}/invitations", "list invites", invAuthClassHuman, invAuthP(invAuthF + "/invitations"), false},
	{"POST /api/v1/archives/{slug}/invitations", "create invite", invAuthClassHuman, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/invitations", map[string]any{"email": "z-" + fx.tag + "@x.example"}
	}, false},
	{"DELETE /api/v1/archives/{slug}/invitations/{id}", "revoke invite", invAuthClassHuman, invAuthP(invAuthF + "/invitations/nonexistent"), false},

	{"GET /api/v1/archives/{slug}/entities", "list entities", invAuthClassRead, invAuthP(invAuthF + "/entities"), false},
	{"POST /api/v1/archives/{slug}/entities", "create archive entity", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "N-" + fx.tag}
	}, false},
	{"POST /api/v1/archives/{slug}/entities", "create private entity", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities", map[string]any{"kind": "person", "visibility": "private", "name": "P-" + fx.tag}
	}, false},
	{"GET /api/v1/archives/{slug}/entity-links", "list entity links", invAuthClassRead, invAuthP(invAuthF + "/entity-links"), false},
	{"POST /api/v1/archives/{slug}/entity-links", "link private entity", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entity-links", map[string]any{"from_entity_id": fx.privEntity, "to_entity_id": fx.privEntity, "relation": "self"}
	}, false},
	{"GET /api/v1/archives/{slug}/shared-events", "list shared events", invAuthClassRead, invAuthP(invAuthF + "/shared-events"), false},
	{"POST /api/v1/archives/{slug}/shared-events", "create archive event", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/shared-events", map[string]any{"visibility": "archive", "title": "E-" + fx.tag, "date_sort": "2026-12-01"}
	}, false},
	{"POST /api/v1/archives/{slug}/shared-events", "create private event", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/shared-events", map[string]any{"visibility": "private", "title": "PE-" + fx.tag, "date_sort": "2026-12-01"}
	}, false},

	{"GET /api/v1/archives/{slug}/entries", "list entries", invAuthClassRead, invAuthP(invAuthF + "/entries"), false},
	{"GET /api/v1/archives/{slug}/entries/{id}", "get family entry", invAuthClassRead, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry, nil
	}, false},
	{"GET /api/v1/archives/{slug}/entries/{id}", "get private entry", invAuthClassPrivRead, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.privEntry, nil
	}, false},
	{"GET /api/v1/archives/{slug}/view/capabilities", "view capabilities", invAuthClassRead, invAuthP(invAuthF + "/view/capabilities"), false},
	{"GET /api/v1/archives/{slug}/view/entries", "view entries", invAuthClassRead, invAuthP(invAuthF + "/view/entries"), false},
	{"GET /api/v1/archives/{slug}/view/entries/{id}", "view family entry", invAuthClassRead, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/view/entries/" + fx.famEntry, nil
	}, false},
	{"GET /api/v1/archives/{slug}/view/entries/{id}", "view private entry", invAuthClassPrivRead, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/view/entries/" + fx.privEntry, nil
	}, false},
	{"GET /api/v1/archives/{slug}/view/days", "view days (group by day)", invAuthClassRead, invAuthP(invAuthF + "/view/days"), false},
	{"GET /api/v1/archives/{slug}/view/days/{date}", "view day", invAuthClassRead, invAuthP(invAuthF + "/view/days/2026-12-03"), false},
	{"GET /api/v1/archives/{slug}/view/calendar/{year}", "view calendar", invAuthClassRead, invAuthP(invAuthF + "/view/calendar/2026"), false},
	{"GET /api/v1/archives/{slug}/view/people", "view people", invAuthClassRead, invAuthP(invAuthF + "/view/people"), false},
	{"GET /api/v1/archives/{slug}/view/summary", "view summary", invAuthClassRead, invAuthP(invAuthF + "/view/summary"), false},
	{"GET /api/v1/archives/{slug}/changes", "sync feed (SCHEMA §12.2)", invAuthClassRead, invAuthP(invAuthF + "/changes"), false},
	{"GET /api/v1/archives/{slug}/entries/{id}/proof", "family entry proof", invAuthClassRead, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry + "/proof", nil
	}, false},
	{"GET /api/v1/archives/{slug}/entries/{id}/related", "family entry related (SCHEMA §11.10)", invAuthClassRead, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry + "/related", nil
	}, false},
	{"POST /mcp", "mcp initialize", invAuthClassMCP, func(*invAuthFixture) (string, any) {
		return "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "sweep", "version": "1"}}}
	}, false},
	{"POST /api/v1/archives/{slug}/entries", "create family entry", invAuthClassWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/entries", map[string]any{"type": "text", "visibility": "family", "times": invAuthDate, "title": "T"}
	}, false},
	{"POST /api/v1/archives/{slug}/entries", "create private entry", invAuthClassPrivWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/entries", map[string]any{"type": "text", "visibility": "private", "times": invAuthDate, "title": "T2"}
	}, false},
	{"PATCH /api/v1/archives/{slug}/entries/{id}", "patch family entry", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry, map[string]any{"expected_revision": 1, "title": "x"}
	}, false},
	{"PATCH /api/v1/archives/{slug}/entries/{id}", "patch private entry", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.privEntry, map[string]any{"expected_revision": 1, "title": "x"}
	}, false},
	{"POST /api/v1/archives/{slug}/entries/{id}/share", "share private entry", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.privEntry + "/share", map[string]any{"visibility": "family", "expected_revision": 2}
	}, false},
	{"POST /api/v1/archives/{slug}/entries/{id}/pins", "pin family entry", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry + "/pins", map[string]any{"world_item_id": invAuthWorldItem}
	}, false},
	{"POST /api/v1/archives/{slug}/entries/{id}/pins", "pin private entry", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.privEntry + "/pins", map[string]any{"world_item_id": invAuthWorldItem}
	}, false},
	{"DELETE /api/v1/archives/{slug}/entries/{id}/pins/{worldItemId}", "unpin family entry", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry + "/pins/" + invAuthWorldItem, nil
	}, false},
	{"POST /api/v1/archives/{slug}/entries/{id}/restore", "restore deleted entry", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.deletedEntry + "/restore", nil
	}, false},
	{"POST /api/v1/archives/{slug}/entities/{id}/make-archive-wide", "promote private entity", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities/" + fx.privEntity + "/make-archive-wide", nil
	}, false},
	{"PATCH /api/v1/archives/{slug}/entities/{id}", "colour private entity", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities/" + fx.privEntity, map[string]any{"color": "#0e7490"}
	}, false},
	{"POST /api/v1/archives/{slug}/entities/{id}/claim", "claim private person", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities/" + fx.privEntity + "/claim", nil
	}, false},
	{"DELETE /api/v1/archives/{slug}/entities/{id}/claim", "unclaim private person", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities/" + fx.privEntity + "/claim", nil
	}, false},
	{"POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide", "promote private entity link", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entity-links/" + fx.privLink + "/make-archive-wide", nil
	}, false},
	{"PATCH /api/v1/archives/{slug}/shared-events/{id}", "edit private event (SCHEMA §12.4)", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/shared-events/" + fx.privEvent, map[string]any{"summary": "s-" + fx.tag}
	}, false},
	{"POST /api/v1/archives/{slug}/entities/{id}/links", "link private entity (SCHEMA §12.4)", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities/" + fx.privEntity + "/links", map[string]any{"ref": "cypherlog:project:" + fx.tag}
	}, false},
	{"DELETE /api/v1/archives/{slug}/entities/{id}/links", "unlink private entity (SCHEMA §12.4)", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entities/" + fx.privEntity + "/links?ref=cypherlog%3Aproject%3Anone", nil
	}, true},
	{"POST /api/v1/archives/{slug}/shared-events/{id}/links", "link private event (SCHEMA §12.4)", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/shared-events/" + fx.privEvent + "/links", map[string]any{"ref": "cypherlog:project:" + fx.tag}
	}, false},
	{"DELETE /api/v1/archives/{slug}/shared-events/{id}/links", "unlink private event (SCHEMA §12.4)", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/shared-events/" + fx.privEvent + "/links?ref=cypherlog%3Aproject%3Anone", nil
	}, true},
	{"GET /api/v1/cards/{ref}", "card of a private entry (SCHEMA §12.4)", invAuthClassPrivRead, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/cards/timestamp:entry:" + fx.privEntry, nil
	}, false},
	{"POST /api/v1/cards", "cards (SCHEMA §12.4)", invAuthClassRead, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/cards", map[string]any{"refs": []string{"timestamp:entry:" + fx.famEntry}}
	}, false},
	{"GET /api/v1/links", "links of a private entry (SCHEMA §12.4)", invAuthClassPrivRead, func(fx *invAuthFixture) (string, any) {
		return "/api/v1/links?ref=timestamp%3Aentry%3A" + fx.privEntry, nil
	}, false},
	{"POST /api/v1/archives/{slug}/shared-events/{id}/make-archive-wide", "promote private event", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/shared-events/" + fx.privEvent + "/make-archive-wide", nil
	}, false},

	{"GET /api/v1/archives/{slug}/drafts", "list drafts", invAuthClassDraftRead, invAuthP(invAuthF + "/drafts"), false},
	{"POST /api/v1/archives/{slug}/drafts", "create draft", invAuthClassDraft, func(*invAuthFixture) (string, any) {
		return invAuthF + "/drafts", map[string]any{"record_type": "entry", "content": map[string]any{"type": "text", "visibility": "family", "times": invAuthDate}}
	}, false},
	{"PUT /api/v1/archives/{slug}/drafts/{id}", "update draft", invAuthClassDraft, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/drafts/" + fx.draft, map[string]any{"content": map[string]any{"type": "text", "visibility": "family", "times": invAuthDate}}
	}, false},
	{"GET /api/v1/archives/{slug}/timeline/wall", "wall", invAuthClassRead, invAuthP(invAuthF + "/timeline/wall"), false},
	{"GET /api/v1/archives/{slug}/timeline/dial", "dial", invAuthClassRead, invAuthP(invAuthF + "/timeline/dial?year=2026"), false},
	{"GET /api/v1/archives/{slug}/world/{date}", "world day", invAuthClassRead, invAuthP(invAuthF + "/world/2026-12-03"), false},
	{"GET /api/v1/archives/{slug}/world/adapters", "list world adapters", invAuthClassRead, invAuthP(invAuthF + "/world/adapters"), false},
	{"PUT /api/v1/archives/{slug}/world/adapters", "put world adapters", invAuthClassWrite, func(*invAuthFixture) (string, any) {
		return invAuthF + "/world/adapters", map[string]any{"adapters": []any{}}
	}, false},
	{"POST /api/v1/archives/{slug}/uploads", "create upload", invAuthClassWrite, invAuthP(invAuthF + "/uploads"), false},
	{"HEAD /api/v1/archives/{slug}/uploads/{uploadId}", "head upload", invAuthClassWrite, invAuthP(invAuthF + "/uploads/nonexistent"), false},
	{"PATCH /api/v1/archives/{slug}/uploads/{uploadId}", "patch upload", invAuthClassWrite, invAuthP(invAuthF + "/uploads/nonexistent"), false},
	{"DELETE /api/v1/archives/{slug}/uploads/{uploadId}", "delete upload", invAuthClassWrite, invAuthP(invAuthF + "/uploads/nonexistent"), false},
	{"GET /api/v1/media/{mediaId}/original", "media original", invAuthClassRead, invAuthP("/api/v1/media/nonexistent/original"), false},
	{"GET /api/v1/media/{mediaId}/proxy", "media proxy", invAuthClassRead, invAuthP("/api/v1/media/nonexistent/proxy"), false},
	{"GET /api/v1/media/{mediaId}/thumb", "media thumb", invAuthClassRead, invAuthP("/api/v1/media/nonexistent/thumb"), false},
	{"GET /api/v1/media/{mediaId}/words.json", "media words", invAuthClassRead, invAuthP("/api/v1/media/nonexistent/words.json"), false},
	{"GET /api/v1/media/{mediaId}/captions.vtt", "media captions", invAuthClassRead, invAuthP("/api/v1/media/nonexistent/captions.vtt"), false},
	{"PUT /api/v1/media/{mediaId}/transcript", "put media transcript", invAuthClassWrite, func(*invAuthFixture) (string, any) {
		return "/api/v1/media/nonexistent/transcript", map[string]any{"text": "hi", "source": "x"}
	}, false},
	{"GET /{$}", "shell root", invAuthClassPublic, invAuthP("/"), false},
	{"GET /shell/{path...}", "shell asset", invAuthClassPublic, invAuthP("/shell/shell.css"), false},
	{"GET /themes/{path...}", "builtin theme asset", invAuthClassPublic, invAuthP("/themes/builtin/plain/theme.json"), false},
	{"GET /api/v1/archives/{slug}/theme", "effective theme", invAuthClassRead, invAuthP(invAuthF + "/theme"), false},
	{"GET /api/v1/me/themes", "list personal themes", invAuthClassTheme, invAuthP("/api/v1/me/themes"), false},
	{"PUT /api/v1/me/themes/{id}", "upload personal theme", invAuthClassTheme, invAuthP("/api/v1/me/themes/x"), false},
	{"DELETE /api/v1/me/themes/{id}", "delete personal theme", invAuthClassTheme, invAuthP("/api/v1/me/themes/x"), false},
	{"GET /api/v1/me/palettes", "list palettes", invAuthClassTheme, invAuthP("/api/v1/me/palettes"), false},
	{"PUT /api/v1/me/palettes/{id}", "upload personal palette", invAuthClassTheme, invAuthP("/api/v1/me/palettes/x"), false},
	{"DELETE /api/v1/me/palettes/{id}", "delete personal palette", invAuthClassTheme, invAuthP("/api/v1/me/palettes/x"), false},
	{"GET /read/{slug}/", "fallback reader list", invAuthClassReader, invAuthP("/read/family/"), false},
	{"GET /read/{slug}/{entryId}", "fallback reader entry", invAuthClassReader, invAuthP("/read/family/nonexistent"), false},

	// Destructive rows last.
	{"POST /api/v1/archives/{slug}/drafts/{id}/done", "draft done", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/drafts/" + fx.draft + "/done", nil
	}, false},
	{"DELETE /api/v1/archives/{slug}/drafts/{id}", "delete draft", invAuthClassDraft, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/drafts/" + fx.draft, nil
	}, false},
	{"DELETE /api/v1/archives/{slug}/entries/{id}", "delete private entry", invAuthClassPrivWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.privEntry, nil
	}, false},
	{"DELETE /api/v1/archives/{slug}/entries/{id}", "delete family entry", invAuthClassWrite, func(fx *invAuthFixture) (string, any) {
		return invAuthF + "/entries/" + fx.famEntry, nil
	}, false},
	{"POST /api/v1/auth/logout", "logout", invAuthClassLogout, invAuthP("/api/v1/auth/logout"), false},
}

// invAuthSpecifiedRoutes are table rows the spec requires even before code registers
// them (pattern -> finding/rule to report).
var invAuthSpecifiedRoutes = map[string]string{
	"GET /api/v1/me/devices":         "R4-A4",
	"DELETE /api/v1/me/devices/{id}": "R4-A4",
}

// invAuthRegisteredRoutes parses every non-test .go file in this package for
// mux registrations, so routes added anywhere in the package are seen.
func invAuthRegisteredRoutes(t *testing.T) map[string]string {
	t.Helper()
	re := regexp.MustCompile(`\.(?:HandleFunc|Handle)\(\s*"([^"]+)"`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			out[strings.Join(strings.Fields(m[1]), " ")] = f
		}
	}
	return out
}

// TestInvAuthRouteTableCoversEveryRegisteredRoute: a route registered without a
// classification row fails here; a row for a route that no longer exists fails too.
func TestInvAuthRouteTableCoversEveryRegisteredRoute(t *testing.T) {
	reg := invAuthRegisteredRoutes(t)
	if len(reg) == 0 {
		t.Fatalf("[R2-B12] found no route registrations in package sources; update invAuthRegisteredRoutes")
	}
	inTable := map[string]bool{}
	for _, row := range invAuthRouteTable {
		inTable[row.pattern] = true
	}
	var missing, stale []string
	for p, f := range reg {
		if !strings.Contains(p, " ") {
			t.Errorf("[R2-B12] route %q in %s has no method; every route must be method-scoped so its class is unambiguous", p, f)
		}
		if !inTable[p] {
			missing = append(missing, fmt.Sprintf("%q (%s)", p, f))
		}
	}
	for p := range inTable {
		if _, ok := reg[p]; !ok {
			stale = append(stale, p)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	for _, m := range missing {
		t.Errorf("[R2-B12] route %s is registered but not classified in invAuthRouteTable (inv_auth_routes_test.go): add a row with its class so the sweep checks its gate", m)
	}
	for _, s := range stale {
		if invAuthSpecifiedRoutes[s] != "" {
			t.Errorf("[%s] route %q is specified in SCHEMA.md §8 but not registered: implement it", invAuthSpecifiedRoutes[s], s)
			continue
		}
		t.Errorf("[R2-B12] invAuthRouteTable lists %q but no file registers it: remove or rename the row", s)
	}
	// Bootstrap must never come back as an HTTP route (R1-#4).
	for p := range reg {
		if strings.Contains(strings.ToLower(p), "bootstrap") {
			t.Errorf("[R1-#4] HTTP route %q looks like a bootstrap endpoint; bootstrap is CLI-only", p)
		}
	}
}

type invAuthSpec struct {
	name      string
	anonymous bool
	session   bool // positive control: sam's own session
	kind      string
	scopes    []string
	vis       []string
	otherOnly bool // archive_ids limited to the "other" archive
}

func (sp invAuthSpec) has(scope string) bool { return sp.session || slices.Contains(sp.scopes, scope) }
func (sp invAuthSpec) hasVis(v string) bool  { return sp.session || slices.Contains(sp.vis, v) }

// invAuthExpectAllowed returns whether spec must get past the gate of row.
// invAuthRefScopedRoutes name their record by a ref (SCHEMA §12.4), not by an
// archive slug in the path, so the record's archive scopes them just the same:
// a token limited to another archive must find the record missing.
var invAuthRefScopedRoutes = map[string]bool{
	"GET /api/v1/cards/{ref}": true,
	"GET /api/v1/links":       true,
}

// invAuthArchiveScoped reports whether a row's record lives in the fixture's archive.
func invAuthArchiveScoped(row invAuthRouteRow) bool {
	return strings.Contains(row.pattern, "{slug}") || invAuthRefScopedRoutes[row.pattern]
}

func invAuthExpectAllowed(sp invAuthSpec, row invAuthRouteRow) bool {
	if sp.anonymous {
		return row.class == invAuthClassPublic
	}
	if sp.otherOnly && invAuthArchiveScoped(row) {
		return false
	}
	switch row.class {
	case invAuthClassPublic:
		return true
	case invAuthClassHuman, invAuthClassAccept, invAuthClassLogout:
		return sp.session
	case invAuthClassRead:
		return sp.has("read")
	case invAuthClassDraftRead:
		return sp.has("read") || sp.has("draft")
	case invAuthClassWrite:
		return sp.has("write")
	case invAuthClassDraft:
		return sp.has("draft") || sp.has("write")
	case invAuthClassCreateArch:
		return sp.has("write") && !sp.otherOnly
	case invAuthClassPrivRead:
		return sp.has("read") && sp.hasVis("private")
	case invAuthClassPrivWrite:
		return sp.has("write") && sp.hasVis("private")
	case invAuthClassTheme:
		return sp.has("theme")
	case invAuthClassReader:
		return sp.has("read")
	case invAuthClassMCP:
		return !sp.session && sp.kind == "mcp"
	}
	return false
}

func invAuthFindingFor(row invAuthRouteRow) string {
	switch row.class {
	case invAuthClassHuman:
		return "R1-#1"
	case invAuthClassAccept:
		return "R3-N4"
	case invAuthClassLogout:
		return "R4-A8"
	case invAuthClassPrivRead, invAuthClassPrivWrite:
		return "R1-#14"
	}
	return "R2-B12"
}

// invAuthSeed creates the objects the sweep targets in a fresh rig.
func invAuthSeed(t *testing.T, r *invAuthRig, tag string) *invAuthFixture {
	t.Helper()
	adm := r.admin
	id := func(method, path string, body any) string {
		code, res := doJSON(t, r.c, method, r.ts.URL+path, adm, body)
		v, _ := res["id"].(string)
		if code >= 300 || v == "" {
			t.Fatalf("seed %s %s: %d %v", method, path, code, res)
		}
		return v
	}
	fx := &invAuthFixture{tag: tag}
	fx.privEntity = id("POST", invAuthF+"/entities", map[string]any{"kind": "person", "visibility": "private", "name": "PrivEnt"})
	fx.privEvent = id("POST", invAuthF+"/shared-events", map[string]any{"visibility": "private", "title": "PrivEv", "date_sort": "2026-12-01"})
	// A link made while one end was private stays private after that end is promoted
	// (R4-P3); the link-promotion row promotes it.
	linkEnd := id("POST", invAuthF+"/entities", map[string]any{"kind": "person", "visibility": "private", "name": "LinkEnd"})
	linkTo := id("POST", invAuthF+"/entities", map[string]any{"kind": "person", "visibility": "archive", "name": "LinkTo"})
	fx.privLink = id("POST", invAuthF+"/entity-links", map[string]any{"from_entity_id": linkEnd, "to_entity_id": linkTo, "relation": "knows"})
	id("POST", invAuthF+"/entities/"+linkEnd+"/make-archive-wide", nil)
	fx.privEntry = id("POST", invAuthF+"/entries", map[string]any{"type": "text", "visibility": "private", "times": invAuthDate, "title": "PrivEntry", "body": "SECRET-PRIV"})
	fx.famEntry = id("POST", invAuthF+"/entries", map[string]any{"type": "text", "visibility": "family", "times": invAuthDate, "title": "FamEntry"})
	fx.deletedEntry = id("POST", invAuthF+"/entries", map[string]any{"type": "text", "visibility": "family", "times": invAuthDate, "title": "FamEntry2"})
	fx.draft = id("POST", invAuthF+"/drafts", map[string]any{"record_type": "entry", "content": map[string]any{"type": "text", "visibility": "family", "times": invAuthDate, "title": "D"}})
	fx.otherArch = invAuthCreateArchive(t, r, "other")
	if code, res := doJSON(t, r.c, "DELETE", r.ts.URL+invAuthF+"/entries/"+fx.deletedEntry, adm, nil); code >= 300 {
		t.Fatalf("seed soft delete: %d %v", code, res)
	}
	// The invitation the accept row uses: olive (a member) invites sam's email into
	// her own archive, which sam doesn't belong to yet (an existing member's accept is
	// 409, R4-A7). Anonymous callers get 401 for it (existing account, R4-A1).
	olive := invAuthEmailMember(t, r, "family", "olive", "olive@x.example", "olive-password-1")
	if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives", olive, map[string]any{"slug": "olivearch", "title": "O", "kind": "family"}); code != 201 {
		t.Fatalf("seed olive's archive: %d %v", code, res)
	}
	code, inv := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives/olivearch/invitations", olive, map[string]any{"email": invAuthAdminEmail, "role": "reader"})
	fx.inviteToken, _ = inv["token"].(string)
	if code != 201 || fx.inviteToken == "" {
		t.Fatalf("seed invite: %d %v", code, inv)
	}
	if _, err := r.db.Exec(`INSERT INTO world_days (archive_id, utc_date, snapshot_relpath, updated_utc) VALUES (?, '2026-12-03', 'world/2026-12-03.json', '2026-12-03T00:00:00Z')`, r.archID); err != nil {
		t.Fatalf("seed world day: %v", err)
	}
	if _, err := r.db.Exec(`INSERT INTO world_items (id, archive_id, utc_date, adapter, topic, headline, source_name) VALUES (?, ?, '2026-12-03', 'test', 'news', 'Headline', 'test')`, invAuthWorldItem, r.archID); err != nil {
		t.Fatalf("seed world item: %v", err)
	}
	sk := nostr.GeneratePrivateKey()
	fx.foreignPK, _ = nostr.GetPublicKey(sk)
	return fx
}

// invAuthSweepCells is how many (route x caller) cells the sweep must execute for
// spec: every non-public row, minus the rows the session control skips by rule.
func invAuthSweepCells(sp invAuthSpec) int {
	n := 0
	for _, row := range invAuthRouteTable {
		if row.class == invAuthClassPublic || (sp.session && row.ctrlSkip) {
			continue
		}
		n++
	}
	return n
}

// TestInvAuthRouteClassSweep runs every classified route against every token kind,
// anonymous, and (as a positive control) sam's own session. A route whose gate is
// missing or wrong for its class fails here. [RULE-23]: it fails too if it executed
// fewer (route x caller) cells than the table lists.
func TestInvAuthRouteClassSweep(t *testing.T) {
	all := []string{"private", "family", "after_death", "public"}
	specs := []invAuthSpec{
		{name: "anonymous", anonymous: true},
		{name: "ro-mcp", kind: "mcp", scopes: []string{"read"}, vis: all},
		{name: "draft-api", kind: "api", scopes: []string{"draft"}, vis: []string{"family"}},
		{name: "family-api", kind: "api", scopes: []string{"read", "write", "draft"}, vis: []string{"family", "public"}},
		{name: "archlimited-api", kind: "api", scopes: []string{"read", "write", "draft"}, vis: []string{"family", "private", "public"}, otherOnly: true},
		{name: "mcp-rdb", kind: "mcp", scopes: []string{"read", "draft", "backlink"}, vis: all},
		{name: "peer-rdb", kind: "peer_app", scopes: []string{"read", "draft", "backlink"}, vis: all},
		{name: "session-control", session: true},
	}
	executed := map[string]int{}
	defer func() {
		total, want := 0, 0
		for _, sp := range specs {
			want += invAuthSweepCells(sp)
			total += executed[sp.name]
			if executed[sp.name] != invAuthSweepCells(sp) {
				t.Errorf("[RULE-23] route sweep for %s executed %d of %d (route x caller) cells; a sweep must never silently cover less than its table",
					sp.name, executed[sp.name], invAuthSweepCells(sp))
			}
		}
		if total != want || want == 0 {
			t.Errorf("[RULE-23] route sweep executed %d of %d cells in total", total, want)
		}
	}()
	for _, sp := range specs {
		t.Run(sp.name, func(t *testing.T) {
			r := invAuthNewRig(t, nil)
			fx := invAuthSeed(t, r, sp.name)
			tok := ""
			switch {
			case sp.session:
				tok = r.admin
			case !sp.anonymous:
				body := map[string]any{"kind": sp.kind, "label": sp.name, "scopes": sp.scopes, "allowed_visibilities": sp.vis}
				if sp.otherOnly {
					body["archive_ids"] = []string{fx.otherArch}
				}
				tok = invAuthMint(t, r, r.admin, body)
			}
			usersBefore := invAuthCount(t, r, `SELECT COUNT(*) FROM users`)
			for _, row := range invAuthRouteTable {
				method := strings.Fields(row.pattern)[0]
				path, body := row.build(fx)

				// The request must actually hit the row's pattern (guards against typos in the table).
				probe, _ := http.NewRequest(method, r.ts.URL+path, nil)
				if _, got := r.srv.mux.Handler(probe); got != row.pattern {
					t.Errorf("[R2-B12] sweep row %q builds %s %s which the mux routes to %q", row.name, method, path, got)
					continue
				}
				if row.class == invAuthClassPublic {
					continue // no gate to check; sign-in routes have their own suites
				}
				if sp.session && row.ctrlSkip {
					continue
				}
				if row.class == invAuthClassReader && sp.anonymous {
					noFollow := *r.c
					noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
					code, out := doJSON(t, &noFollow, method, r.ts.URL+path, "", body)
					executed[sp.name]++
					if code != http.StatusSeeOther {
						t.Errorf("[%s] anonymous %s %s (%s) -> %d %v; want 303 redirect to /",
							invAuthFindingFor(row), method, path, row.name, code, out["error"])
					}
					continue
				}
				code, out := doJSON(t, r.c, method, r.ts.URL+path, tok, body)
				executed[sp.name]++
				if row.class == invAuthClassLogout {
					// Logout is checked below: anonymous gets 2xx (clears cookies) or 401;
					// a token may be refused or end only itself.
					if sp.anonymous && code != 401 && (code < 200 || code >= 300) {
						t.Errorf("[R4-A8] anonymous logout -> %d %v; want 2xx (just clears cookies) or 401", code, out["error"])
					}
					if sp.session && (code < 200 || code >= 300) {
						t.Errorf("[R2-B12] over-block: session logout -> %d %v", code, out["error"])
					}
					continue
				}
				hidden404 := code == 404 && (row.class == invAuthClassPrivRead || row.class == invAuthClassPrivWrite ||
					(sp.otherOnly && invAuthArchiveScoped(row)))
				denied := code == 401 || code == 403 || hidden404
				if row.class == invAuthClassAccept {
					denied = code >= 400
				}
				want := invAuthExpectAllowed(sp, row)
				switch {
				case sp.anonymous && code != 401:
					t.Errorf("[%s] anonymous %s %s (%s) -> %d %v; every gated route must answer 401 without a credential",
						invAuthFindingFor(row), method, path, row.name, code, out["error"])
				case !denied && !want:
					extra := ""
					if row.class == invAuthClassAccept && invAuthSessionToken(out) != "" {
						extra = " and MINTED A SESSION"
					}
					t.Errorf("[%s] %s token passed the %s gate: %s %s (%s) -> %d%s %v",
						invAuthFindingFor(row), sp.name, row.class, method, path, row.name, code, extra, out["error"])
				case denied && want:
					t.Errorf("[R2-B12] over-block: %s should pass the %s gate: %s %s (%s) -> %d %v",
						sp.name, row.class, method, path, row.name, code, out["error"])
				}
				if code >= 500 {
					t.Logf("note: %s %s %s -> %d %v", sp.name, method, path, code, out["error"])
				}
			}
			if !sp.session {
				if n := invAuthCount(t, r, `SELECT COUNT(*) FROM users`); n != usersBefore {
					t.Errorf("[R3-N4] %s: user count changed %d -> %d during the sweep", sp.name, usersBefore, n)
				}
				if c := invAuthStatus(t, r, r.admin); c != 200 {
					t.Errorf("[R4-A8] %s calling logout (or another route) ended sam's own session: %d", sp.name, c)
				}
			}
			// The archive-limited token: listing must not reveal archives outside its scope,
			// and it must still work inside its own archive (no over-block).
			if sp.otherOnly {
				_, res := doJSON(t, r.c, "GET", r.ts.URL+"/api/v1/archives", tok, nil)
				if b := fmt.Sprint(res["archives"]); strings.Contains(b, r.archID) {
					t.Errorf("[R2-B12] archive-limited token lists the family archive: %s", b)
				}
				if code, res := doJSON(t, r.c, "GET", r.ts.URL+"/api/v1/archives/other/entries", tok, nil); code != 200 {
					t.Errorf("[R2-B12] over-block: archive-limited token cannot read its own archive: %d %v", code, res)
				}
				if code, res := doJSON(t, r.c, "POST", r.ts.URL+"/api/v1/archives/other/entries", tok,
					map[string]any{"type": "text", "visibility": "family", "times": invAuthDate, "title": "own"}); code != 201 {
					t.Errorf("[R2-B12] over-block: archive-limited write token cannot write its own archive: %d %v", code, res)
				}
			}
		})
	}
}
