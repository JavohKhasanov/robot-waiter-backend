// Package trips runs robot deliveries: the kitchen puts ready orders on a
// robot's trays, confirms the loading and sends the robot; the runner then
// drives it table by table, waits for each guest to take their order, and
// brings it home. Multi-stop logic lives here, so any driver that can reach
// one point at a time can deliver.
package trips

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

type Status string

const (
	StatusLoading    Status = "loading"
	StatusDelivering Status = "delivering"
	StatusReturning  Status = "returning"
	StatusCompleted  Status = "completed"
	StatusCancelled  Status = "cancelled"
	StatusFailed     Status = "failed"
)

type StopStatus string

const (
	StopPending  StopStatus = "pending"
	StopStarting StopStatus = "starting" // move requested, id not recorded yet
	StopMoving   StopStatus = "moving"
	StopArrived  StopStatus = "arrived" // waiting for the guest
	StopDone     StopStatus = "done"
	StopFailed   StopStatus = "failed"
)

type Trip struct {
	ID           uuid.UUID
	RestaurantID uuid.UUID
	RobotID      uuid.UUID
	RobotName    string
	Status       Status
	Version      int
	CurrentStop  *int
	Failure      string
	LoadedAt     *time.Time
	DispatchedAt *time.Time
	FinishedAt   *time.Time
	CreatedAt    time.Time
	Stops        []Stop
	Slots        []Slot

	homeMove string // the robot's move home, once sent
}

type Stop struct {
	ID          uuid.UUID
	Position    int
	TableID     uuid.UUID
	TableNumber int
	TableName   i18n.Text
	PointID     string
	Status      StopStatus
	MoveRef     string
	Attempts    int
	ArrivedAt   *time.Time
	DoneAt      *time.Time
}

type Slot struct {
	Tray        int
	OrderID     uuid.UUID
	OrderNumber int
	OrderStatus string
	StopID      uuid.UUID
}

// Assignment puts one order on one tray.
type Assignment struct {
	OrderID uuid.UUID
	Tray    int
}

type Service struct {
	store       *db.Store
	orders      *orders.Service
	robots      *robots.Service
	restaurants *restaurant.Service
	clock       clock.Clock
	kick        chan struct{}
}

func NewService(store *db.Store, ord *orders.Service, rob *robots.Service, rest *restaurant.Service, clk clock.Clock) *Service {
	return &Service{store: store, orders: ord, robots: rob, restaurants: rest, clock: clk, kick: make(chan struct{}, 1)}
}

