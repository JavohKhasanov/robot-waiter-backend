package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

const (
	refreshPrefix = "rwr_"
	// Two tabs refreshing at once present the same token twice. A token
	// replaced this recently is treated as that race, not as theft.
	rotationGrace = 30 * time.Second
)

type Service struct {
	store      *db.Store
	tokens     *Tokens
	clock      clock.Clock
	refreshTTL time.Duration
	limiter    *Limiter
}

func NewService(store *db.Store, tokens *Tokens, clk clock.Clock, refreshTTL time.Duration, limiter *Limiter) *Service {
	return &Service{store: store, tokens: tokens, clock: clk, refreshTTL: refreshTTL, limiter: limiter}
}

type Credentials struct {
	Login     string
	Password  string
	IP        string
	UserAgent string
}

// Session is what a successful sign-in or refresh hands to the client.
type Session struct {
	Staff            Staff
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
	sessionID        uuid.UUID
}

var (
	errInvalidCredentials = apperr.Unauthorized("invalid_credentials", "login or password is wrong")
	errSessionInvalid     = apperr.Unauthorized("session_invalid", "please sign in again")
)

// Verify checks a login and password: rate limited, failures audited.
// Unknown, wrong and disabled accounts get the same answer.
func (s *Service) Verify(ctx context.Context, restaurantID uuid.UUID, cr Credentials) (dbq.User, error) {
	login := strings.ToLower(strings.TrimSpace(cr.Login))
	if login == "" || cr.Password == "" {
		return dbq.User{}, apperr.Validation(map[string]string{"login": "required", "password": "required"})
	}
	now := s.clock.Now()
	key := login + "|" + cr.IP
	if blocked, wait := s.limiter.Blocked(key, now); blocked {
		return dbq.User{}, apperr.RateLimited(wait)
	}

	user, err := s.store.Q().GetUserByLogin(ctx, dbq.GetUserByLoginParams{RestaurantID: restaurantID, Login: login})
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return dbq.User{}, fmt.Errorf("auth: load user: %w", err)
	}
	hash := user.PasswordHash
	if !found {
		hash = string(dummyHash)
	}
	if !passwordMatches(hash, cr.Password) || !found || !user.IsActive {
		s.limiter.Fail(key, now)
		entry := audit.Entry{RestaurantID: restaurantID, Action: audit.AuthLoginFailed, New: map[string]string{"login": login}, IP: cr.IP}
		if found {
			entry.UserID = &user.ID
		}
		if err := audit.Record(ctx, s.store.Q(), entry); err != nil {
			return dbq.User{}, err
		}
		return dbq.User{}, errInvalidCredentials
	}
	s.limiter.Reset(key)
	return user, nil
}

// Login verifies credentials and opens a new session family.
func (s *Service) Login(ctx context.Context, restaurantID uuid.UUID, cr Credentials) (Session, error) {
	user, err := s.Verify(ctx, restaurantID, cr)
	if err != nil {
		return Session{}, err
	}
	var sess Session
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		family := uuid.New()
		var txErr error
		sess, txErr = s.open(ctx, q, user, family, cr)
		if txErr != nil {
			return txErr
		}
		if err := q.TouchUserLogin(ctx, user.ID); err != nil {
			return fmt.Errorf("auth: touch login: %w", err)
		}
		return audit.Record(ctx, q, audit.Entry{
			RestaurantID: user.RestaurantID, UserID: &user.ID, Action: audit.AuthLogin, IP: cr.IP,
		})
	})
	return sess, err
}

