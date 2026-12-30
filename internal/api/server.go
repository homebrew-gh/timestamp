package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
	"github.com/homebrew-gh/timestamp/internal/auth"
	"github.com/homebrew-gh/timestamp/internal/config"
	"github.com/homebrew-gh/timestamp/internal/export"
	"github.com/homebrew-gh/timestamp/internal/jobs"
	"github.com/homebrew-gh/timestamp/internal/outbound"
	"github.com/homebrew-gh/timestamp/internal/secrets"
	"github.com/homebrew-gh/timestamp/internal/semantic"
)

const (
	maxJSONBodyBytes          = 4 << 20 // 4 MiB
	unknownAcctLimiterMaxKeys = 4096
	defaultPWLimitPerAddr     = 20
	defaultPWLimitPerAcct     = 50
	defaultPWLimitPerDev      = 5
	pwAddrWindow              = 15 * time.Minute
	pwAcctWindow              = 1 * time.Hour
	pwDevWindow               = 15 * time.Minute
)

// Server implements the TimeStamp /api/v1 HTTP surface.
type Server struct {
	captureMu           sync.Mutex // §11.3 capture limit check-and-record
	cfg                 config.Config
	db                  *sql.DB
	auth                *auth.Service
	mux                 *http.ServeMux
	locker              *archive.EntryLocker
	keyRing             *secrets.KeyRing
	worker              *jobs.Worker
	limiter             *rateLimiter
	pwLimiter           *rateLimiter
	unknownAcctLimiter  *rateLimiter
	emailSendLimiter    *rateLimiter
	loopbackXFFWarnOnce sync.Once
	rateLimitPerIP      int
	pwLimitPerAddr      int
	pwLimitPerAcct      int
	pwLimitPerDevice    int
	pwLimitsExplicit    bool
	now                 func() time.Time
	seamMu              sync.RWMutex
	allowedLocalHosts   []string
	transcribeURL       string
	transcribeModel     string
	transcribeLocal     bool
	allowRemoteTx       bool
	embed               embedConfig     // §11.10, guarded by seamMu
	embedStoreMu        sync.Mutex      // guards embedStore
	embedStore          *semantic.Store // the vector cache, opened on first use
	embedSyncMu         sync.Mutex      // one sync round at a time
	embedWriteMu        sync.Mutex      // serializes Forget vs SyncEmbeddings flush
	embedHTTPMu         sync.Mutex      // guards cached embedHTTP client
	embedHTTPKey        string          // allowlist key for embedHTTP
	embedHTTP           *http.Client    // reused HTTP client/transport for embeddings
	bgWg                sync.WaitGroup  // tracks scheduler, worker, and embedder goroutines
	mailerFn            func(to, subject, body string) error
	StartupWarnings     []string
}

// NewServer constructs an HTTP handler wired to all Phase 1 routes.
func NewServer(cfg config.Config, sqlDB *sql.DB, authSvc *auth.Service) *Server {
	if absDir, err := config.ResolveDataDir(cfg.DataDir); err == nil {
		cfg.DataDir = absDir
	}
	unknownLim := newRateLimiter()
	unknownLim.SetMaxKeys(unknownAcctLimiterMaxKeys)
	emailLim := newRateLimiter()
	emailLim.SetMaxKeys(unknownAcctLimiterMaxKeys)
	txModel := strings.TrimSpace(cfg.TranscribeModel)
	if txModel == "" {
		txModel = config.DefaultTranscribeModel
	}
	s := &Server{
		cfg:                cfg,
		db:                 sqlDB,
		auth:               authSvc,
		mux:                http.NewServeMux(),
		locker:             archive.NewEntryLocker(),
		limiter:            newRateLimiter(),
		pwLimiter:          newUnboundedRateLimiter(),
		unknownAcctLimiter: unknownLim,
		emailSendLimiter:   emailLim,
		rateLimitPerIP:     120,
		pwLimitPerAddr:     defaultPWLimitPerAddr,
		pwLimitPerAcct:     defaultPWLimitPerAcct,
		pwLimitPerDevice:   defaultPWLimitPerDev,
		now:                func() time.Time { return time.Now().UTC() },
		transcribeURL:      strings.TrimSpace(cfg.TranscribeURL),
		transcribeModel:    txModel,
		transcribeLocal:    cfg.TranscribeLocal,
		allowRemoteTx:      cfg.AllowRemoteTranscription,
		embed:              embedConfigFrom(cfg),
	}
	s.embedWarnIfNotAllowed()
	if rep, err := archive.ReconcileStartup(context.Background(), cfg.DataDir, sqlDB, s.locker); err != nil {
		msg := fmt.Sprintf("startup reconcile warning: %v", err)
		s.StartupWarnings = append(s.StartupWarnings, msg)
		fmt.Fprintln(os.Stderr, msg)
	} else if len(rep.Warnings) > 0 {
		s.StartupWarnings = append(s.StartupWarnings, rep.Warnings...)
		for _, w := range rep.Warnings {
			fmt.Fprintf(os.Stderr, "startup reconcile warning: %s\n", w)
		}
	}
	if kr, srep, err := secrets.RecoverAndLoadKeys(cfg.DataDir, sqlDB); err != nil {
		msg := fmt.Sprintf("startup secrets warning: %v", err)
		s.StartupWarnings = append(s.StartupWarnings, msg)
		fmt.Fprintln(os.Stderr, msg)
	} else {
		s.keyRing = kr
		if srep.Warning != "" {
			s.StartupWarnings = append(s.StartupWarnings, srep.Warning)
			fmt.Fprintln(os.Stderr, srep.Warning)
		}
	}
	if err := archive.RequeueMissingJobs(context.Background(), sqlDB, false, cfg.OTSEnabled); err != nil {
		msg := fmt.Sprintf("startup jobs sweep warning: %v", err)
		s.StartupWarnings = append(s.StartupWarnings, msg)
		fmt.Fprintln(os.Stderr, msg)
	}
	s.worker = jobs.NewWorker(sqlDB, "")
	s.auth.SetNostrDMChannelDisabler(s.disableEncryptedNostrDMChannelsTx)
	s.registerJobHandlers()
	s.registerRoutes()
	return s
}

