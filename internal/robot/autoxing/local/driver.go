package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// Driver adapts the LAN client to robot.Driver.
type Driver struct {
	c *Client
	// Accuracy is the arrival radius in metres for delivery moves.
	Accuracy float64
}

func NewDriver(addr string) (*Driver, error) {
	c, err := New(addr)
	if err != nil {
		return nil, err
	}
	return &Driver{c: c, Accuracy: 0.5}, nil
}

// NewDriverVia drives a robot whose API is reached over t; label is shown
// where the LAN address would be.
func NewDriverVia(t Transport, label string) *Driver {
	return &Driver{c: Via(t, label), Accuracy: 0.5}
}

func (d *Driver) Client() *Client { return d.c }

func (d *Driver) Status(ctx context.Context) (robot.Status, error) {
	st := robot.Status{BatteryPct: -1, CheckedAt: time.Now()}
	info, err := d.c.DeviceInfo(ctx)
	if errors.Is(err, robot.ErrUnavailable) {
		st.Detail = err.Error()
		return st, nil // offline is a state, not a failure
	}
	if err != nil {
		return st, err
	}
	st.Online = true
	st.Detail = fmt.Sprintf("%s, axbot %s", info.Device.Model, info.AxbotVersion)

	msgs, err := d.c.Topics(ctx, statusTopics, 3*time.Second)
	if err != nil {
		// The robot answered over HTTP but its state could not be read.
		st.Faults = []robot.Fault{{Code: robot.FaultUnknownState, Detail: err.Error()}}
		return st, nil
	}
	t := readTelemetry(msgs)
	st.Pose, st.BatteryPct, st.Charging = t.pose, t.battery, t.charging
	st.Faults = t.faults()
	return st, nil
}

func (d *Driver) Points(ctx context.Context) (robot.Map, []robot.Point, error) {
	m, err := d.c.CurrentMap(ctx)
	if err != nil {
		return robot.Map{}, nil, err
	}
	ps, err := d.c.Points(ctx, m.ID)
	return robot.Map{ID: strconv.Itoa(m.ID), Name: m.Name}, ps, err
}

func (d *Driver) StartMove(ctx context.Context, req robot.MoveRequest) (robot.Move, error) {
	var (
		id  int
		err error
	)
	if req.Dock {
		id, err = d.c.Dock(ctx)
	} else {
		id, err = d.c.MoveTo(ctx, req.Point.Pose, d.Accuracy)
	}
	if err != nil {
		return robot.Move{}, err
	}
	return robot.Move{ID: strconv.Itoa(id), State: robot.MovePending, Target: req.Point.Pose, UpdatedAt: time.Now()}, nil
}

func (d *Driver) GetMove(ctx context.Context, moveID string) (robot.Move, error) {
	id, err := strconv.Atoi(moveID)
	if err != nil {
		return robot.Move{}, fmt.Errorf("local: move id %q: %w", moveID, robot.ErrMoveNotFound)
	}
	m, err := d.c.Move(ctx, id)
	if err != nil {
		return robot.Move{}, err
	}
	return toMove(m), nil
}

// CancelMove cancels the robot's current move; the LAN API has no
// per-move cancel, so it is only issued while that move is current.
func (d *Driver) CancelMove(ctx context.Context, moveID string) error {
	cur, ok, err := d.CurrentMove(ctx)
	if err != nil {
		return err
	}
	if !ok || cur.ID != moveID {
		return nil // already finished or replaced
	}
	return d.c.CancelCurrentMove(ctx)
}

func (d *Driver) CurrentMove(ctx context.Context) (robot.Move, bool, error) {
	ms, err := d.c.Moves(ctx)
	if err != nil {
		return robot.Move{}, false, err
	}
	if len(ms) == 0 {
		return robot.Move{}, false, nil
	}
	// The list is newest first and carries no target; the detail does.
	m, err := d.c.Move(ctx, ms[0].ID)
	if err != nil {
		return robot.Move{}, false, err
	}
	mv := toMove(m)
	return mv, !mv.State.Terminal(), nil
}

func toMove(m Move) robot.Move {
	raw, _ := json.Marshal(m) // plain struct, cannot fail
	out := robot.Move{
		ID:         strconv.Itoa(m.ID),
		Target:     robot.Pose{X: m.TargetX, Y: m.TargetY},
		FailCode:   m.FailReason,
		FailReason: m.FailReasonStr,
		External:   m.Creator != creator,
		UpdatedAt:  time.Now(),
		Raw:        raw,
	}
	if m.TargetOri != nil {
		out.Target.Yaw = *m.TargetOri
	}
	switch strings.ToLower(m.State) {
	case "succeeded":
		out.State = robot.MoveSucceeded
	case "failed":
		out.State = robot.MoveFailed
	case "cancelled":
		out.State = robot.MoveCancelled
	case "moving":
		out.State = robot.MoveRunning
	default:
		out.State = robot.MovePending
	}
	return out
}

var _ robot.Driver = (*Driver)(nil)
