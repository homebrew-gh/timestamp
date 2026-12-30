package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nbd-wtf/go-nostr"
)

var (
	ErrUnauthorized   = errors.New("unauthorized")
	ErrForbidden      = errors.New("forbidden")
	ErrStepUpRequired = errors.New("step-up authentication required")
	ErrInviteRequired = errors.New("invitation required")
	ErrConflict       = errors.New("conflict")
	ErrValidation     = errors.New("validation error")
	ErrNotFound       = errors.New("not found")
	ErrServiceBusy    = errors.New("service busy")
	ErrInvalidBody    = errors.New("invalid request body")
)

const (
	SessionCookieName        = "timestamp_session"
	DeviceCookieName         = "timestamp_device"
	SessionTTL               = 30 * 24 * time.Hour
	TrustedDeviceTTL         = 180 * 24 * time.Hour
	MaxTrustedDevicesPerUser = 10
)

// Principal describes the authenticated caller on an HTTP or MCP request.
type Principal struct {
	UserID              string
	Username            string
	DisplayName         string
	Role                string
	TokenID             string
	TokenKind           string
	TokenLabel          string
	TrustedDeviceID     string
	ArchiveIDs          []string
	AllowedVisibilities []string
	Scopes              []string
	SignedInWithPubkey  *string
	NIP98HasPayloadTag  bool
}

func (p *Principal) HasScope(scope string) bool {
	return slices.Contains(p.Scopes, scope)
}

func (p *Principal) AllowsArchive(archiveID string) bool {
	return slices.Contains(p.ArchiveIDs, "*") || slices.Contains(p.ArchiveIDs, archiveID)
}

func (p *Principal) AllowsVisibility(vis string) bool {
	return slices.Contains(p.AllowedVisibilities, vis)
}

// Service handles user identity, passwords, Nostr NIP-98 auth, tokens, and invitations.
type Service struct {
	db              *sql.DB
	replay          *ReplayCache
	now             func() time.Time
	nostrDMDisabler func(ctx context.Context, tx *sql.Tx, userID, pubkeyHex, npub string) error
}

// SetNostrDMChannelDisabler registers a hook invoked inside removeNostrKey's
// transaction so encrypted nostr_dm notification channels targeting a removed
// key can be decrypted and disabled (SCHEMA §7).
func (s *Service) SetNostrDMChannelDisabler(fn func(ctx context.Context, tx *sql.Tx, userID, pubkeyHex, npub string) error) {
	s.nostrDMDisabler = fn
}

// NewService constructs an auth Service using sqlDB.
func NewService(sqlDB *sql.DB) *Service {
	nowFn := func() time.Time { return time.Now().UTC() }
	return &Service{
		db:     sqlDB,
		replay: NewReplayCache(nowFn()),
		now:    nowFn,
	}
}

// WithClock overrides the clock (primarily for deterministic testing).
func (s *Service) WithClock(fn func() time.Time) {
	s.now = fn
	s.replay = NewReplayCache(fn().Add(-1 * time.Second))
}

// SessionResult is returned after a successful login or account acceptance.
type SessionResult struct {
	Token             string   `json:"token"`
	ExpiresAt         *string  `json:"expires_utc,omitempty"`
	User              UserView `json:"user"`
	DeviceCookieValue string   `json:"-"`
}

// JoinedArchive reports an archive membership auto-accepted during sign-in.
type JoinedArchive struct {
	ArchiveID string `json:"archive_id"`
	Role      string `json:"role"`
}

// VerifyChallengeResult is returned by VerifyNostrSignIn.
type VerifyChallengeResult struct {
	Status         string          `json:"status"` // "authenticated" | "needs_profile"
	Session        *SessionResult  `json:"session,omitempty"`
	SignupTicket   string          `json:"signup_ticket,omitempty"`
	ArchiveID      string          `json:"archive_id,omitempty"`
	Role           string          `json:"role,omitempty"`
	JoinedArchives []JoinedArchive `json:"joined_archives,omitempty"`
}

// UserView is a safe public representation of an account.
type UserView struct {
	ID                string  `json:"id"`
	Username          string  `json:"username"`
	DisplayName       string  `json:"display_name"`
	Email             *string `json:"email"`
	PendingEmail      *string `json:"pending_email,omitempty"`
	EmailResetAllowed bool    `json:"email_reset_allowed"`
	Status            string  `json:"status"`
	Role              string  `json:"role"`
	HasPassword       bool    `json:"has_password"`
}

// NostrKeyView represents one key attached to an account.
type NostrKeyView struct {
	Pubkey      string  `json:"pubkey"`
	Npub        string  `json:"npub"`
	Label       string  `json:"label"`
	AddedUTC    string  `json:"added_utc"`
	LastUsedUTC *string `json:"last_used_utc"`
}

// InvitationView represents a pending or accepted invitation.
type InvitationView struct {
	ID          string  `json:"id"`
	ArchiveID   string  `json:"archive_id"`
	Role        string  `json:"role"`
	Email       *string `json:"email"`
	NostrPubkey *string `json:"nostr_pubkey"`
	ExpiresUTC  string  `json:"expires_utc"`
	AcceptedUTC *string `json:"accepted_utc"`
	CreatedUTC  string  `json:"created_utc"`
	Token       string  `json:"token,omitempty"`
}

// TokenView represents a scoped API/MCP token without exposing its raw secret after creation.
type TokenView struct {
	ID                  string   `json:"id"`
	Kind                string   `json:"kind"`
	Label               string   `json:"label"`
	ArchiveIDs          []string `json:"archive_ids"`
	AllowedVisibilities []string `json:"allowed_visibilities"`
	Scopes              []string `json:"scopes"`
	ExpiresUTC          *string  `json:"expires_utc"`
	LastUsedUTC         *string  `json:"last_used_utc"`
	CreatedUTC          string   `json:"created_utc"`
	Token               string   `json:"token,omitempty"`
}

// AcceptInviteResult includes account/user info, optional session info (only when
// authenticating anonymously, never when accepting as an already signed-in caller),
// plus archive membership to sync to archive.json.
type AcceptInviteResult struct {
	Session   *SessionResult `json:"session,omitempty"`
	User      UserView       `json:"user"`
	ArchiveID string         `json:"archive_id"`
	Role      string         `json:"role"`
}

// TrustedDeviceView represents one remembered device for GET /api/v1/me/devices.
type TrustedDeviceView struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	CreatedUTC  string `json:"created_utc"`
	LastUsedUTC string `json:"last_used_utc"`
	ExpiresUTC  string `json:"expires_utc"`
}

// StepUpProof carries fresh proof from an existing credential required for
// credential-mutating operations (SCHEMA.md §8 SM 3, INVARIANTS.md Rule 14).
type StepUpProof struct {
	PreVerified        bool
	TokenKind          string
	ActorPubkey        *string
	NIP98HasPayloadTag bool
	HeaderEvent        *nostr.Event
	BodyBytes          []byte
	ExpectedURL        string
	ExpectedURLs       []string
	ExpectedMethod     string
}

var reservedUsernames = map[string]bool{
	"exports":    true,
	"revisions":  true,
	"media":      true,
	"quarantine": true,
	"family":     true,
	"private":    true,
	"legacy":     true,
	"public":     true,
	"world":      true,
}

// ValidateArchiveSlug enforces safe folder slugs ([a-z0-9][a-z0-9._-]{0,31}) without blocking
// default archive slugs like "family".
func ValidateArchiveSlug(s string) error {
	if len(s) == 0 || len(s) > 32 {
		return fmt.Errorf("%w: slug must be 1..32 characters", ErrValidation)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isPunct := i > 0 && (c == '.' || c == '_' || c == '-')
		if !isAlphaNum && !isPunct {
			return fmt.Errorf("%w: slug must use lowercase letters, digits, ., _, or -", ErrValidation)
		}
	}
	return nil
}

