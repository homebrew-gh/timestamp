package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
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
	ErrInviteRequired = errors.New("invitation required")
	ErrConflict       = errors.New("conflict")
	ErrValidation     = errors.New("validation error")
	ErrNotFound       = errors.New("not found")
	ErrServiceBusy    = errors.New("service busy")
)

const (
	SessionCookieName = "timestamp_session"
	SessionTTL        = 30 * 24 * time.Hour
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
	ArchiveIDs          []string
	AllowedVisibilities []string
	Scopes              []string
	SignedInWithPubkey  *string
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
	db     *sql.DB
	replay *ReplayCache
	now    func() time.Time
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
	Token     string   `json:"token"`
	ExpiresAt *string  `json:"expires_utc,omitempty"`
	User      UserView `json:"user"`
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

// StepUpProof carries fresh proof from an existing credential required for
// credential-mutating operations (INVARIANTS.md Rule 14 / R3-N5).
type StepUpProof struct {
	TokenKind       string
	ActorPubkey     *string
	CurrentPassword *string
	AuthEvent       *nostr.Event
	ExpectedURL     string
	ExpectedMethod  string
}

// ValidateUsername enforces safe plain-folder usernames ([a-z0-9][a-z0-9._-]{0,31}).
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
	tok, err := s.issueTokenTx(ctx, tx, u.ID, "session", "Password session", []string{"*"}, allVisibilities(), fullUserScopes(), nil, &expStr)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &SessionResult{Token: tok.Token, User: u}, nil
}

// CreateChallenge creates a short-lived one-time Nostr challenge ('sign_in' or 'add_key').
func (s *Service) CreateChallenge(ctx context.Context, purpose string, userID *string) (challenge string, expiresUTC string, err error) {
	if purpose != "sign_in" && purpose != "add_key" {
		return "", "", fmt.Errorf("%w: invalid challenge purpose", ErrValidation)
	}
	if purpose == "add_key" && (userID == nil || *userID == "") {
		return "", "", fmt.Errorf("%w: add_key requires authenticated user", ErrUnauthorized)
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
	ch := extractTag(ev, "challenge")
	if ch == "" {
		return nil, fmt.Errorf("%w: missing challenge tag", ErrUnauthorized)
	}
	pubkey, err := VerifyNIP98Event(ev, expectedURL, expectedMethod, nil, ch, s.now(), nil)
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
		// Auto-accept any pending npub invitations for this existing key so inviting
		// an existing Nostr user to a second archive seamlessly grants membership.
		invRows, invErr := tx.QueryContext(ctx,
			`SELECT id, archive_id, role FROM invitations WHERE nostr_pubkey = ? AND accepted_utc IS NULL AND expires_utc > ?`,
			pubkey, nowStr,
		)
		var joined []JoinedArchive
		if invErr == nil {
			for invRows.Next() {
				var iid, aid, r string
				if invRows.Scan(&iid, &aid, &r) == nil {
					joined = append(joined, JoinedArchive{ArchiveID: aid, Role: r})
					_, _ = tx.ExecContext(ctx, `UPDATE invitations SET accepted_utc = ?, accepted_user_id = ? WHERE id = ?`, nowStr, uid, iid)
				}
			}
			_ = invRows.Close()
		}
		for _, ja := range joined {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO archive_members (archive_id, user_id, role) VALUES (?, ?, ?) ON CONFLICT(archive_id, user_id) DO NOTHING`,
				ja.ArchiveID, uid, ja.Role,
			); err != nil {
				return nil, err
			}
		}
		u, err := loadUserViewTx(ctx, tx, uid)
		if err != nil {
			return nil, err
		}
		expStr := s.now().Add(SessionTTL).Format(time.RFC3339)
		tok, err := s.issueTokenTx(ctx, tx, uid, "session", "Nostr session", []string{"*"}, allVisibilities(), fullUserScopes(), &pubkey, &expStr)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &VerifyChallengeResult{
			Status:         "authenticated",
			Session:        &SessionResult{Token: tok.Token, User: u},
			JoinedArchives: joined,
		}, nil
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

func (s *Service) verifyStepUpTx(ctx context.Context, tx *sql.Tx, userID string, proof StepUpProof) error {
	// Per-request NIP-98 caller already proved possession of an existing attached key.
	if proof.TokenKind == "nip98" && proof.ActorPubkey != nil && *proof.ActorPubkey != "" {
		return nil
	}
	if proof.AuthEvent != nil {
		pk, verErr := VerifyNIP98Event(proof.AuthEvent, proof.ExpectedURL, proof.ExpectedMethod, nil, "", s.now(), s.replay)
		if verErr != nil {
			return fmt.Errorf("%w: invalid NIP-98 step-up proof", ErrForbidden)
		}
		var keyCount int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ? AND pubkey = ?`,
			userID, pk,
		).Scan(&keyCount); err != nil {
			return err
		}
		if keyCount == 0 {
			return fmt.Errorf("%w: NIP-98 step-up key does not belong to this account", ErrForbidden)
		}
		return nil
	}
	if proof.CurrentPassword != nil && *proof.CurrentPassword != "" {
		var curHash sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&curHash); err != nil {
			return err
		}
		if !curHash.Valid || curHash.String == "" {
			return fmt.Errorf("%w: account has no password; NIP-98 step-up from an existing key is required", ErrForbidden)
		}
		okPW, bErr := VerifyPasswordChecked(*proof.CurrentPassword, curHash.String)
		if bErr != nil {
			return bErr
		}
		if !okPW {
			return fmt.Errorf("%w: valid current_password is required", ErrForbidden)
		}
		return nil
	}
	return fmt.Errorf("%w: step-up proof required (current_password or NIP-98 from an existing key)", ErrForbidden)
}