// Kick wakes the runner now instead of at its next tick.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Create puts ready orders on a robot. Nothing moves yet: the kitchen must
// confirm the loading and then dispatch.
func (s *Service) Create(ctx context.Context, r restaurant.Restaurant, robotID uuid.UUID, as []Assignment, actor events.Actor) (Trip, error) {
	rb, err := s.robots.Get(ctx, r.ID, robotID)
	if err != nil {
		return Trip{}, err
	}
	// A robot called to a table is busy there until it leaves (package calls).
	if _, err := s.store.Q().GetOpenCallIDForRobot(ctx, &robotID); err == nil {
		return Trip{}, apperr.Conflict("robot_on_call", "the robot is answering a table's call")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Trip{}, fmt.Errorf("trips: robot's call: %w", err)
	}
	if err := validateAssignments(as, rb.Trays); err != nil {
		return Trip{}, err
	}
	if rb.KitchenPointID == "" || rb.HomePointID == "" {
		return Trip{}, apperr.Validation(map[string]string{"robot_id": "the robot has no kitchen or home point set"})
	}
	points, err := s.robots.Points(ctx, rb.ID)
	if err != nil {
		return Trip{}, err
	}
	kitchen, ok := points[rb.KitchenPointID]
	if !ok {
		return Trip{}, apperr.Validation(map[string]string{"robot_id": "the robot's kitchen point is not on its map; sync its points"})
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Trip{}, fmt.Errorf("trips: new id: %w", err)
	}
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		type stopPlan struct {
			tableID uuid.UUID
			point   robot.Point
			stopID  uuid.UUID
		}
		var plans []*stopPlan
		byTable := map[uuid.UUID]*stopPlan{}
		tableNumber := map[uuid.UUID]int{}
		orderStop := map[uuid.UUID]*stopPlan{}
		problems := map[string]string{}
		for i, a := range as {
			o, err := q.GetOrderForTrip(ctx, dbq.GetOrderForTripParams{RestaurantID: r.ID, ID: a.OrderID})
			if errors.Is(err, pgx.ErrNoRows) {
				problems[fmt.Sprintf("assignments[%d].order_id", i)] = "order not found"
				continue
			}
			if err != nil {
				return fmt.Errorf("trips: load order: %w", err)
			}
			if orders.Status(o.Status) != orders.StatusReady {
				problems[fmt.Sprintf("assignments[%d].order_id", i)] = fmt.Sprintf("order #%d is %s, not ready", o.Number, o.Status)
				continue
			}
			pointID := deref(o.RobotPointID)
			p, ok := points[pointID]
			if pointID == "" || !ok {
				problems[fmt.Sprintf("assignments[%d].order_id", i)] = fmt.Sprintf("table %d has no point on this robot's map", o.TableNumber)
				continue
			}
			sp := byTable[o.TableID]
			if sp == nil {
				sp = &stopPlan{tableID: o.TableID, point: p}
				byTable[o.TableID] = sp
				plans = append(plans, sp)
				tableNumber[o.TableID] = int(o.TableNumber)
			}
			orderStop[a.OrderID] = sp
		}
		if len(problems) > 0 {
			e := apperr.Validation(problems)
			e.Code = "orders_not_loadable"
			return e
		}
		// One robot per table at a time: a table another trip still goes to
		// waits for that trip, rather than two robots meeting at it.
		active, err := q.ListHallStops(ctx, r.ID)
		if err != nil {
			return fmt.Errorf("trips: active stops: %w", err)
		}
		for _, st := range active {
			if _, ours := byTable[st.TableID]; ours {
				return apperr.Conflict("table_has_trip", fmt.Sprintf("%s is already going to table %d", st.RobotName, tableNumber[st.TableID]))
			}
		}

		if err := q.InsertTrip(ctx, dbq.InsertTripParams{ID: id, RestaurantID: r.ID, RobotID: rb.ID, CreatedBy: actor.ID}); err != nil {
			if db.IsUnique(err, "trips_one_active_per_robot") {
				return apperr.Conflict("robot_busy", "this robot already has an active trip")
			}
			return fmt.Errorf("trips: insert: %w", err)
		}
		for i, sp := range nearestFirst(kitchen.Pose, plans, func(p *stopPlan) robot.Pose { return p.point.Pose }) {
			sp.stopID = uuid.Must(uuid.NewV7())
			if err := q.InsertTripStop(ctx, dbq.InsertTripStopParams{ID: sp.stopID, TripID: id, Position: int32(i), TableID: sp.tableID, PointID: sp.point.ID}); err != nil {
				return fmt.Errorf("trips: insert stop: %w", err)
			}
		}
		for _, a := range as {
			if err := q.InsertTripSlot(ctx, dbq.InsertTripSlotParams{TripID: id, Tray: int32(a.Tray), OrderID: a.OrderID, StopID: orderStop[a.OrderID].stopID}); err != nil {
				return fmt.Errorf("trips: insert slot: %w", err)
			}
		}
		return s.record(ctx, q, r.ID, id, 1, events.TripCreated, map[string]any{"robot_id": rb.ID, "orders": len(as)}, actor)
	})
	if err != nil {
		return Trip{}, err
	}
	return s.Get(ctx, r.ID, id)
}

