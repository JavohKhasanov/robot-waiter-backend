// Package sim is a stand-in AutoXing robot. It serves the robot's LAN API
// (REST and the /ws/v2/topics WebSocket on one handler) so the real
// autoxing/local driver, and everything above it, runs without hardware.
//
// What it plays back is recorded: telemetry from traces captured on the
// client's robot (battery, positioning, wheel state, alerts), the Floor1
// map points and the move record shapes from the field test (docs/03). What
// it makes up is the motion itself, because no trace of the robot driving
// exists yet: a move goes in a straight line at Speed, and pose and
// /planning_state follow it in the recorded message shapes.
//
// Like the real robot, it accepts a move while its wheels report a fault
// and then does not drive (docs/03, motor DISCONNECT_ERROR on the dock).
package sim

import (
	"encoding/json"
	"math"
	"sync"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
)

const (
	// DefaultSpeed is how fast the simulated robot drives, in m/s.
	DefaultSpeed = 0.5
	// planDelay is how long a new move stays "idle" before driving.
	planDelay = time.Second
	// dockOffset is how far in front of its charging pile a docked robot
	// stands: the demo robot docked at (1.19, 3.49) by pile (1.415, 3.419).
	dockOffset = 0.23
	// chargerRadius is how close to a pile the robot counts as on it.
	chargerRadius = 0.5
	// creatorUnknown fills a move created without a creator.
	creatorUnknown = "unknown"
)

type Config struct {
	Trace *Trace // required
	// Points of the map; Floor1Points when nil.
	Points []Point
	Clock  clock.Clock // clock.System{} when nil
	Speed  float64     // DefaultSpeed when zero
}

type Sim struct {
	trace  *Trace
	points []Point
	clock  clock.Clock
	speed  float64
	start  time.Time
	// plan is a /planning_state message from the trace, used as the shape
	// of the ones the simulator writes.
	plan map[string]any

	mu       sync.Mutex
	pose     pose
	moves    []*move // oldest first
	cur      *move
	last     time.Time // motion is integrated up to here
	commands bool      // a move was created here; pose and plan are ours
	override Override
}

type pose struct{ X, Y, Ori float64 }

type move struct {
	ID       int
	Creator  string
	Type     string
	State    string // idle | moving | succeeded | failed | cancelled
	From     pose
	Target   pose
	Ori      *float64
	Accuracy *float64
	Retries  int
	Dist     float64 // straight-line length of the move
	Done     float64 // metres driven
	Wait     time.Duration
	Fail     int
	Created  time.Time
	Modified time.Time
}

func (m *move) terminal() bool {
	return m.State == "succeeded" || m.State == "failed" || m.State == "cancelled"
}

// Override replaces parts of the replayed state, to rehearse faults the
// traces do not contain. Nil fields leave the trace alone.
type Override struct {
	EmergencyStop *bool   `json:"emergency_stop,omitempty"`
	ControlMode   *string `json:"control_mode,omitempty"`
	WheelError    *string `json:"wheel_error,omitempty"`
	PositionLost  *bool   `json:"position_lost,omitempty"`
}

func New(cfg Config) *Sim {
	s := &Sim{trace: cfg.Trace, points: cfg.Points, clock: cfg.Clock, speed: cfg.Speed}
	if s.points == nil {
		s.points = Floor1Points()
	}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.speed <= 0 {
		s.speed = DefaultSpeed
	}
	s.start = s.clock.Now()
	s.last = s.start

	// Start where the recording saw the robot, with its last move on record.
	if raw, ok := s.trace.first("/tracked_pose"); ok {
		var p struct {
			Pos []float64 `json:"pos"`
			Ori float64   `json:"ori"`
		}
		if json.Unmarshal(raw, &p) == nil && len(p.Pos) == 2 {
			s.pose = pose{p.Pos[0], p.Pos[1], p.Ori}
		}
	}
	if raw, ok := s.trace.first(topicPlan); ok && json.Unmarshal(raw, &s.plan) == nil {
		s.seedHistory(raw)
	} else {
		_ = json.Unmarshal(idlePlan, &s.plan) // constant, valid JSON
	}
	return s
}

func (s *Sim) seedHistory(raw json.RawMessage) {
	var p struct {
		ActionID   int    `json:"action_id"`
		ActionType string `json:"action_type"`
		Creator    string `json:"creator"`
		MoveState  string `json:"move_state"`
		Targets    []struct {
			Pos []float64 `json:"pos"`
			Ori float64   `json:"ori"`
		} `json:"target_poses"`
	}
	if json.Unmarshal(raw, &p) != nil || p.ActionID <= 0 {
		return
	}
	m := &move{ID: p.ActionID, Creator: p.Creator, Type: p.ActionType, State: p.MoveState, From: s.pose, Target: s.pose, Created: s.start, Modified: s.start}
	if len(p.Targets) > 0 && len(p.Targets[0].Pos) == 2 {
		m.Target = pose{p.Targets[0].Pos[0], p.Targets[0].Pos[1], p.Targets[0].Ori}
	}
	s.moves = append(s.moves, m)
	if !m.terminal() {
		m.State = "succeeded" // it is not driving now; the trace pose is still
	}
}