// SetRateLimits overrides the per-IP request limit and (unless SetPasswordLimits was called) password limits.
func (s *Server) SetRateLimits(perAddressPerMinute, perAccount int) {
	s.rateLimitPerIP = perAddressPerMinute
	if !s.pwLimitsExplicit {
		s.pwLimitPerAddr = perAccount
		pwAcct := perAccount * 2
		if pwAcct < 20 {
			pwAcct = 20
		}
		if perAccount <= 0 {
			pwAcct = 0
		}
		s.pwLimitPerAcct = pwAcct
	}
}

// SetPasswordLimits overrides the password-failure ceilings (SCHEMA.md §8 SM 1).
func (s *Server) SetPasswordLimits(perAddress, perAccount, perDevice int) {
	s.pwLimitPerAddr = perAddress
	s.pwLimitPerAcct = perAccount
	s.pwLimitPerDevice = perDevice
	s.pwLimitsExplicit = true
}

// SetRateLimiterMaxKeys sets the capacity of the request-rate bucket map (SCHEMA.md §8 SM 1).
func (s *Server) SetRateLimiterMaxKeys(n int) {
	s.limiter.SetMaxKeys(n)
}

// AllowOutboundHostForTest adds hostOrCIDR to the admin integration allowlist (SCHEMA.md §10.8).
func (s *Server) AllowOutboundHostForTest(hostOrCIDR string) {
	s.seamMu.Lock()
	defer s.seamMu.Unlock()
	if trimmed := strings.TrimSpace(hostOrCIDR); trimmed != "" {
		s.allowedLocalHosts = append(s.allowedLocalHosts, trimmed)
	}
}

// OutboundIPAllowed enforces the §10.4 address policy for user-supplied URLs (SCHEMA.md §10.8).
func (s *Server) OutboundIPAllowed(addr netip.Addr) bool {
	return outbound.IPAllowed(addr)
}

// OutboundClient returns an SSRF-safe *http.Client for user-supplied URLs (true) or admin integrations (false).
func (s *Server) OutboundClient(userSupplied bool) *http.Client {
	return s.outboundClientWithTimeout(userSupplied, 0)
}

func (s *Server) outboundPolicy(userSupplied bool, timeout time.Duration) outbound.Policy {
	if userSupplied {
		return outbound.Policy{
			UserSupplied: true,
			Timeout:      timeout,
		}
	}
	s.seamMu.RLock()
	extra := append([]string(nil), s.allowedLocalHosts...)
	s.seamMu.RUnlock()
	allowed := append([]string(nil), s.cfg.OutboundAllowedHosts...)
	allowed = append(allowed, extra...)
	return outbound.Policy{
		UserSupplied:      false,
		AllowLocalEntries: allowed,
		Timeout:           timeout,
	}
}

func (s *Server) outboundClientWithTimeout(userSupplied bool, timeout time.Duration) *http.Client {
	return outbound.NewClient(s.outboundPolicy(userSupplied, timeout))
}

func (s *Server) clientIPForRequest(r *http.Request) string {
	if !s.cfg.TrustProxy && len(r.Header.Values("X-Forwarded-For")) > 0 {
		if peerIP := parsePeerIP(r); peerIP != nil && peerIP.IsLoopback() {
			s.loopbackXFFWarnOnce.Do(func() {
				msg := "warning: X-Forwarded-For received from loopback peer while --trust-proxy is disabled; set --trust-proxy if behind a reverse proxy"
				s.StartupWarnings = append(s.StartupWarnings, msg)
				fmt.Fprintln(os.Stderr, msg)
			})
		}
	}
	trusted := parseTrustedProxyCIDRs(s.cfg.TrustedProxies, s.cfg.TrustProxy)
	return clientIPFromRequest(r, s.cfg.TrustProxy, trusted)
}

func (s *Server) checkAuthRateLimit(r *http.Request, _ string) error {
	return s.checkAuthIPRateLimit(r)
}

