// Package calls brings a robot to a table: a guest scans the table's QR
// code, or staff send one. A free robot goes there, waits while the guest
// orders on its screen, then goes home.
//
// A call is waiting until a robot is free, sent once one is on its way,
// arrived at the table, and then done, cancelled or failed. One table has
// one open call and a robot answers one call at a time (unique indexes).
package calls

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

type Status string

const (
	Waiting   Status = "waiting"
	Sent      Status = "sent"
	Arrived   Status = "arrived"
	Done      Status = "done"
	Cancelled Status = "cancelled"
	Failed    Status = "failed"
)

const (
	SourceQR    = "qr"
	SourceStaff = "staff"
)

const (
	// Stay is how long a robot waits at the table for an order.
	Stay = 3 * time.Minute
	// AfterOrder is how long it stays once the guest has ordered, so they
	// see the confirmation before it drives off.
	AfterOrder = 20 * time.Second
	// Cooldown keeps one table's QR code from calling again at once.
	Cooldown = time.Minute
	// GiveUp ends a call no robot became free for.
	GiveUp = 10 * time.Minute
	// Calls from one address before it waits; a QR code is public.
	qrCallsPerWindow = 10
	qrWindow         = 10 * time.Minute
)

type Call struct {
	ID           uuid.UUID
	RestaurantID uuid.UUID
	TableID      uuid.UUID
	TableNumber  int
	TableName    i18n.Text
	Source       string
	Status       Status
	RobotID      *uuid.UUID
	RobotName    string
	Failure      string
	CreatedAt    time.Time
	SentAt       *time.Time
	ArrivedAt    *time.Time
	LeaveAt      *time.Time
	FinishedAt   *time.Time

	moveRef string
	pointID string
	version int32
}

// Open reports whether the call still has a robot coming or waiting.
func (c Call) Open() bool { return c.Status == Waiting || c.Status == Sent || c.Status == Arrived }

type Service struct {
	store   *db.Store
	robots  *robots.Service
	clock   clock.Clock
	log     *slog.Logger
	limiter *auth.Limiter
	kick    chan struct{}
}

func NewService(store *db.Store, rob *robots.Service, clk clock.Clock, log *slog.Logger) *Service {
	return &Service{store: store, robots: rob, clock: clk, log: log, limiter: auth.NewLimiter(qrCallsPerWindow, qrWindow), kick: make(chan struct{}, 1)}
}

// Kick wakes the dispatcher now instead of at its next tick.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Service) Get(ctx context.Context, restaurantID, id uuid.UUID) (Call, error) {
	r, err := s.store.Q().GetCall(ctx, dbq.GetCallParams{RestaurantID: restaurantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Call{}, apperr.NotFound("call_not_found", "call not found")
	}
	if err != nil {
		return Call{}, fmt.Errorf("calls: get: %w", err)
	}
	c := Call{
		ID: r.ID, RestaurantID: r.RestaurantID, TableID: r.TableID, TableNumber: int(r.TableNumber), TableName: r.TableName,
		Source: r.Source, Status: Status(r.Status), RobotID: r.RobotID, Failure: deref(r.Failure), CreatedAt: r.CreatedAt,
		SentAt: r.SentAt, ArrivedAt: r.ArrivedAt, LeaveAt: r.LeaveAt, FinishedAt: r.FinishedAt,
		moveRef: deref(r.MoveRef), pointID: deref(r.RobotPointID), version: r.Version,
	}
	c.RobotName = deref(r.RobotName)
	return c, nil
}