// ReorderStops sets the order the robot visits the tables in (TZ 5.2.4),
// first to last. The server proposes nearest-first; the cook may know
// better, until the robot leaves.
func (s *Service) ReorderStops(ctx context.Context, restaurantID, id uuid.UUID, stopIDs []uuid.UUID, actor events.Actor) (Trip, error) {
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		t, err := lock(ctx, q, restaurantID, id)
		if err != nil {
			return err
		}
		if Status(t.Status) != StatusLoading {
			return apperr.Conflict("invalid_trip_state", "the robot has already left")
		}
		stops, err := q.ListTripStops(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("trips: stops: %w", err)
		}
		known := map[uuid.UUID]bool{}
		for _, st := range stops {
			known[st.ID] = true
		}
		seen := map[uuid.UUID]bool{}
		for _, sid := range stopIDs {
			if !known[sid] || seen[sid] {
				return apperr.Validation(map[string]string{"stop_ids": "give each stop of the trip once"})
			}
			seen[sid] = true
		}
		if len(stopIDs) != len(stops) {
			return apperr.Validation(map[string]string{"stop_ids": "give each stop of the trip once"})
		}
		// Positions are unique per trip: move them all out of the way first.
		for _, st := range stops {
			if err := q.SetTripStopPosition(ctx, dbq.SetTripStopPositionParams{TripID: t.ID, ID: st.ID, Position: st.Position + 1000}); err != nil {
				return fmt.Errorf("trips: move stop: %w", err)
			}
		}
		for i, sid := range stopIDs {
			if err := q.SetTripStopPosition(ctx, dbq.SetTripStopPositionParams{TripID: t.ID, ID: sid, Position: int32(i)}); err != nil {
				return fmt.Errorf("trips: move stop: %w", err)
			}
		}
		if err := q.UpdateTrip(ctx, tripUpdate(t, dbq.UpdateTripParams{})); err != nil {
			return fmt.Errorf("trips: update: %w", err)
		}
		return s.record(ctx, q, restaurantID, t.ID, t.Version+1, events.TripReordered, nil, actor)
	})
	if err != nil {
		return Trip{}, err
	}
	return s.Get(ctx, restaurantID, id)
}

// ConfirmLoading records that the cook put every order on its tray
// (TZ 5.2.3). Only a confirmed trip can be sent.
func (s *Service) ConfirmLoading(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (Trip, error) {
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		t, err := lock(ctx, q, restaurantID, id)
		if err != nil {
			return err
		}
		if Status(t.Status) != StatusLoading {
			return apperr.Conflict("invalid_trip_state", "the trip is no longer loading")
		}
		if t.LoadedAt != nil {
			return nil
		}
		slots, err := q.ListTripSlots(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("trips: slots: %w", err)
		}
		for _, sl := range slots {
			if err := s.orders.TransitionInTx(ctx, q, restaurantID, sl.OrderID, orders.StatusLoaded, events.OrderLoaded, actor, ""); err != nil {
				return err
			}
		}
		now := s.clock.Now()
		if err := q.UpdateTrip(ctx, tripUpdate(t, dbq.UpdateTripParams{LoadedAt: &now, LoadedBy: actor.ID})); err != nil {
			return fmt.Errorf("trips: update: %w", err)
		}
		return s.record(ctx, q, restaurantID, t.ID, t.Version+1, events.TripLoaded, nil, actor)
	})
	if err != nil {
		return Trip{}, err
	}
	return s.Get(ctx, restaurantID, id)
}

// Dispatch sends the robot. It refuses a trip whose loading was not
// confirmed, through the API as well as the interface (TZ 5.2.3).
func (s *Service) Dispatch(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (Trip, error) {
	// Asked before the transaction: it may wait seconds on the robot.
	if t, err := s.Get(ctx, restaurantID, id); err != nil {
		return Trip{}, err
	} else if t.Status == StatusLoading && t.LoadedAt != nil {
		rb, err := s.robots.Get(ctx, restaurantID, t.RobotID)
		if err != nil {
			return Trip{}, err
		}
		if err := s.robots.CheckCanMove(ctx, rb); err != nil {
			return Trip{}, err
		}
	}
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		t, err := lock(ctx, q, restaurantID, id)
		if err != nil {
			return err
		}
		switch Status(t.Status) {
		case StatusLoading:
		case StatusDelivering, StatusReturning, StatusCompleted:
			return nil // already sent; a repeated tap is not an error
		default:
			return apperr.Conflict("invalid_trip_state", "the trip was cancelled")
		}
		if t.LoadedAt == nil {
			return apperr.Conflict("loading_not_confirmed", "confirm the loading before sending the robot")
		}
		slots, err := q.ListTripSlots(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("trips: slots: %w", err)
		}
		for _, sl := range slots {
			if err := s.orders.TransitionInTx(ctx, q, restaurantID, sl.OrderID, orders.StatusDelivering, events.OrderDelivering, actor, ""); err != nil {
				return err
			}
		}
		now := s.clock.Now()
		zero := int32(0)
		u := tripUpdate(t, dbq.UpdateTripParams{Status: string(StatusDelivering), DispatchedAt: &now})
		u.CurrentStop = &zero
		if err := q.UpdateTrip(ctx, u); err != nil {
			return fmt.Errorf("trips: update: %w", err)
		}
		return s.record(ctx, q, restaurantID, t.ID, t.Version+1, events.TripDispatched, nil, actor)
	})
	if err != nil {
		return Trip{}, err
	}
	s.Kick()
	return s.Get(ctx, restaurantID, id)
}

