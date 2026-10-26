package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
)

const (
	issuer        = "robot-waiter"
	audienceStaff = "staff"
)

type accessClaims struct {
	jwt.RegisteredClaims
	RestaurantID uuid.UUID `json:"rid"`
	Role         Role      `json:"role"`
	Name         string    `json:"name"`
}

// Tokens signs and verifies access tokens.
type Tokens struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

func NewTokens(secret string, ttl time.Duration, clk clock.Clock) (*Tokens, error) {
	if len(secret) < 32 {
		return nil, errors.New("auth: JWT secret must be at least 32 characters")
	}
	return &Tokens{secret: []byte(secret), ttl: ttl, now: clk.Now}, nil
}

func (t *Tokens) TTL() time.Duration { return t.ttl }

func (t *Tokens) Issue(s Staff, now time.Time) (string, time.Time, error) {
	exp := now.Add(t.ttl)
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   s.UserID.String(),
			Audience:  jwt.ClaimStrings{audienceStaff},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
		RestaurantID: s.RestaurantID,
		Role:         s.Role,
		Name:         s.Name,
	})
	signed, err := tok.SignedString(t.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: sign token: %w", err)
	}
	return signed, exp, nil
}

// ErrTokenExpired lets clients tell "refresh and retry" from "sign in".
var ErrTokenExpired = errors.New("auth: access token expired")

func (t *Tokens) Parse(raw string) (Staff, error) {
	var c accessClaims
	_, err := jwt.ParseWithClaims(raw, &c, func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(issuer),
		jwt.WithAudience(audienceStaff),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(10*time.Second),
		jwt.WithTimeFunc(t.now),
	)
	if errors.Is(err, jwt.ErrTokenExpired) {
		return Staff{}, ErrTokenExpired
	}
	if err != nil {
		return Staff{}, fmt.Errorf("auth: invalid token: %w", err)
	}
	id, err := uuid.Parse(c.Subject)
	if err != nil || !c.Role.Valid() {
		return Staff{}, errors.New("auth: malformed token claims")
	}
	return Staff{UserID: id, RestaurantID: c.RestaurantID, Role: c.Role, Name: c.Name}, nil
}

// NewSecret returns prefix + 32 random bytes, base64url, and its sha256.
// Used for refresh tokens and device keys; only the hash is stored.
func NewSecret(prefix string) (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("auth: random: %w", err)
	}
	s := prefix + base64.RawURLEncoding.EncodeToString(b)
	return s, HashSecret(s), nil
}

func HashSecret(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}
