package sim_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/local"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/sim"
)

type rig struct {
	t     *testing.T
	ctx   context.Context
	clock *clock.Manual
	trace *sim.Trace
	url   string
	d     *local.Driver
}

// start serves a simulated robot replaying trace and points the real LAN
// driver at it.
func start(t *testing.T, trace string) *rig {
	t.Helper()
	tr, err := sim.LoadTrace(trace)
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewManual(time.Date(2026, 10, 26, 10, 45, 0, 0, time.UTC))
	srv := httptest.NewServer(sim.New(sim.Config{Trace: tr, Clock: clk}).Handler())
	t.Cleanup(srv.Close)
	d, err := local.NewDriver(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, ctx: context.Background(), clock: clk, trace: tr, url: srv.URL, d: d}
}

func (r *rig) status() robot.Status {
	r.t.Helper()
	st, err := r.d.Status(r.ctx)
	if err != nil {
		r.t.Fatalf("status: %v", err)
	}
	return st
}

func (r *rig) point(name string) robot.Point {
	r.t.Helper()
	_, ps, err := r.d.Points(r.ctx)
	if err != nil {
		r.t.Fatalf("points: %v", err)
	}
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	r.t.Fatalf("no point %q", name)
	return robot.Point{}
}

func (r *rig) move(id string) robot.Move {
	r.t.Helper()
	mv, err := r.d.GetMove(r.ctx, id)
	if err != nil {
		r.t.Fatalf("get move %s: %v", id, err)
	}
	return mv
}

func (r *rig) post(path, body string) {
	r.t.Helper()
	res, err := http.Post(r.url+path, "application/json", strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		r.t.Fatalf("POST %s: %s", path, res.Status)
	}
}

func near(p *robot.Pose, x, y float64) bool {
	return p != nil && math.Hypot(p.X-x, p.Y-y) < 0.05
}

func codes(fs []robot.Fault) []robot.FaultCode {
	var out []robot.FaultCode
	for _, f := range fs {
		out = append(out, f.Code)
	}
	return out
}

// TestDriverOnRecordedRobot runs the LAN driver against the healthy robot
// recorded on its charger: status, map, a delivery move, docking, cancel.
func TestDriverOnRecordedRobot(t *testing.T) {
	r := start(t, "charger-ok")

	st := r.status()
	if !st.CanMove() || st.BatteryPct != 100 || !st.Charging || !near(st.Pose, 1.19, 3.4925) {
		t.Fatalf("docked robot as recorded: %+v", st)
	}

	m, ps, err := r.d.Points(r.ctx)
	if err != nil || m.ID != "26" || m.Name != "Floor1" || len(ps) != 11 {
		t.Fatalf("map %+v with %d points: %v", m, len(ps), err)
	}
	kinds := map[string]robot.PointKind{}
	for _, p := range ps {
		kinds[p.Name] = p.Kind
	}
	if kinds["D"] != robot.PointDelivery || kinds["Charging pile 1046I"] != robot.PointCharger || kinds["Shelve 1"] != robot.PointRack {
		t.Fatalf("point kinds: %v", kinds)
	}

	// The robot's last move on record was CarPad's, not ours.
	if prev := r.move("1183"); !prev.External || prev.State != robot.MoveSucceeded {
		t.Fatalf("recorded recharge move: %+v", prev)
	}

	d := r.point("D")
	mv, err := r.d.StartMove(r.ctx, robot.MoveRequest{Point: d})
	if err != nil || mv.ID != "1184" {
		t.Fatalf("start move: %+v, %v", mv, err)
	}
	if got := r.move(mv.ID).State; got != robot.MovePending {
		t.Fatalf("a new move plans first: %s", got)
	}
	r.clock.Advance(2 * time.Second)
	cur, active, err := r.d.CurrentMove(r.ctx)
	if err != nil || !active || cur.ID != mv.ID || cur.External || cur.State != robot.MoveRunning ||
		!near(&cur.Target, d.Pose.X, d.Pose.Y) {
		t.Fatalf("current move should be ours, running, aimed at D: %+v, %v, %v", cur, active, err)
	}
	if st := r.status(); st.Charging {
		t.Fatalf("a robot off its charger is not charging: %+v", st)
	}

	r.clock.Advance(time.Minute)
	if got := r.move(mv.ID).State; got != robot.MoveSucceeded {
		t.Fatalf("move to D = %s, want succeeded", got)
	}
	if st := r.status(); !near(st.Pose, d.Pose.X, d.Pose.Y) {
		t.Fatalf("robot should stand at D: %+v", st.Pose)
	}

	home, err := r.d.StartMove(r.ctx, robot.MoveRequest{Point: r.point("Charging pile 1046I"), Dock: true})
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Minute)
	if got := r.move(home.ID).State; got != robot.MoveSucceeded {
		t.Fatalf("dock = %s, want succeeded", got)
	}
	if st := r.status(); !st.Charging || !near(st.Pose, 1.185, 3.419) {
		t.Fatalf("robot should be docked where it was recorded: %+v", st)
	}

	a, err := r.d.StartMove(r.ctx, robot.MoveRequest{Point: r.point("A")})
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(3 * time.Second)
	if err := r.d.CancelMove(r.ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.move(a.ID).State; got != robot.MoveCancelled {
		t.Fatalf("cancelled move = %s", got)
	}
}