// Open lists the restaurant's open calls, oldest first.
func (s *Service) Open(ctx context.Context, restaurantID uuid.UUID) ([]Call, error) {
	ids, err := s.store.Q().ListRestaurantOpenCalls(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("calls: open: %w", err)
	}
	out := make([]Call, 0, len(ids))
	for _, id := range ids {
		c, err := s.Get(ctx, restaurantID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// ForRobot returns the call a robot is answering, if any: its screen shows
// that table's menu.
func (s *Service) ForRobot(ctx context.Context, restaurantID, robotID uuid.UUID) (*Call, error) {
	id, err := s.store.Q().GetOpenCallIDForRobot(ctx, &robotID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("calls: for robot: %w", err)
	}
	c, err := s.Get(ctx, restaurantID, id)
	return &c, err
}

// --- the table's QR code --------------------------------------------------

// QRTable is the table behind a QR code.
type QRTable struct {
	ID           uuid.UUID
	RestaurantID uuid.UUID
	Number       int
	Name         i18n.Text
	hasPoint     bool
}

func (s *Service) TableByToken(ctx context.Context, token string) (QRTable, error) {
	t, err := s.store.Q().GetTableByCallToken(ctx, &token)
	if errors.Is(err, pgx.ErrNoRows) {
		return QRTable{}, apperr.NotFound("unknown_code", "this code does not belong to a table")
	}
	if err != nil {
		return QRTable{}, fmt.Errorf("calls: table by token: %w", err)
	}
	return QRTable{ID: t.ID, RestaurantID: t.RestaurantID, Number: int(t.Number), Name: t.Name, hasPoint: deref(t.RobotPointID) != ""}, nil
}

// Latest is the table's open call, or its last one within Cooldown, so the
// guest's page can still say how it ended.
func (s *Service) Latest(ctx context.Context, t QRTable) (*Call, error) {
	last, err := s.store.Q().GetLastCallForTable(ctx, t.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("calls: last: %w", err)
	}
	c, err := s.Get(ctx, t.RestaurantID, last.ID)
	if err != nil {
		return nil, err
	}
	if !c.Open() && (c.FinishedAt == nil || s.clock.Now().Sub(*c.FinishedAt) > Cooldown) {
		return nil, nil
	}
	return &c, nil
}

// CallFromQR is a guest's call. Calling again while a call is open returns
// that call.
func (s *Service) CallFromQR(ctx context.Context, token, ip string) (Call, error) {
	t, err := s.TableByToken(ctx, token)
	if err != nil {
		return Call{}, err
	}
	now := s.clock.Now()
	if id, err := s.store.Q().GetOpenCallIDForTable(ctx, t.ID); err == nil {
		return s.Get(ctx, t.RestaurantID, id)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Call{}, fmt.Errorf("calls: open for table: %w", err)
	}
	if blocked, wait := s.limiter.Blocked(ip, now); blocked {
		return Call{}, apperr.RateLimited(wait)
	}
	if last, err := s.store.Q().GetLastCallForTable(ctx, t.ID); err == nil && last.Source == SourceQR &&
		last.FinishedAt != nil && now.Sub(*last.FinishedAt) < Cooldown {
		return Call{}, apperr.RateLimited(Cooldown - now.Sub(*last.FinishedAt))
	}
	if !t.hasPoint {
		return Call{}, apperr.Conflict("table_has_no_point", "this table is not on the robots' map yet")
	}
	s.limiter.Fail(ip, now) // counts calls, not failures
	id := uuid.Must(uuid.NewV7())
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		if err := q.InsertCall(ctx, dbq.InsertCallParams{ID: id, RestaurantID: t.RestaurantID, TableID: t.ID, Source: SourceQR, Status: string(Waiting), CreatedAt: now}); err != nil {
			return err
		}
		return s.record(ctx, q, t.RestaurantID, id, 1, events.CallCreated, events.Actor{Type: events.ActorGuest})
	})
	if db.IsUnique(err, "table_calls_open_table") {
		// Two scans at once: the other one made the call.
		if oid, err := s.store.Q().GetOpenCallIDForTable(ctx, t.ID); err == nil {
			return s.Get(ctx, t.RestaurantID, oid)
		}
	}
	if err != nil {
		return Call{}, fmt.Errorf("calls: create: %w", err)
	}
	s.Kick()
	return s.Get(ctx, t.RestaurantID, id)
}

// CancelFromQR lets the guest take their call back.
func (s *Service) CancelFromQR(ctx context.Context, token string) error {
	t, err := s.TableByToken(ctx, token)
	if err != nil {
		return err
	}
	id, err := s.store.Q().GetOpenCallIDForTable(ctx, t.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("calls: open for table: %w", err)
	}
	return s.Cancel(ctx, t.RestaurantID, id, events.Actor{Type: events.ActorGuest})
}

// --- staff ---------------------------------------------------------------

// Send has staff send a given robot to a table now.
func (s *Service) Send(ctx context.Context, st auth.Staff, robotID, tableID uuid.UUID) (Call, error) {
	r, err := s.robots.Get(ctx, st.RestaurantID, robotID)
	if err != nil {
		return Call{}, err
	}
	table, err := s.store.Q().GetTable(ctx, dbq.GetTableParams{RestaurantID: st.RestaurantID, ID: tableID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Call{}, apperr.NotFound("table_not_found", "table not found")
	}
	if err != nil {
		return Call{}, fmt.Errorf("calls: table: %w", err)
	}
	if deref(table.RobotPointID) == "" {
		return Call{}, apperr.Conflict("table_has_no_point", "this table is not on the robots' map yet")
	}
	if _, err := s.store.Q().GetOpenCallIDForRobot(ctx, &robotID); err == nil {
		return Call{}, apperr.Conflict("robot_on_call", "the robot is answering another call")
	}
	waiting, err := s.store.Q().GetOpenCallIDForTable(ctx, tableID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		waiting = uuid.Nil
	case err != nil:
		return Call{}, fmt.Errorf("calls: open for table: %w", err)
	default:
		if c, err := s.Get(ctx, st.RestaurantID, waiting); err != nil {
			return Call{}, err
		} else if c.Status != Waiting {
			return Call{}, apperr.Conflict("table_has_call", "a robot is already on its way to this table")
		}
	}

	mv, err := s.robots.Errand(ctx, r, deref(table.RobotPointID))
	if err != nil {
		return Call{}, err
	}
	now := s.clock.Now()
	actor := events.Actor{Type: events.ActorStaff, ID: &st.UserID}
	if waiting != uuid.Nil {
		// A guest's call waited for a robot: staff answer it.
		err = s.update(ctx, st.RestaurantID, waiting, func(c *Call) (string, bool) {
			if c.Status != Waiting {
				return "", false
			}
			c.Status, c.RobotID, c.moveRef, c.SentAt = Sent, &robotID, mv.ID, &now
			return events.CallSent, true
		}, actor)
		if err != nil {
			return Call{}, err
		}
		s.Kick()
		return s.Get(ctx, st.RestaurantID, waiting)
	}
	id := uuid.Must(uuid.NewV7())
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		if err := q.InsertCall(ctx, dbq.InsertCallParams{
			ID: id, RestaurantID: st.RestaurantID, TableID: tableID, Source: SourceStaff, Status: string(Sent),
			RobotID: &robotID, MoveRef: &mv.ID, CreatedBy: &st.UserID, SentAt: &now, CreatedAt: now,
		}); err != nil {
			return err
		}
		return s.record(ctx, q, st.RestaurantID, id, 1, events.CallSent, actor)
	})
	if err != nil {
		return Call{}, fmt.Errorf("calls: create: %w", err)
	}
	s.Kick()
	return s.Get(ctx, st.RestaurantID, id)
}

