package trips

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

const (
	tickEvery    = time.Second
	robotTimeout = 8 * time.Second
	// maxAttempts bounds how often one destination is retried after the
	// robot reported the move failed. An offline robot does not use them up.
	maxAttempts = 3
	// adoptRadius is how close a move found on the robot after a restart
	// must aim to a stop's point to be taken as ours.
	adoptRadius = 0.5 // metres
	warnEvery   = 30 * time.Second
)

var systemActor = events.Actor{Type: events.ActorSystem}

// errStale aborts a runner write when the trip changed since it was read;
// the next tick decides again from fresh state.
var errStale = errors.New("trips: trip changed")

// Runner drives dispatched trips: one destination at a time, waiting at
// each table, then home. It keeps no state that matters across restarts:
// every decision is made from the database and the robot.
type Runner struct {
	svc *Service
	log *slog.Logger

	mu        sync.Mutex
	homeFails map[uuid.UUID]int
	warned    map[uuid.UUID]time.Time
	held      map[uuid.UUID]robot.FaultCode // the fault a trip waits out
}

func NewRunner(svc *Service, log *slog.Logger) *Runner {
	return &Runner{
		svc: svc, log: log,
		homeFails: map[uuid.UUID]int{}, warned: map[uuid.UUID]time.Time{}, held: map[uuid.UUID]robot.FaultCode{},
	}
}

// Run ticks until ctx ends. A dispatch, handover or cancel kicks it early.
func (r *Runner) Run(ctx context.Context) error {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-r.svc.kick:
		}
	}
}

// Tick advances every running trip by at most one step. Robots are
// independent, so a slow robot does not hold up the others.
func (r *Runner) Tick(ctx context.Context) {
	running, err := r.svc.store.Q().ListRunningTrips(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("trips: list running", "err", err)
		}
		return
	}
	var wg sync.WaitGroup
	for _, row := range running {
		wg.Go(func() {
			progressed, err := r.step(ctx, row)
			if err != nil && ctx.Err() == nil {
				r.log.Error("trips: step", "trip", row.ID, "err", err)
			}
			if progressed {
				r.svc.Kick() // take the next step without waiting a full tick
			}
		})
	}
	wg.Wait()
}

func (r *Runner) step(ctx context.Context, row dbq.Trip) (bool, error) {
	t, err := r.svc.Get(ctx, row.RestaurantID, row.ID)
	if err != nil {
		return false, err
	}
	rb, err := r.svc.robots.Get(ctx, t.RestaurantID, t.RobotID)
	if err != nil {
		return false, err
	}
	d, err := r.svc.robots.Driver(rb)
	if err != nil {
		return false, err
	}
	points, err := r.svc.robots.Points(ctx, rb.ID)
	if err != nil {
		return false, err
	}
	switch t.Status {
	case StatusDelivering:
		return r.deliver(ctx, t, rb, d, points)
	case StatusReturning:
		return r.returnHome(ctx, t, rb, d, points)
	}
	return false, nil
}

func (r *Runner) deliver(ctx context.Context, t Trip, rb robots.Robot, d robot.Driver, points map[string]robot.Point) (bool, error) {
	if t.CurrentStop == nil || *t.CurrentStop >= len(t.Stops) {
		return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
			u := tripUpdate(row, dbq.UpdateTripParams{Status: string(StatusReturning)})
			u.CurrentStop, u.HomeMoveRef = nil, nil
			return r.svc.write(ctx, q, row, u, events.TripReturning, nil)
		})
	}
	st := t.Stops[*t.CurrentStop]
	p, ok := points[st.PointID]
	if !ok && (st.Status == StopPending || st.Status == StopStarting) {
		return r.failStop(ctx, t, st, st.Status, "the table's point is no longer on the robot's map")
	}
	switch st.Status {
	case StopPending:
		if held, err := r.hold(ctx, t, rb, map[string]any{"table": st.TableNumber}); held || err != nil {
			return false, err
		}
		return r.startStop(ctx, t, st, d, p)
	case StopStarting:
		return r.recoverStop(ctx, t, st, d, p)
	case StopMoving:
		return r.watchStop(ctx, t, st, d)
	case StopArrived:
		return r.awaitHandover(ctx, t, st)
	case StopDone, StopFailed:
		return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
			next := int32(st.Position + 1)
			u := tripUpdate(row, dbq.UpdateTripParams{})
			u.CurrentStop = &next
			return r.svc.write(ctx, q, row, u, "", nil)
		})
	}
	return false, nil
}