// ValidateUsername enforces safe plain-folder usernames ([a-z0-9][a-z0-9._-]{0,31})
// and rejects reserved directory/visibility names (SCHEMA.md §6, R4-S7).
func ValidateUsername(u string) error {
	if len(u) == 0 || len(u) > 32 {
		return fmt.Errorf("%w: username must be 1..32 characters", ErrValidation)
	}
	for i := 0; i < len(u); i++ {
		c := u[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isPunct := i > 0 && (c == '.' || c == '_' || c == '-')
		if !isAlphaNum && !isPunct {
			return fmt.Errorf("%w: username must use lowercase letters, digits, ., _, or -", ErrValidation)
		}
	}
	if reservedUsernames[strings.ToLower(u)] {
		return fmt.Errorf("%w: username is reserved", ErrValidation)
	}
	return nil
}

// BootstrapAdmin creates the initial server admin atomically inside BEGIN IMMEDIATE
// when no users exist yet.
func (s *Service) BootstrapAdmin(ctx context.Context, username, displayName, email, password, nostrPubkey string) (*SessionResult, error) {
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = username
	}
	if password == "" && strings.TrimSpace(nostrPubkey) == "" {
		return nil, fmt.Errorf("%w: password or nostr pubkey required", ErrValidation)
	}

	var pwHash *string
	if password != "" {
		h, err := HashPassword(password)
		if err != nil {
			return nil, err
		}
		pwHash = &h
	}
	var pkHex *string
	if strings.TrimSpace(nostrPubkey) != "" {
		norm, err := NormalizePubkey(nostrPubkey)
		if err != nil {
			return nil, err
		}
		pkHex = &norm
	}
	var emailPtr *string
	if strings.TrimSpace(email) != "" {
		le := strings.ToLower(strings.TrimSpace(email))
		emailPtr = &le
	}

	uid, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	nowStr := s.now().Format(time.RFC3339)

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return nil, fmt.Errorf("begin immediate bootstrap: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()

	var count int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&count); err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, fmt.Errorf("%w: users already exist; use invitations", ErrConflict)
	}

	var emailVerifiedPtr *string
	if emailPtr != nil {
		emailVerifiedPtr = &nowStr
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, email, email_verified_utc, password_hash, status, role, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, 'active', 'admin', ?)`,
		uid.String(), username, displayName, emailPtr, emailVerifiedPtr, pwHash, nowStr,
	); err != nil {
		return nil, fmt.Errorf("create admin user: %w", err)
	}
	if pkHex != nil {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc) VALUES (?, ?, 'Primary key', ?)`,
			*pkHex, uid.String(), nowStr,
		); err != nil {
			return nil, fmt.Errorf("attach admin nostr key: %w", err)
		}
	}

	rawTok, tokHash, err := GenerateOpaqueToken()
	if err != nil {
		return nil, err
	}
	tid, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	archB, _ := json.Marshal([]string{"*"})
	visB, _ := json.Marshal(allVisibilities())
	scB, _ := json.Marshal(fullUserScopes())
	expStr := s.now().Add(SessionTTL).Format(time.RFC3339)
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, archive_ids_json, allowed_visibilities_json, scopes_json, signed_in_with_pubkey, expires_utc, created_utc)
		 VALUES (?, ?, ?, 'session', 'Bootstrap session', ?, ?, ?, ?, ?, ?)`,
		tid.String(), uid.String(), tokHash, string(archB), string(visB), string(scB), pkHex, expStr, nowStr,
	); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return nil, err
	}
	committed = true

	return &SessionResult{
		Token: rawTok,
		User: UserView{
			ID:                uid.String(),
			Username:          username,
			DisplayName:       displayName,
			Email:             emailPtr,
			EmailResetAllowed: true,
			Status:            "active",
			Role:              "admin",
			HasPassword:       pwHash != nil,
		},
	}, nil
}

// LoginPassword verifies username or lowercased email + password and issues a session token.
func (s *Service) LoginPassword(ctx context.Context, identifier, password string) (*SessionResult, error) {
	return s.LoginPasswordWithDevice(ctx, identifier, password, nil)
}

// LoginPasswordWithDevice verifies username or lowercased email + password and issues a
// session token, creating and binding a new trusted device when issueDeviceLabel != nil.
func (s *Service) LoginPasswordWithDevice(ctx context.Context, identifier, password string, issueDeviceLabel *string) (*SessionResult, error) {
	ident := strings.TrimSpace(identifier)
	if ident == "" || password == "" {
		return nil, ErrUnauthorized
	}

	var u UserView
	var pwHash sql.NullString
	var email sql.NullString
	var resetAllowed int
	err := s.db.QueryRowContext(ctx,
		`SELECT id, username, display_name, email, email_reset_allowed, status, role, password_hash
		   FROM users
		  WHERE (username = ? OR (email = ? AND email_verified_utc IS NOT NULL))`,
		ident, strings.ToLower(ident),
	).Scan(&u.ID, &u.Username, &u.DisplayName, &email, &resetAllowed, &u.Status, &u.Role, &pwHash)
	if errors.Is(err, sql.ErrNoRows) || u.Status != "active" || !pwHash.Valid {
		_, bErr := VerifyPasswordChecked(password, dummyPasswordHash)
		if bErr != nil {
			return nil, bErr
		}
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	okPW, bErr := VerifyPasswordChecked(password, pwHash.String)
	if bErr != nil {
		return nil, bErr
	}
	if !okPW {
		return nil, ErrUnauthorized
	}
	if email.Valid {
		u.Email = &email.String
	}
	u.EmailResetAllowed = resetAllowed == 1
	u.HasPassword = true

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	expStr := s.now().Add(SessionTTL).Format(time.RFC3339)
	var devID *string
	var devRaw string
	if issueDeviceLabel != nil {
		id, raw, dErr := s.createTrustedDeviceTx(ctx, tx, u.ID, *issueDeviceLabel)
		if dErr != nil {
			return nil, dErr
		}
		devID = &id
		devRaw = raw
	}
	tok, err := s.issueTokenTxWithDevice(ctx, tx, u.ID, "session", "Password session", []string{"*"}, allVisibilities(), fullUserScopes(), nil, &expStr, devID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &SessionResult{Token: tok.Token, User: u, DeviceCookieValue: devRaw}, nil
}

// CreateChallenge creates a short-lived one-time Nostr challenge ('sign_in', 'add_key', or 'step_up').
func (s *Service) CreateChallenge(ctx context.Context, purpose string, userID *string) (challenge string, expiresUTC string, err error) {
	if purpose != "sign_in" && purpose != "add_key" && purpose != "step_up" {
		return "", "", fmt.Errorf("%w: invalid challenge purpose", ErrValidation)
	}
	if (purpose == "add_key" || purpose == "step_up") && (userID == nil || *userID == "") {
		return "", "", fmt.Errorf("%w: %s requires authenticated user", ErrUnauthorized, purpose)
	}
	ch, err := RandomHex(32)
	if err != nil {
		return "", "", err
	}
	nowStr := s.now().Format(time.RFC3339)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM auth_challenges WHERE expires_utc <= ? OR used_utc IS NOT NULL`, nowStr)
	exp := s.now().Add(5 * time.Minute).Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO auth_challenges (challenge, purpose, user_id, expires_utc) VALUES (?, ?, ?, ?)`,
		ch, purpose, userID, exp,
	); err != nil {
		return "", "", err
	}
	return ch, exp, nil
}

// VerifyNostrSignIn consumes a 'sign_in' challenge signed in a NIP-98 event.
func (s *Service) VerifyNostrSignIn(ctx context.Context, ev *nostr.Event, expectedURL, expectedMethod string) (*VerifyChallengeResult, error) {
	return s.VerifyNostrSignInWithDevice(ctx, ev, expectedURL, expectedMethod, nil)
}

// VerifyNostrSignInWithDevice verifies a Nostr sign-in event and optionally links the issued session to a new trusted device.
func (s *Service) VerifyNostrSignInWithDevice(ctx context.Context, ev *nostr.Event, expectedURL, expectedMethod string, issueDeviceLabel *string) (*VerifyChallengeResult, error) {
	return s.VerifyNostrSignInWithDeviceURLs(ctx, ev, []string{expectedURL}, expectedMethod, issueDeviceLabel)
}

// VerifyNostrSignInWithDeviceURLs verifies a Nostr sign-in event against any configured server URL.
func (s *Service) VerifyNostrSignInWithDeviceURLs(ctx context.Context, ev *nostr.Event, expectedURLs []string, expectedMethod string, issueDeviceLabel *string) (*VerifyChallengeResult, error) {
	ch := extractTag(ev, "challenge")
	if ch == "" {
		return nil, fmt.Errorf("%w: missing challenge tag", ErrUnauthorized)
	}
	pubkey, err := VerifyNIP98EventAnyURL(ev, expectedURLs, expectedMethod, nil, ch, s.now(), nil)
	if err != nil {
		return nil, err
	}

	nowStr := s.now().Format(time.RFC3339)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := consumeChallengeTx(ctx, tx, ch, "sign_in", nil, nowStr); err != nil {
		return nil, err
	}

	var uid, uStatus string
	err = tx.QueryRowContext(ctx,
		`SELECT u.id, u.status
		   FROM user_nostr_keys k
		   JOIN users u ON u.id = k.user_id
		  WHERE k.pubkey = ?`,
		pubkey,
	).Scan(&uid, &uStatus)
	if err == nil {
		if uStatus != "active" {
			return nil, ErrUnauthorized
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_nostr_keys SET last_used_utc = ? WHERE pubkey = ?`, nowStr, pubkey); err != nil {
			return nil, err
		}
		// Auto-accept pending npub invitations only for archives this user does not already belong to (R5-A7b).
		type pendingInv struct {
			id        string
			archiveID string
			role      string
		}
		invRows, invErr := tx.QueryContext(ctx,
			`SELECT id, archive_id, role
			   FROM invitations
			  WHERE nostr_pubkey = ? AND accepted_utc IS NULL AND expires_utc > ?
			  ORDER BY created_utc ASC, id ASC`,
			pubkey, nowStr,
		)
		if invErr != nil {
			return nil, invErr
		}
		var pending []pendingInv
		for invRows.Next() {
			var pi pendingInv
			if err := invRows.Scan(&pi.id, &pi.archiveID, &pi.role); err != nil {
				_ = invRows.Close()
				return nil, err
			}
			pending = append(pending, pi)
		}
		if err := invRows.Err(); err != nil {
			_ = invRows.Close()
			return nil, err
		}
		_ = invRows.Close()

		var joined []JoinedArchive
		for _, pi := range pending {
			var existingMem int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`,
				pi.archiveID, uid,
			).Scan(&existingMem); err != nil {
				return nil, err
			}
			if existingMem > 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, ?)`,
				pi.archiveID, uid, pi.role,
			); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE invitations SET accepted_utc = ?, accepted_user_id = ? WHERE id = ?`,
				nowStr, uid, pi.id,
			); err != nil {
				return nil, err
			}
			joined = append(joined, JoinedArchive{ArchiveID: pi.archiveID, Role: pi.role})
		}
		u, err := loadUserViewTx(ctx, tx, uid)
		if err != nil {
			return nil, err
		}
		expStr := s.now().Add(SessionTTL).Format(time.RFC3339)
		var devID *string
		var devRaw string
		if issueDeviceLabel != nil {
			id, raw, dErr := s.createTrustedDeviceTx(ctx, tx, uid, *issueDeviceLabel)
			if dErr != nil {
				return nil, dErr
			}
			devID = &id
			devRaw = raw
		}
		tok, err := s.issueTokenTxWithDevice(ctx, tx, uid, "session", "Nostr session", []string{"*"}, allVisibilities(), fullUserScopes(), &pubkey, &expStr, devID)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		res := &VerifyChallengeResult{
			Status:         "authenticated",
			Session:        &SessionResult{Token: tok.Token, User: u},
			JoinedArchives: joined,
		}
		if devRaw != "" && res.Session != nil {
			res.Session.DeviceCookieValue = devRaw
		}
		return res, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Unknown key: check open npub invitation.
	var invID, archiveID, role string
	err = tx.QueryRowContext(ctx,
		`SELECT id, archive_id, role
		   FROM invitations
		  WHERE nostr_pubkey = ? AND accepted_utc IS NULL AND expires_utc > ?
		  ORDER BY created_utc DESC
		  LIMIT 1`,
		pubkey, nowStr,
	).Scan(&invID, &archiveID, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteRequired
	}
	if err != nil {
		return nil, err
	}

	ticket, err := RandomHex(32)
	if err != nil {
		return nil, err
	}
	exp := s.now().Add(15 * time.Minute).Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO auth_challenges (challenge, purpose, pubkey, invitation_id, expires_utc)
		 VALUES (?, 'signup', ?, ?, ?)`,
		ticket, pubkey, invID, exp,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &VerifyChallengeResult{
		Status:       "needs_profile",
		SignupTicket: ticket,
		ArchiveID:    archiveID,
		Role:         role,
	}, nil
}

// VerifyStepUp verifies proof from an existing credential of userID without performing
// a separate state mutation (consuming any step_up challenge if used).
func (s *Service) VerifyStepUp(ctx context.Context, userID string, proof StepUpProof) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.verifyStepUpTx(ctx, tx, userID, proof); err != nil {
		return err
	}
	return tx.Commit()
}

// VerifyUserPassword checks rawPassword against userID's stored password hash without mutating state.
func (s *Service) VerifyUserPassword(ctx context.Context, userID, rawPassword string) error {
	if rawPassword == "" {
		return ErrStepUpRequired
	}
	var curHash sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&curHash); err != nil {
		return err
	}
	if !curHash.Valid || curHash.String == "" {
		_, bErr := VerifyPasswordChecked(rawPassword, dummyPasswordHash)
		if bErr != nil {
			return bErr
		}
		return ErrStepUpRequired
	}
	okPW, bErr := VerifyPasswordChecked(rawPassword, curHash.String)
	if bErr != nil {
		return bErr
	}
	if !okPW {
		return ErrStepUpRequired
	}
	return nil
}