// Cancel ends an open call; a robot already sent turns home.
func (s *Service) Cancel(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) error {
	var robotID *uuid.UUID
	err := s.update(ctx, restaurantID, id, func(c *Call) (string, bool) {
		if !c.Open() {
			return "", false
		}
		now := s.clock.Now()
		robotID = c.RobotID
		c.Status, c.FinishedAt = Cancelled, &now
		return events.CallCancelled, true
	}, actor)
	if err == nil && robotID != nil {
		s.goHome(ctx, restaurantID, *robotID)
	}
	return err
}

// CancelForRobot ends the call a robot answers, when staff send it
// elsewhere.
func (s *Service) CancelForRobot(ctx context.Context, restaurantID, robotID uuid.UUID, actor events.Actor) error {
	id, err := s.store.Q().GetOpenCallIDForRobot(ctx, &robotID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("calls: open for robot: %w", err)
	}
	return s.update(ctx, restaurantID, id, func(c *Call) (string, bool) {
		if !c.Open() {
			return "", false
		}
		now := s.clock.Now()
		c.Status, c.FinishedAt = Cancelled, &now
		return events.CallCancelled, true
	}, actor)
}

// --- the robot's screen --------------------------------------------------

// Release is the guest on the robot's screen saying they are done: the
// robot leaves now.
func (s *Service) Release(ctx context.Context, d auth.Device) error {
	return s.leaveAt(ctx, d, nil, 0)
}