func (s *Server) checkAuthIPRateLimit(r *http.Request) error {
	now := s.now()
	ip := s.clientIPForRequest(r)
	if !s.limiter.Allow("ip:"+ip, now, s.rateLimitPerIP, time.Minute) {
		return ErrRateLimited
	}
	return nil
}

func (s *Server) resolveCanonicalLoginAccount(ctx context.Context, ident string) (bucketKey, userID string) {
	trimmed := strings.TrimSpace(ident)
	if trimmed == "" {
		return "", ""
	}
	var uid string
	if err := s.db.QueryRowContext(ctx,
		`SELECT id FROM users WHERE username = ? OR (email = ? AND email_verified_utc IS NOT NULL)`,
		trimmed, strings.ToLower(trimmed),
	).Scan(&uid); err == nil && uid != "" {
		return "uid:" + uid, uid
	}
	return "raw:" + strings.ToLower(trimmed), ""
}

// reservePasswordCheck implements the single password limiter (SCHEMA.md §8 SM 1):
// atomically reserves slots BEFORE argon2 runs. When allowDeviceBypass is true and a valid
// timestamp_device cookie for targetUserID is presented, only that device's bucket is checked.
func (s *Server) reservePasswordCheck(r *http.Request, targetUserID, ident string, allowDeviceBypass bool) (release func(refund bool), err error) {
	now := s.now()
	if allowDeviceBypass && targetUserID != "" {
		if c, cErr := r.Cookie(auth.DeviceCookieName); cErr == nil && c.Value != "" {
			if devID, ok := s.auth.LookupValidTrustedDevice(r.Context(), c.Value, targetUserID); ok {
				devKey := "dev:" + devID
				tok, okDev := s.pwLimiter.Reserve(devKey, now, s.pwLimitPerDevice, pwDevWindow)
				if !okDev {
					return nil, ErrRateLimited
				}
				return func(refund bool) {
					bgCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
					defer cancel()
					if refund {
						s.pwLimiter.Release(devKey, tok)
						s.auth.TouchTrustedDevice(bgCtx, devID)
					} else {
						s.auth.RecordTrustedDeviceFailure(bgCtx, devID, s.pwLimitPerDevice)
					}
				}, nil
			}
		}
	}

	if allowDeviceBypass {
		if err := s.checkAuthIPRateLimit(r); err != nil {
			return nil, err
		}
	}

	ip := s.clientIPForRequest(r)
	addrKey := "addr:" + ip
	var realAcctKey, unknownAcctKey string
	if targetUserID != "" {
		realAcctKey = "acct:uid:" + targetUserID
	} else {
		bucket, uid := s.resolveCanonicalLoginAccount(r.Context(), ident)
		if uid != "" {
			realAcctKey = "acct:uid:" + uid
		} else if bucket != "" {
			unknownAcctKey = "acct:" + bucket
		}
	}

	if realAcctKey != "" || unknownAcctKey == "" {
		tAddr, tAcct, ok := s.pwLimiter.ReserveTwo(addrKey, s.pwLimitPerAddr, pwAddrWindow, realAcctKey, s.pwLimitPerAcct, pwAcctWindow, now)
		if !ok {
			return nil, ErrRateLimited
		}
		return func(refund bool) {
			if refund {
				s.pwLimiter.ReleaseTwo(addrKey, tAddr, realAcctKey, tAcct)
			}
		}, nil
	}

	// Nonexistent login identifiers are isolated in a bounded fail-closed limiter
	// so rotating unknown usernames cannot bloat pwLimiter unboundedly (R5-A6),
	// while keeping all real account buckets non-evicting (Rule 17).
	tAddr, okAddr := s.pwLimiter.Reserve(addrKey, now, s.pwLimitPerAddr, pwAddrWindow)
	if !okAddr {
		return nil, ErrRateLimited
	}
	tUnknown, okUnknown := s.unknownAcctLimiter.Reserve(unknownAcctKey, now, s.pwLimitPerAcct, pwAcctWindow)
	if !okUnknown {
		s.pwLimiter.Release(addrKey, tAddr)
		return nil, ErrRateLimited
	}
	return func(refund bool) {
		if refund {
			s.pwLimiter.Release(addrKey, tAddr)
			s.unknownAcctLimiter.Release(unknownAcctKey, tUnknown)
		}
	}, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/themes/") || strings.HasPrefix(r.URL.RawPath, "/themes/") || strings.HasPrefix(r.RequestURI, "/themes/") {
		s.handleThemes(w, r)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Health
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)

	// Sign-in, invitations, tokens, profile (account/token/admin routes require human session or NIP-98)
	s.mux.HandleFunc("POST /api/v1/auth/nostr/challenge", s.handleChallenge)
	s.mux.HandleFunc("POST /api/v1/auth/nostr/verify", s.handleNostrVerify)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handlePasswordLogin)
	s.mux.HandleFunc("POST /api/v1/auth/password-reset", s.handlePasswordResetRequest)
	s.mux.HandleFunc("POST /api/v1/auth/password-reset/confirm", s.handlePasswordResetConfirm)
	s.mux.HandleFunc("POST /api/v1/auth/email-verify/confirm", s.handleEmailVerifyConfirm)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	s.mux.HandleFunc("POST /api/v1/invitations/accept", s.handleAcceptInvitation)

	s.mux.HandleFunc("GET /api/v1/me/profile", s.withHumanAuth(s.handleGetProfile))
	s.mux.HandleFunc("PATCH /api/v1/me/profile", s.withHumanAuth(s.handlePatchProfile))
	s.mux.HandleFunc("GET /api/v1/me/notifications/channels", s.withHumanAuth(s.handleListNotificationChannels))
	s.mux.HandleFunc("POST /api/v1/me/notifications/channels", s.withHumanAuth(s.handleCreateNotificationChannel))
	s.mux.HandleFunc("PUT /api/v1/me/notifications/channels/{id}", s.withHumanAuth(s.handleUpdateNotificationChannel))
	s.mux.HandleFunc("DELETE /api/v1/me/notifications/channels/{id}", s.withHumanAuth(s.handleDeleteNotificationChannel))
	s.mux.HandleFunc("POST /api/v1/me/notifications/channels/{id}/test", s.withHumanAuth(s.handleTestNotificationChannel))
	s.mux.HandleFunc("GET /api/v1/me/nostr-keys", s.withHumanAuth(s.handleListNostrKeys))
	s.mux.HandleFunc("POST /api/v1/me/nostr-keys", s.withHumanAuth(s.handleAddNostrKey))
	s.mux.HandleFunc("DELETE /api/v1/me/nostr-keys/{pubkey}", s.withHumanAuth(s.handleRemoveNostrKey))
	s.mux.HandleFunc("GET /api/v1/me/devices", s.withHumanAuth(s.handleListDevices))
	s.mux.HandleFunc("DELETE /api/v1/me/devices/{id}", s.withHumanAuth(s.handleRevokeDevice))

	s.mux.HandleFunc("GET /api/v1/auth/tokens", s.withHumanAuth(s.handleListTokens))
	s.mux.HandleFunc("POST /api/v1/auth/tokens", s.withHumanAuth(s.handleCreateToken))
	s.mux.HandleFunc("PATCH /api/v1/auth/tokens/{id}", s.withHumanAuth(s.handleUpdateToken))
	s.mux.HandleFunc("DELETE /api/v1/auth/tokens/{id}", s.withHumanAuth(s.handleRevokeToken))

	s.mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", s.withHumanAuth(s.handleAdminResetPassword))
	s.mux.HandleFunc("POST /api/v1/admin/users/{id}/nostr-keys", s.withHumanAuth(s.handleAdminAttachNostrKey))
	s.mux.HandleFunc("GET /api/v1/admin/credentials", s.withHumanAuth(s.handleListCredentials))
	s.mux.HandleFunc("POST /api/v1/admin/credentials", s.withHumanAuth(s.handleCreateCredential))
	s.mux.HandleFunc("PUT /api/v1/admin/credentials/{id}", s.withHumanAuth(s.handleUpdateCredential))
	s.mux.HandleFunc("DELETE /api/v1/admin/credentials/{id}", s.withHumanAuth(s.handleDeleteCredential))

	// Archives, members/invitations, preferences, exports
	s.mux.HandleFunc("GET /api/v1/archives", s.withAnyScope([]string{"read", "capture"}, s.handleListArchives))
	s.mux.HandleFunc("POST /api/v1/archives", s.withWriteScope(s.handleCreateArchive))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/preferences", s.withReadScope(s.handleGetUserPrefs))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/preferences", s.withWriteScope(s.handlePutUserPrefs))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/display-defaults", s.withReadScope(s.handleGetArchivePrefs))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/display-defaults", s.withWriteScope(s.handlePutArchivePrefs))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/export/folder", s.withWriteScope(s.handleExportFolder))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/invitations", s.withHumanAuth(s.handleListInvites))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/invitations", s.withHumanAuth(s.handleCreateInvite))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/invitations/{id}", s.withHumanAuth(s.handleRevokeInvite))

	// Entities, entity links, shared events
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entities", s.withReadScope(s.handleListEntities))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entities", s.withWriteScope(s.handleCreateEntity))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entities/{id}/make-archive-wide", s.withWriteScope(s.handleMakeEntityArchiveWide))
	s.mux.HandleFunc("PATCH /api/v1/archives/{slug}/entities/{id}", s.withWriteScope(s.handlePatchEntity))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entities/{id}/claim", s.withWriteScope(s.handleClaimEntity))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/entities/{id}/claim", s.withWriteScope(s.handleUnclaimEntity))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entity-links", s.withReadScope(s.handleListEntityLinks))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entity-links", s.withWriteScope(s.handleCreateEntityLink))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entity-links/{id}/make-archive-wide", s.withWriteScope(s.handleMakeEntityLinkArchiveWide))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/shared-events", s.withReadScope(s.handleListSharedEvents))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/shared-events", s.withWriteScope(s.handleCreateSharedEvent))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/shared-events/{id}/make-archive-wide", s.withWriteScope(s.handleMakeEventArchiveWide))
	s.mux.HandleFunc("PATCH /api/v1/archives/{slug}/shared-events/{id}", s.withWriteScope(s.handlePatchSharedEvent))

	// Links and cards (SCHEMA §12.4)
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entities/{id}/links", s.withWriteScope(s.handleRecordLink(entityKind, false)))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/entities/{id}/links", s.withWriteScope(s.handleRecordLink(entityKind, true)))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/shared-events/{id}/links", s.withWriteScope(s.handleRecordLink(eventKind, false)))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/shared-events/{id}/links", s.withWriteScope(s.handleRecordLink(eventKind, true)))
	s.mux.HandleFunc("GET /api/v1/cards/{ref}", s.withReadScope(s.handleGetCard))
	s.mux.HandleFunc("POST /api/v1/cards", s.withReadScope(s.handlePostCards))
	s.mux.HandleFunc("GET /api/v1/links", s.withReadScope(s.handleGetLinks))

	// Entries, drafts, sharing, timelines, world snapshots, pins
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entries", s.withReadScope(s.handleListEntries))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries", s.withAnyScope([]string{"write", "capture"}, s.handleCreateEntry))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entries/{id}", s.withReadScope(s.handleGetEntry))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entries/{id}/proof", s.withReadScope(s.handleGetEntryProof))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/entries/{id}/related", s.withReadScope(s.handleRelatedEntries))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/changes", s.withReadScope(s.handleChanges))
	s.mux.Handle("POST /mcp", s.mcpHandler())
	s.mux.HandleFunc("PATCH /api/v1/archives/{slug}/entries/{id}", s.withWriteScope(s.handlePatchEntry))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/entries/{id}", s.withWriteScope(s.handleDeleteEntry))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries/{id}/restore", s.withWriteScope(s.handleRestoreEntry))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries/{id}/share", s.withWriteScope(s.handleShareEntry))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/drafts", s.withAnyScope([]string{"read", "draft"}, s.handleListDrafts))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/drafts", s.withDraftOrWriteScope(s.handleCreateDraft))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/drafts/{id}", s.withDraftOrWriteScope(s.handleUpdateDraft))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/drafts/{id}", s.withDraftOrWriteScope(s.handleDeleteDraft))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/drafts/{id}/done", s.withWriteScope(s.handleDoneDraft))

	s.mux.HandleFunc("GET /api/v1/archives/{slug}/timeline/wall", s.withReadScope(s.handleTimelineWall))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/timeline/dial", s.withReadScope(s.handleTimelineDial))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/world/{date}", s.withReadScope(s.handleWorldDate))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/world/adapters", s.withReadScope(s.handleListWorldAdapters))
	s.mux.HandleFunc("PUT /api/v1/archives/{slug}/world/adapters", s.withWriteScope(s.handlePutWorldAdapters))
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/entries/{id}/pins", s.withWriteScope(s.handleAddPin))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/entries/{id}/pins/{worldItemId}", s.withWriteScope(s.handleDeletePin))

	// tus uploads and hardened media streaming (SCHEMA.md §10.3, §10.6)
	s.mux.HandleFunc("POST /api/v1/archives/{slug}/uploads", s.withUploadWriteScope(s.handleCreateUpload))
	s.mux.HandleFunc("HEAD /api/v1/archives/{slug}/uploads/{uploadId}", s.withUploadWriteScope(s.handleHeadUpload))
	s.mux.HandleFunc("PATCH /api/v1/archives/{slug}/uploads/{uploadId}", s.withUploadWriteScope(s.handlePatchUpload))
	s.mux.HandleFunc("DELETE /api/v1/archives/{slug}/uploads/{uploadId}", s.withUploadWriteScope(s.handleDeleteUpload))
	s.mux.HandleFunc("GET /api/v1/media/{mediaId}/original", s.withReadScope(s.handleMediaOriginal))
	s.mux.HandleFunc("GET /api/v1/media/{mediaId}/proxy", s.withReadScope(s.handleMediaProxy))
	s.mux.HandleFunc("GET /api/v1/media/{mediaId}/thumb", s.withReadScope(s.handleMediaThumb))
	s.mux.HandleFunc("GET /api/v1/media/{mediaId}/words.json", s.withReadScope(s.handleMediaWordsJSON))
	s.mux.HandleFunc("GET /api/v1/media/{mediaId}/captions.vtt", s.withReadScope(s.handleMediaCaptionsVTT))
	s.mux.HandleFunc("PUT /api/v1/media/{mediaId}/transcript", s.withWriteScopeMaxBody(10<<20, s.handlePutMediaTranscript))

	// Shell, sandboxed themes, personal theme API, and no-script fallback reader (SCHEMA.md §11.2)
	s.mux.HandleFunc("GET /{$}", s.handleShellRoot)
	s.mux.HandleFunc("GET /shell/{path...}", s.handleShellAsset)
	s.mux.HandleFunc("GET /themes/{path...}", s.handleThemes)
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/theme", s.withReadScope(s.handleGetArchiveTheme))
	// View routes (SCHEMA §11.5): the stable read model behind the theme API.
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/capabilities", s.withReadScope(s.handleViewCapabilities))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/entries", s.withReadScope(s.handleViewEntries))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/entries/{id}", s.withReadScope(s.handleViewEntry))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/days", s.withReadScope(s.handleViewDays))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/days/{date}", s.withReadScope(s.handleViewDay))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/calendar/{year}", s.withReadScope(s.handleViewCalendar))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/people", s.withReadScope(s.handleViewPeople))
	s.mux.HandleFunc("GET /api/v1/archives/{slug}/view/summary", s.withReadScope(s.handleViewSummary))
	s.mux.HandleFunc("GET /api/v1/me/themes", s.withThemeScope(s.handleListMeThemes))
	s.mux.HandleFunc("PUT /api/v1/me/themes/{id}", s.withThemeUploadScope(s.handlePutMeTheme))
	s.mux.HandleFunc("DELETE /api/v1/me/themes/{id}", s.withThemeScope(s.handleDeleteMeTheme))
	s.mux.HandleFunc("GET /api/v1/me/palettes", s.withThemeScope(s.handleListMePalettes))
	s.mux.HandleFunc("PUT /api/v1/me/palettes/{id}", s.withThemeScope(s.handlePutMePalette))
	s.mux.HandleFunc("DELETE /api/v1/me/palettes/{id}", s.withThemeScope(s.handleDeleteMePalette))
	s.mux.HandleFunc("GET /read/{slug}/", s.handleReaderList)
	s.mux.HandleFunc("GET /read/{slug}/{entryId}", s.handleReaderEntry)
}