// LookupPasswordTargetAccount resolves a login identifier (username or verified lowercased email)
// to its canonical user ID for account-level password rate limiting.
func (s *Service) LookupPasswordTargetAccount(ctx context.Context, identifier string) (userID string, active bool) {
	ident := strings.TrimSpace(identifier)
	if ident == "" {
		return "", false
	}
	var st string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, status FROM users WHERE username = ? OR (email = ? AND email_verified_utc IS NOT NULL)`,
		ident, strings.ToLower(ident),
	).Scan(&userID, &st)
	if err != nil {
		return "", false
	}
	return userID, st == "active"
}

func (s *Service) verifyStepUpTx(ctx context.Context, tx *sql.Tx, userID string, proof StepUpProof) error {
	if proof.PreVerified {
		return nil
	}
	// Per-request NIP-98 caller counts as step-up ONLY when the event carries an explicit
	// payload tag bound to the exact body and the key already belonged to userID.
	if proof.TokenKind == "nip98" && proof.ActorPubkey != nil && *proof.ActorPubkey != "" && proof.NIP98HasPayloadTag {
		var keyCount int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ? AND pubkey = ?`,
			userID, *proof.ActorPubkey,
		).Scan(&keyCount); err != nil {
			return err
		}
		if keyCount > 0 {
			return nil
		}
		return ErrStepUpRequired
	}
	if proof.HeaderEvent != nil {
		urls := proof.ExpectedURLs
		if len(urls) == 0 {
			urls = []string{proof.ExpectedURL}
		}
		pk, ch, verErr := VerifyNIP98StepUpEventAnyURL(proof.HeaderEvent, urls, proof.ExpectedMethod, proof.BodyBytes, s.now(), s.replay)
		if verErr != nil {
			return ErrStepUpRequired
		}
		nowStr := s.now().Format(time.RFC3339)
		if err := consumeChallengeTx(ctx, tx, ch, "step_up", &userID, nowStr); err != nil {
			return ErrStepUpRequired
		}
		var keyCount int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ? AND pubkey = ?`,
			userID, pk,
		).Scan(&keyCount); err != nil {
			return err
		}
		if keyCount == 0 {
			return ErrStepUpRequired
		}
		return nil
	}
	return ErrStepUpRequired
}

// AddNostrKey verifies an 'add_key' NIP-98 event and attaches the new pubkey to userID.
// HTTP callers MUST use AddNostrKeyWithStepUpAndDevice so an existing credential is verified first (R3-N5).
func (s *Service) AddNostrKey(ctx context.Context, userID string, ev *nostr.Event, expectedURL, expectedMethod, label string) (*NostrKeyView, error) {
	return s.addNostrKey(ctx, userID, ev, []string{expectedURL}, expectedMethod, label, nil, "")
}

// AddNostrKeyWithStepUp enforces Rule 14 / R3-N5 step-up from an existing credential.
func (s *Service) AddNostrKeyWithStepUp(ctx context.Context, userID string, ev *nostr.Event, expectedURL, expectedMethod, label string, stepUp StepUpProof) (*NostrKeyView, error) {
	return s.addNostrKey(ctx, userID, ev, []string{expectedURL}, expectedMethod, label, &stepUp, "")
}

// AddNostrKeyWithStepUpAndDevice enforces step-up and revokes all trusted devices except keepDeviceID.
func (s *Service) AddNostrKeyWithStepUpAndDevice(ctx context.Context, userID string, ev *nostr.Event, expectedURL, expectedMethod, label string, stepUp StepUpProof, keepDeviceID string) (*NostrKeyView, error) {
	return s.addNostrKey(ctx, userID, ev, []string{expectedURL}, expectedMethod, label, &stepUp, keepDeviceID)
}

// AddNostrKeyWithStepUpAndDeviceURLs enforces step-up against any configured server URL.
func (s *Service) AddNostrKeyWithStepUpAndDeviceURLs(ctx context.Context, userID string, ev *nostr.Event, expectedURLs []string, expectedMethod, label string, stepUp StepUpProof, keepDeviceID string) (*NostrKeyView, error) {
	return s.addNostrKey(ctx, userID, ev, expectedURLs, expectedMethod, label, &stepUp, keepDeviceID)
}

func (s *Service) addNostrKey(ctx context.Context, userID string, ev *nostr.Event, expectedURLs []string, expectedMethod, label string, stepUp *StepUpProof, keepDeviceID string) (*NostrKeyView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if stepUp != nil {
		if err := s.verifyStepUpTx(ctx, tx, userID, *stepUp); err != nil {
			return nil, err
		}
	}

	ch := extractTag(ev, "challenge")
	if ch == "" {
		return nil, fmt.Errorf("%w: missing challenge tag", ErrUnauthorized)
	}
	pubkey, err := VerifyNIP98EventAnyURL(ev, expectedURLs, expectedMethod, nil, ch, s.now(), nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(label) == "" {
		label = "Nostr key"
	}
	nowStr := s.now().Format(time.RFC3339)

	if err := consumeChallengeTx(ctx, tx, ch, "add_key", &userID, nowStr); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc) VALUES (?, ?, ?, ?)`,
		pubkey, userID, label, nowStr,
	); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "PRIMARY KEY") {
			return nil, fmt.Errorf("%w: nostr key already attached", ErrConflict)
		}
		return nil, err
	}
	if err := revokeOtherTrustedDevicesTx(ctx, tx, userID, keepDeviceID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	npub, _ := EncodeNpub(pubkey)
	return &NostrKeyView{Pubkey: pubkey, Npub: npub, Label: label, AddedUTC: nowStr}, nil
}

// ListNostrKeys lists all Nostr keys attached to userID.
func (s *Service) ListNostrKeys(ctx context.Context, userID string) ([]NostrKeyView, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT pubkey, label, added_utc, last_used_utc FROM user_nostr_keys WHERE user_id = ? ORDER BY added_utc ASC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NostrKeyView{}
	for rows.Next() {
		var k NostrKeyView
		var last sql.NullString
		if err := rows.Scan(&k.Pubkey, &k.Label, &k.AddedUTC, &last); err != nil {
			return nil, err
		}
		if last.Valid {
			k.LastUsedUTC = &last.String
		}
		k.Npub, _ = EncodeNpub(k.Pubkey)
		out = append(out, k)
	}
	return out, rows.Err()
}

// RemoveNostrKey deletes pubkeyOrNpub from userID and revokes all sessions it started.
// HTTP callers MUST use RemoveNostrKeyWithStepUp (R3-N5).
func (s *Service) RemoveNostrKey(ctx context.Context, userID, pubkeyOrNpub string) error {
	return s.removeNostrKey(ctx, userID, pubkeyOrNpub, nil, "")
}

// RemoveNostrKeyWithStepUp enforces Rule 14 / R3-N5 step-up from an existing credential.
func (s *Service) RemoveNostrKeyWithStepUp(ctx context.Context, userID, pubkeyOrNpub string, stepUp StepUpProof) error {
	return s.removeNostrKey(ctx, userID, pubkeyOrNpub, &stepUp, "")
}

// RemoveNostrKeyWithStepUpAndDevice enforces step-up and revokes all trusted devices except keepDeviceID.
func (s *Service) RemoveNostrKeyWithStepUpAndDevice(ctx context.Context, userID, pubkeyOrNpub string, stepUp StepUpProof, keepDeviceID string) error {
	return s.removeNostrKey(ctx, userID, pubkeyOrNpub, &stepUp, keepDeviceID)
}

func (s *Service) removeNostrKey(ctx context.Context, userID, pubkeyOrNpub string, stepUp *StepUpProof, keepDeviceID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if stepUp != nil {
		if err := s.verifyStepUpTx(ctx, tx, userID, *stepUp); err != nil {
			return err
		}
	}

	pubkey, err := NormalizePubkey(pubkeyOrNpub)
	if err != nil {
		return err
	}

	// Pre-check target existence and last-credential rule cleanly in Go before DELETE
	// so raw SQLite trigger/constraint text never surfaces to callers (R2-C5).
	var hasKey int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ? AND pubkey = ?`, userID, pubkey).Scan(&hasKey); err != nil {
		return err
	}
	if hasKey == 0 {
		return ErrNotFound
	}
	var status string
	var pwHash sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT status, password_hash FROM users WHERE id = ?`, userID).Scan(&status, &pwHash); err != nil {
		return err
	}
	var keyCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ?`, userID).Scan(&keyCount); err != nil {
		return err
	}
	if status == "active" && !pwHash.Valid && keyCount <= 1 {
		return fmt.Errorf("%w: cannot remove the last sign-in method from an active account", ErrValidation)
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM user_nostr_keys WHERE user_id = ? AND pubkey = ?`, userID, pubkey)
	if err != nil {
		return fmt.Errorf("%w: cannot remove the last sign-in method from an active account", ErrValidation)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ? AND signed_in_with_pubkey = ?`, userID, pubkey); err != nil {
		return err
	}
	if err := revokeOtherTrustedDevicesTx(ctx, tx, userID, keepDeviceID); err != nil {
		return err
	}
	// Disable only nostr_dm notification channels targeting this removed pubkey/npub
	// (or all nostr_dm channels if this was the user's last key).
	npubStr, _ := EncodeNpub(pubkey)
	if _, err := tx.ExecContext(ctx,
		`UPDATE notification_channels
		    SET enabled = 0
		  WHERE user_id = ? AND kind = 'nostr_dm'
		    AND NOT EXISTS (SELECT 1 FROM user_nostr_keys k WHERE k.user_id = ?)`,
		userID, userID,
	); err != nil {
		return err
	}
	if s.nostrDMDisabler != nil {
		if err := s.nostrDMDisabler(ctx, tx, userID, pubkey, npubStr); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx,
		`UPDATE notification_channels
		    SET enabled = 0
		  WHERE user_id = ? AND kind = 'nostr_dm'
		    AND (config_json LIKE ? OR (? != '' AND config_json LIKE ?))`,
		userID, "%"+pubkey+"%", npubStr, "%"+npubStr+"%",
	); err != nil {
		return err
	}
	return tx.Commit()
}

// CreateEmailInvite creates an email invitation link token for an archive.
func (s *Service) CreateEmailInvite(ctx context.Context, archiveID, invitedByUserID, role, email string, ttl time.Duration) (*InvitationView, error) {
	if role != "owner" && role != "contributor" && role != "reader" {
		return nil, fmt.Errorf("%w: invalid role", ErrValidation)
	}
	le := strings.ToLower(strings.TrimSpace(email))
	if le == "" || !strings.Contains(le, "@") {
		return nil, fmt.Errorf("%w: valid email required", ErrValidation)
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	rawTok, tokHash, err := GenerateOpaqueToken()
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	nowStr := s.now().Format(time.RFC3339)
	expStr := s.now().Add(ttl).Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO invitations (id, archive_id, role, email, token_hash, invited_by_user_id, expires_utc, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), archiveID, role, le, tokHash, invitedByUserID, expStr, nowStr,
	); err != nil {
		return nil, err
	}
	return &InvitationView{
		ID:         id.String(),
		ArchiveID:  archiveID,
		Role:       role,
		Email:      &le,
		ExpiresUTC: expStr,
		CreatedUTC: nowStr,
		Token:      rawTok,
	}, nil
}

// CreateNpubInvite creates a Nostr pubkey invitation for an archive.
func (s *Service) CreateNpubInvite(ctx context.Context, archiveID, invitedByUserID, role, npubOrHex string, ttl time.Duration) (*InvitationView, error) {
	if role != "owner" && role != "contributor" && role != "reader" {
		return nil, fmt.Errorf("%w: invalid role", ErrValidation)
	}
	pk, err := NormalizePubkey(npubOrHex)
	if err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	nowStr := s.now().Format(time.RFC3339)
	expStr := s.now().Add(ttl).Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO invitations (id, archive_id, role, nostr_pubkey, invited_by_user_id, expires_utc, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id.String(), archiveID, role, pk, invitedByUserID, expStr, nowStr,
	); err != nil {
		return nil, err
	}
	return &InvitationView{
		ID:          id.String(),
		ArchiveID:   archiveID,
		Role:        role,
		NostrPubkey: &pk,
		ExpiresUTC:  expStr,
		CreatedUTC:  nowStr,
	}, nil
}

// ListInvites lists invitations for archiveID.
func (s *Service) ListInvites(ctx context.Context, archiveID string) ([]InvitationView, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, archive_id, role, email, nostr_pubkey, expires_utc, accepted_utc, created_utc
		   FROM invitations WHERE archive_id = ? ORDER BY created_utc DESC`,
		archiveID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InvitationView{}
	for rows.Next() {
		var iv InvitationView
		var em, pk, acc sql.NullString
		if err := rows.Scan(&iv.ID, &iv.ArchiveID, &iv.Role, &em, &pk, &iv.ExpiresUTC, &acc, &iv.CreatedUTC); err != nil {
			return nil, err
		}
		if em.Valid {
			iv.Email = &em.String
		}
		if pk.Valid {
			iv.NostrPubkey = &pk.String
		}
		if acc.Valid {
			iv.AcceptedUTC = &acc.String
		}
		out = append(out, iv)
	}
	return out, rows.Err()
}