// startStop sends the robot to the current table. The stop is marked
// starting first, so a crash before the move id is saved is recovered by
// recoverStop instead of being forgotten.
func (r *Runner) startStop(ctx context.Context, t Trip, st Stop, d robot.Driver, p robot.Point) (bool, error) {
	q := r.svc.store.Q()
	attempt := int32(st.Attempts + 1)
	n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(StopPending), Status: string(StopStarting), Attempts: &attempt})
	if err != nil || n == 0 {
		return false, err
	}
	mctx, cancel := context.WithTimeout(ctx, robotTimeout)
	mv, err := d.StartMove(mctx, robot.MoveRequest{Point: p, Key: fmt.Sprintf("trip:%s:stop:%d:%d", t.ID, st.Position, attempt)})
	cancel()
	if err != nil {
		if robot.Retryable(err) {
			// The robot is unreachable: try again later without spending
			// an attempt. The kitchen sees the robot as offline meanwhile.
			r.warn(t.ID, "trips: robot unreachable, will retry", "table", st.TableNumber, "err", err)
			back := int32(st.Attempts)
			_, uerr := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(StopStarting), Status: string(StopPending), Attempts: &back})
			return false, uerr
		}
		st.Attempts = int(attempt)
		return r.failAttempt(ctx, t, st, StopStarting, err.Error())
	}
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(StopStarting), Status: string(StopMoving), MoveRef: &mv.ID})
		if err != nil || n == 0 {
			return err
		}
		return r.svc.write(ctx, q, row, tripUpdate(row, dbq.UpdateTripParams{}), events.TripMoving, map[string]any{
			"table": st.TableNumber, "attempt": attempt, "move_id": mv.ID,
		})
	})
}

// recoverStop handles a stop left in starting by a crash: if the robot is
// on its way there (or already arrived), the move is adopted; otherwise
// the stop is started again.
func (r *Runner) recoverStop(ctx context.Context, t Trip, st Stop, d robot.Driver, p robot.Point) (bool, error) {
	mctx, cancel := context.WithTimeout(ctx, robotTimeout)
	mv, active, err := d.CurrentMove(mctx)
	cancel()
	if err != nil {
		return false, fmt.Errorf("trips: current move: %w", err)
	}
	q := r.svc.store.Q()
	ours := mv.ID != "" && !mv.External && (active || mv.State == robot.MoveSucceeded) &&
		math.Hypot(mv.Target.X-p.Pose.X, mv.Target.Y-p.Pose.Y) <= adoptRadius
	if !ours {
		back := int32(max(st.Attempts-1, 0))
		_, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(StopStarting), Status: string(StopPending), Attempts: &back})
		return err == nil, err
	}
	r.log.Info("trips: adopted move after restart", "trip", t.ID, "table", st.TableNumber, "move", mv.ID)
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(StopStarting), Status: string(StopMoving), MoveRef: &mv.ID})
		if err != nil || n == 0 {
			return err
		}
		return r.svc.write(ctx, q, row, tripUpdate(row, dbq.UpdateTripParams{}), events.TripMoving, map[string]any{
			"table": st.TableNumber, "attempt": st.Attempts, "move_id": mv.ID, "adopted": true,
		})
	})
}

func (r *Runner) watchStop(ctx context.Context, t Trip, st Stop, d robot.Driver) (bool, error) {
	mctx, cancel := context.WithTimeout(ctx, robotTimeout)
	mv, err := d.GetMove(mctx, st.MoveRef)
	cancel()
	switch {
	case errors.Is(err, robot.ErrMoveNotFound):
		return r.failAttempt(ctx, t, st, StopMoving, "the robot lost the move")
	case robot.Retryable(err):
		r.warn(t.ID, "trips: robot unreachable while moving", "table", st.TableNumber, "err", err)
		return false, nil
	case err != nil:
		return false, fmt.Errorf("trips: get move: %w", err)
	}
	switch mv.State {
	case robot.MoveSucceeded:
		return r.arrive(ctx, t, st)
	case robot.MoveFailed:
		return r.failAttempt(ctx, t, st, StopMoving, moveFailure(mv))
	case robot.MoveCancelled:
		// Someone stopped the robot by hand; do not fight them by sending
		// it anywhere. The kitchen decides what happens next.
		return r.failTrip(ctx, t, cancelReason(ctx, d, "the robot was stopped on its screen"))
	}
	return false, nil
}

// cancelReason tells a move stopped on the robot from one replaced by a
// task given in the robot's own app.
func cancelReason(ctx context.Context, d robot.Driver, stopped string) string {
	ctx, cancel := context.WithTimeout(ctx, robotTimeout)
	defer cancel()
	if cur, active, err := d.CurrentMove(ctx); err == nil && active && cur.External {
		return "the robot was given another task in its own app"
	}
	return stopped
}