// SetPublicURL updates the server's configured canonical PublicURL (useful for tests or CLI flags).
func (s *Server) SetPublicURL(raw string) {
	s.cfg.PublicURL = strings.TrimRight(strings.TrimSpace(raw), "/")
}

// SetAlsoURLs updates the server's additional accepted public URLs (LAN, Tailscale, Tor).
func (s *Server) SetAlsoURLs(urls []string) {
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		if trimmed := strings.TrimRight(strings.TrimSpace(raw), "/"); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	s.cfg.AlsoURLs = out
}

func formatExpectedURL(base string, reqURI string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(b)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return b + reqURI
	}
	return fmt.Sprintf("%s://%s%s%s", u.Scheme, u.Host, strings.TrimRight(u.Path, "/"), reqURI)
}

// ExpectedRequestURL computes the canonical absolute URL used for NIP-98 u-tag
// verification from cfg.PublicURL. PublicURL is always authoritative for scheme
// and host so forwarded headers can never spoof host binding (Must-Fix A3).
func (s *Server) ExpectedRequestURL(r *http.Request) string {
	base := strings.TrimRight(strings.TrimSpace(s.cfg.PublicURL), "/")
	if base == "" {
		addr := strings.TrimSpace(s.cfg.ListenAddr)
		if addr == "" {
			addr = "127.0.0.1:8765"
		}
		base = "http://" + addr
	}
	return formatExpectedURL(base, r.URL.RequestURI())
}