// Refresh rotates a refresh token. A token that was already rotated (and
// not just now) means it leaked: the whole family is revoked.
func (s *Service) Refresh(ctx context.Context, refreshToken string, cr Credentials) (Session, error) {
	if !strings.HasPrefix(refreshToken, refreshPrefix) {
		return Session{}, errSessionInvalid
	}
	now := s.clock.Now()
	var (
		sess  Session
		theft bool
	)
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		old, err := q.GetSessionByHashForUpdate(ctx, HashSecret(refreshToken))
		if errors.Is(err, pgx.ErrNoRows) {
			return errSessionInvalid
		}
		if err != nil {
			return fmt.Errorf("auth: load session: %w", err)
		}
		if now.After(old.ExpiresAt) {
			return errSessionInvalid
		}
		if old.RevokedAt != nil {
			if old.ReplacedBy == nil || now.Sub(*old.RevokedAt) > rotationGrace {
				theft = true
				if _, err := q.RevokeSessionFamily(ctx, dbq.RevokeSessionFamilyParams{FamilyID: old.FamilyID, RevokedAt: &now}); err != nil {
					return fmt.Errorf("auth: revoke family: %w", err)
				}
				user, err := q.GetUser(ctx, old.UserID)
				if err != nil {
					return fmt.Errorf("auth: load user: %w", err)
				}
				// Commit the revocation; the caller still gets an error.
				return audit.Record(ctx, q, audit.Entry{
					RestaurantID: user.RestaurantID, UserID: &user.ID, Action: audit.AuthRefreshReuse, IP: cr.IP,
				})
			}
		}

		user, err := q.GetUser(ctx, old.UserID)
		if err != nil {
			return fmt.Errorf("auth: load user: %w", err)
		}
		if !user.IsActive {
			if _, err := q.RevokeSessionFamily(ctx, dbq.RevokeSessionFamilyParams{FamilyID: old.FamilyID, RevokedAt: &now}); err != nil {
				return fmt.Errorf("auth: revoke family: %w", err)
			}
			theft = true // not theft, but the same answer: sign in again
			return nil
		}
		sess, err = s.open(ctx, q, user, old.FamilyID, cr)
		if err != nil {
			return err
		}
		if old.RevokedAt == nil {
			newID := sess.sessionID
			if err := q.RevokeSession(ctx, dbq.RevokeSessionParams{ID: old.ID, ReplacedBy: &newID, RevokedAt: &now}); err != nil {
				return fmt.Errorf("auth: rotate session: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	if theft {
		return Session{}, errSessionInvalid
	}
	return sess, nil
}

// Logout revokes the session family of refreshToken. Unknown tokens are
// ignored: the client is signed out either way.
func (s *Service) Logout(ctx context.Context, refreshToken, ip string) error {
	if refreshToken == "" {
		return nil
	}
	now := s.clock.Now()
	return s.store.InTx(ctx, func(q *dbq.Queries) error {
		sess, err := q.GetSessionByHashForUpdate(ctx, HashSecret(refreshToken))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("auth: load session: %w", err)
		}
		if _, err := q.RevokeSessionFamily(ctx, dbq.RevokeSessionFamilyParams{FamilyID: sess.FamilyID, RevokedAt: &now}); err != nil {
			return fmt.Errorf("auth: revoke family: %w", err)
		}
		user, err := q.GetUser(ctx, sess.UserID)
		if err != nil {
			return fmt.Errorf("auth: load user: %w", err)
		}
		return audit.Record(ctx, q, audit.Entry{RestaurantID: user.RestaurantID, UserID: &user.ID, Action: audit.AuthLogout, IP: ip})
	})
}

// Authenticate checks an access token from a request.
func (s *Service) Authenticate(raw string) (Staff, error) {
	st, err := s.tokens.Parse(raw)
	if errors.Is(err, ErrTokenExpired) {
		return Staff{}, apperr.Unauthorized("token_expired", "access token expired")
	}
	if err != nil {
		return Staff{}, apperr.Unauthorized("unauthorized", "sign in required")
	}
	return st, nil
}

func (s *Service) open(ctx context.Context, q *dbq.Queries, user dbq.User, family uuid.UUID, cr Credentials) (Session, error) {
	now := s.clock.Now()
	refresh, hash, err := NewSecret(refreshPrefix)
	if err != nil {
		return Session{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Session{}, fmt.Errorf("auth: session id: %w", err)
	}
	expires := now.Add(s.refreshTTL)
	if err := q.InsertSession(ctx, dbq.InsertSessionParams{
		ID: id, UserID: user.ID, FamilyID: family, RefreshHash: hash, ExpiresAt: expires,
		Ip: emptyToNil(cr.IP), UserAgent: emptyToNil(truncate(cr.UserAgent, 300)),
	}); err != nil {
		return Session{}, fmt.Errorf("auth: insert session: %w", err)
	}
	staff := Staff{UserID: user.ID, RestaurantID: user.RestaurantID, Role: Role(user.Role), Name: user.Name}
	access, accessExp, err := s.tokens.Issue(staff, now)
	if err != nil {
		return Session{}, err
	}
	return Session{
		Staff: staff, AccessToken: access, AccessExpiresAt: accessExp,
		RefreshToken: refresh, RefreshExpiresAt: expires, sessionID: id,
	}, nil
}

func emptyToNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
