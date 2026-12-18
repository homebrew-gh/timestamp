package api

// docs/openapi.json describes the public HTTP API. These tests fail when it
// and the server drift apart: a route added, removed or re-gated without the
// spec following, a spec path the real mux doesn't route, or a broken $ref.

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

const openAPIFile = "../../docs/openapi.json"

// openAPINonAPIRoutes are the registered routes that are not part of the
// HTTP API: the shell's pages and assets, theme files and the no-script
// reader (SCHEMA §11.2). Every other registered route must be in the spec.
var openAPINonAPIRoutes = map[string]string{
	"GET /{$}":                   "shell page",
	"GET /shell/{path...}":       "shell assets",
	"GET /themes/{path...}":      "theme files for the sandboxed frame",
	"GET /read/{slug}/":          "fallback reader (HTML)",
	"GET /read/{slug}/{entryId}": "fallback reader (HTML)",
}

var openAPIMethods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

type openAPIAccess struct {
	Credential string   `json:"credential"`
	Scopes     []string `json:"scopes"`
}

type openAPIOp struct {
	pattern string
	raw     map[string]any
	access  openAPIAccess
}

func loadOpenAPI(t *testing.T) (map[string]any, []openAPIOp) {
	t.Helper()
	b, err := os.ReadFile(openAPIFile)
	if err != nil {
		t.Fatalf("[OPENAPI] read %s: %v", openAPIFile, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("[OPENAPI] %s is not JSON: %v", openAPIFile, err)
	}
	paths, _ := doc["paths"].(map[string]any)
	var ops []openAPIOp
	for p, item := range paths {
		m, _ := item.(map[string]any)
		for k, v := range m {
			if !slices.Contains(openAPIMethods, k) {
				t.Errorf("[OPENAPI] %s has %q, which is not an operation; keep path items to operations only", p, k)
				continue
			}
			raw, _ := v.(map[string]any)
			op := openAPIOp{pattern: strings.ToUpper(k) + " " + p, raw: raw}
			ab, _ := json.Marshal(raw["x-timestamp-access"])
			_ = json.Unmarshal(ab, &op.access)
			ops = append(ops, op)
		}
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].pattern < ops[j].pattern })
	return doc, ops
}

// openAPIRegistrations maps each route registered in this package's sources
// to the handler expression it is registered with.
func openAPIRegistrations(t *testing.T) map[string]string {
	t.Helper()
	re := regexp.MustCompile(`\.(?:HandleFunc|Handle)\(\s*"([^"]+)",\s*(.*)\)\s*\n`)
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
			out[strings.Join(strings.Fields(m[1]), " ")] = strings.TrimSpace(m[2])
		}
	}
	return out
}

// openAPIAccessOf is the credential a registration's wrapper demands.
func openAPIAccessOf(expr string) (openAPIAccess, bool) {
	if m := regexp.MustCompile(`^s\.withAnyScope\(\[\]string\{([^}]*)\}`).FindStringSubmatch(expr); m != nil {
		var sc []string
		for _, x := range strings.Split(m[1], ",") {
			sc = append(sc, strings.Trim(strings.TrimSpace(x), `"`))
		}
		return openAPIAccess{"scoped", sc}, true
	}
	wrappers := []struct {
		prefix string
		acc    openAPIAccess
	}{
		{"s.withReadScope(", openAPIAccess{"scoped", []string{"read"}}},
		{"s.withWriteScopeMaxBody(", openAPIAccess{"scoped", []string{"write"}}},
		{"s.withWriteScope(", openAPIAccess{"scoped", []string{"write"}}},
		{"s.withDraftOrWriteScope(", openAPIAccess{"scoped", []string{"draft", "write"}}},
		{"s.withUploadWriteScope(", openAPIAccess{"scoped", []string{"write", "capture"}}},
		{"s.withThemeUploadScope(", openAPIAccess{"scoped", []string{"theme"}}},
		{"s.withThemeScope(", openAPIAccess{"scoped", []string{"theme"}}},
		{"s.withHumanAuth(", openAPIAccess{Credential: "human"}},
		{"s.mcpHandler(", openAPIAccess{Credential: "mcp_key"}},
	}
	for _, w := range wrappers {
		if strings.HasPrefix(expr, w.prefix) {
			return w.acc, true
		}
	}
	if regexp.MustCompile(`^s\.handle\w+$`).MatchString(expr) {
		return openAPIAccess{Credential: "none"}, true
	}
	return openAPIAccess{}, false
}