// Cancel stops a trip. While loading, the orders go back to ready. On the
// way, undelivered orders become not_received and the robot returns home.
func (s *Service) Cancel(ctx context.Context, restaurantID, id uuid.UUID, reason string, actor events.Actor) (Trip, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Trip{}, apperr.Validation(map[string]string{"reason": "required"})
	}
	var moveToCancel string
	var robotID uuid.UUID
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		t, err := lock(ctx, q, restaurantID, id)
		if err != nil {
			return err
		}
		robotID = t.RobotID
		slots, err := q.ListTripSlots(ctx, t.ID)
		if err != nil {
			return fmt.Errorf("trips: slots: %w", err)
		}
		switch Status(t.Status) {
		case StatusLoading:
			for _, sl := range slots {
				if err := s.orders.TransitionInTx(ctx, q, restaurantID, sl.OrderID, orders.StatusReady, events.OrderUnloaded, actor, reason); err != nil {
					return err
				}
			}
			now := s.clock.Now()
			u := tripUpdate(t, dbq.UpdateTripParams{Status: string(StatusCancelled), FinishedAt: &now, Failure: ptr("cancelled: " + reason)})
			if err := q.UpdateTrip(ctx, u); err != nil {
				return fmt.Errorf("trips: update: %w", err)
			}
		case StatusDelivering:
			stops, err := q.ListTripStops(ctx, t.ID)
			if err != nil {
				return fmt.Errorf("trips: stops: %w", err)
			}
			for _, st := range stops {
				if StopStatus(st.Status) == StopMoving && st.MoveRef != nil {
					moveToCancel = *st.MoveRef
				}
			}
			failure := "cancelled: " + reason
			if err := s.closeOpenStops(ctx, q, t, failure, actor); err != nil {
				return err
			}
			u := tripUpdate(t, dbq.UpdateTripParams{Status: string(StatusReturning), Failure: &failure})
			u.CurrentStop, u.HomeMoveRef = nil, nil
			if err := q.UpdateTrip(ctx, u); err != nil {
				return fmt.Errorf("trips: update: %w", err)
			}
		default:
			return nil
		}
		return s.record(ctx, q, restaurantID, t.ID, t.Version+1, events.TripCancelled, map[string]any{"reason": reason}, actor)
	})
	if err != nil {
		return Trip{}, err
	}
	if moveToCancel != "" {
		s.cancelMove(ctx, restaurantID, robotID, moveToCancel)
	}
	s.Kick()
	return s.Get(ctx, restaurantID, id)
}

// TrayCheck is the answer to a guest touching a tray on the robot screen.
type TrayCheck struct {
	Correct     bool
	Tray        int
	OrderNumber int
	TableNumber int // the table the tray's order belongs to
}