// TestDriverSeesRecordedMotorFault replays the robot as found on the dock:
// motors disconnected, then switched to remote control. Neither may get a
// trip, and a move sent anyway is accepted but goes nowhere.
func TestDriverSeesRecordedMotorFault(t *testing.T) {
	r := start(t, "charger-motor-fault")

	st := r.status()
	if st.CanMove() || len(st.Faults) != 1 || st.Faults[0].Code != robot.FaultDrive || !strings.Contains(st.Faults[0].Detail, "DISCONNECT_ERROR") {
		t.Fatalf("motor fault from the trace: %+v", st.Faults)
	}

	mv, err := r.d.StartMove(r.ctx, robot.MoveRequest{Point: r.point("D")})
	if err != nil {
		t.Fatalf("the robot accepts the move: %v", err)
	}

	var remoteAt time.Duration
	for _, f := range r.trace.Frames {
		if f.Topic == "/wheel_state" && strings.Contains(string(f.Raw), `"remote"`) {
			remoteAt = f.At
		}
	}
	r.clock.Advance(remoteAt)
	got := codes(r.status().Faults)
	if len(got) != 2 || got[0] != robot.FaultManualControl || got[1] != robot.FaultDrive {
		t.Fatalf("after the switch to remote: %v", got)
	}
	if m := r.move(mv.ID); m.State.Terminal() || m.State == robot.MoveSucceeded {
		t.Fatalf("a faulted robot does not drive: %+v", m)
	}
	if st := r.status(); !near(st.Pose, 1.1925, 3.5) {
		t.Fatalf("robot should not have moved: %+v", st.Pose)
	}
}

// TestOverridesRehearseFaults covers faults no trace has yet.
func TestOverridesRehearseFaults(t *testing.T) {
	r := start(t, "charger-ok")

	r.post("/_sim/state", `{"emergency_stop": true, "position_lost": true}`)
	if got := codes(r.status().Faults); len(got) != 2 || got[0] != robot.FaultEmergencyStop || got[1] != robot.FaultPositionLost {
		t.Fatalf("faults: %v", got)
	}
	r.post("/_sim/state", `{"reset": true}`)
	if st := r.status(); !st.CanMove() {
		t.Fatalf("after reset: %+v", st.Faults)
	}

	mv, err := r.d.StartMove(r.ctx, robot.MoveRequest{Point: r.point("C")})
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(3 * time.Second)
	r.post("/_sim/fail", `{"code": 15}`)
	if m := r.move(mv.ID); m.State != robot.MoveFailed || m.FailCode != 15 || !strings.HasPrefix(m.FailReason, "MoveTimeout") {
		t.Fatalf("failed move: %+v", m)
	}
}

func TestParseTraceTiming(t *testing.T) {
	tr, err := sim.LoadTrace("charger-ok")
	if err != nil {
		t.Fatal(err)
	}
	// 40 battery ticks, one second apart (secs 1792993526…565)
	if tr.Length != 40*time.Second {
		t.Fatalf("length = %s", tr.Length)
	}

	tr, err = sim.ParseTrace("rx", strings.NewReader(
		`{"enabled_topics": ["/alerts"]}`+"\n"+
			`{"topic": "/alerts", "alerts": [], "_rx": 100.0}`+"\n"+
			`{"topic": "/tracked_pose", "pos": [1, 2], "ori": 0, "_rx": 102.5}`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Frames) != 2 || tr.Frames[1].At != 2500*time.Millisecond || strings.Contains(string(tr.Frames[1].Raw), "_rx") {
		t.Fatalf("frames: %+v", tr.Frames)
	}
}
