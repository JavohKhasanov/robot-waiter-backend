// Package devices pairs robot screens with the server and recognises them
// on every guest request by their device key (TZ 10).
package devices

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

const (
	KindGuestScreen = "guest_screen"
	// KindRobotLink is our app on a robot relaying its LAN API to the
	// server (package robotlink). Its key opens only that link.
	KindRobotLink = "robot_link"
	keyPrefix     = "rwd_"
	maxNameLen    = 80
	// last_seen_at is a hint for the admin list; do not write it per request.
	touchEvery = time.Minute
)

type Service struct {
	store *db.Store
	auth  *auth.Service
	clock clock.Clock
}

func NewService(store *db.Store, authSvc *auth.Service, clk clock.Clock) *Service {
	return &Service{store: store, auth: authSvc, clock: clk}
}

type Paired struct {
	Device auth.Device
	// Key is returned once and never stored in plain form.
	Key string
}

// Pair registers a screen. A manager or admin types their credentials on
// the screen itself; no staff session is left behind on the device.
func (s *Service) Pair(ctx context.Context, restaurantID uuid.UUID, cr auth.Credentials, name string) (Paired, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		return Paired{}, apperr.Validation(map[string]string{"name": fmt.Sprintf("required, at most %d characters", maxNameLen)})
	}
	user, err := s.auth.Verify(ctx, restaurantID, cr)
	if err != nil {
		return Paired{}, err
	}
	if role := auth.Role(user.Role); role != auth.RoleManager && role != auth.RoleAdmin {
		if err := audit.Record(ctx, s.store.Q(), audit.Entry{
			RestaurantID: restaurantID, UserID: &user.ID, Action: audit.DevicePairDenied, IP: cr.IP,
		}); err != nil {
			return Paired{}, err
		}
		return Paired{}, apperr.Forbidden("role_cannot_pair", "only a manager or an administrator can pair a screen")
	}

	key, hash, err := auth.NewSecret(keyPrefix)
	if err != nil {
		return Paired{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Paired{}, fmt.Errorf("devices: new id: %w", err)
	}
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		if err := q.InsertDevice(ctx, dbq.InsertDeviceParams{
			ID: id, RestaurantID: restaurantID, Name: name, Kind: KindGuestScreen,
			KeyHash: hash, KeyPrefix: key[:len(keyPrefix)+6], PairedBy: &user.ID,
		}); err != nil {
			return fmt.Errorf("devices: insert: %w", err)
		}
		return audit.Record(ctx, q, audit.Entry{
			RestaurantID: restaurantID, UserID: &user.ID, DeviceID: &id, Action: audit.DevicePaired,
			ObjectType: "device", ObjectID: id.String(), New: map[string]string{"name": name}, IP: cr.IP,
		})
	})
	if err != nil {
		return Paired{}, err
	}
	return Paired{Device: auth.Device{ID: id, RestaurantID: restaurantID, Name: name}, Key: key}, nil
}

// Authenticate resolves a device key from a guest request.
func (s *Service) Authenticate(ctx context.Context, key string) (auth.Device, error) {
	return s.lookup(ctx, key, KindGuestScreen)
}

// AuthenticateLink resolves the key a robot's app dials in with.
func (s *Service) AuthenticateLink(ctx context.Context, key string) (auth.Device, error) {
	d, err := s.lookup(ctx, key, KindRobotLink)
	if err == nil && d.RobotID == nil {
		err = apperr.Unauthorized("device_unauthorized", "this robot is not linked")
	}
	return d, err
}

// lookup accepts a key only for its own kind: a robot link's key does not
// open the guest API, nor a screen's the link.
func (s *Service) lookup(ctx context.Context, key, kind string) (auth.Device, error) {
	if !strings.HasPrefix(key, keyPrefix) {
		return auth.Device{}, apperr.Unauthorized("device_unauthorized", "this screen is not paired")
	}
	d, err := s.store.Q().GetActiveDeviceByKeyHash(ctx, auth.HashSecret(key))
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Device{}, apperr.Unauthorized("device_unauthorized", "this screen is not paired")
	}
	if err != nil {
		return auth.Device{}, fmt.Errorf("devices: lookup: %w", err)
	}
	if d.Kind != kind {
		return auth.Device{}, apperr.Unauthorized("device_unauthorized", "this screen is not paired")
	}
	if d.LastSeenAt == nil || s.clock.Now().Sub(*d.LastSeenAt) > touchEvery {
		if err := s.store.Q().TouchDevice(ctx, d.ID); err != nil {
			return auth.Device{}, fmt.Errorf("devices: touch: %w", err)
		}
	}
	return auth.Device{ID: d.ID, RestaurantID: d.RestaurantID, Name: d.Name, RobotID: d.RobotID}, nil
}