// AddNostrKey verifies an 'add_key' NIP-98 event and attaches the new pubkey to userID.
// HTTP callers MUST use AddNostrKeyWithStepUp so an existing credential is verified first (R3-N5).
func (s *Service) AddNostrKey(ctx context.Context, userID string, ev *nostr.Event, expectedURL, expectedMethod, label string) (*NostrKeyView, error) {
	return s.addNostrKey(ctx, userID, ev, expectedURL, expectedMethod, label, nil)
}

// AddNostrKeyWithStepUp enforces Rule 14 / R3-N5 step-up from an existing credential
// before attaching a new Nostr key to userID.
func (s *Service) AddNostrKeyWithStepUp(ctx context.Context, userID string, ev *nostr.Event, expectedURL, expectedMethod, label string, stepUp StepUpProof) (*NostrKeyView, error) {
	return s.addNostrKey(ctx, userID, ev, expectedURL, expectedMethod, label, &stepUp)
}

func (s *Service) addNostrKey(ctx context.Context, userID string, ev *nostr.Event, expectedURL, expectedMethod, label string, stepUp *StepUpProof) (*NostrKeyView, error) {
	ch := extractTag(ev, "challenge")
	if ch == "" {
		return nil, fmt.Errorf("%w: missing challenge tag", ErrUnauthorized)
	}
	pubkey, err := VerifyNIP98Event(ev, expectedURL, expectedMethod, nil, ch, s.now(), nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(label) == "" {
		label = "Nostr key"
	}
	nowStr := s.now().Format(time.RFC3339)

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
	return s.removeNostrKey(ctx, userID, pubkeyOrNpub, nil)
}

// RemoveNostrKeyWithStepUp enforces Rule 14 / R3-N5 step-up from an existing credential
// before removing pubkeyOrNpub from userID, returning clean validation errors if it
// is the account's last sign-in method (R2-C5).
func (s *Service) RemoveNostrKeyWithStepUp(ctx context.Context, userID, pubkeyOrNpub string, stepUp StepUpProof) error {
	return s.removeNostrKey(ctx, userID, pubkeyOrNpub, &stepUp)
}

func (s *Service) removeNostrKey(ctx context.Context, userID, pubkeyOrNpub string, stepUp *StepUpProof) error {
	pubkey, err := NormalizePubkey(pubkeyOrNpub)
	if err != nil {
		return err
	}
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
	// Disable only nostr_dm notification channels targeting this removed pubkey/npub
	// (or all nostr_dm channels if this was the user's last key).
	npubStr, _ := EncodeNpub(pubkey)
	if _, err := tx.ExecContext(ctx,
		`UPDATE notification_channels
		    SET enabled = 0
		  WHERE user_id = ? AND kind = 'nostr_dm'
		    AND (config_json LIKE ? OR (? != '' AND config_json LIKE ?) OR NOT EXISTS (SELECT 1 FROM user_nostr_keys k WHERE k.user_id = ?))`,
		userID, "%"+pubkey+"%", npubStr, "%"+npubStr+"%", userID,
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

// AcceptEmailInviteWithProof accepts an email invite, supporting existing verified-email
// Nostr-only users authenticating via NIP-98 authEvent or an active session (C10).
func (s *Service) AcceptEmailInviteWithProof(ctx context.Context, token, username, displayName, password string, authEvent *nostr.Event, expectedURL, expectedMethod, authenticatedUserID string) (*AcceptInviteResult, error) {
	nowStr := s.now().Format(time.RFC3339)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Validate invitation token BEFORE running argon2id hashing (Should-Fix DoS defense).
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

	// If the caller is already authenticated via a human session or per-request NIP-98
	// (R3-N4, R2-C10), NEVER create a second account and NEVER mint a new session token;
	// add membership directly to the authenticated caller.
	var uidStr string
	if authenticatedUserID != "" {
		var authStatus string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM users WHERE id = ?`, authenticatedUserID).Scan(&authStatus); err != nil || authStatus != "active" {
			return nil, ErrUnauthorized
		}
		var ownerUID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ? AND email_verified_utc IS NOT NULL`, email).Scan(&ownerUID); err == nil && ownerUID != authenticatedUserID {
			return nil, ErrForbidden
		}
		uidStr = authenticatedUserID
	} else {
		// If an active verified-email user already exists with this invited email, authenticate
		// either by password or fresh NIP-98 auth_event proof (C10).
		var existingUID, existingStatus string
		var existingHash sql.NullString
		err = tx.QueryRowContext(ctx,
			`SELECT id, status, password_hash FROM users WHERE email = ? AND email_verified_utc IS NOT NULL`,
			email,
		).Scan(&existingUID, &existingStatus, &existingHash)
		if err == nil {
			if existingStatus != "active" {
				return nil, ErrUnauthorized
			}
			authenticatedExisting := false
			if existingHash.Valid && password != "" {
				okPW, bErr := VerifyPasswordChecked(password, existingHash.String)
				if bErr != nil {
					return nil, bErr
				}
				authenticatedExisting = okPW
			} else if authEvent != nil {
				if pk, vErr := VerifyNIP98Event(authEvent, expectedURL, expectedMethod, nil, "", s.now(), s.replay); vErr == nil {
					var kCnt int
					if tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_nostr_keys WHERE user_id = ? AND pubkey = ?`, existingUID, pk).Scan(&kCnt) == nil && kCnt > 0 {
						authenticatedExisting = true
					}
				}
			}
			if !authenticatedExisting {
				return nil, ErrUnauthorized
			}
			uidStr = existingUID
		} else if errors.Is(err, sql.ErrNoRows) {
			if err := ValidateUsername(username); err != nil {
				return nil, err
			}
			if strings.TrimSpace(displayName) == "" {
				displayName = username
			}
			pwHash, err := HashPassword(password)
			if err != nil {
				return nil, err
			}
			uid, err := uuid.NewV7()
			if err != nil {
				return nil, err
			}
			uidStr = uid.String()
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO users (id, username, display_name, email, email_verified_utc, password_hash, status, role, created_utc)
				 VALUES (?, ?, ?, ?, ?, ?, 'active', 'member', ?)`,
				uidStr, username, displayName, email, nowStr, pwHash, nowStr,
			); err != nil {
				if strings.Contains(err.Error(), "UNIQUE") {
					return nil, fmt.Errorf("%w: username or email already taken", ErrConflict)
				}
				return nil, err
			}
		} else {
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
		tok, err := s.issueTokenTx(ctx, tx, uidStr, "session", "Email invite session", []string{"*"}, allVisibilities(), fullUserScopes(), nil, &expStr)
		if err != nil {
			return nil, err
		}
		sess = &SessionResult{Token: tok.Token, User: u}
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
	tok, err := s.issueTokenTx(ctx, tx, uid.String(), "session", "Nostr session", []string{"*"}, allVisibilities(), fullUserScopes(), &pubkey, &expStr)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &AcceptInviteResult{
		Session:   &SessionResult{Token: tok.Token, User: u},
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
	DisplayName       *string      `json:"display_name"`
	Email             *string      `json:"email"`
	EmailResetAllowed *bool        `json:"email_reset_allowed"`
	CurrentPassword   *string      `json:"current_password"`
	Password          *string      `json:"password"`
	RemovePassword    bool         `json:"remove_password"`
	AuthEvent         *nostr.Event `json:"auth_event"`
}

// UpdateProfile applies allowed profile changes while enforcing Rule 14 step-up and sign-in safety.
func (s *Service) UpdateProfile(ctx context.Context, userID, currentTokenID, tokenKind string, actorPubkey *string, expectedURL, expectedMethod string, p ProfilePatch) (*UserView, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	needsCredStepUp := p.Email != nil || p.RemovePassword || p.Password != nil
	if needsCredStepUp {
		if err := s.verifyStepUpTx(ctx, tx, userID, StepUpProof{
			TokenKind:       tokenKind,
			ActorPubkey:     actorPubkey,
			CurrentPassword: p.CurrentPassword,
			AuthEvent:       p.AuthEvent,
			ExpectedURL:     expectedURL,
			ExpectedMethod:  expectedMethod,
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
		le := strings.ToLower(strings.TrimSpace(*p.Email))
		if le == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET email = NULL, email_verified_utc = NULL, pending_email = NULL WHERE id = ?`, userID); err != nil {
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
			// Setting a new/different email requires SMTP verification (Phase 2);
			// refuse cleanly until verification exists instead of returning a silent no-op 200 (R3-N15).
			if !curEmail.Valid || !curVer.Valid || curEmail.String != le {
				return nil, fmt.Errorf("%w: email changes require verification, which is not yet configured (SMTP lands in Phase 2)", ErrValidation)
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
		// Must-Fix #20: revoke all other sessions and tokens after credential change.
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ? AND id != ?`, userID, currentTokenID); err != nil {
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
// and revokes all existing sessions and tokens for targetUserID (Must-Fix #20).
func (s *Service) AdminResetPassword(ctx context.Context, targetUserID, newPassword string) error {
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
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ?`, targetUserID); err != nil {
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
	// Must-Fix B9: revoke all existing sessions and tokens so compromised old access ends on reclaim.
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_tokens WHERE user_id = ?`, uid); err != nil {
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
	if len(archiveIDs) == 0 {
		archiveIDs = slices.Clone(caller.ArchiveIDs)
	} else {
		for _, aid := range archiveIDs {
			if !caller.AllowsArchive(aid) {
				return nil, ErrForbidden
			}
		}
	}
	if len(allowedVis) == 0 {
		allowedVis = []string{"family", "public"}
	}
	for _, v := range allowedVis {
		if v != "private" && v != "family" && v != "after_death" && v != "public" {
			return nil, fmt.Errorf("%w: invalid visibility %q", ErrValidation, v)
		}
		if !caller.AllowsVisibility(v) {
			return nil, ErrForbidden
		}
	}
	if len(scopes) == 0 {
		scopes = []string{"read"}
	}
	for _, sc := range scopes {
		switch sc {
		case "read", "draft", "write", "backlink":
		default:
			return nil, fmt.Errorf("%w: unknown scope %q", ErrValidation, sc)
		}
		if !caller.HasScope(sc) {
			return nil, ErrForbidden
		}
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
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authz, "Nostr ") {
		return s.authenticateNIP98Request(ctx, r, expectedURL, strings.TrimSpace(strings.TrimPrefix(authz, "Nostr ")), bodyBytes)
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
	var archJ, visJ, scJ string
	var pubkey, exp sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.role,
		        t.id, t.kind, t.label, t.archive_ids_json, t.allowed_visibilities_json, t.scopes_json, t.signed_in_with_pubkey, t.expires_utc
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
		&p.TokenID, &p.TokenKind, &p.TokenLabel, &archJ, &visJ, &scJ, &pubkey, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(archJ), &p.ArchiveIDs)
	_ = json.Unmarshal([]byte(visJ), &p.AllowedVisibilities)
	_ = json.Unmarshal([]byte(scJ), &p.Scopes)
	if pubkey.Valid {
		p.SignedInWithPubkey = &pubkey.String
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE auth_tokens SET last_used_utc = ? WHERE id = ?`, nowStr, p.TokenID)
	return &p, nil
}

func (s *Service) authenticateNIP98Request(ctx context.Context, r *http.Request, expectedURL, encodedEvent string, bodyBytes []byte) (*Principal, error) {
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
	pubkey, err := VerifyNIP98Event(&ev, expectedURL, r.Method, bodyBytes, "", s.now(), s.replay)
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
	return &p, nil
}

func (s *Service) issueTokenTx(ctx context.Context, tx *sql.Tx, userID, kind, label string, archiveIDs, visibilities, scopes []string, pubkey *string, expiresUTC *string) (*TokenView, error) {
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
		`INSERT INTO auth_tokens (id, user_id, token_hash, kind, label, archive_ids_json, allowed_visibilities_json, scopes_json, signed_in_with_pubkey, expires_utc, created_utc)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.String(), userID, tokHash, kind, label, string(archB), string(visB), string(scB), pubkey, expiresUTC, nowStr,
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
func fullUserScopes() []string  { return []string{"read", "draft", "write", "backlink"} }
