// Package fake is a simulated robot for development and tests: moves take
// time proportional to distance and then succeed, so the whole trip flow
// can run without hardware.
package fake

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// Speed is how fast the simulated robot drives, in metres per second.
const Speed = 0.8

// MinMove keeps short moves visible on screen.
const MinMove = 3 * time.Second

type Driver struct {
	clock  clock.Clock
	points []robot.Point

	mu     sync.Mutex
	pose   robot.Pose
	seq    int
	moves  map[string]*move
	cur    string
	faults []robot.Fault
}

type move struct {
	m        robot.Move
	from     robot.Pose
	start    time.Time
	duration time.Duration
}

// New creates a fake robot standing on the first charger of points.
func New(clk clock.Clock, points []robot.Point) *Driver {
	d := &Driver{clock: clk, points: points, moves: map[string]*move{}}
	for _, p := range points {
		if p.Kind == robot.PointCharger {
			d.pose = p.Pose
			break
		}
	}
	return d
}

// Point ids of DemoPoints.
const (
	ChargerPointID = "fake-charger"
	KitchenPointID = "fake-kitchen"
)

// TablePointID is the id of table point "T<n>" in DemoPoints.
func TablePointID(n int) string { return "fake-t" + strconv.Itoa(n) }

// DemoPoints is a small restaurant floor: a kitchen, a charger and n tables
// named "T1".."Tn" in two rows.
func DemoPoints(n int) []robot.Point {
	ps := []robot.Point{
		{ID: ChargerPointID, Name: "Charger", Kind: robot.PointCharger, VendorType: 9, MapID: "fake", Pose: robot.Pose{X: 0, Y: 0, Yaw: math.Pi}},
		{ID: KitchenPointID, Name: "Kitchen", Kind: robot.PointDelivery, VendorType: 11, MapID: "fake", Pose: robot.Pose{X: -2, Y: 1}},
	}
	for i := 1; i <= n; i++ {
		row, col := (i-1)/7, (i-1)%7
		ps = append(ps, robot.Point{
			ID: TablePointID(i), Name: "T" + strconv.Itoa(i), Kind: robot.PointDelivery, VendorType: 11, MapID: "fake",
			Pose: robot.Pose{X: 2 + float64(col)*2.5, Y: 3 + float64(row)*4, Yaw: math.Pi / 2},
		})
	}
	return ps
}

func (d *Driver) Status(context.Context) (robot.Status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pose := d.poseLocked()
	moving := d.moves[d.cur] != nil && !d.moves[d.cur].m.State.Terminal()
	return robot.Status{
		Online: true, BatteryPct: 87, Charging: !moving && d.atChargerLocked(pose),
		Pose: &pose, Faults: d.faults, Detail: "simulated robot", CheckedAt: d.clock.Now(),
	}, nil
}

// SetFaults makes Status report faults until they are set again; moves
// still run, as the fake only plays the report.
func (d *Driver) SetFaults(fs ...robot.Fault) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.faults = fs
}

func (d *Driver) Points(context.Context) (robot.Map, []robot.Point, error) {
	return robot.Map{ID: "fake", Name: "Demo floor"}, d.points, nil
}

func (d *Driver) StartMove(_ context.Context, req robot.MoveRequest) (robot.Move, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	from := d.poseLocked()
	if cur := d.moves[d.cur]; cur != nil && !cur.m.State.Terminal() {
		cur.m.State = robot.MoveCancelled // a new move replaces the running one, as on the real robot
	}
	d.seq++
	id := strconv.Itoa(d.seq)
	dist := math.Hypot(req.Point.Pose.X-from.X, req.Point.Pose.Y-from.Y)
	dur := time.Duration(dist / Speed * float64(time.Second))
	if dur < MinMove {
		dur = MinMove
	}
	mv := &move{
		m:    robot.Move{ID: id, State: robot.MoveRunning, Target: req.Point.Pose, UpdatedAt: d.clock.Now()},
		from: from, start: d.clock.Now(), duration: dur,
	}
	d.moves[id] = mv
	d.cur = id
	return mv.m, nil
}

func (d *Driver) GetMove(_ context.Context, id string) (robot.Move, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	mv := d.moves[id]
	if mv == nil {
		return robot.Move{}, fmt.Errorf("fake: move %s: %w", id, robot.ErrMoveNotFound)
	}
	d.advanceLocked(mv)
	return mv.m, nil
}

func (d *Driver) CancelMove(_ context.Context, id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	mv := d.moves[id]
	if mv == nil {
		return fmt.Errorf("fake: move %s: %w", id, robot.ErrMoveNotFound)
	}
	d.advanceLocked(mv)
	if !mv.m.State.Terminal() {
		d.pose = d.interpolate(mv)
		mv.m.State = robot.MoveCancelled
		mv.m.UpdatedAt = d.clock.Now()
	}
	return nil
}

func (d *Driver) CurrentMove(context.Context) (robot.Move, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	mv := d.moves[d.cur]
	if mv == nil {
		return robot.Move{}, false, nil
	}
	d.advanceLocked(mv)
	return mv.m, !mv.m.State.Terminal(), nil
}

func (d *Driver) advanceLocked(mv *move) {
	if mv.m.State.Terminal() {
		return
	}
	if d.clock.Now().Sub(mv.start) >= mv.duration {
		mv.m.State = robot.MoveSucceeded
		mv.m.UpdatedAt = d.clock.Now()
		d.pose = mv.m.Target
	}
}

func (d *Driver) poseLocked() robot.Pose {
	mv := d.moves[d.cur]
	if mv == nil {
		return d.pose
	}
	d.advanceLocked(mv)
	if mv.m.State.Terminal() {
		return d.pose
	}
	return d.interpolate(mv)
}

func (d *Driver) interpolate(mv *move) robot.Pose {
	f := float64(d.clock.Now().Sub(mv.start)) / float64(mv.duration)
	f = math.Max(0, math.Min(1, f))
	return robot.Pose{
		X:   mv.from.X + (mv.m.Target.X-mv.from.X)*f,
		Y:   mv.from.Y + (mv.m.Target.Y-mv.from.Y)*f,
		Yaw: mv.m.Target.Yaw,
	}
}

func (d *Driver) atChargerLocked(p robot.Pose) bool {
	for _, c := range d.points {
		if c.Kind == robot.PointCharger && math.Hypot(c.Pose.X-p.X, c.Pose.Y-p.Y) < 0.3 {
			return true
		}
	}
	return false
}

var _ robot.Driver = (*Driver)(nil)
