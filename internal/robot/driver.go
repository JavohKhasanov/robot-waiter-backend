// Package robot is the boundary between the server and robot hardware.
// Nothing outside a driver implementation knows which vendor or API sits
// behind it. Planned implementations: fake (development without hardware),
// autoxing/local (primary, LAN REST + WebSocket on the robot) and
// autoxing/cloud (fallback, remote monitoring).
package robot

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Driver is the only path from the server to a robot.
//
// A move has exactly one destination: the AutoXing local Move API accepts
// one target at a time. Multi-stop trips are a domain concept owned by the
// trips service, which issues moves one by one and owns waiting at tables,
// handover, polling and retries. Keeping that logic out of drivers means
// every vendor gets the same trip behaviour.
type Driver interface {
	ListRobots(ctx context.Context) ([]Robot, error)
	ListPoints(ctx context.Context, robotID string) ([]Point, error)

	// StartMove sends the robot to one point. req.Key identifies the move;
	// drivers that support client keys pass it on. Exactly-once delivery is
	// guaranteed by the server's task table, not by the driver.
	StartMove(ctx context.Context, req MoveRequest) (Move, error)
	CancelMove(ctx context.Context, robotID, moveID string) error
	GetMove(ctx context.Context, robotID, moveID string) (Move, error)

	// Watch streams robot and move updates until ctx ends; the channel is
	// closed then. Delivery is best effort and may skip updates while the
	// driver reconnects, so callers must also poll GetMove.
	Watch(ctx context.Context) (<-chan Event, error)
}

type MoveRequest struct {
	RobotID string
	PointID string
	Key     string // e.g. "trip:<id>:stop:<n>"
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
	RobotID    string
	PointID    string
	State      MoveState
	FailCode   int    // vendor failure code, valid when State == MoveFailed
	FailReason string // vendor failure text, for logs and the error journal
	UpdatedAt  time.Time
	Raw        json.RawMessage // untouched vendor payload, stored as jsonb
}

type Robot struct {
	ID         string // vendor identifier (serial number)
	Name       string
	Online     bool
	Busy       bool
	Charging   bool
	BatteryPct int
	Pose       *Pose
	UpdatedAt  time.Time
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

type AlertLevel string

const (
	AlertInfo    AlertLevel = "info"
	AlertWarning AlertLevel = "warning"
	AlertError   AlertLevel = "error"
)

type Alert struct {
	Code    string
	Level   AlertLevel
	Message string
}

// Event is one update from a robot. Exactly one of Robot, Move or Alert is set.
type Event struct {
	RobotID string
	At      time.Time
	Robot   *Robot
	Move    *Move
	Alert   *Alert
}

var (
	ErrRobotNotFound = errors.New("robot: robot not found")
	ErrMoveNotFound  = errors.New("robot: move not found")
	ErrPointNotFound = errors.New("robot: point not found")
	// ErrUnavailable wraps transient failures: timeouts, robot offline,
	// connection refused. Callers may retry these with backoff.
	ErrUnavailable = errors.New("robot: unavailable")
)

// Retryable reports whether err is transient. Requests the robot rejected as
// invalid are never retried.
func Retryable(err error) bool {
	return errors.Is(err, ErrUnavailable)
}
