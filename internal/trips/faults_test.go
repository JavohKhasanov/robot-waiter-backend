package trips_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/sim"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/fake"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

func (f *fixture) fakeDriver() *fake.Driver {
	f.t.Helper()
	d, err := f.robots.Driver(f.robot)
	if err != nil {
		f.t.Fatal(err)
	}
	return d.(*fake.Driver)
}

// problems returns the trip.problem payloads recorded for a trip.
func (f *fixture) problems(tripID uuid.UUID) []map[string]any {
	f.t.Helper()
	evs, err := f.store.Q().ListAggregateEvents(f.ctx, dbq.ListAggregateEventsParams{AggregateType: events.AggregateTrip, AggregateID: tripID})
	if err != nil {
		f.t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range evs {
		if e.Type != events.TripProblem {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// TestRobotFaultHoldsTrip: a robot whose wheels report a fault is not sent
// anywhere (docs/03, field test). A trip already out waits for the fault
// to clear without spending attempts, and the kitchen is told once.
func TestRobotFaultHoldsTrip(t *testing.T) {
	f := setup(t)
	d := f.fakeDriver()
	motor := robot.Fault{Code: robot.FaultDrive, Detail: "Amps left: BIT[15](DISCONNECT_ERROR)"}

	d.SetFaults(motor)
	_, err := f.robots.Errand(f.ctx, f.robot, fake.KitchenPointID)
	wantCode(t, err, "robot_fault")

	o := f.readyOrder(3)
	tr, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: o.ID, Tray: 1}}, cook)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ConfirmLoading(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Dispatch(f.ctx, f.RestaurantID, tr.ID, cook)
	wantCode(t, err, "robot_fault")
	if got := f.orderStatus(o.ID); got != orders.StatusLoaded {
		t.Fatalf("a refused dispatch changes nothing: order %s", got)
	}

	d.SetFaults()
	f.clock.Advance(6 * time.Second) // past the status cache
	if _, err := f.svc.Dispatch(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatalf("dispatch once the fault cleared: %v", err)
	}

	// Someone presses the emergency stop before the robot sets off.
	d.SetFaults(robot.Fault{Code: robot.FaultEmergencyStop})
	tr = f.run(6 * time.Second)
	tr = f.run(time.Minute)
	if st := tr.Stops[0]; st.Status != trips.StopPending || st.Attempts != 0 {
		t.Fatalf("held stop: %s after %d attempts", st.Status, st.Attempts)
	}
	ps := f.problems(tr.ID)
	if len(ps) != 1 || ps[0]["fault"] != "emergency_stop" || ps[0]["retrying"] != true {
		t.Fatalf("the kitchen should be told once: %v", ps)
	}
	errs, err := journal.NewService(f.store).Errors(f.ctx, f.RestaurantID, 0)
	if err != nil || len(errs) != 1 || errs[0].Code != events.TripProblem || errs[0].TripID == nil || *errs[0].TripID != tr.ID ||
		!strings.Contains(errs[0].Message, "emergency_stop") {
		t.Fatalf("the error journal should hold the problem: %+v, %v", errs, err)
	}

	d.SetFaults()
	tr = f.run(6 * time.Second)
	if st := tr.Stops[0]; st.Status != trips.StopMoving || st.Attempts != 1 {
		t.Fatalf("after the fault cleared: %s, attempt %d", st.Status, st.Attempts)
	}
}

// TestTripOverLANWithRecordedRobot runs a whole trip through the real LAN
// driver against the simulated demo robot: its Floor1 map, the telemetry
// recorded on its charger, moves over HTTP and state over WebSocket.
func TestTripOverLANWithRecordedRobot(t *testing.T) {
	f := setup(t)
	tr0, err := sim.LoadTrace(sim.DefaultTrace)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sim.New(sim.Config{Trace: tr0, Clock: f.clock}).Handler())
	t.Cleanup(srv.Close)

	id, addr := uuid.New(), srv.URL
	if _, err := f.store.Q().UpsertRobot(f.ctx, dbq.UpsertRobotParams{
		ID: id, RestaurantID: f.RestaurantID, Name: "Mars", Driver: robots.DriverAutoxingLocal, Address: &addr, Trays: 4,
	}); err != nil {
		t.Fatal(err)
	}
	if f.robot, err = f.robots.Get(f.ctx, f.RestaurantID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.robots.SyncPoints(f.ctx, f.robot); err != nil {
		t.Fatalf("sync points: %v", err)
	}
	pid := map[string]string{}
	for _, p := range sim.Floor1Points() {
		pid[p.Name] = p.ID
	}
	kitchen, home := pid["B"], pid["Charging pile 1046I"]
	if err := f.store.Q().SetRobotRoutePoints(f.ctx, dbq.SetRobotRoutePointsParams{RestaurantID: f.RestaurantID, ID: id, KitchenPointID: &kitchen, HomePointID: &home}); err != nil {
		t.Fatal(err)
	}
	for n, name := range map[int]string{3: "D", 5: "C", 7: "A"} {
		p := pid[name]
		if _, err := f.store.Q().SetTablePoint(f.ctx, dbq.SetTablePointParams{RestaurantID: f.RestaurantID, Number: int32(n), RobotPointID: &p}); err != nil {
			t.Fatal(err)
		}
	}
	if f.robot, err = f.robots.Get(f.ctx, f.RestaurantID, id); err != nil {
		t.Fatal(err)
	}
	f.screen.RobotID = &id

	a, b := f.readyOrder(7), f.readyOrder(3)
	tr := f.loadAndSend(trips.Assignment{OrderID: a.ID, Tray: 1}, trips.Assignment{OrderID: b.ID, Tray: 2})
	if len(tr.Stops) != 2 || tr.Stops[0].TableNumber != 7 || tr.Stops[1].TableNumber != 3 {
		t.Fatalf("from the kitchen (B) table 7 at A is nearer than table 3 at D: %+v", tr.Stops)
	}

	for i, st := range tr.Stops {
		tr = f.run(0)
		if tr.Stops[i].Status != trips.StopMoving {
			t.Fatalf("stop %d (table %d) = %s, want moving", i, st.TableNumber, tr.Stops[i].Status)
		}
		tr = f.run(time.Minute)
		if tr.Stops[i].Status != trips.StopArrived {
			t.Fatalf("stop %d (table %d) = %s, want arrived", i, st.TableNumber, tr.Stops[i].Status)
		}
		if _, err := f.svc.CompleteHandover(f.ctx, f.screen, tr.Stops[i].ID); err != nil {
			t.Fatalf("handover at table %d: %v", st.TableNumber, err)
		}
	}
	tr = f.run(0) // send it home
	if tr = f.run(time.Minute); tr.Status != trips.StatusCompleted {
		t.Fatalf("trip = %s (%v), want completed", tr.Status, tr.Failure)
	}
	if st := f.robots.Status(f.ctx, f.robot); !st.Charging || !st.CanMove() {
		t.Fatalf("robot should be docked and healthy: %+v", st)
	}
	for _, o := range []uuid.UUID{a.ID, b.ID} {
		if got := f.orderStatus(o); got != orders.StatusDelivered {
			t.Fatalf("order %s = %s", o, got)
		}
	}
}
