package calls

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

const tickEvery = 2 * time.Second

// Run moves calls along until ctx ends: it sends a free robot to each
// waiting call, notices arrivals and sends robots home once they are done.
func (s *Service) Run(ctx context.Context) error {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		s.Tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-s.kick:
		}
	}
}

// Tick advances every open call by at most one step, oldest first, so the
// first guest to call gets the first free robot.
func (s *Service) Tick(ctx context.Context) {
	open, err := s.store.Q().ListOpenCalls(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("calls: list open", "err", err)
		}
		return
	}
	for _, row := range open {
		c, err := s.Get(ctx, row.RestaurantID, row.ID)
		if err == nil {
			err = s.step(ctx, c)
		}
		if err != nil && ctx.Err() == nil {
			s.log.Error("calls: step", "call", row.ID, "err", err)
		}
	}
}

func (s *Service) step(ctx context.Context, c Call) error {
	now := s.clock.Now()
	system := events.Actor{Type: events.ActorSystem}
	switch c.Status {
	case Waiting:
		if now.Sub(c.CreatedAt) > GiveUp {
			return s.fail(ctx, c, "no robot became free")
		}
		r := s.pick(ctx, c)
		if r == nil {
			return nil // try again next tick
		}
		mv, err := s.robots.Errand(ctx, *r, c.pointID)
		if err != nil {
			s.log.Warn("calls: send robot", "call", c.ID, "robot", r.Name, "err", err)
			return nil
		}
		return s.update(ctx, c.RestaurantID, c.ID, func(x *Call) (string, bool) {
			if x.Status != Waiting {
				return "", false
			}
			x.Status, x.RobotID, x.moveRef, x.SentAt = Sent, &r.ID, mv.ID, &now
			return events.CallSent, true
		}, system)

	case Sent:
		r, err := s.robots.Get(ctx, c.RestaurantID, *c.RobotID)
		if err != nil {
			return err
		}
		d, err := s.robots.Driver(r)
		if err != nil {
			return err
		}
		mv, err := d.GetMove(ctx, c.moveRef)
		if errors.Is(err, robot.ErrUnavailable) {
			return nil // offline for a moment; the move goes on without us
		}
		if err != nil {
			return err
		}
		switch mv.State {
		case robot.MoveSucceeded:
			leave := now.Add(Stay)
			return s.update(ctx, c.RestaurantID, c.ID, func(x *Call) (string, bool) {
				if x.Status != Sent {
					return "", false
				}
				x.Status, x.ArrivedAt, x.LeaveAt = Arrived, &now, &leave
				return events.CallArrived, true
			}, system)
		case robot.MoveFailed, robot.MoveCancelled:
			reason := "the robot could not reach the table"
			if mv.FailReason != "" {
				reason += ": " + mv.FailReason
			}
			if err := s.fail(ctx, c, reason); err != nil {
				return err
			}
			s.goHome(ctx, c.RestaurantID, r.ID)
		}
		return nil

	case Arrived:
		if c.LeaveAt == nil || now.Before(*c.LeaveAt) {
			return nil
		}
		err := s.update(ctx, c.RestaurantID, c.ID, func(x *Call) (string, bool) {
			if x.Status != Arrived {
				return "", false
			}
			x.Status, x.FinishedAt = Done, &now
			return events.CallDone, true
		}, system)
		if err == nil {
			s.goHome(ctx, c.RestaurantID, *c.RobotID)
		}
		return err
	}
	return nil
}

func (s *Service) fail(ctx context.Context, c Call, reason string) error {
	now := s.clock.Now()
	return s.update(ctx, c.RestaurantID, c.ID, func(x *Call) (string, bool) {
		if !x.Open() {
			return "", false
		}
		x.Status, x.Failure, x.FinishedAt = Failed, reason, &now
		return events.CallFailed, true
	}, events.Actor{Type: events.ActorSystem})
}

// pick chooses the robot to send: in the fleet, online and healthy, not on
// a trip or another call, able to get home afterwards, with the table on
// its map, and the nearest of those to the table.
func (s *Service) pick(ctx context.Context, c Call) *robots.Robot {
	list, err := s.robots.List(ctx, c.RestaurantID)
	if err != nil {
		s.log.Error("calls: list robots", "err", err)
		return nil
	}
	var best *robots.Robot
	bestDist := math.Inf(1)
	for i := range list {
		r := list[i]
		if r.HomePointID == "" {
			continue
		}
		points, err := s.robots.Points(ctx, r.ID)
		if err != nil {
			continue
		}
		target, ok := points[c.pointID]
		if !ok {
			continue
		}
		if _, err := s.store.Q().GetActiveTripForRobot(ctx, r.ID); !errors.Is(err, pgx.ErrNoRows) {
			continue // on a trip, or unknown
		}
		if _, err := s.store.Q().GetOpenCallIDForRobot(ctx, &r.ID); !errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		st := s.robots.Status(ctx, r)
		if !st.CanMove() {
			continue
		}
		dist := math.MaxFloat64 / 2 // no position: after those with one
		if st.Pose != nil {
			dist = math.Hypot(st.Pose.X-target.Pose.X, st.Pose.Y-target.Pose.Y)
		}
		if dist < bestDist {
			best, bestDist = &list[i], dist
		}
	}
	return best
}