// ExpectedRequestURLs returns the primary ExpectedRequestURL followed by any
// configured AlsoURLs expanded with the request's URI. Forwarded headers are
// never consulted.
func (s *Server) ExpectedRequestURLs(r *http.Request) []string {
	uri := r.URL.RequestURI()
	urls := make([]string, 1, 1+len(s.cfg.AlsoURLs))
	urls[0] = s.ExpectedRequestURL(r)
	for _, raw := range s.cfg.AlsoURLs {
		b := strings.TrimRight(strings.TrimSpace(raw), "/")
		if b != "" {
			urls = append(urls, formatExpectedURL(b, uri))
		}
	}
	return urls
}

func (s *Server) originAllowedForCSRF(origin string, r *http.Request) bool {
	origU, err := url.Parse(origin)
	if err != nil {
		return false
	}
	for _, exp := range s.ExpectedRequestURLs(r) {
		expU, err := url.Parse(exp)
		if err == nil && originsMatchForCSRF(origU, expU) {
			return true
		}
	}
	return false
}

type authedHandler func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte)

func (s *Server) withAuth(next authedHandler) http.HandlerFunc {
	return s.withAuthMaxBody(maxJSONBodyBytes, next)
}

func (s *Server) withAuthMaxBody(maxBytes int64, next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := readBodyBytesLimit(r, maxBytes)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if s.isCookieAuthRequest(r) && isMutatingMethod(r.Method) {
			if err := s.verifyCookieCSRF(r, body); err != nil {
				s.writeError(w, err)
				return
			}
		}
		p, err := s.auth.AuthenticateRequestURLs(r.Context(), r, s.ExpectedRequestURLs(r), body)
		if err != nil {
			s.writeError(w, err)
			return
		}
		next(w, r, p, body)
	}
}