// OrderPlaced lets the robot leave shortly after a guest ordered for the
// table it was called to.
func (s *Service) OrderPlaced(ctx context.Context, d auth.Device, tableID uuid.UUID) error {
	return s.leaveAt(ctx, d, &tableID, AfterOrder)
}

func (s *Service) leaveAt(ctx context.Context, d auth.Device, tableID *uuid.UUID, after time.Duration) error {
	if d.RobotID == nil {
		return nil
	}
	c, err := s.ForRobot(ctx, d.RestaurantID, *d.RobotID)
	if err != nil || c == nil || c.Status != Arrived || (tableID != nil && c.TableID != *tableID) {
		return err
	}
	at := s.clock.Now().Add(after)
	err = s.update(ctx, d.RestaurantID, c.ID, func(c *Call) (string, bool) {
		if c.Status != Arrived || (c.LeaveAt != nil && !c.LeaveAt.After(at)) {
			return "", false
		}
		c.LeaveAt = &at
		return "", true
	}, events.Actor{Type: events.ActorGuest, ID: &d.ID})
	s.Kick()
	return err
}

// --- helpers --------------------------------------------------------------

// update changes a call under a row lock. change returns the event to
// record ("" for none) and whether to save at all.
func (s *Service) update(ctx context.Context, restaurantID, id uuid.UUID, change func(*Call) (string, bool), actor events.Actor) error {
	return s.store.InTx(ctx, func(q *dbq.Queries) error {
		row, err := q.LockCall(ctx, dbq.LockCallParams{RestaurantID: restaurantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("call_not_found", "call not found")
		}
		if err != nil {
			return fmt.Errorf("calls: lock: %w", err)
		}
		c := Call{
			ID: row.ID, Status: Status(row.Status), RobotID: row.RobotID, moveRef: deref(row.MoveRef), LeaveAt: row.LeaveAt,
			Failure: deref(row.Failure), SentAt: row.SentAt, ArrivedAt: row.ArrivedAt, FinishedAt: row.FinishedAt,
		}
		typ, save := change(&c)
		if !save {
			return nil
		}
		if err := q.UpdateCall(ctx, dbq.UpdateCallParams{
			RestaurantID: restaurantID, ID: id, Status: string(c.Status), RobotID: c.RobotID, MoveRef: optional(c.moveRef),
			LeaveAt: c.LeaveAt, Failure: optional(c.Failure), SentAt: c.SentAt, ArrivedAt: c.ArrivedAt, FinishedAt: c.FinishedAt,
		}); err != nil {
			return fmt.Errorf("calls: update: %w", err)
		}
		if typ == "" {
			return nil
		}
		return s.record(ctx, q, restaurantID, id, row.Version+1, typ, actor)
	})
}

func (s *Service) record(ctx context.Context, q *dbq.Queries, restaurantID, id uuid.UUID, version int32, typ string, actor events.Actor) error {
	_, err := events.Record(ctx, q, events.Event{
		RestaurantID: restaurantID, Type: typ, AggregateType: events.AggregateCall, AggregateID: id,
		AggregateVersion: version, Payload: map[string]any{}, Actor: actor,
	})
	return err
}

// goHome sends a robot back to its home point; a failure is only logged,
// the call is over either way.
func (s *Service) goHome(ctx context.Context, restaurantID, robotID uuid.UUID) {
	r, err := s.robots.Get(ctx, restaurantID, robotID)
	if err == nil && r.HomePointID != "" {
		_, err = s.robots.Errand(ctx, r, r.HomePointID)
	}
	if err != nil {
		s.log.Warn("calls: send robot home", "robot_id", robotID, "err", err)
	}
}

// NewToken makes the secret in a table's QR code.
func NewToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