// TestOpenAPICoversEveryRoute: the spec's operations are exactly the
// registered API routes, each with the credential its wrapper demands.
func TestOpenAPICoversEveryRoute(t *testing.T) {
	_, ops := loadOpenAPI(t)
	reg := openAPIRegistrations(t)
	if len(reg) < 90 || len(ops) < 90 {
		t.Fatalf("[OPENAPI] coverage guard: %d registered routes, %d spec operations; expected both well over 90", len(reg), len(ops))
	}
	inSpec := map[string]openAPIOp{}
	for _, op := range ops {
		inSpec[op.pattern] = op
	}
	for p, why := range openAPINonAPIRoutes {
		if _, ok := reg[p]; !ok {
			t.Errorf("[OPENAPI] openAPINonAPIRoutes lists %q (%s), which is no longer registered: remove it", p, why)
		}
		if strings.Contains(p, " /api/") || strings.HasSuffix(p, " /mcp") {
			t.Errorf("[OPENAPI] %q is an API route; it can't be excluded from the spec", p)
		}
		if _, ok := inSpec[p]; ok {
			t.Errorf("[OPENAPI] %q is excluded as non-API but also in the spec", p)
		}
	}
	var missing []string
	for p, expr := range reg {
		if _, skip := openAPINonAPIRoutes[p]; skip {
			continue
		}
		op, ok := inSpec[p]
		if !ok {
			missing = append(missing, p)
			continue
		}
		want, known := openAPIAccessOf(expr)
		if !known {
			t.Errorf("[OPENAPI] %s is registered with %q; teach openAPIAccessOf what that wrapper demands", p, expr)
			continue
		}
		if op.access.Credential != want.Credential || !slices.Equal(op.access.Scopes, want.Scopes) {
			t.Errorf("[OPENAPI] %s: spec x-timestamp-access %+v, but the route is registered with %s, which demands %+v", p, op.access, expr, want)
		}
	}
	sort.Strings(missing)
	for _, p := range missing {
		t.Errorf("[OPENAPI] %s is registered but not in docs/openapi.json: add the operation", p)
	}
	for _, op := range ops {
		if _, ok := reg[op.pattern]; !ok {
			t.Errorf("[OPENAPI] docs/openapi.json has %s, which the server does not register: remove it or fix the path", op.pattern)
		}
	}
}

// TestOpenAPIPathsRouteOnTheRealMux: every spec operation, with its path
// parameters filled in, is routed by the running server's mux to exactly that
// pattern, so the spec's paths are real routes and not near misses.
func TestOpenAPIPathsRouteOnTheRealMux(t *testing.T) {
	_, ops := loadOpenAPI(t)
	r := invStoreNewRig(t)
	param := regexp.MustCompile(`\{(\w+)\}`)
	checked := 0
	for _, op := range ops {
		method, path, _ := strings.Cut(op.pattern, " ")
		concrete := param.ReplaceAllStringFunc(path, func(m string) string { return "v-" + strings.Trim(m, "{}") })
		req := httptest.NewRequest(method, concrete, nil)
		_, got := r.srv.mux.Handler(req)
		if got != op.pattern {
			t.Errorf("[OPENAPI] %s %s routes to %q on the real mux, want %q", method, concrete, got, op.pattern)
		}
		checked++
	}
	if checked != len(ops) || checked < 90 {
		t.Fatalf("[OPENAPI] coverage guard: routed %d of %d operations", checked, len(ops))
	}
}