// RevokeInvite removes an invitation in archiveID.
func (s *Service) RevokeInvite(ctx context.Context, archiveID, inviteID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM invitations WHERE id = ? AND archive_id = ? AND accepted_utc IS NULL`, inviteID, archiveID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AcceptEmailInvite accepts an email invite, creates (or joins) an active user + archive membership, and returns a session.
func (s *Service) AcceptEmailInvite(ctx context.Context, token, username, displayName, password string) (*AcceptInviteResult, error) {
	return s.AcceptEmailInviteWithProof(ctx, token, username, displayName, password, nil, "", "", "")
}

// AcceptEmailInviteWithProof accepts an email invitation, optionally authenticated via session/NIP-98.
func (s *Service) AcceptEmailInviteWithProof(ctx context.Context, token, username, displayName, password string, _ *nostr.Event, _, _, authenticatedUserID string) (*AcceptInviteResult, error) {
	return s.AcceptEmailInviteFull(ctx, token, username, displayName, password, authenticatedUserID, nil)
}

// AcceptEmailInviteFull accepts an email invitation:
// - If authenticatedUserID != "", attaches archive membership to the signed-in caller (409 if already a member).
// - If anonymous and the invited email belongs to an active verified-email user, returns ErrUnauthorized without running argon2 (R4-A1).
// - Otherwise creates a new active user with email_verified_utc = NULL (R4-A10) and optionally binds a new trusted device.
func (s *Service) AcceptEmailInviteFull(ctx context.Context, token, username, displayName, password, authenticatedUserID string, issueDeviceLabel *string) (*AcceptInviteResult, error) {
	nowStr := s.now().Format(time.RFC3339)

	// Compute password hash outside the SQLite write transaction, while still
	// rejecting invalid tokens and existing verified emails before running argon2 (R4-A1).
	var preHashedPW string
	if authenticatedUserID == "" {
		var preEmail string
		err := s.db.QueryRowContext(ctx,
			`SELECT email FROM invitations WHERE token_hash = ? AND accepted_utc IS NULL AND expires_utc > ?`,
			HashToken(token), nowStr,
		).Scan(&preEmail)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUnauthorized
		}
		if err != nil {
			return nil, err
		}
		var existingVerifiedUID string
		err = s.db.QueryRowContext(ctx,
			`SELECT id FROM users WHERE email = ? AND email_verified_utc IS NOT NULL`,
			preEmail,
		).Scan(&existingVerifiedUID)
		if err == nil {
			return nil, ErrUnauthorized
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err := ValidateUsername(username); err != nil {
			return nil, err
		}
		preHashedPW, err = HashPassword(password)
		if err != nil {
			return nil, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var invID, archiveID, role, email string
	err = tx.QueryRowContext(ctx,
		`SELECT id, archive_id, role, email
		   FROM invitations
		  WHERE token_hash = ? AND accepted_utc IS NULL AND expires_utc > ?`,
		HashToken(token), nowStr,
	).Scan(&invID, &archiveID, &role, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}

	var uidStr string
	if authenticatedUserID != "" {
		var authStatus string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM users WHERE id = ?`, authenticatedUserID).Scan(&authStatus); err != nil || authStatus != "active" {
			return nil, ErrUnauthorized
		}
		var existingMem int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`, archiveID, authenticatedUserID).Scan(&existingMem); err != nil {
			return nil, err
		}
		if existingMem > 0 {
			return nil, fmt.Errorf("%w: already a member of this archive", ErrConflict)
		}
		var ownerUID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ? AND email_verified_utc IS NOT NULL`, email).Scan(&ownerUID); err == nil && ownerUID != authenticatedUserID {
			return nil, ErrForbidden
		}
		uidStr = authenticatedUserID
	} else {
		var existingVerifiedUID string
		err = tx.QueryRowContext(ctx,
			`SELECT id FROM users WHERE email = ? AND email_verified_utc IS NOT NULL`,
			email,
		).Scan(&existingVerifiedUID)
		if err == nil {
			return nil, ErrUnauthorized
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}

		if strings.TrimSpace(displayName) == "" {
			displayName = username
		}
		pwHash := preHashedPW
		uid, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		uidStr = uid.String()
		// An unverified email does not block the true address owner from accepting (SCHEMA.md §8).
		var emailHeld int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE email = ?`, email).Scan(&emailHeld)
		var storedEmail, pendingEmail *string
		if emailHeld == 0 {
			storedEmail = &email
		} else {
			pendingEmail = &email
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO users (id, username, display_name, email, email_verified_utc, pending_email, password_hash, status, role, created_utc)
			 VALUES (?, ?, ?, ?, NULL, ?, ?, 'active', 'member', ?)`,
			uidStr, username, displayName, storedEmail, pendingEmail, pwHash, nowStr,
		); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return nil, fmt.Errorf("%w: username or email already taken", ErrConflict)
			}
			return nil, err
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, ?) ON CONFLICT(archive_id, user_id) DO NOTHING`,
		archiveID, uidStr, role,
	); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE invitations SET accepted_utc = ?, accepted_user_id = ? WHERE id = ?`,
		nowStr, uidStr, invID,
	); err != nil {
		return nil, err
	}

	u, err := loadUserViewTx(ctx, tx, uidStr)
	if err != nil {
		return nil, err
	}
	var sess *SessionResult
	if authenticatedUserID == "" {
		expStr := s.now().Add(SessionTTL).Format(time.RFC3339)
		var devID *string
		var devRaw string
		if issueDeviceLabel != nil {
			id, raw, dErr := s.createTrustedDeviceTx(ctx, tx, uidStr, *issueDeviceLabel)
			if dErr != nil {
				return nil, dErr
			}
			devID = &id
			devRaw = raw
		}
		tok, err := s.issueTokenTxWithDevice(ctx, tx, uidStr, "session", "Email invite session", []string{"*"}, allVisibilities(), fullUserScopes(), nil, &expStr, devID)
		if err != nil {
			return nil, err
		}
		sess = &SessionResult{Token: tok.Token, User: u, DeviceCookieValue: devRaw}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &AcceptInviteResult{
		Session:   sess,
		User:      u,
		ArchiveID: archiveID,
		Role:      role,
	}, nil
}

// AcceptNpubInvite consumes a one-time signup_ticket, creates the user + Nostr key + membership, and returns a session.
func (s *Service) AcceptNpubInvite(ctx context.Context, signupTicket, username, displayName string) (*AcceptInviteResult, error) {
	return s.AcceptNpubInviteWithDevice(ctx, signupTicket, username, displayName, nil)
}