// PairRobotLink issues the key for a robot's app. A robot has one link:
// pairing again revokes the previous key. issuedBy is the administrator
// who handed out the pairing code.
func (s *Service) PairRobotLink(ctx context.Context, restaurantID, robotID uuid.UUID, name string, issuedBy *uuid.UUID, ip string) (Paired, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		name = "Robot app"
	}
	key, hash, err := auth.NewSecret(keyPrefix)
	if err != nil {
		return Paired{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Paired{}, fmt.Errorf("devices: new id: %w", err)
	}
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		if _, err := q.RevokeRobotDevices(ctx, dbq.RevokeRobotDevicesParams{RestaurantID: restaurantID, RobotID: &robotID, Kind: KindRobotLink}); err != nil {
			return fmt.Errorf("devices: revoke old link: %w", err)
		}
		if err := q.InsertDevice(ctx, dbq.InsertDeviceParams{
			ID: id, RestaurantID: restaurantID, Name: name, Kind: KindRobotLink,
			KeyHash: hash, KeyPrefix: key[:len(keyPrefix)+6], PairedBy: issuedBy, RobotID: &robotID,
		}); err != nil {
			return fmt.Errorf("devices: insert link: %w", err)
		}
		return audit.Record(ctx, q, audit.Entry{
			RestaurantID: restaurantID, UserID: issuedBy, DeviceID: &id, Action: audit.RobotLinkPaired,
			ObjectType: "robot", ObjectID: robotID.String(), New: map[string]string{"name": name}, IP: ip,
		})
	})
	if err != nil {
		return Paired{}, err
	}
	return Paired{Device: auth.Device{ID: id, RestaurantID: restaurantID, Name: name, RobotID: &robotID}, Key: key}, nil
}

// MountOnRobot records which robot a screen is mounted on; delivery
// screens follow that robot's trips.
func (s *Service) MountOnRobot(ctx context.Context, d auth.Device, robotID *uuid.UUID) error {
	if err := s.store.Q().SetDeviceRobot(ctx, dbq.SetDeviceRobotParams{RestaurantID: d.RestaurantID, ID: d.ID, RobotID: robotID}); err != nil {
		return fmt.Errorf("devices: mount on robot: %w", err)
	}
	return nil
}

// Screen is a paired robot screen as the admin panel lists it.
type Screen struct {
	ID         uuid.UUID
	Name       string
	KeyPrefix  string
	RobotID    *uuid.UUID
	RobotName  string
	LastSeenAt *time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
}

func (s *Service) List(ctx context.Context, restaurantID uuid.UUID) ([]Screen, error) {
	rows, err := s.store.Q().ListDevices(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("devices: list: %w", err)
	}
	out := make([]Screen, 0, len(rows))
	for _, r := range rows {
		sc := Screen{ID: r.ID, Name: r.Name, KeyPrefix: r.KeyPrefix, RobotID: r.RobotID, LastSeenAt: r.LastSeenAt, RevokedAt: r.RevokedAt, CreatedAt: r.CreatedAt}
		if r.RobotName != nil {
			sc.RobotName = *r.RobotName
		}
		out = append(out, sc)
	}
	return out, nil
}

// Revoke unpairs a screen at once, e.g. a lost tablet; it must be paired
// again by a manager.
func (s *Service) Revoke(ctx context.Context, by audit.By, id uuid.UUID) error {
	return s.store.InTx(ctx, func(q *dbq.Queries) error {
		n, err := q.RevokeDevice(ctx, dbq.RevokeDeviceParams{RestaurantID: by.RestaurantID, ID: id})
		if err != nil {
			return fmt.Errorf("devices: revoke: %w", err)
		}
		if n == 0 {
			return apperr.NotFound("device_not_found", "screen not found or already unpaired")
		}
		return audit.Record(ctx, q, by.Entry(audit.DeviceRevoked, "device", id.String(), nil, nil))
	})
}