func (s *Server) isCookieAuthRequest(r *http.Request) bool {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authz, "Bearer ") || strings.HasPrefix(authz, "Nostr ") {
		return false
	}
	c, err := r.Cookie(auth.SessionCookieName)
	return err == nil && strings.TrimSpace(c.Value) != ""
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func (s *Server) isHTTPS(r *http.Request) bool {
	if strings.HasPrefix(strings.ToLower(s.cfg.PublicURL), "https://") {
		return true
	}
	if r.TLS != nil {
		return true
	}
	trusted := parseTrustedProxyCIDRs(s.cfg.TrustedProxies, s.cfg.TrustProxy)
	return isTrustedProxyRequest(r, s.cfg.TrustProxy, trusted) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func isLoopbackHostname(h string) bool {
	low := strings.ToLower(strings.Trim(h, "[]"))
	return low == "localhost" || low == "127.0.0.1" || low == "::1"
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// originsMatchForCSRF allows exact scheme+host matches and loopback synonyms
// (e.g. localhost:8765 vs 127.0.0.1:8765 on the same port). Never used for NIP-98.
func originsMatchForCSRF(origU, expU *url.URL) bool {
	if origU == nil || expU == nil || !strings.EqualFold(origU.Scheme, expU.Scheme) {
		return false
	}
	if strings.EqualFold(origU.Host, expU.Host) {
		return true
	}
	return isLoopbackHostname(origU.Hostname()) && isLoopbackHostname(expU.Hostname()) &&
		effectivePort(origU) == effectivePort(expU)
}

func (s *Server) verifyJSONOriginCSRF(r *http.Request, body []byte) error {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && !strings.EqualFold(sfs, "same-origin") && !strings.EqualFold(sfs, "none") {
		return fmt.Errorf("%w: cross-site request rejected", auth.ErrForbidden)
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if !s.originAllowedForCSRF(origin, r) {
			return fmt.Errorf("%w: Origin mismatch", auth.ErrForbidden)
		}
	}
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct != "" || len(body) > 0 || origin != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			return fmt.Errorf("%w: application/json Content-Type required", auth.ErrForbidden)
		}
	}
	return nil
}