// AcceptNpubInviteWithDevice consumes a one-time signup_ticket and optionally issues a trusted device.
func (s *Service) AcceptNpubInviteWithDevice(ctx context.Context, signupTicket, username, displayName string, issueDeviceLabel *string) (*AcceptInviteResult, error) {
	if err := ValidateUsername(username); err != nil {
		return nil, err
	}
	if strings.TrimSpace(displayName) == "" {
		displayName = username
	}
	nowStr := s.now().Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var pubkey, invID string
	err = tx.QueryRowContext(ctx,
		`SELECT pubkey, invitation_id
		   FROM auth_challenges
		  WHERE challenge = ? AND purpose = 'signup' AND used_utc IS NULL AND expires_utc > ?`,
		signupTicket, nowStr,
	).Scan(&pubkey, &invID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}

	var archiveID, role string
	err = tx.QueryRowContext(ctx,
		`SELECT archive_id, role FROM invitations WHERE id = ? AND accepted_utc IS NULL AND expires_utc > ?`,
		invID, nowStr,
	).Scan(&archiveID, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE auth_challenges SET used_utc = ? WHERE challenge = ? AND used_utc IS NULL`,
		nowStr, signupTicket,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrUnauthorized
	}

	uid, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, status, role, created_utc)
		 VALUES (?, ?, ?, 'active', 'member', ?)`,
		uid.String(), username, displayName, nowStr,
	); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("%w: username already taken", ErrConflict)
		}
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc, last_used_utc) VALUES (?, ?, 'Primary key', ?, ?)`,
		pubkey, uid.String(), nowStr, nowStr,
	); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, ?)`,
		archiveID, uid.String(), role,
	); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE invitations SET accepted_utc = ?, accepted_user_id = ? WHERE id = ?`,
		nowStr, uid.String(), invID,
	); err != nil {
		return nil, err
	}

	u, err := loadUserViewTx(ctx, tx, uid.String())
	if err != nil {
		return nil, err
	}
	expStr := s.now().Add(SessionTTL).Format(time.RFC3339)
	var devID *string
	var devRaw string
	if issueDeviceLabel != nil {
		id, raw, dErr := s.createTrustedDeviceTx(ctx, tx, uid.String(), *issueDeviceLabel)
		if dErr != nil {
			return nil, dErr
		}
		devID = &id
		devRaw = raw
	}
	tok, err := s.issueTokenTxWithDevice(ctx, tx, uid.String(), "session", "Nostr session", []string{"*"}, allVisibilities(), fullUserScopes(), &pubkey, &expStr, devID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &AcceptInviteResult{
		Session:   &SessionResult{Token: tok.Token, User: u, DeviceCookieValue: devRaw},
		User:      u,
		ArchiveID: archiveID,
		Role:      role,
	}, nil
}

// GetProfile returns UserView for userID.
func (s *Service) GetProfile(ctx context.Context, userID string) (*UserView, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	u, err := loadUserViewTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// ProfilePatch controls updates to the signed-in user's profile/credentials.
type ProfilePatch struct {
	DisplayName            *string      `json:"display_name"`
	Email                  *string      `json:"email"`
	EmailResetAllowed      *bool        `json:"email_reset_allowed"`
	CurrentPassword        *string      `json:"current_password"`
	Password               *string      `json:"password"`
	RemovePassword         bool         `json:"remove_password"`
	AllowEmailVerification bool         `json:"-"`
	StepUpPreVerified      bool         `json:"-"`
	NIP98HasPayloadTag     bool         `json:"-"`
	StepUpHeaderEvent      *nostr.Event `json:"-"`
	BodyBytes              []byte       `json:"-"`
	KeepTrustedDevice      string       `json:"-"`
}

// UpdateProfile applies allowed profile changes while enforcing Rule 14 step-up and sign-in safety.
func (s *Service) UpdateProfile(ctx context.Context, userID, currentTokenID, tokenKind string, actorPubkey *string, expectedURL, expectedMethod string, p ProfilePatch) (*UserView, error) {
	return s.UpdateProfileURLs(ctx, userID, currentTokenID, tokenKind, actorPubkey, []string{expectedURL}, expectedMethod, p)
}

// UpdateProfileURLs applies allowed profile changes accepting step-up proofs for any configured server URL.
func (s *Service) UpdateProfileURLs(ctx context.Context, userID, currentTokenID, tokenKind string, actorPubkey *string, expectedURLs []string, expectedMethod string, p ProfilePatch) (*UserView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	needsCredStepUp := p.Email != nil || p.RemovePassword || p.Password != nil || p.EmailResetAllowed != nil
	if needsCredStepUp {
		if err := s.verifyStepUpTx(ctx, tx, userID, StepUpProof{
			PreVerified:        p.StepUpPreVerified,
			TokenKind:          tokenKind,
			ActorPubkey:        actorPubkey,
			NIP98HasPayloadTag: p.NIP98HasPayloadTag,
			HeaderEvent:        p.StepUpHeaderEvent,
			BodyBytes:          p.BodyBytes,
			ExpectedURLs:       expectedURLs,
			ExpectedMethod:     expectedMethod,
		}); err != nil {
			return nil, err
		}
	}

	if p.DisplayName != nil {
		dn := strings.TrimSpace(*p.DisplayName)
		if dn == "" {
			return nil, fmt.Errorf("%w: display_name cannot be empty", ErrValidation)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = ? WHERE id = ?`, dn, userID); err != nil {
			return nil, err
		}
	}
	if p.Email != nil {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM auth_challenges WHERE user_id = ? AND purpose = 'email_verify' AND used_utc IS NULL`,
			userID,
		); err != nil {
			return nil, err
		}
		le := strings.ToLower(strings.TrimSpace(*p.Email))
		if le == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET email = NULL, email_verified_utc = NULL, pending_email = NULL WHERE id = ?`, userID); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM auth_challenges WHERE user_id = ? AND purpose = 'password_reset' AND used_utc IS NULL`,
				userID,
			); err != nil {
				return nil, err
			}
		} else {
			if !strings.Contains(le, "@") || strings.ContainsAny(le, " \t\r\n") {
				return nil, fmt.Errorf("%w: invalid email address", ErrValidation)
			}
			var curEmail sql.NullString
			var curVer sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT email, email_verified_utc FROM users WHERE id = ?`, userID).Scan(&curEmail, &curVer); err != nil {
				return nil, err
			}
			if !curEmail.Valid || !curVer.Valid || curEmail.String != le {
				if !p.AllowEmailVerification {
					return nil, fmt.Errorf("%w: email changes require configured SMTP/mailer verification", ErrValidation)
				}
				var taken int
				if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE email = ? AND id != ?`, le, userID).Scan(&taken); err != nil {
					return nil, err
				}
				if taken > 0 {
					return nil, fmt.Errorf("%w: email address already in use", ErrConflict)
				}
				if _, err := tx.ExecContext(ctx, `UPDATE users SET pending_email = ? WHERE id = ?`, le, userID); err != nil {
					return nil, err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE users SET pending_email = NULL WHERE id = ?`, userID); err != nil {
					return nil, err
				}
			}
		}
	}
	if p.EmailResetAllowed != nil {
		v := 0
		if *p.EmailResetAllowed {
			v = 1
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET email_reset_allowed = ? WHERE id = ?`, v, userID); err != nil {
			return nil, err
		}
		if !*p.EmailResetAllowed {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM auth_challenges WHERE user_id = ? AND purpose = 'password_reset' AND used_utc IS NULL`,
				userID,
			); err != nil {
				return nil, err
			}
		}
	}

	if p.RemovePassword || p.Password != nil {
		if p.RemovePassword {
			var status string
			var keyCount int
			if err := tx.QueryRowContext(ctx, `SELECT status FROM users WHERE id = ?`, userID).Scan(&status); err != nil {
				return nil, err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ?`, userID).Scan(&keyCount); err != nil {
				return nil, err
			}
			if status == "active" && keyCount == 0 {
				return nil, fmt.Errorf("%w: cannot remove password from an active account without at least one Nostr key", ErrValidation)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = NULL WHERE id = ?`, userID); err != nil {
				return nil, fmt.Errorf("%w: cannot remove password from an active account without at least one Nostr key", ErrValidation)
			}
		} else if p.Password != nil {
			h, err := HashPassword(*p.Password)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, h, userID); err != nil {
				return nil, err
			}
		}
		// Rule 15: revoke all other sessions and tokens after credential change.
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ? AND id != ?`, userID, currentTokenID); err != nil {
			return nil, err
		}
	}
	if needsCredStepUp {
		if err := revokeOtherTrustedDevicesTx(ctx, tx, userID, p.KeepTrustedDevice); err != nil {
			return nil, err
		}
	}

	u, err := loadUserViewTx(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &u, nil
}

// AdminResetPassword sets a user's password, activates 'unclaimed' accounts,
// and revokes all existing sessions, tokens, and trusted devices for targetUserID.
func (s *Service) AdminResetPassword(ctx context.Context, targetUserID, newPassword string) error {
	return s.AdminResetPasswordWithKeep(ctx, targetUserID, newPassword, "", "")
}

// AdminResetPasswordWithKeep sets targetUserID's password and revokes other sessions,
// tokens, and trusted devices while preserving keepTokenID and keepDeviceID when acting on self.
func (s *Service) AdminResetPasswordWithKeep(ctx context.Context, targetUserID, newPassword, keepTokenID, keepDeviceID string) error {
	h, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, status = CASE WHEN status = 'unclaimed' THEN 'active' ELSE status END WHERE id = ?`,
		h, targetUserID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if keepTokenID != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ? AND id != ?`, targetUserID, keepTokenID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ?`, targetUserID); err != nil {
			return err
		}
	}
	if err := revokeOtherTrustedDevicesTx(ctx, tx, targetUserID, keepDeviceID); err != nil {
		return err
	}
	return tx.Commit()
}

// ReclaimUser restores access to an unclaimed (or locked-out) account after archives-only
// DB recovery by setting new credentials and optionally granting admin (Must-Fix #16, B9).
func (s *Service) ReclaimUser(ctx context.Context, username, password, npubOrHex string, grantAdmin, allowEnable bool) (*UserView, error) {
	if strings.TrimSpace(username) == "" {
		return nil, fmt.Errorf("%w: username is required", ErrValidation)
	}
	var pwHash *string
	if password != "" {
		h, err := HashPassword(password)
		if err != nil {
			return nil, err
		}
		pwHash = &h
	}
	var pkHex *string
	if strings.TrimSpace(npubOrHex) != "" {
		pk, err := NormalizePubkey(npubOrHex)
		if err != nil {
			return nil, err
		}
		pkHex = &pk
	}

	nowStr := s.now().Format(time.RFC3339)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var uid, curStatus string
	var curPW sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT id, status, password_hash FROM users WHERE username = ?`, username).Scan(&uid, &curStatus, &curPW)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if curStatus == "disabled" && !allowEnable {
		return nil, fmt.Errorf("%w: account %q is disabled (pass --enable to re-enable)", ErrForbidden, username)
	}

	if pwHash != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, *pwHash, uid); err != nil {
			return nil, err
		}
	}
	if pkHex != nil {
		var existingOwner string
		kErr := tx.QueryRowContext(ctx, `SELECT user_id FROM user_nostr_keys WHERE pubkey = ?`, *pkHex).Scan(&existingOwner)
		if kErr == nil && existingOwner != uid {
			return nil, fmt.Errorf("%w: pubkey belongs to another user", ErrConflict)
		}
		if errors.Is(kErr, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc) VALUES (?, ?, 'Reclaimed key', ?)`,
				*pkHex, uid, nowStr,
			); err != nil {
				return nil, err
			}
		}
	}

	var keyCount int
	_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ?`, uid).Scan(&keyCount)
	if pwHash == nil && !curPW.Valid && keyCount == 0 {
		return nil, fmt.Errorf("%w: must provide --password/--password-prompt or --npub", ErrValidation)
	}

	roleClause := "role"
	if grantAdmin {
		roleClause = "'admin'"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET status = 'active', role = `+roleClause+` WHERE id = ?`,
		uid,
	); err != nil {
		return nil, err
	}
	// Must-Fix B9 & SM 2: revoke all existing sessions, tokens, and trusted devices so compromised old access ends on reclaim.
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ?`, uid); err != nil {
		return nil, err
	}
	if err := revokeOtherTrustedDevicesTx(ctx, tx, uid, ""); err != nil {
		return nil, err
	}

	u, err := loadUserViewTx(ctx, tx, uid)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &u, nil
}

// AdminAttachNostrKey attaches a Nostr key to targetUserID and activates 'unclaimed' accounts.
func (s *Service) AdminAttachNostrKey(ctx context.Context, targetUserID, npubOrHex, label string) (*NostrKeyView, error) {
	return s.AdminAttachNostrKeyWithKeep(ctx, targetUserID, npubOrHex, label, "")
}

// AdminAttachNostrKeyWithKeep attaches a Nostr key to targetUserID and revokes trusted devices except keepDeviceID (when acting on self).
func (s *Service) AdminAttachNostrKeyWithKeep(ctx context.Context, targetUserID, npubOrHex, label, keepDeviceID string) (*NostrKeyView, error) {
	pk, err := NormalizePubkey(npubOrHex)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(label) == "" {
		label = "Admin-attached key"
	}
	nowStr := s.now().Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_nostr_keys (pubkey, user_id, label, added_utc) VALUES (?, ?, ?, ?)`,
		pk, targetUserID, label, nowStr,
	); err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return nil, ErrNotFound
		}
		if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "PRIMARY KEY") {
			return nil, fmt.Errorf("%w: nostr key already attached", ErrConflict)
		}
		return nil, err
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE users SET status = 'active' WHERE id = ? AND status = 'unclaimed'`,
		targetUserID,
	)
	if err != nil {
		return nil, err
	}
	_ = res
	if err := revokeOtherTrustedDevicesTx(ctx, tx, targetUserID, keepDeviceID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	npub, _ := EncodeNpub(pk)
	return &NostrKeyView{Pubkey: pk, Npub: npub, Label: label, AddedUTC: nowStr}, nil
}

// CreateScopedToken issues a scoped 'api', 'mcp', or 'peer_app' token for caller.
// Scopes, visibilities, and archives are validated and bounded to a subset of caller's own rights.
func (s *Service) CreateScopedToken(ctx context.Context, caller *Principal, kind, label string, archiveIDs, allowedVis, scopes []string, ttl *time.Duration) (*TokenView, error) {
	if caller == nil || (caller.TokenKind != "session" && caller.TokenKind != "nip98") {
		return nil, ErrForbidden
	}
	if kind != "api" && kind != "mcp" && kind != "peer_app" {
		return nil, fmt.Errorf("%w: token kind must be api, mcp, or peer_app", ErrValidation)
	}
	if strings.TrimSpace(label) == "" {
		return nil, fmt.Errorf("%w: token label is required", ErrValidation)
	}
	if ttl != nil && *ttl <= 0 {
		return nil, fmt.Errorf("%w: ttl_seconds must be positive", ErrValidation)
	}
	if len(scopes) == 0 {
		scopes = []string{"read"}
	}
	hasCapture := slices.Contains(scopes, "capture")
	if hasCapture && kind != "api" && kind != "mcp" {
		return nil, fmt.Errorf("%w: capture scope requires api or mcp token", ErrValidation)
	}
	if hasCapture {
		if len(archiveIDs) == 0 {
			return nil, fmt.Errorf("%w: capture scope requires explicit archive_ids", ErrValidation)
		}
		if len(allowedVis) == 0 {
			return nil, fmt.Errorf("%w: capture scope requires explicit allowed_visibilities", ErrValidation)
		}
	}
	if len(archiveIDs) == 0 {
		archiveIDs = slices.Clone(caller.ArchiveIDs)
	}
	if len(allowedVis) == 0 {
		allowedVis = []string{"family", "public"}
	}
	if err := s.checkTokenAccess(ctx, caller, kind, archiveIDs, allowedVis, scopes); err != nil {
		return nil, err
	}
	var exp *string
	if ttl != nil {
		sExp := s.now().Add(*ttl).Format(time.RFC3339)
		exp = &sExp
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	tv, err := s.issueTokenTx(ctx, tx, caller.UserID, kind, label, archiveIDs, allowedVis, scopes, caller.SignedInWithPubkey, exp)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return tv, nil
}

// checkTokenAccess applies every minting rule to a key's complete access
// (SCHEMA §8, §11.3): known scopes within the caller's own, no write on mcp
// or peer_app keys, capture only on api or mcp keys with explicit archives the
// person belongs to and no after_death, and archives and visibilities within
// the caller's rights. Minting and editing (§11.9) both call it, so an edit
// can never leave a key in a state minting refuses.
func (s *Service) checkTokenAccess(ctx context.Context, caller *Principal, kind string, archiveIDs, allowedVis, scopes []string) error {
	hasCapture := slices.Contains(scopes, "capture")
	if slices.Contains(scopes, "write") && (kind == "mcp" || kind == "peer_app") {
		return fmt.Errorf("%w: %s tokens cannot hold write", ErrValidation, kind)
	}
	if hasCapture && kind != "api" && kind != "mcp" {
		return fmt.Errorf("%w: capture scope requires api or mcp token", ErrValidation)
	}
	for _, sc := range scopes {
		switch sc {
		case "read", "draft", "write", "backlink", "theme", "capture":
		default:
			return fmt.Errorf("%w: unknown scope %q", ErrValidation, sc)
		}
	}
	for _, v := range allowedVis {
		if v != "private" && v != "family" && v != "after_death" && v != "public" {
			return fmt.Errorf("%w: invalid visibility %q", ErrValidation, v)
		}
	}
	if hasCapture {
		for _, aid := range archiveIDs {
			if strings.TrimSpace(aid) == "" || aid == "*" {
				return fmt.Errorf("%w: capture scope requires explicit archive_ids (no wildcard)", ErrValidation)
			}
		}
		for _, v := range allowedVis {
			if v == "after_death" {
				return fmt.Errorf("%w: capture scope cannot allow after_death", ErrValidation)
			}
		}
	}
	for _, sc := range scopes {
		if sc != "capture" && !caller.HasScope(sc) {
			return ErrForbidden
		}
	}
	for _, aid := range archiveIDs {
		if !caller.AllowsArchive(aid) {
			return ErrForbidden
		}
		if hasCapture {
			var memberCnt int
			if err := s.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM archive_members WHERE archive_id = ? AND user_id = ?`,
				aid, caller.UserID,
			).Scan(&memberCnt); err != nil {
				return err
			}
			if memberCnt == 0 {
				return ErrForbidden
			}
		}
	}
	for _, v := range allowedVis {
		if !caller.AllowsVisibility(v) {
			return ErrForbidden
		}
	}
	return nil
}