func (r *Runner) arrive(ctx context.Context, t Trip, st Stop) (bool, error) {
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		now := r.svc.clock.Now()
		n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(StopMoving), Status: string(StopArrived), ArrivedAt: &now})
		if err != nil || n == 0 {
			return err
		}
		for _, sl := range t.Slots {
			if sl.StopID != st.ID {
				continue
			}
			if err := r.svc.orders.TransitionInTx(ctx, q, t.RestaurantID, sl.OrderID, orders.StatusAtTable, events.OrderAtTable, systemActor, ""); err != nil {
				return err
			}
		}
		return r.svc.write(ctx, q, row, tripUpdate(row, dbq.UpdateTripParams{}), events.TripArrived, map[string]any{"table": st.TableNumber})
	})
}

func (r *Runner) awaitHandover(ctx context.Context, t Trip, st Stop) (bool, error) {
	rest, err := r.svc.restaurants.Get(ctx, t.RestaurantID)
	if err != nil {
		return false, err
	}
	wait := time.Duration(rest.Settings.HandoverTimeoutSeconds) * time.Second
	if st.ArrivedAt == nil || r.svc.clock.Now().Sub(*st.ArrivedAt) < wait {
		return false, nil
	}
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		return r.svc.finishStop(ctx, q, row, st, false, nil, systemActor)
	})
}

// failAttempt records a failed move: retried while attempts remain, then
// the table is given up and the robot goes on to the next one.
func (r *Runner) failAttempt(ctx context.Context, t Trip, st Stop, from StopStatus, reason string) (bool, error) {
	if st.Attempts >= maxAttempts {
		return r.failStop(ctx, t, st, from, reason)
	}
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(from), Status: string(StopPending)})
		if err != nil || n == 0 {
			return err
		}
		return r.svc.write(ctx, q, row, tripUpdate(row, dbq.UpdateTripParams{}), events.TripProblem, map[string]any{
			"table": st.TableNumber, "attempt": st.Attempts, "reason": reason, "retrying": true,
		})
	})
}

func (r *Runner) failStop(ctx context.Context, t Trip, st Stop, from StopStatus, reason string) (bool, error) {
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		n, err := q.UpdateTripStop(ctx, dbq.UpdateTripStopParams{ID: st.ID, ExpectedStatus: string(from), Status: string(StopFailed)})
		if err != nil || n == 0 {
			return err
		}
		for _, sl := range t.Slots {
			if sl.StopID != st.ID {
				continue
			}
			if err := r.svc.orders.TransitionInTx(ctx, q, t.RestaurantID, sl.OrderID, orders.StatusNotReceived, events.OrderNotReceived, systemActor, reason); err != nil {
				return err
			}
		}
		return r.svc.write(ctx, q, row, tripUpdate(row, dbq.UpdateTripParams{}), events.TripProblem, map[string]any{
			"table": st.TableNumber, "attempt": st.Attempts, "reason": reason, "retrying": false,
		})
	})
}

// failTrip ends a trip where it stands: open stops fail, their orders are
// not received, and the robot is left for staff.
func (r *Runner) failTrip(ctx context.Context, t Trip, reason string) (bool, error) {
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		if err := r.svc.closeOpenStops(ctx, q, row, reason, systemActor); err != nil {
			return err
		}
		now := r.svc.clock.Now()
		u := tripUpdate(row, dbq.UpdateTripParams{Status: string(StatusFailed), Failure: &reason, FinishedAt: &now})
		u.CurrentStop = nil
		return r.svc.write(ctx, q, row, u, events.TripFailed, map[string]any{"reason": reason})
	})
}

// returnHome sends the robot to its home point, docking when that is a
// charger. A lost or failed home move is simply sent again; reaching home
// twice is harmless.
func (r *Runner) returnHome(ctx context.Context, t Trip, rb robots.Robot, d robot.Driver, points map[string]robot.Point) (bool, error) {
	if t.homeMove == "" {
		home, ok := points[rb.HomePointID]
		if !ok {
			return r.failTrip(ctx, t, "the robot's home point is not on its map")
		}
		if held, err := r.hold(ctx, t, rb, map[string]any{"home": true}); held || err != nil {
			return false, err
		}
		mctx, cancel := context.WithTimeout(ctx, robotTimeout)
		mv, err := d.StartMove(mctx, robot.MoveRequest{Point: home, Dock: home.Kind == robot.PointCharger, Key: fmt.Sprintf("trip:%s:home", t.ID)})
		cancel()
		if robot.Retryable(err) {
			r.warn(t.ID, "trips: robot unreachable, cannot send it home yet", "err", err)
			return false, nil
		}
		if err != nil {
			return r.homeFailed(ctx, t, err.Error())
		}
		return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
			u := tripUpdate(row, dbq.UpdateTripParams{HomeMoveRef: &mv.ID})
			return r.svc.write(ctx, q, row, u, "", nil)
		})
	}

	mctx, cancel := context.WithTimeout(ctx, robotTimeout)
	mv, err := d.GetMove(mctx, t.homeMove)
	cancel()
	switch {
	case errors.Is(err, robot.ErrMoveNotFound):
		return r.homeFailed(ctx, t, "the robot lost the move home")
	case robot.Retryable(err):
		r.warn(t.ID, "trips: robot unreachable on its way home", "err", err)
		return false, nil
	case err != nil:
		return false, fmt.Errorf("trips: get move: %w", err)
	}
	switch mv.State {
	case robot.MoveSucceeded:
		r.forget(t.ID)
		return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
			now := r.svc.clock.Now()
			u := tripUpdate(row, dbq.UpdateTripParams{Status: string(StatusCompleted), FinishedAt: &now})
			return r.svc.write(ctx, q, row, u, events.TripCompleted, nil)
		})
	case robot.MoveFailed:
		return r.homeFailed(ctx, t, moveFailure(mv))
	case robot.MoveCancelled:
		r.forget(t.ID)
		return r.failTrip(ctx, t, cancelReason(ctx, d, "the robot was stopped on its way home"))
	}
	return false, nil
}