// CheckTray tells the screen whether a tray belongs to the table the robot
// stands at. A wrong tray is logged and raised to the kitchen (TZ 5.1.4).
func (s *Service) CheckTray(ctx context.Context, d auth.Device, tray int) (TrayCheck, error) {
	t, stop, err := s.arrivedStop(ctx, d)
	if err != nil {
		return TrayCheck{}, err
	}
	var slot *Slot
	for i := range t.Slots {
		if t.Slots[i].Tray == tray {
			slot = &t.Slots[i]
		}
	}
	if slot == nil {
		return TrayCheck{}, apperr.Validation(map[string]string{"tray": "this tray is empty"})
	}
	res := TrayCheck{Correct: slot.StopID == stop.ID, Tray: tray, OrderNumber: slot.OrderNumber}
	for _, st := range t.Stops {
		if st.ID == slot.StopID {
			res.TableNumber = st.TableNumber
		}
	}
	if res.Correct {
		return res, nil
	}
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		orderID := slot.OrderID
		if err := q.InsertHandover(ctx, dbq.InsertHandoverParams{
			RestaurantID: t.RestaurantID, TripID: t.ID, StopID: stop.ID, TableID: stop.TableID,
			OrderID: &orderID, Tray: ptr(int32(tray)), Result: "wrong_tray", DeviceID: &d.ID,
		}); err != nil {
			return fmt.Errorf("trips: log wrong tray: %w", err)
		}
		return s.record(ctx, q, t.RestaurantID, t.ID, int32(t.Version), events.TripWrongTray, map[string]any{
			"tray": tray, "at_table": stop.TableNumber, "belongs_to_table": res.TableNumber, "order_number": slot.OrderNumber,
		}, events.Actor{Type: events.ActorGuest, ID: &d.ID})
	})
	return res, err
}

// CompleteHandover is the guest pressing "I took it": every order of the
// stop is delivered and the robot may go on.
func (s *Service) CompleteHandover(ctx context.Context, d auth.Device, stopID uuid.UUID) (Trip, error) {
	t, stop, err := s.arrivedStop(ctx, d)
	if err != nil {
		return Trip{}, err
	}
	if stop.ID != stopID {
		return Trip{}, apperr.Conflict("stop_changed", "the robot is no longer at that table")
	}
	actor := events.Actor{Type: events.ActorGuest, ID: &d.ID}
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		tr, err := lock(ctx, q, t.RestaurantID, t.ID)
		if err != nil {
			return err
		}
		return s.finishStop(ctx, q, tr, stop, true, &d.ID, actor)
	})
	if err != nil {
		return Trip{}, err
	}
	s.Kick()
	return s.Get(ctx, t.RestaurantID, t.ID)
}

// ForRobot returns the robot's active trip, if any.
func (s *Service) ForRobot(ctx context.Context, restaurantID, robotID uuid.UUID) (Trip, bool, error) {
	t, err := s.store.Q().GetActiveTripForRobot(ctx, robotID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Trip{}, false, nil
	}
	if err != nil {
		return Trip{}, false, fmt.Errorf("trips: active for robot: %w", err)
	}
	if t.RestaurantID != restaurantID {
		return Trip{}, false, nil
	}
	tr, err := s.Get(ctx, restaurantID, t.ID)
	return tr, err == nil, err
}