func (s *Server) verifyCookieCSRF(r *http.Request, body []byte) error {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return fmt.Errorf("%w: Origin header required for cookie writes", auth.ErrForbidden)
	}
	if !s.originAllowedForCSRF(origin, r) {
		return fmt.Errorf("%w: Origin mismatch", auth.ErrForbidden)
	}
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if len(body) > 0 || ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			return fmt.Errorf("%w: application/json Content-Type required for cookie writes", auth.ErrForbidden)
		}
	}
	return nil
}

// withHumanAuth enforces that only interactive human sessions or per-request NIP-98
// callers reach account, token-minting, invitation, and admin endpoints (Must-Fix #1).
func (s *Server) withHumanAuth(next authedHandler) http.HandlerFunc {
	return s.withAuth(func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
		if p.TokenKind != "session" && p.TokenKind != "nip98" {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		next(w, r, p, body)
	})
}

func (s *Server) withAnyScope(scopes []string, next authedHandler) http.HandlerFunc {
	return s.withAuth(func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
		for _, sc := range scopes {
			if p.HasScope(sc) {
				next(w, r, p, body)
				return
			}
		}
		s.writeError(w, auth.ErrForbidden)
	})
}

func (s *Server) withReadScope(next authedHandler) http.HandlerFunc {
	return s.withAnyScope([]string{"read"}, next)
}

func (s *Server) withWriteScope(next authedHandler) http.HandlerFunc {
	return s.withAnyScope([]string{"write"}, next)
}

func (s *Server) withWriteScopeMaxBody(maxBytes int64, next authedHandler) http.HandlerFunc {
	return s.withAuthMaxBody(maxBytes, func(w http.ResponseWriter, r *http.Request, p *auth.Principal, body []byte) {
		if !p.HasScope("write") {
			s.writeError(w, auth.ErrForbidden)
			return
		}
		next(w, r, p, body)
	})
}

func (s *Server) withDraftOrWriteScope(next authedHandler) http.HandlerFunc {
	return s.withAnyScope([]string{"draft", "write"}, next)
}

func readBodyBytes(r *http.Request) ([]byte, error) {
	return readBodyBytesLimit(r, maxJSONBodyBytes)
}

func readBodyBytesLimit(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: request body too large", auth.ErrValidation)
	}
	return b, nil
}