// advanceLocked drives the current move up to now.
func (s *Sim) advanceLocked(now time.Time) {
	dt := now.Sub(s.last)
	s.last = now
	m := s.cur
	if m == nil || m.terminal() || dt <= 0 || len(s.wheelFaultsLocked(now)) > 0 {
		return // a robot with a fault keeps the move but does not drive
	}
	if m.Wait > 0 {
		use := min(dt, m.Wait)
		m.Wait -= use
		dt -= use
		if m.Wait > 0 {
			return
		}
		m.State, m.Modified = "moving", now
	}
	m.Done = math.Min(m.Dist, m.Done+dt.Seconds()*s.speed)
	if m.Done >= m.Dist {
		m.State, m.Modified = "succeeded", now
		s.pose = m.Target
		return
	}
	f := m.Done / m.Dist
	s.pose = pose{
		X:   m.From.X + (m.Target.X-m.From.X)*f,
		Y:   m.From.Y + (m.Target.Y-m.From.Y)*f,
		Ori: math.Atan2(m.Target.Y-m.From.Y, m.Target.X-m.From.X),
	}
}

// startLocked creates a move; the one running is cancelled, as on the
// robot, where a new move replaces the current one.
func (s *Sim) startLocked(now time.Time, req moveRequest) (*move, error) {
	s.advanceLocked(now)
	m := &move{
		ID: s.nextIDLocked(), Creator: req.Creator, Type: req.Type, State: "idle",
		From: s.pose, Accuracy: req.Accuracy, Retries: req.ChargeRetryCount,
		Wait: planDelay, Created: now, Modified: now,
	}
	if m.Creator == "" {
		m.Creator = creatorUnknown
	}
	switch req.Type {
	case "", "standard":
		if req.TargetX == nil || req.TargetY == nil {
			return nil, errBadRequest("target_x and target_y are required")
		}
		m.Type = "standard"
		m.Target = pose{*req.TargetX, *req.TargetY, 0}
		if req.TargetOri != nil {
			m.Ori = req.TargetOri
			m.Target.Ori = *req.TargetOri
		} else {
			m.Target.Ori = math.Atan2(m.Target.Y-m.From.Y, m.Target.X-m.From.X)
		}
	case "charge":
		pile, ok := s.nearestChargerLocked()
		if !ok {
			return nil, errBadRequest("no charger on the map")
		}
		yaw := pile.Yaw * math.Pi / 180
		m.Target = pose{pile.X + dockOffset*math.Cos(yaw), pile.Y + dockOffset*math.Sin(yaw), yaw}
	default:
		return nil, errBadRequest("the simulator only drives standard and charge moves, not " + req.Type)
	}
	m.Dist = math.Hypot(m.Target.X-m.From.X, m.Target.Y-m.From.Y)
	if s.cur != nil && !s.cur.terminal() {
		s.cur.State, s.cur.Modified = "cancelled", now
	}
	s.moves = append(s.moves, m)
	s.cur = m
	s.commands = true
	return m, nil
}

func (s *Sim) nextIDLocked() int {
	id := 1
	for _, m := range s.moves {
		id = max(id, m.ID+1)
	}
	return id
}

func (s *Sim) findLocked(id int) *move {
	for _, m := range s.moves {
		if m.ID == id {
			return m
		}
	}
	return nil
}

func (s *Sim) nearestChargerLocked() (Point, bool) {
	var (
		best Point
		d    = math.Inf(1)
	)
	for _, p := range s.points {
		if p.Type != TypeCharger {
			continue
		}
		if dd := math.Hypot(p.X-s.pose.X, p.Y-s.pose.Y); dd < d {
			best, d = p, dd
		}
	}
	return best, !math.IsInf(d, 1)
}

func (s *Sim) onChargerLocked() bool {
	for _, p := range s.points {
		if p.Type == TypeCharger && math.Hypot(p.X-s.pose.X, p.Y-s.pose.Y) <= chargerRadius {
			return true
		}
	}
	return false
}

// moving reports whether the robot is driving or about to.
func (s *Sim) movingLocked() bool {
	return s.cur != nil && !s.cur.terminal()
}

func (s *Sim) elapsed(now time.Time) time.Duration { return now.Sub(s.start) }
