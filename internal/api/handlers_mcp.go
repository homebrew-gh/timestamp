package api

// SCHEMA §11.4: /mcp, the Streamable HTTP transport for the thin MCP tool
// layer, and the proof route the get_proof tool uses.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCPVersion is reported in the MCP server's implementation info.
var MCPVersion = "dev"

// maxMCPBodyBytes caps POST /mcp JSON-RPC request bodies (36 MiB covers
// upload_media's 25 MiB base64 payload plus JSON overhead).
var maxMCPBodyBytes int64 = 36 << 20

// inProcessTransport serves API calls from the MCP tools straight through
// the server's own handler, so every call goes through the same routes,
// middleware and checks as an HTTP client's.
type inProcessTransport struct {
	s          *Server
	remoteAddr string
}

func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.RemoteAddr = t.remoteAddr
	r.RequestURI = r.URL.RequestURI()
	rec := httptest.NewRecorder()
	t.s.ServeHTTP(rec, r)
	res := rec.Result()
	res.Request = req
	return res, nil
}

func (s *Server) mcpHandler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		api := &mcpserver.API{
			Base:   "http://timestamp.internal",
			Token:  tok,
			Client: &http.Client{Transport: inProcessTransport{s: s, remoteAddr: r.RemoteAddr}, Timeout: 5 * time.Minute},
		}
		return mcpserver.New(api, MCPVersion)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authz := r.Header.Get("Authorization")
		if !strings.HasPrefix(authz, "Bearer ") {
			s.writeError(w, auth.ErrUnauthorized)
			return
		}
		p, err := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), nil)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if p.TokenKind != "mcp" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxMCPBodyBytes)
		h.ServeHTTP(w, r)
	})
}

// handleGetEntryProof serves entry.json.ots (SCHEMA §11.4). Hidden == missing.
func (s *Server) handleGetEntryProof(w http.ResponseWriter, r *http.Request, p *auth.Principal, _ []byte) {
	acc, err := s.requireArchiveAccess(r.Context(), p, r.PathValue("slug"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	entryID := r.PathValue("id")
	defer s.locker.Lock(entryID)()
	visCond, visArgs := visibleEntryWhere("e", p, s.now().Format(time.RFC3339), "all")
	var relpath string
	q := fmt.Sprintf(`SELECT e.manifest_relpath FROM entries e WHERE e.archive_id = ? AND e.id = ? AND %s`, visCond)
	err = s.db.QueryRowContext(r.Context(), q, append([]any{acc.ArchiveID, entryID}, visArgs...)...).Scan(&relpath)
	if errors.Is(err, sql.ErrNoRows) {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	if err != nil {
		s.writeError(w, err)
		return
	}
	archDir := filepath.Join(s.cfg.DataDir, "archives", acc.Slug)
	manAbs, err := archive.SafeJoinInside(archDir, filepath.FromSlash(relpath))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	entryDir := filepath.Dir(manAbs)
	var st struct {
		OTS struct {
			ProofRelpath *string `json:"proof_relpath"`
		} `json:"ots"`
	}
	raw, err := os.ReadFile(filepath.Join(entryDir, "entry.state.json"))
	if err != nil || json.Unmarshal(raw, &st) != nil || st.OTS.ProofRelpath == nil || strings.TrimSpace(*st.OTS.ProofRelpath) == "" {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	proofAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(*st.OTS.ProofRelpath))
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	b, err := os.ReadFile(proofAbs)
	if err != nil {
		s.writeError(w, auth.ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}