// Recent lists active trips and those finished within the hour.
func (s *Service) Recent(ctx context.Context, restaurantID uuid.UUID) ([]Trip, error) {
	// Finished trips stay on the board for an hour.
	since := s.clock.Now().Add(-time.Hour)
	rows, err := s.store.Q().ListRecentTrips(ctx, dbq.ListRecentTripsParams{RestaurantID: restaurantID, Since: &since})
	if err != nil {
		return nil, fmt.Errorf("trips: recent: %w", err)
	}
	out := make([]Trip, 0, len(rows))
	for _, r := range rows {
		t, err := s.Get(ctx, restaurantID, r.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, restaurantID, id uuid.UUID) (Trip, error) {
	q := s.store.Q()
	row, err := q.GetTrip(ctx, dbq.GetTripParams{RestaurantID: restaurantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Trip{}, apperr.NotFound("trip_not_found", "trip not found")
	}
	if err != nil {
		return Trip{}, fmt.Errorf("trips: get: %w", err)
	}
	stops, err := q.ListTripStops(ctx, id)
	if err != nil {
		return Trip{}, fmt.Errorf("trips: stops: %w", err)
	}
	slots, err := q.ListTripSlots(ctx, id)
	if err != nil {
		return Trip{}, fmt.Errorf("trips: slots: %w", err)
	}
	tables, err := q.ListActiveTables(ctx, restaurantID)
	if err != nil {
		return Trip{}, fmt.Errorf("trips: tables: %w", err)
	}
	rb, err := s.robots.Get(ctx, restaurantID, row.RobotID)
	if err != nil {
		return Trip{}, err
	}
	t := Trip{
		ID: row.ID, RestaurantID: row.RestaurantID, RobotID: row.RobotID, RobotName: rb.Name, Status: Status(row.Status),
		Version: int(row.Version), Failure: deref(row.Failure), LoadedAt: row.LoadedAt, DispatchedAt: row.DispatchedAt,
		FinishedAt: row.FinishedAt, CreatedAt: row.CreatedAt, homeMove: deref(row.HomeMoveRef),
	}
	if row.CurrentStop != nil {
		v := int(*row.CurrentStop)
		t.CurrentStop = &v
	}
	tableByID := map[uuid.UUID]dbq.ListActiveTablesRow{}
	for _, tb := range tables {
		tableByID[tb.ID] = tb
	}
	for _, st := range stops {
		tb := tableByID[st.TableID]
		t.Stops = append(t.Stops, Stop{
			ID: st.ID, Position: int(st.Position), TableID: st.TableID, TableNumber: int(tb.Number), TableName: tb.Name,
			PointID: st.PointID, Status: StopStatus(st.Status), MoveRef: deref(st.MoveRef), Attempts: int(st.Attempts),
			ArrivedAt: st.ArrivedAt, DoneAt: st.DoneAt,
		})
	}
	for _, sl := range slots {
		t.Slots = append(t.Slots, Slot{Tray: int(sl.Tray), OrderID: sl.OrderID, OrderNumber: int(sl.OrderNumber), OrderStatus: sl.OrderStatus, StopID: sl.StopID})
	}
	return t, nil
}

// arrivedStop finds the stop where the device's robot waits for a guest.
func (s *Service) arrivedStop(ctx context.Context, d auth.Device) (Trip, Stop, error) {
	if d.RobotID == nil {
		return Trip{}, Stop{}, apperr.Conflict("screen_not_on_robot", "this screen is not mounted on a robot")
	}
	t, ok, err := s.ForRobot(ctx, d.RestaurantID, *d.RobotID)
	if err != nil {
		return Trip{}, Stop{}, err
	}
	if !ok || t.Status != StatusDelivering || t.CurrentStop == nil || *t.CurrentStop >= len(t.Stops) {
		return Trip{}, Stop{}, apperr.Conflict("robot_not_at_table", "the robot is not waiting at a table")
	}
	stop := t.Stops[*t.CurrentStop]
	if stop.Status != StopArrived {
		return Trip{}, Stop{}, apperr.Conflict("robot_not_at_table", "the robot is not waiting at a table")
	}
	return t, stop, nil
}

// finishStop closes a stop: delivered when the guest confirmed, otherwise
// not_received (timeout). The runner moves on at its next tick.
func (s *Service) finishStop(ctx context.Context, q *dbq.Queries, t dbq.Trip, stop Stop, received bool, deviceID *uuid.UUID, actor events.Actor) error {
	now := s.clock.Now()
	n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: stop.ID, ExpectedStatus: string(StopArrived), Status: string(StopDone), DoneAt: &now})
	if err != nil {
		return fmt.Errorf("trips: finish stop: %w", err)
	}
	if n == 0 {
		return nil // already finished by the other path (guest vs timeout)
	}
	slots, err := q.ListTripSlots(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("trips: slots: %w", err)
	}
	result, to, evt := "success", orders.StatusDelivered, events.OrderDelivered
	if !received {
		result, to, evt = "timeout", orders.StatusNotReceived, events.OrderNotReceived
	}
	for _, sl := range slots {
		if sl.StopID != stop.ID {
			continue
		}
		if err := s.orders.TransitionInTx(ctx, q, t.RestaurantID, sl.OrderID, to, evt, actor, ""); err != nil {
			return err
		}
		orderID, tray := sl.OrderID, sl.Tray
		if err := q.InsertHandover(ctx, dbq.InsertHandoverParams{
			RestaurantID: t.RestaurantID, TripID: t.ID, StopID: stop.ID, TableID: stop.TableID,
			OrderID: &orderID, Tray: &tray, Result: result, DeviceID: deviceID,
		}); err != nil {
			return fmt.Errorf("trips: log handover: %w", err)
		}
	}
	if err := q.UpdateTrip(ctx, tripUpdate(t, dbq.UpdateTripParams{})); err != nil {
		return fmt.Errorf("trips: bump: %w", err)
	}
	return s.record(ctx, q, t.RestaurantID, t.ID, t.Version+1, events.TripHandover, map[string]any{
		"table": stop.TableNumber, "result": result,
	}, actor)
}

// closeOpenStops ends deliveries early: stops not yet served fail and their
// orders become not_received with the reason recorded.
func (s *Service) closeOpenStops(ctx context.Context, q *dbq.Queries, t dbq.Trip, reason string, actor events.Actor) error {
	stops, err := q.ListTripStops(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("trips: stops: %w", err)
	}
	slots, err := q.ListTripSlots(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("trips: slots: %w", err)
	}
	open := map[uuid.UUID]bool{}
	for _, st := range stops {
		switch StopStatus(st.Status) {
		case StopDone, StopFailed:
			continue
		}
		open[st.ID] = true
		if _, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: st.Status, Status: string(StopFailed)}); err != nil {
			return fmt.Errorf("trips: fail stop: %w", err)
		}
	}
	for _, sl := range slots {
		if !open[sl.StopID] {
			continue
		}
		if err := s.orders.TransitionInTx(ctx, q, t.RestaurantID, sl.OrderID, orders.StatusNotReceived, events.OrderNotReceived, actor, reason); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) cancelMove(ctx context.Context, restaurantID, robotID uuid.UUID, moveID string) {
	rb, err := s.robots.Get(ctx, restaurantID, robotID)
	if err != nil {
		return
	}
	d, err := s.robots.Driver(rb)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = d.CancelMove(cctx, moveID) // best effort; the runner sends the robot home anyway
}

