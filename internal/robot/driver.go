// Package robot is the boundary between the server and robot hardware.
// Nothing outside a driver implementation knows which vendor or API sits
// behind it. Implementations: fake (development without hardware) and
// autoxing/local (the robot's LAN API). An AutoXing cloud driver, where the
// vendor's delivery app runs the whole trip, comes later as an extra
// capability; see docs/03 §M4.
package robot

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Driver controls one robot.
//
// A move has exactly one destination. Multi-stop trips are a domain concept
// owned by the trips service, which issues moves one by one and owns
// waiting at tables, handover, polling and retries, so every vendor gets
// the same trip behaviour.
type Driver interface {
	// Status reads connectivity, battery and pose. An unreachable robot is
	// reported as Online=false with a nil error.
	Status(ctx context.Context) (Status, error)

	// Points lists the named points of the map the robot is on.
	Points(ctx context.Context) (Map, []Point, error)

	// StartMove sends the robot to one point and returns the move.
	StartMove(ctx context.Context, req MoveRequest) (Move, error)
	GetMove(ctx context.Context, moveID string) (Move, error)
	CancelMove(ctx context.Context, moveID string) error

	// CurrentMove returns the move the robot is executing, if any. After a
	// server restart it lets a trip adopt a move it started but did not
	// record.
	CurrentMove(ctx context.Context) (Move, bool, error)
}

type MoveRequest struct {
	Point Point
	// Dock asks the robot to dock with the charger instead of only reaching
	// the point (return to a charging pile).
	Dock bool
	// Key identifies the move for logs and idempotent retries,
	// e.g. "trip:<id>:stop:<n>".
	Key string
}

type MoveState string

const (
	MovePending   MoveState = "pending"
	MoveRunning   MoveState = "running"
	MoveSucceeded MoveState = "succeeded"
	MoveFailed    MoveState = "failed"
	MoveCancelled MoveState = "cancelled"
)

// Terminal reports whether the move will not change state again.
func (s MoveState) Terminal() bool {
	return s == MoveSucceeded || s == MoveFailed || s == MoveCancelled
}

type Move struct {
	ID         string
	State      MoveState
	Target     Pose
	FailCode   int    // vendor failure code, valid when State == MoveFailed
	FailReason string // vendor failure text, for logs and the error journal
	UpdatedAt  time.Time
	Raw        json.RawMessage // untouched vendor payload, stored as jsonb
}

type Status struct {
	Online     bool
	BatteryPct int // -1 when unknown
	Charging   bool
	Pose       *Pose
	Detail     string // short vendor description for diagnostics
	CheckedAt  time.Time
}

type Map struct {
	ID   string
	Name string
}

type PointKind string

// Kinds the robot's map distinguishes. Which delivery point is a table and
// which is the kitchen is our assignment, not the robot's.
const (
	PointDelivery PointKind = "delivery" // a stop a robot can be sent to
	PointCharger  PointKind = "charger"
	PointDock     PointKind = "dock" // charger docking approach point
	PointRack     PointKind = "rack" // shelf rack for lifting robots, not food trays
	PointOther    PointKind = "other"
)

type Point struct {
	ID         string
	Name       string
	Kind       PointKind
	VendorType int // the vendor's own point type code, kept for diagnostics
	MapID      string
	Pose       Pose
}

// Pose is a position on the robot's map. Yaw is in radians (0 = +X axis).
type Pose struct {
	X, Y, Yaw float64
}

var (
	ErrMoveNotFound = errors.New("robot: move not found")
	// ErrUnavailable wraps transient failures: timeouts, robot offline,
	// connection refused. Callers may retry these with backoff.
	ErrUnavailable = errors.New("robot: unavailable")
)

// Retryable reports whether err is transient. Requests the robot rejected as
// invalid are never retried.
func Retryable(err error) bool {
	return errors.Is(err, ErrUnavailable)
}