func decodeJSON(body []byte, dst any) error {
	if len(strings.TrimSpace(string(body))) == 0 {
		return auth.ErrInvalidBody
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return auth.ErrInvalidBody
	}
	return nil
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	msg := "internal server error"
	switch {
	case errors.Is(err, ErrRateLimited), errors.Is(err, errCaptureLimit):
		status = http.StatusTooManyRequests
		msg = err.Error()
	case errors.Is(err, auth.ErrServiceBusy):
		status = http.StatusServiceUnavailable
		msg = err.Error()
	case errors.Is(err, auth.ErrUnauthorized):
		status = http.StatusUnauthorized
		msg = err.Error()
	case errors.Is(err, auth.ErrStepUpRequired):
		status = http.StatusForbidden
		msg = auth.ErrStepUpRequired.Error()
	case errors.Is(err, auth.ErrForbidden), errors.Is(err, auth.ErrInviteRequired), errors.Is(err, export.ErrForbidden):
		status = http.StatusForbidden
		msg = err.Error()
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, archive.ErrNotFound):
		status = http.StatusNotFound
		msg = err.Error()
	case errors.Is(err, archive.ErrReadOnlyEntry), errors.Is(err, archive.ErrReadOnlyCatalog):
		status = http.StatusConflict
		msg = archive.ErrReadOnlyEntry.Error()
	case errors.Is(err, auth.ErrConflict), errors.Is(err, archive.ErrConflict):
		status = http.StatusConflict
		msg = err.Error()
	case errors.Is(err, errInvalidTranscript), errors.Is(err, errInvalidRichText), errors.Is(err, errInvalidTheme), errors.Is(err, errUnknownTheme), errors.Is(err, errInvalidPalette):
		status = http.StatusBadRequest
		msg = err.Error()
	case errors.Is(err, auth.ErrInvalidBody):
		status = http.StatusBadRequest
		msg = auth.ErrInvalidBody.Error()
	case errors.Is(err, auth.ErrValidation), errors.Is(err, archive.ErrInvalid), errors.Is(err, archive.ErrUnsupportedVersion):
		status = http.StatusBadRequest
		msg = err.Error()
	case strings.Contains(err.Error(), "UNIQUE constraint failed"):
		status = http.StatusConflict
		msg = "conflict: resource already exists"
	default:
		fmt.Fprintf(os.Stderr, "internal server error: %v\n", err)
	}
	if s.cfg.DataDir != "" {
		msg = strings.ReplaceAll(msg, s.cfg.DataDir, "<data_dir>")
	}
	s.writeJSON(w, status, map[string]any{"error": msg})
}

type archiveAccess struct {
	ArchiveID string
	Slug      string
	Kind      string
	Title     string
	Role      string
}

func (s *Server) requireArchiveAccess(ctx context.Context, p *auth.Principal, slug string) (archiveAccess, error) {
	var acc archiveAccess
	err := s.db.QueryRowContext(ctx,
		`SELECT a.id, a.slug, a.kind, a.title, m.role
		   FROM archives a
		   JOIN archive_members m ON m.archive_id = a.id
		  WHERE a.slug = ? AND m.user_id = ?`,
		slug, p.UserID,
	).Scan(&acc.ArchiveID, &acc.Slug, &acc.Kind, &acc.Title, &acc.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return archiveAccess{}, auth.ErrNotFound
	}
	if err != nil {
		return archiveAccess{}, err
	}
	if !p.AllowsArchive(acc.ArchiveID) {
		return archiveAccess{}, auth.ErrForbidden
	}
	return acc, nil
}

// visibleEntryWhere returns a SQL condition (and arguments) restricting rows on
// entries alias e to active entries visible to p (SCHEMA.md Rule 10 + token scopes).
func visibleEntryWhere(alias string, p *auth.Principal, nowUTC string, scope string) (string, []any) {
	return visibleEntryAccessWhere(alias, p, nowUTC, scope, "active")
}

func visibleEntryAccessWhere(alias string, p *auth.Principal, nowUTC string, scope string, deletedMode string) (string, []any) {
	var args []any
	visList := allowedVisibilitySet(p.AllowedVisibilities)
	if len(visList) == 0 {
		return "0=1", nil
	}
	placeholders := strings.Repeat("?,", len(visList))
	placeholders = placeholders[:len(placeholders)-1]
	for _, v := range visList {
		args = append(args, v)
	}

	delCond := fmt.Sprintf("%s.deleted_utc IS NULL", alias)
	if deletedMode == "deleted" {
		delCond = fmt.Sprintf("%s.deleted_utc IS NOT NULL", alias)
	} else if deletedMode == "any" {
		delCond = "1=1"
	}

	cond := fmt.Sprintf(
		"%s AND %s.visibility IN (%s) AND ((%s.visibility IN ('family','public') AND (%s.unlock_at_utc IS NULL OR %s.unlock_at_utc <= ?)) OR %s.owner_user_id = ?)",
		delCond, alias, placeholders, alias, alias, alias, alias,
	)
	args = append(args, nowUTC, p.UserID)

	if p.IsAgentKey() {
		// SCHEMA §12.5: an entry hidden from agents is missing to every key.
		cond += fmt.Sprintf(" AND %s.hidden_from_agents = 0", alias)
	}
	switch scope {
	case "family":
		cond += fmt.Sprintf(" AND %s.visibility IN ('family', 'public')", alias)
	case "mine":
		cond += fmt.Sprintf(" AND %s.owner_user_id = ?", alias)
		args = append(args, p.UserID)
	}
	return cond, args
}

func allowedVisibilitySet(in []string) []string {
	valid := make([]string, 0, len(in))
	for _, v := range in {
		switch v {
		case "private", "family", "after_death", "public":
			valid = append(valid, v)
		}
	}
	return valid
}

// Close waits for background worker/scheduler/embedder goroutines started by
// StartWorker/StartEmbedder to exit, then closes the embedding cache DB.
func (s *Server) Close() error {
	s.bgWg.Wait()
	s.embedStoreMu.Lock()
	defer s.embedStoreMu.Unlock()
	if s.embedStore != nil {
		err := s.embedStore.Close()
		s.embedStore = nil
		return err
	}
	return nil
}