// TestOpenAPIIsWellFormed: the document is OpenAPI 3.1 with unique operation
// ids, declared path parameters, a success answer on every operation, and
// no $ref that points nowhere.
func TestOpenAPIIsWellFormed(t *testing.T) {
	doc, ops := loadOpenAPI(t)
	if doc["openapi"] != "3.1.0" {
		t.Errorf("[OPENAPI] openapi = %v, want 3.1.0", doc["openapi"])
	}
	info, _ := doc["info"].(map[string]any)
	// The spec's version follows the version the server reports.
	rec := httptest.NewRecorder()
	(&Server{}).handleHealth(rec, httptest.NewRequest("GET", "/api/v1/health", nil))
	var health struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &health)
	if health.Version == "" || info["version"] != health.Version {
		t.Errorf("[OPENAPI] info.version = %v, but GET /api/v1/health reports %q", info["version"], health.Version)
	}
	ids := map[string]string{}
	param := regexp.MustCompile(`\{(\w+)\}`)
	for _, op := range ops {
		_, path, _ := strings.Cut(op.pattern, " ")
		id, _ := op.raw["operationId"].(string)
		if id == "" {
			t.Errorf("[OPENAPI] %s has no operationId", op.pattern)
		} else if prev, dup := ids[id]; dup {
			t.Errorf("[OPENAPI] operationId %q is used by %s and %s", id, prev, op.pattern)
		}
		ids[id] = op.pattern
		if s, _ := op.raw["summary"].(string); strings.TrimSpace(s) == "" {
			t.Errorf("[OPENAPI] %s has no summary", op.pattern)
		}
		switch op.access.Credential {
		case "none", "human", "mcp_key":
			if len(op.access.Scopes) != 0 {
				t.Errorf("[OPENAPI] %s: credential %s takes no scopes", op.pattern, op.access.Credential)
			}
		case "scoped":
			if len(op.access.Scopes) == 0 {
				t.Errorf("[OPENAPI] %s: scoped access lists no scopes", op.pattern)
			}
		default:
			t.Errorf("[OPENAPI] %s: x-timestamp-access.credential %q is not none, human, mcp_key or scoped", op.pattern, op.access.Credential)
		}
		var want []string
		for _, m := range param.FindAllStringSubmatch(path, -1) {
			want = append(want, m[1])
		}
		var got []string
		params, _ := op.raw["parameters"].([]any)
		for _, p := range params {
			pm, _ := p.(map[string]any)
			if pm["in"] == "path" {
				got = append(got, fmt.Sprint(pm["name"]))
				if pm["required"] != true {
					t.Errorf("[OPENAPI] %s: path parameter %v must be required", op.pattern, pm["name"])
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("[OPENAPI] %s declares path parameters %v, the path has %v", op.pattern, got, want)
		}
		resps, _ := op.raw["responses"].(map[string]any)
		ok := false
		for code := range resps {
			if strings.HasPrefix(code, "2") {
				ok = true
			}
		}
		if !ok {
			t.Errorf("[OPENAPI] %s documents no 2xx answer", op.pattern)
		}
	}
	// Every $ref resolves: local ones into this document, and the view
	// shapes into docs/theme-api-v1.schema.json.
	themeB, err := os.ReadFile("../../docs/theme-api-v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var themeDoc map[string]any
	if err := json.Unmarshal(themeB, &themeDoc); err != nil {
		t.Fatal(err)
	}
	refs := 0
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if r, ok := x["$ref"].(string); ok {
				refs++
				target := doc
				ptr := r
				if f, frag, ext := strings.Cut(r, "#"); ext && f != "" {
					if f != "theme-api-v1.schema.json" {
						t.Errorf("[OPENAPI] $ref %q points outside docs/openapi.json and docs/theme-api-v1.schema.json", r)
						return
					}
					target, ptr = themeDoc, "#"+frag
				}
				if !openAPIResolve(target, ptr) {
					t.Errorf("[OPENAPI] $ref %q does not resolve", r)
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(doc)
	if refs < 10 {
		t.Errorf("[OPENAPI] coverage guard: only %d $refs checked", refs)
	}
}

func openAPIResolve(doc map[string]any, ptr string) bool {
	if !strings.HasPrefix(ptr, "#/") {
		return false
	}
	var cur any = doc
	for _, part := range strings.Split(strings.TrimPrefix(ptr, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[part]; !ok {
			return false
		}
	}
	return cur != nil
}