func (r *Runner) homeFailed(ctx context.Context, t Trip, reason string) (bool, error) {
	r.mu.Lock()
	r.homeFails[t.ID]++
	fails := r.homeFails[t.ID]
	r.mu.Unlock()
	if fails >= maxAttempts {
		r.forget(t.ID)
		return r.failTrip(ctx, t, "could not return home: "+reason)
	}
	return r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		u := tripUpdate(row, dbq.UpdateTripParams{})
		u.HomeMoveRef = nil
		return r.svc.write(ctx, q, row, u, events.TripProblem, map[string]any{
			"home": true, "attempt": fails, "reason": reason, "retrying": true,
		})
	})
}

// hold keeps a trip from sending its robot anywhere while the robot
// reports a fault: a robot with one takes the move and stands still. No
// attempt is spent. The kitchen is told once per fault; the robot card
// shows it until it clears.
func (r *Runner) hold(ctx context.Context, t Trip, rb robots.Robot, detail map[string]any) (bool, error) {
	st := r.svc.robots.Status(ctx, rb)
	r.mu.Lock()
	prev := r.held[t.ID]
	if len(st.Faults) == 0 {
		delete(r.held, t.ID)
		r.mu.Unlock()
		return false, nil
	}
	f := st.Faults[0]
	r.held[t.ID] = f.Code
	r.mu.Unlock()
	if prev == f.Code {
		return true, nil
	}
	r.log.Warn("trips: robot has a fault, holding the trip", "trip", t.ID, "robot", rb.Name, "fault", f.String())
	detail["fault"], detail["reason"], detail["retrying"] = f.Code, f.String(), true
	told, err := r.mutate(ctx, t, func(q *dbq.Queries, row dbq.Trip) error {
		return r.svc.write(ctx, q, row, tripUpdate(row, dbq.UpdateTripParams{}), events.TripProblem, detail)
	})
	if !told {
		r.mu.Lock()
		delete(r.held, t.ID) // tell on the next tick instead
		r.mu.Unlock()
	}
	return true, err
}

// mutate applies fn to the locked trip if nobody changed it since t was
// read. It reports whether the change was made.
func (r *Runner) mutate(ctx context.Context, t Trip, fn func(q *dbq.Queries, row dbq.Trip) error) (bool, error) {
	err := r.svc.store.InTx(ctx, func(q *dbq.Queries) error {
		row, err := lock(ctx, q, t.RestaurantID, t.ID)
		if err != nil {
			return err
		}
		if int(row.Version) != t.Version {
			return errStale
		}
		return fn(q, row)
	})
	if errors.Is(err, errStale) {
		return false, nil
	}
	return err == nil, err
}

// warn logs a repeating condition at most every warnEvery per trip.
func (r *Runner) warn(tripID uuid.UUID, msg string, args ...any) {
	r.mu.Lock()
	last, seen := r.warned[tripID]
	now := time.Now()
	if seen && now.Sub(last) < warnEvery {
		r.mu.Unlock()
		return
	}
	r.warned[tripID] = now
	r.mu.Unlock()
	r.log.Warn(msg, append([]any{"trip", tripID}, args...)...)
}

func (r *Runner) forget(tripID uuid.UUID) {
	r.mu.Lock()
	delete(r.homeFails, tripID)
	delete(r.warned, tripID)
	delete(r.held, tripID)
	r.mu.Unlock()
}

func moveFailure(mv robot.Move) string {
	if mv.FailReason != "" {
		return fmt.Sprintf("%s (code %d)", mv.FailReason, mv.FailCode)
	}
	return fmt.Sprintf("move failed (code %d)", mv.FailCode)
}
