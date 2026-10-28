package robotlink

import (
	"context"
	"crypto/rand"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

const (
	// CodeTTL is how long a pairing code stays valid.
	CodeTTL = 10 * time.Minute
	// Typed on the robot's screen: no 0/O or 1/I to confuse.
	codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	codeLen      = 8
	// Wrong codes allowed per address before it waits a while.
	pairFailures = 10
)

// Service pairs a robot's app with the server and serves its link.
//
// An administrator asks for a short code in the panel and types it on the
// robot's screen; the app trades it for a key once. Codes live in memory:
// one server process per installation, and a restart only means asking
// for a new code.
type Service struct {
	Hub     *Hub
	devices *devices.Service
	store   *db.Store
	clock   clock.Clock
	limiter *auth.Limiter

	mu    sync.Mutex
	codes map[string]pending // by code
}

type pending struct {
	restaurantID uuid.UUID
	robotID      uuid.UUID
	issuedBy     *uuid.UUID
	expires      time.Time
}

func NewService(store *db.Store, hub *Hub, dev *devices.Service, clk clock.Clock) *Service {
	return &Service{Hub: hub, devices: dev, store: store, clock: clk, limiter: auth.NewLimiter(pairFailures, CodeTTL), codes: map[string]pending{}}
}

// Code is a pairing code shown in the admin panel.
type Code struct {
	Code    string
	Expires time.Time
}

// IssueCode hands out a pairing code for a robot driven through its app.
// A robot has at most one code; asking again replaces it.
func (s *Service) IssueCode(ctx context.Context, by audit.By, r robots.Robot) (Code, error) {
	if r.Driver != robots.DriverAutoxingLink {
		return Code{}, apperr.Conflict("not_a_link_robot", "this robot is reached directly, not through its app")
	}
	code := newCode()
	exp := s.clock.Now().Add(CodeTTL)
	s.mu.Lock()
	for c, p := range s.codes {
		if p.robotID == r.ID || s.clock.Now().After(p.expires) {
			delete(s.codes, c)
		}
	}
	s.codes[code] = pending{restaurantID: by.RestaurantID, robotID: r.ID, issuedBy: by.UserID, expires: exp}
	s.mu.Unlock()
	if err := audit.Record(ctx, s.store.Q(), by.Entry(audit.RobotLinkCode, "robot", r.ID.String(), nil, map[string]any{"expires_at": exp})); err != nil {
		return Code{}, err
	}
	return Code{Code: code, Expires: exp}, nil
}

// Paired is what the app keeps after pairing.
type Paired struct {
	Key          string
	RobotID      uuid.UUID
	RestaurantID uuid.UUID
}

// Pair trades a code for the app's key. A code works once.
func (s *Service) Pair(ctx context.Context, code, name, ip string) (Paired, error) {
	now := s.clock.Now()
	if blocked, wait := s.limiter.Blocked(ip, now); blocked {
		return Paired{}, apperr.RateLimited(wait)
	}
	code = normalize(code)
	s.mu.Lock()
	p, ok := s.codes[code]
	if ok {
		delete(s.codes, code)
	}
	s.mu.Unlock()
	if !ok || now.After(p.expires) {
		s.limiter.Fail(ip, now)
		return Paired{}, apperr.Validation(map[string]string{"code": "wrong or expired code, ask for a new one in the admin panel"})
	}
	s.limiter.Reset(ip)
	d, err := s.devices.PairRobotLink(ctx, p.restaurantID, p.robotID, name, p.issuedBy, ip)
	if err != nil {
		return Paired{}, err
	}
	return Paired{Key: d.Key, RobotID: p.robotID, RestaurantID: p.restaurantID}, nil
}

func newCode() string {
	b := make([]byte, codeLen)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
	}
	return string(b)
}

// normalize accepts what a person types: any case, with dashes or spaces.
func normalize(code string) string {
	code = strings.ToUpper(code)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, code)
}