// write saves a change the runner made and, when typ is set, its event.
// Every write bumps the version; versions may skip numbers, since clients
// only compare them.
func (s *Service) write(ctx context.Context, q *dbq.Queries, row dbq.Trip, u dbq.UpdateTripParams, typ string, payload map[string]any) error {
	if err := q.UpdateTrip(ctx, u); err != nil {
		return fmt.Errorf("trips: update: %w", err)
	}
	if typ == "" {
		return nil
	}
	if typ == events.TripProblem || typ == events.TripFailed {
		// Trouble also goes to the admin's error journal (TZ 5.3.6).
		if err := journal.Record(ctx, q, row.RestaurantID, journal.Error{
			Source: journal.SourceTrip, Code: typ, Message: problemText(payload), RobotID: &row.RobotID, TripID: &row.ID,
		}); err != nil {
			return err
		}
	}
	return s.record(ctx, q, row.RestaurantID, row.ID, row.Version+1, typ, payload, systemActor)
}

// problemText is a one-line account of a trip problem for the journal.
func problemText(p map[string]any) string {
	reason, _ := p["reason"].(string)
	switch {
	case p["table"] != nil:
		msg := fmt.Sprintf("table %v: %s", p["table"], reason)
		if p["retrying"] == true {
			msg += " (retrying)"
		}
		return msg
	case p["home"] == true:
		return "on the way home: " + reason
	}
	return reason
}

func (s *Service) record(ctx context.Context, q *dbq.Queries, restaurantID, tripID uuid.UUID, version int32, typ string, payload map[string]any, actor events.Actor) error {
	if payload == nil {
		payload = map[string]any{}
	}
	_, err := events.Record(ctx, q, events.Event{
		RestaurantID: restaurantID, Type: typ, AggregateType: events.AggregateTrip, AggregateID: tripID,
		AggregateVersion: version, Payload: payload, Actor: actor,
	})
	return err
}