// TokenEdit is a change to a key's access (SCHEMA §11.9). A nil field is left
// as it is; a given list replaces the stored one and must not be empty.
type TokenEdit struct {
	Label               *string
	ArchiveIDs          *[]string
	AllowedVisibilities *[]string
	Scopes              *[]string
}

// UpdateTokenAccess edits one of the caller's own api, mcp or peer_app keys in
// place. The secret, kind, expiry and sign-in binding never change. Anything
// else (another person's key, a session, a revoked or missing id) is
// ErrNotFound. The edited key must pass every minting rule; when the edit adds
// capture, it must list archive_ids and allowed_visibilities itself.
func (s *Service) UpdateTokenAccess(ctx context.Context, caller *Principal, tokenID string, ed TokenEdit) (*TokenView, error) {
	if caller == nil || (caller.TokenKind != "session" && caller.TokenKind != "nip98") {
		return nil, ErrForbidden
	}
	if ed.Label == nil && ed.ArchiveIDs == nil && ed.AllowedVisibilities == nil && ed.Scopes == nil {
		return nil, fmt.Errorf("%w: nothing to change", ErrValidation)
	}
	cur, err := s.loadEditableToken(ctx, caller.UserID, tokenID)
	if err != nil {
		return nil, err
	}
	next := *cur
	if ed.Label != nil {
		if strings.TrimSpace(*ed.Label) == "" {
			return nil, fmt.Errorf("%w: token label is required", ErrValidation)
		}
		next.Label = *ed.Label
	}
	for name, pair := range map[string]struct {
		in  *[]string
		dst *[]string
	}{
		"archive_ids":          {ed.ArchiveIDs, &next.ArchiveIDs},
		"allowed_visibilities": {ed.AllowedVisibilities, &next.AllowedVisibilities},
		"scopes":               {ed.Scopes, &next.Scopes},
	} {
		if pair.in == nil {
			continue
		}
		if len(*pair.in) == 0 {
			return nil, fmt.Errorf("%w: %s must not be empty", ErrValidation, name)
		}
		*pair.dst = slices.Clone(*pair.in)
	}
	if slices.Contains(next.Scopes, "capture") && !slices.Contains(cur.Scopes, "capture") &&
		(ed.ArchiveIDs == nil || ed.AllowedVisibilities == nil) {
		return nil, fmt.Errorf("%w: adding capture requires explicit archive_ids and allowed_visibilities", ErrValidation)
	}
	if err := s.checkTokenAccess(ctx, caller, next.Kind, next.ArchiveIDs, next.AllowedVisibilities, next.Scopes); err != nil {
		return nil, err
	}
	newArch, _ := json.Marshal(next.ArchiveIDs)
	newVis, _ := json.Marshal(next.AllowedVisibilities)
	newSc, _ := json.Marshal(next.Scopes)
	// Compare-and-set against what was read, so a concurrent edit or revoke is
	// never overwritten by values merged from a stale read.
	res, err := s.db.ExecContext(ctx,
		`UPDATE auth_tokens
		    SET label = ?, archive_ids_json = ?, allowed_visibilities_json = ?, scopes_json = ?
		  WHERE id = ? AND user_id = ? AND kind IN ('api', 'mcp', 'peer_app')
		    AND label = ? AND archive_ids_json = ? AND allowed_visibilities_json = ? AND scopes_json = ?`,
		next.Label, string(newArch), string(newVis), string(newSc),
		tokenID, caller.UserID,
		cur.Label, cur.rawArch, cur.rawVis, cur.rawSc,
	)
	if err != nil {
		if strings.Contains(err.Error(), "CHECK") {
			return nil, fmt.Errorf("%w: invalid token configuration", ErrValidation)
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.loadEditableToken(ctx, caller.UserID, tokenID); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: the key changed while it was being edited; try again", ErrConflict)
	}
	out := next.TokenView
	return &out, nil
}

type editableToken struct {
	TokenView
	rawArch, rawVis, rawSc string
}

func (s *Service) loadEditableToken(ctx context.Context, userID, tokenID string) (*editableToken, error) {
	var t editableToken
	var exp, last sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT id, kind, label, archive_ids_json, allowed_visibilities_json, scopes_json, expires_utc, last_used_utc, created_utc
		   FROM auth_tokens
		  WHERE id = ? AND user_id = ? AND kind IN ('api', 'mcp', 'peer_app')`,
		tokenID, userID,
	).Scan(&t.ID, &t.Kind, &t.Label, &t.rawArch, &t.rawVis, &t.rawSc, &exp, &last, &t.CreatedUTC)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(t.rawArch), &t.ArchiveIDs)
	_ = json.Unmarshal([]byte(t.rawVis), &t.AllowedVisibilities)
	_ = json.Unmarshal([]byte(t.rawSc), &t.Scopes)
	if exp.Valid {
		t.ExpiresUTC = &exp.String
	}
	if last.Valid {
		t.LastUsedUTC = &last.String
	}
	return &t, nil
}

// ListTokens lists non-ephemeral auth tokens owned by userID.
func (s *Service) ListTokens(ctx context.Context, userID string) ([]TokenView, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, label, archive_ids_json, allowed_visibilities_json, scopes_json, expires_utc, last_used_utc, created_utc
		   FROM auth_tokens
		  WHERE user_id = ? AND kind NOT IN ('password_reset', 'email_verify')
		  ORDER BY created_utc DESC`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenView{}
	for rows.Next() {
		var tv TokenView
		var archJ, visJ, scJ string
		var exp, last sql.NullString
		if err := rows.Scan(&tv.ID, &tv.Kind, &tv.Label, &archJ, &visJ, &scJ, &exp, &last, &tv.CreatedUTC); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(archJ), &tv.ArchiveIDs)
		_ = json.Unmarshal([]byte(visJ), &tv.AllowedVisibilities)
		_ = json.Unmarshal([]byte(scJ), &tv.Scopes)
		if exp.Valid {
			tv.ExpiresUTC = &exp.String
		}
		if last.Valid {
			tv.LastUsedUTC = &last.String
		}
		out = append(out, tv)
	}
	return out, rows.Err()
}