func lock(ctx context.Context, q *dbq.Queries, restaurantID, id uuid.UUID) (dbq.Trip, error) {
	t, err := q.GetTripForUpdate(ctx, dbq.GetTripForUpdateParams{RestaurantID: restaurantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbq.Trip{}, apperr.NotFound("trip_not_found", "trip not found")
	}
	if err != nil {
		return dbq.Trip{}, fmt.Errorf("trips: lock: %w", err)
	}
	return t, nil
}

// tripUpdate starts an UpdateTrip call from the current row; fields set in
// change override it. Status, current stop and home move are carried over.
func tripUpdate(t dbq.Trip, change dbq.UpdateTripParams) dbq.UpdateTripParams {
	u := change
	u.ID = t.ID
	if u.Status == "" {
		u.Status = t.Status
	}
	if u.CurrentStop == nil {
		u.CurrentStop = t.CurrentStop
	}
	if u.HomeMoveRef == nil {
		u.HomeMoveRef = t.HomeMoveRef
	}
	return u
}

func validateAssignments(as []Assignment, trays int) error {
	if len(as) == 0 {
		return apperr.Validation(map[string]string{"assignments": "choose at least one order"})
	}
	if len(as) > trays {
		return apperr.Validation(map[string]string{"assignments": fmt.Sprintf("the robot has %d trays", trays)})
	}
	problems := map[string]string{}
	usedTray := map[int]bool{}
	usedOrder := map[uuid.UUID]bool{}
	for i, a := range as {
		if a.Tray < 1 || a.Tray > trays {
			problems[fmt.Sprintf("assignments[%d].tray", i)] = fmt.Sprintf("must be 1-%d", trays)
		} else if usedTray[a.Tray] {
			problems[fmt.Sprintf("assignments[%d].tray", i)] = "two orders on one tray"
		}
		if usedOrder[a.OrderID] {
			problems[fmt.Sprintf("assignments[%d].order_id", i)] = "order listed twice"
		}
		usedTray[a.Tray], usedOrder[a.OrderID] = true, true
	}
	if len(problems) > 0 {
		return apperr.Validation(problems)
	}
	return nil
}

// nearestFirst orders stops greedily by distance, starting at the kitchen.
// Good enough for a dining room; the cook can still see the order.
func nearestFirst[T any](from robot.Pose, items []T, pose func(T) robot.Pose) []T {
	rest := append([]T(nil), items...)
	out := make([]T, 0, len(items))
	cur := from
	for len(rest) > 0 {
		best, bestD := 0, math.Inf(1)
		for i, it := range rest {
			p := pose(it)
			if d := math.Hypot(p.X-cur.X, p.Y-cur.Y); d < bestD {
				best, bestD = i, d
			}
		}
		out = append(out, rest[best])
		cur = pose(rest[best])
		rest = append(rest[:best], rest[best+1:]...)
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func ptr[T any](v T) *T { return &v }

// Delivery is how one trip carried an order, for the order's history.
type Delivery struct {
	TripID       uuid.UUID
	TripStatus   Status
	Failure      string
	Robot        string
	Tray         int
	StopStatus   StopStatus
	Attempts     int
	DispatchedAt *time.Time
	ArrivedAt    *time.Time
	DoneAt       *time.Time
	FinishedAt   *time.Time
	Handovers    []Handover
}

// Handover is one attempt at the table: success, wrong tray or timeout.
type Handover struct {
	Result string
	Tray   *int
	At     time.Time
}

// Deliveries lists the trips an order rode on, oldest first.
func (s *Service) Deliveries(ctx context.Context, restaurantID, orderID uuid.UUID) ([]Delivery, error) {
	rows, err := s.store.Q().ListOrderDeliveries(ctx, dbq.ListOrderDeliveriesParams{RestaurantID: restaurantID, OrderID: orderID})
	if err != nil {
		return nil, fmt.Errorf("trips: deliveries: %w", err)
	}
	hs, err := s.store.Q().ListOrderHandovers(ctx, dbq.ListOrderHandoversParams{RestaurantID: restaurantID, OrderID: &orderID})
	if err != nil {
		return nil, fmt.Errorf("trips: handovers: %w", err)
	}
	out := make([]Delivery, 0, len(rows))
	for _, r := range rows {
		d := Delivery{
			TripID: r.TripID, TripStatus: Status(r.TripStatus), Failure: deref(r.Failure), Robot: r.RobotName,
			Tray: int(r.Tray), StopStatus: StopStatus(r.StopStatus), Attempts: int(r.Attempts),
			DispatchedAt: r.DispatchedAt, ArrivedAt: r.ArrivedAt, DoneAt: r.DoneAt, FinishedAt: r.FinishedAt,
			Handovers: []Handover{},
		}
		for _, h := range hs {
			if h.TripID != r.TripID {
				continue
			}
			ho := Handover{Result: h.Result, At: h.CreatedAt}
			if h.Tray != nil {
				v := int(*h.Tray)
				ho.Tray = &v
			}
			d.Handovers = append(d.Handovers, ho)
		}
		out = append(out, d)
	}
	return out, nil
}