// RevokeToken deletes a token owned by userID.
func (s *Service) RevokeToken(ctx context.Context, userID, tokenID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM auth_tokens WHERE id = ? AND user_id = ?`, tokenID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AuthenticateRequest verifies Bearer token, session cookie, or per-request NIP-98 auth
// against expectedURL (which must be derived from the configured server PublicURL, never Host).
func (s *Service) AuthenticateRequest(ctx context.Context, r *http.Request, expectedURL string, bodyBytes []byte) (*Principal, error) {
	return s.AuthenticateRequestURLs(ctx, r, []string{expectedURL}, bodyBytes)
}

// AuthenticateRequestURLs verifies Bearer token, session cookie, or per-request NIP-98 auth
// against any configured server URL (PublicURL or AlsoURLs).
func (s *Service) AuthenticateRequestURLs(ctx context.Context, r *http.Request, expectedURLs []string, bodyBytes []byte) (*Principal, error) {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if authz != "" {
		if strings.HasPrefix(authz, "Nostr ") {
			return s.authenticateNIP98Request(ctx, r, expectedURLs, strings.TrimSpace(strings.TrimPrefix(authz, "Nostr ")), bodyBytes)
		}
		if !strings.HasPrefix(authz, "Bearer ") {
			return nil, ErrUnauthorized
		}
	}

	rawToken := ""
	if strings.HasPrefix(authz, "Bearer ") {
		rawToken = strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	} else if c, err := r.Cookie(SessionCookieName); err == nil {
		rawToken = strings.TrimSpace(c.Value)
	}
	if rawToken == "" {
		return nil, ErrUnauthorized
	}

	nowStr := s.now().Format(time.RFC3339)
	var p Principal
	var archJ, visJ, scJ, devID string
	var pubkey, exp sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.role,
		        t.id, t.kind, t.label, COALESCE(t.trusted_device_id, ''), t.archive_ids_json, t.allowed_visibilities_json, t.scopes_json, t.signed_in_with_pubkey, t.expires_utc
		   FROM auth_tokens t
		   JOIN users u ON u.id = t.user_id
		  WHERE t.token_hash = ?
		    AND u.status = 'active'
		    AND t.kind IN ('session', 'device_tv', 'mcp', 'api', 'peer_app')
		    AND ((t.kind != 'session' AND t.expires_utc IS NULL) OR (t.expires_utc IS NOT NULL AND t.expires_utc > ?))
		    AND (t.signed_in_with_pubkey IS NULL OR EXISTS (
		        SELECT 1 FROM user_nostr_keys k WHERE k.user_id = u.id AND k.pubkey = t.signed_in_with_pubkey
		    ))`,
		HashToken(rawToken), nowStr,
	).Scan(&p.UserID, &p.Username, &p.DisplayName, &p.Role,
		&p.TokenID, &p.TokenKind, &p.TokenLabel, &devID, &archJ, &visJ, &scJ, &pubkey, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	p.TrustedDeviceID = devID
	_ = json.Unmarshal([]byte(archJ), &p.ArchiveIDs)
	_ = json.Unmarshal([]byte(visJ), &p.AllowedVisibilities)
	_ = json.Unmarshal([]byte(scJ), &p.Scopes)
	if pubkey.Valid {
		p.SignedInWithPubkey = &pubkey.String
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE auth_tokens SET last_used_utc = ? WHERE id = ?`, nowStr, p.TokenID)
	return &p, nil
}

func (s *Service) authenticateNIP98Request(ctx context.Context, r *http.Request, expectedURLs []string, encodedEvent string, bodyBytes []byte) (*Principal, error) {
	rawJSON, err := base64.StdEncoding.DecodeString(encodedEvent)
	if err != nil {
		rawJSON, err = base64.RawURLEncoding.DecodeString(encodedEvent)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid base64 nip-98 header", ErrUnauthorized)
		}
	}
	var ev nostr.Event
	if err := json.Unmarshal(rawJSON, &ev); err != nil {
		return nil, fmt.Errorf("%w: invalid nip-98 event json", ErrUnauthorized)
	}
	pubkey, err := VerifyNIP98EventAnyURL(&ev, expectedURLs, r.Method, bodyBytes, "", s.now(), s.replay)
	if err != nil {
		return nil, err
	}

	var p Principal
	err = s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.role
		   FROM user_nostr_keys k
		   JOIN users u ON u.id = k.user_id
		  WHERE k.pubkey = ? AND u.status = 'active'`,
		pubkey,
	).Scan(&p.UserID, &p.Username, &p.DisplayName, &p.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	p.TokenKind = "nip98"
	p.ArchiveIDs = []string{"*"}
	p.AllowedVisibilities = allVisibilities()
	p.Scopes = fullUserScopes()
	p.SignedInWithPubkey = &pubkey
	p.NIP98HasPayloadTag = extractTag(&ev, "payload") != ""
	return &p, nil
}

func (s *Service) issueTokenTx(ctx context.Context, tx *sql.Tx, userID, kind, label string, archiveIDs, visibilities, scopes []string, pubkey *string, expiresUTC *string) (*TokenView, error) {
	return s.issueTokenTxWithDevice(ctx, tx, userID, kind, label, archiveIDs, visibilities, scopes, pubkey, expiresUTC, nil)
}

func (s *Service) issueTokenTxWithDevice(ctx context.Context, tx *sql.Tx, userID, kind, label string, archiveIDs, visibilities, scopes []string, pubkey *string, expiresUTC, trustedDeviceID *string) (*TokenView, error) {
	rawTok, tokHash, err := GenerateOpaqueToken()
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	archB, _ := json.Marshal(archiveIDs)
	visB, _ := json.Marshal(visibilities)
	scB, _ := json.Marshal(scopes)
	nowStr := s.now().Format(time.RFC3339)

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, trusted_device_id, archive_ids_json, allowed_visibilities_json, scopes_json, signed_in_with_pubkey, expires_utc, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), userID, tokHash, kind, label, trustedDeviceID, string(archB), string(visB), string(scB), pubkey, expiresUTC, nowStr,
	); err != nil {
		if strings.Contains(err.Error(), "CHECK") {
			return nil, fmt.Errorf("%w: invalid token configuration", ErrValidation)
		}
		return nil, err
	}
	return &TokenView{
		ID:                  id.String(),
		Kind:                kind,
		Label:               label,
		ArchiveIDs:          archiveIDs,
		AllowedVisibilities: visibilities,
		Scopes:              scopes,
		ExpiresUTC:          expiresUTC,
		CreatedUTC:          nowStr,
		Token:               rawTok,
	}, nil
}

func hashDeviceCookieValue(rawCookie string) (string, bool) {
	rawBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(rawCookie))
	if err != nil || len(rawBytes) != 32 {
		return "", false
	}
	sum := sha256.Sum256(rawBytes)
	return hex.EncodeToString(sum[:]), true
}

func (s *Service) createTrustedDeviceTx(ctx context.Context, tx *sql.Tx, userID, label string) (deviceID, rawCookieValue string, err error) {
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return "", "", err
	}
	rawCookieValue = base64.RawURLEncoding.EncodeToString(rawBytes)
	sum := sha256.Sum256(rawBytes)
	tokHash := hex.EncodeToString(sum[:])

	id, err := uuid.NewV7()
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(label) == "" {
		label = "Remembered device"
	}
	now := s.now()
	nowStr := now.Format(time.RFC3339)
	expStr := now.Add(TrustedDeviceTTL).Format(time.RFC3339)

	// Prune expired devices first, then keep at most MaxTrustedDevicesPerUser-1 so inserting brings count <= MaxTrustedDevicesPerUser.
	_, _ = tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE user_id = ? AND expires_utc <= ?`, userID, nowStr)
	rows, qErr := tx.QueryContext(ctx, `SELECT id FROM trusted_devices WHERE user_id = ? ORDER BY last_used_utc DESC, created_utc DESC, rowid DESC`, userID)
	if qErr == nil {
		var keep []string
		for rows.Next() {
			var did string
			if rows.Scan(&did) == nil {
				keep = append(keep, did)
			}
		}
		_ = rows.Close()
		for i := MaxTrustedDevicesPerUser - 1; i < len(keep); i++ {
			_, _ = tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE id = ?`, keep[i])
		}
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO trusted_devices (id, user_id, token_hash, label, failed_attempts, created_utc, last_used_utc, expires_utc)
		 VALUES (?, ?, ?, ?, 0, ?, ?, ?)`,
		id.String(), userID, tokHash, label, nowStr, nowStr, expStr,
	); err != nil {
		return "", "", err
	}
	return id.String(), rawCookieValue, nil
}

// LookupValidTrustedDevice checks if rawCookie matches an unexpired trusted_device belonging to targetUserID.
func (s *Service) LookupValidTrustedDevice(ctx context.Context, rawCookie, targetUserID string) (string, bool) {
	if targetUserID == "" {
		return "", false
	}
	tokHash, ok := hashDeviceCookieValue(rawCookie)
	if !ok {
		return "", false
	}
	nowStr := s.now().Format(time.RFC3339)
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM trusted_devices WHERE token_hash = ? AND user_id = ? AND expires_utc > ?`,
		tokHash, targetUserID, nowStr,
	).Scan(&id)
	if err != nil {
		return "", false
	}
	return id, true
}

// TrustedDeviceFailWindow is the rolling window over which failed password attempts
// count toward revoking a remembered device (R5-A3 / SCHEMA.md §8 SM 2).
const TrustedDeviceFailWindow = 15 * time.Minute

// RecordTrustedDeviceFailure increments failed_attempts within TrustedDeviceFailWindow
// (resetting the window once expired) and deletes the device if attempts >= limit.
func (s *Service) RecordTrustedDeviceFailure(ctx context.Context, deviceID string, limit int) (revoked bool) {
	if deviceID == "" {
		return false
	}
	if limit <= 0 {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM trusted_devices WHERE id = ?`, deviceID)
		return true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer func() { _ = tx.Rollback() }()

	var curFails int
	var winStartRaw sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT failed_attempts, window_start_utc FROM trusted_devices WHERE id = ?`,
		deviceID,
	).Scan(&curFails, &winStartRaw); err != nil {
		return false
	}

	now := s.now()
	nowStr := now.Format(time.RFC3339)
	winStr := nowStr
	nextFails := 1
	if winStartRaw.Valid && winStartRaw.String != "" {
		if ws, parseErr := time.Parse(time.RFC3339, winStartRaw.String); parseErr == nil && now.Sub(ws) < TrustedDeviceFailWindow {
			nextFails = curFails + 1
			winStr = winStartRaw.String
		}
	}

	if nextFails >= limit {
		if _, err := tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE id = ?`, deviceID); err != nil {
			return false
		}
		if err := tx.Commit(); err != nil {
			return false
		}
		return true
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE trusted_devices SET failed_attempts = ?, window_start_utc = ? WHERE id = ?`,
		nextFails, winStr, deviceID,
	); err != nil {
		return false
	}
	_ = tx.Commit()
	return false
}

// TouchTrustedDevice refreshes last_used_utc, slides expires_utc by 180d, and clears failure counters.
func (s *Service) TouchTrustedDevice(ctx context.Context, deviceID string) {
	if deviceID == "" {
		return
	}
	now := s.now()
	_, _ = s.db.ExecContext(ctx,
		`UPDATE trusted_devices SET last_used_utc = ?, expires_utc = ?, failed_attempts = 0, window_start_utc = NULL WHERE id = ?`,
		now.Format(time.RFC3339), now.Add(TrustedDeviceTTL).Format(time.RFC3339), deviceID,
	)
}

// ListTrustedDevices returns all non-expired remembered devices for userID without token material.
func (s *Service) ListTrustedDevices(ctx context.Context, userID string) ([]TrustedDeviceView, error) {
	nowStr := s.now().Format(time.RFC3339)
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, label, created_utc, last_used_utc, expires_utc
		   FROM trusted_devices
		  WHERE user_id = ? AND expires_utc > ?
		  ORDER BY last_used_utc DESC`,
		userID, nowStr,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrustedDeviceView{}
	for rows.Next() {
		var d TrustedDeviceView
		if err := rows.Scan(&d.ID, &d.Label, &d.CreatedUTC, &d.LastUsedUTC, &d.ExpiresUTC); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RevokeTrustedDevice deletes a specific trusted device owned by userID.
func (s *Service) RevokeTrustedDevice(ctx context.Context, userID, deviceID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM trusted_devices WHERE id = ? AND user_id = ?`, deviceID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeSessionAndDevice deletes the current session token and its associated trusted device (if any).
func (s *Service) RevokeSessionAndDevice(ctx context.Context, userID, tokenID, trustedDeviceID, rawDeviceCookie string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if tokenID != "" {
		_, _ = tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE id = ? AND user_id = ?`, tokenID, userID)
	}
	if trustedDeviceID != "" {
		_, _ = tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE id = ? AND user_id = ?`, trustedDeviceID, userID)
	} else if h, ok := hashDeviceCookieValue(rawDeviceCookie); ok {
		_, _ = tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE token_hash = ? AND user_id = ?`, h, userID)
	}
	return tx.Commit()
}

func revokeOtherTrustedDevicesTx(ctx context.Context, tx *sql.Tx, userID, keepDeviceID string) error {
	if keepDeviceID != "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE user_id = ? AND id != ?`, userID, keepDeviceID)
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE user_id = ?`, userID)
	return err
}

func consumeChallengeTx(ctx context.Context, tx *sql.Tx, challenge, purpose string, userID *string, nowStr string) error {
	var dbPurpose, expUTC string
	var dbUser, usedUTC sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT purpose, user_id, expires_utc, used_utc FROM auth_challenges WHERE challenge = ?`,
		challenge,
	).Scan(&dbPurpose, &dbUser, &expUTC, &usedUTC)
	if errors.Is(err, sql.ErrNoRows) || usedUTC.Valid || dbPurpose != purpose || expUTC <= nowStr {
		return fmt.Errorf("%w: challenge invalid or expired", ErrUnauthorized)
	}
	if err != nil {
		return err
	}
	if userID != nil && (!dbUser.Valid || dbUser.String != *userID) {
		return ErrUnauthorized
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE auth_challenges SET used_utc = ? WHERE challenge = ? AND used_utc IS NULL`,
		nowStr, challenge,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrUnauthorized
	}
	return nil
}

func loadUserViewTx(ctx context.Context, tx *sql.Tx, userID string) (UserView, error) {
	var u UserView
	var email, pendingEmail, pwHash sql.NullString
	var resetAllowed int
	err := tx.QueryRowContext(ctx,
		`SELECT id, username, display_name, email, pending_email, email_reset_allowed, status, role, password_hash
		   FROM users WHERE id = ?`,
		userID,
	).Scan(&u.ID, &u.Username, &u.DisplayName, &email, &pendingEmail, &resetAllowed, &u.Status, &u.Role, &pwHash)
	if err != nil {
		return UserView{}, err
	}
	if email.Valid {
		u.Email = &email.String
	}
	if pendingEmail.Valid {
		u.PendingEmail = &pendingEmail.String
	}
	u.EmailResetAllowed = resetAllowed == 1
	u.HasPassword = pwHash.Valid
	return u, nil
}

func extractTag(ev *nostr.Event, key string) string {
	if ev == nil {
		return ""
	}
	for _, t := range ev.Tags {
		if len(t) >= 2 && t[0] == key {
			return t[1]
		}
	}
	return ""
}

func allVisibilities() []string { return []string{"private", "family", "after_death", "public"} }
func fullUserScopes() []string  { return []string{"read", "draft", "write", "backlink", "theme"} }

// LookupPasswordResetCandidate returns the active user's ID and canonical verified email
// if and only if the account is active, has a verified email matching email, and has email_reset_allowed = 1.
func (s *Service) LookupPasswordResetCandidate(ctx context.Context, email string) (userID, normEmail string, ok bool, err error) {
	normEmail = strings.ToLower(strings.TrimSpace(email))
	if normEmail == "" || !strings.Contains(normEmail, "@") {
		return "", "", false, nil
	}
	var allowed int
	var ver sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT id, email_verified_utc, email_reset_allowed
		   FROM users
		  WHERE email = ? AND status = 'active'`,
		normEmail,
	).Scan(&userID, &ver, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if !ver.Valid || strings.TrimSpace(ver.String) == "" || allowed != 1 {
		return "", "", false, nil
	}
	return userID, normEmail, true, nil
}

// CreateEmailChallenge generates a high-entropy single-use token, stores its SHA-256 hex
// digest in auth_challenges under purpose ('password_reset' or 'email_verify'), and returns the raw token.
func (s *Service) CreateEmailChallenge(ctx context.Context, userID, purpose string, ttl time.Duration) (string, error) {
	if userID == "" || (purpose != "password_reset" && purpose != "email_verify") {
		return "", fmt.Errorf("%w: invalid email challenge purpose", ErrValidation)
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(tok))
	tokHash := hex.EncodeToString(sum[:])

	now := s.now().UTC()
	exp := now.Add(ttl).Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO auth_challenges (challenge, purpose, user_id, expires_utc)
		 VALUES (?, ?, ?, ?)`,
		tokHash, purpose, userID, exp,
	); err != nil {
		return "", err
	}
	return tok, nil
}

// CreateEmailVerifyChallenge generates a single-use email_verify token bound
// to the normalized pendingEmail address (stored as sha256(token):sha256(email)).
func (s *Service) CreateEmailVerifyChallenge(ctx context.Context, userID, pendingEmail string, ttl time.Duration) (string, error) {
	normEmail := strings.ToLower(strings.TrimSpace(pendingEmail))
	if userID == "" || normEmail == "" {
		return "", fmt.Errorf("%w: user_id and pending email required", ErrValidation)
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw[:])
	tSum := sha256.Sum256([]byte(tok))
	eSum := sha256.Sum256([]byte(normEmail))
	challenge := hex.EncodeToString(tSum[:]) + ":" + hex.EncodeToString(eSum[:])

	exp := s.now().UTC().Add(ttl).Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO auth_challenges (challenge, purpose, user_id, expires_utc)
		 VALUES (?, 'email_verify', ?, ?)`,
		challenge, userID, exp,
	); err != nil {
		return "", err
	}
	return tok, nil
}

// ConfirmPasswordReset validates a single-use password_reset token, sets newPassword,
// and revokes all sessions, minted tokens, and trusted devices for the user in one tx (rule 15).
func (s *Service) ConfirmPasswordReset(ctx context.Context, rawToken, newPassword string) error {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return fmt.Errorf("%w: reset token is invalid or expired", ErrValidation)
	}
	sum := sha256.Sum256([]byte(tok))
	tokHash := hex.EncodeToString(sum[:])
	nowStr := s.now().UTC().Format(time.RFC3339)

	// Pre-check token existence/expiry before spending Argon2id budget.
	var preUID, preExp string
	var preUsed sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, expires_utc, used_utc
		   FROM auth_challenges
		  WHERE challenge = ? AND purpose = 'password_reset'`,
		tokHash,
	).Scan(&preUID, &preExp, &preUsed)
	if errors.Is(err, sql.ErrNoRows) || preUsed.Valid || preExp <= nowStr || preUID == "" {
		return fmt.Errorf("%w: reset token is invalid or expired", ErrValidation)
	}
	if err != nil {
		return err
	}

	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var userID, expStr string
	var usedStr sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT user_id, expires_utc, used_utc
		   FROM auth_challenges
		  WHERE challenge = ? AND purpose = 'password_reset'`,
		tokHash,
	).Scan(&userID, &expStr, &usedStr)
	if errors.Is(err, sql.ErrNoRows) || usedStr.Valid || expStr <= nowStr || userID == "" {
		return fmt.Errorf("%w: reset token is invalid or expired", ErrValidation)
	}
	if err != nil {
		return err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE auth_challenges SET used_utc = ?
		  WHERE challenge = ? AND purpose = 'password_reset' AND used_utc IS NULL AND expires_utc > ?`,
		nowStr, tokHash, nowStr,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: reset token is invalid or expired", ErrValidation)
	}

	res, err = tx.ExecContext(ctx,
		`UPDATE users SET password_hash = ? WHERE id = ? AND status = 'active' AND email_reset_allowed = 1 AND email_verified_utc IS NOT NULL`,
		newHash, userID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: account cannot reset password", ErrValidation)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// ConfirmEmailVerification validates an email_verify token and promotes users.pending_email
// to users.email with email_verified_utc set. Tokens are bound to the pending_email
// they were issued for and only work for active accounts.
func (s *Service) ConfirmEmailVerification(ctx context.Context, rawToken string) error {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return fmt.Errorf("%w: verification token is invalid or expired", ErrValidation)
	}
	sum := sha256.Sum256([]byte(tok))
	tokHash := hex.EncodeToString(sum[:])
	nowStr := s.now().UTC().Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var storedChallenge, userID, expStr string
	var usedStr sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT challenge, user_id, expires_utc, used_utc
		   FROM auth_challenges
		  WHERE challenge >= ? AND challenge < ? AND purpose = 'email_verify'
		  LIMIT 1`,
		tokHash+":", tokHash+";",
	).Scan(&storedChallenge, &userID, &expStr, &usedStr)
	if errors.Is(err, sql.ErrNoRows) || usedStr.Valid || expStr <= nowStr || userID == "" {
		return fmt.Errorf("%w: verification token is invalid or expired", ErrValidation)
	}
	if err != nil {
		return err
	}
	_, wantEmailHash, hasBound := strings.Cut(storedChallenge, ":")
	if !hasBound || wantEmailHash == "" {
		return fmt.Errorf("%w: verification token is invalid or expired", ErrValidation)
	}

	var pending sql.NullString
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT pending_email, status FROM users WHERE id = ?`, userID).Scan(&pending, &status); err != nil {
		return err
	}
	if status != "active" || !pending.Valid || strings.TrimSpace(pending.String) == "" {
		return fmt.Errorf("%w: verification token is invalid or expired", ErrValidation)
	}
	normPending := strings.ToLower(strings.TrimSpace(pending.String))
	pSum := sha256.Sum256([]byte(normPending))
	if hex.EncodeToString(pSum[:]) != wantEmailHash {
		return fmt.Errorf("%w: verification token is invalid or expired", ErrValidation)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE auth_challenges SET used_utc = ?
		  WHERE challenge = ? AND purpose = 'email_verify' AND used_utc IS NULL AND expires_utc > ?`,
		nowStr, storedChallenge, nowStr,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: verification token is invalid or expired", ErrValidation)
	}

	var taken int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE email = ? AND id != ?`, normPending, userID).Scan(&taken); err != nil {
		return err
	}
	if taken > 0 {
		return fmt.Errorf("%w: email address already in use", ErrConflict)
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET email = ?, pending_email = NULL, email_verified_utc = ? WHERE id = ?`,
		normPending, nowStr, userID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// IsAgentKey reports whether the caller uses a key rather than a person's
// own sign-in (SCHEMA §12.5): mcp, api and peer_app tokens. Sessions, signed
// requests and paired TVs are people.
func (p *Principal) IsAgentKey() bool {
	if p == nil {
		return false
	}
	switch p.TokenKind {
	case "mcp", "api", "peer_app":
		return true
	}
	return false
}
