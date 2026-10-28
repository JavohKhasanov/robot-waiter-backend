package trips_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/dbtest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/fake"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

func (f *fixture) calls() *calls.Service {
	return calls.NewService(f.store, f.robots, f.clock, slog.New(slog.DiscardHandler))
}

func (f *fixture) qrCode(table int) string {
	f.t.Helper()
	token := calls.NewToken()
	if _, err := f.store.Q().SetTableCallToken(f.ctx, dbq.SetTableCallTokenParams{RestaurantID: f.RestaurantID, ID: f.tables[table], CallToken: &token}); err != nil {
		f.t.Fatal(err)
	}
	return token
}

func (f *fixture) call(cs *calls.Service, id calls.Call) calls.Call {
	f.t.Helper()
	c, err := cs.Get(f.ctx, f.RestaurantID, id.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

// TestCallFromQR: a guest scans table 7's code, the free robot goes there,
// waits while they order on its screen, then goes home.
func TestCallFromQR(t *testing.T) {
	f := setup(t)
	cs := f.calls()
	code := f.qrCode(7)

	c, err := cs.CallFromQR(f.ctx, code, "203.0.113.9")
	if err != nil || c.Status != calls.Waiting || c.TableNumber != 7 {
		t.Fatalf("call: %+v, %v", c, err)
	}
	if again, err := cs.CallFromQR(f.ctx, code, "203.0.113.9"); err != nil || again.ID != c.ID {
		t.Fatalf("scanning again keeps the one call: %+v, %v", again, err)
	}
	if _, err := cs.CallFromQR(f.ctx, "not-a-code", "203.0.113.9"); err == nil {
		t.Fatal("an unknown code calls a robot")
	}

	cs.Tick(f.ctx)
	if c = f.call(cs, c); c.Status != calls.Sent || c.RobotID == nil || *c.RobotID != f.robot.ID {
		t.Fatalf("the free robot is sent: %+v", c)
	}
	// Busy at the table: the kitchen cannot load it meanwhile.
	o := f.readyOrder(3)
	_, err = f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: o.ID, Tray: 1}}, cook)
	wantCode(t, err, "robot_on_call")

	f.clock.Advance(time.Minute)
	cs.Tick(f.ctx)
	if c = f.call(cs, c); c.Status != calls.Arrived || c.LeaveAt == nil {
		t.Fatalf("arrived: %+v", c)
	}
	screen := auth.Device{ID: f.screen.ID, RestaurantID: f.RestaurantID, RobotID: &f.robot.ID}
	if rc, err := cs.ForRobot(f.ctx, f.RestaurantID, f.robot.ID); err != nil || rc == nil || rc.TableNumber != 7 {
		t.Fatalf("the robot's screen shows table 7: %+v, %v", rc, err)
	}

	// The guest orders; the robot leaves a little later.
	if err := cs.OrderPlaced(f.ctx, screen, f.tables[7]); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(calls.AfterOrder - time.Second)
	cs.Tick(f.ctx)
	if c = f.call(cs, c); c.Status != calls.Arrived {
		t.Fatalf("stays to show the order: %+v", c)
	}
	f.clock.Advance(2 * time.Second)
	cs.Tick(f.ctx)
	if c = f.call(cs, c); c.Status != calls.Done {
		t.Fatalf("done after the order: %+v", c)
	}
	var home robot.Pose
	for _, p := range fake.DemoPoints(14) {
		if p.ID == fake.ChargerPointID {
			home = p.Pose
		}
	}
	mv, ok, err := f.fakeDriver().CurrentMove(f.ctx)
	if err != nil || !ok || mv.Target != home {
		t.Fatalf("the robot heads home: %+v %v %v", mv, ok, err)
	}

	// Calling straight again waits a minute; then it works, and the guest
	// can take it back.
	if _, err := cs.CallFromQR(f.ctx, code, "203.0.113.9"); err == nil {
		t.Fatal("no pause between two calls of one table")
	}
	f.clock.Advance(calls.Cooldown + time.Second)
	c2, err := cs.CallFromQR(f.ctx, code, "203.0.113.9")
	if err != nil || c2.ID == c.ID {
		t.Fatalf("second call: %+v, %v", c2, err)
	}
	if err := cs.CancelFromQR(f.ctx, code); err != nil {
		t.Fatal(err)
	}
	if c2 = f.call(cs, c2); c2.Status != calls.Cancelled {
		t.Fatalf("cancelled: %+v", c2)
	}
}

// TestCallWaitsForAFreeRobot: no robot is free while it is on a trip; the
// call waits, and gives up after calls.GiveUp.
func TestCallWaitsForAFreeRobot(t *testing.T) {
	f := setup(t)
	cs := f.calls()
	o := f.readyOrder(3)
	if _, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: o.ID, Tray: 1}}, cook); err != nil {
		t.Fatal(err)
	}
	c, err := cs.CallFromQR(f.ctx, f.qrCode(7), "203.0.113.9")
	if err != nil {
		t.Fatal(err)
	}
	cs.Tick(f.ctx)
	if c = f.call(cs, c); c.Status != calls.Waiting {
		t.Fatalf("the only robot is loading a trip: %+v", c)
	}
	f.clock.Advance(calls.GiveUp + time.Second)
	cs.Tick(f.ctx)
	if c = f.call(cs, c); c.Status != calls.Failed || c.Failure == "" {
		t.Fatalf("gives up: %+v", c)
	}
}

// TestStaffSendRobotToTable: the kitchen sends a robot to a table itself,
// and sending it elsewhere ends that call.
func TestStaffSendRobotToTable(t *testing.T) {
	f := setup(t)
	cs := f.calls()
	st := auth.Staff{UserID: dbtest.SeedUser(t, f.store, f.RestaurantID, "oshpaz", "cook", "pw-pw-pw-pw"), RestaurantID: f.RestaurantID, Role: auth.RoleCook}
	c, err := cs.Send(f.ctx, st, f.robot.ID, f.tables[5])
	if err != nil || c.Status != calls.Sent || c.Source != calls.SourceStaff {
		t.Fatalf("send: %+v, %v", c, err)
	}
	if _, err := cs.Send(f.ctx, st, f.robot.ID, f.tables[3]); err == nil {
		t.Fatal("one robot answers two calls")
	}
	if err := cs.CancelForRobot(f.ctx, f.RestaurantID, f.robot.ID, cook); err != nil {
		t.Fatal(err)
	}
	if c = f.call(cs, c); c.Status != calls.Cancelled {
		t.Fatalf("sending it elsewhere ends the call: %+v", c)
	}
}

// TestOneRobotPerTable: while one robot's trip still goes to table 3, a
// second robot is not given a trip to table 3; another table is fine.
func TestOneRobotPerTable(t *testing.T) {
	f := setup(t)
	second := uuid.New()
	err := f.store.InTx(f.ctx, func(q *dbq.Queries) error {
		if _, err := q.UpsertRobot(f.ctx, dbq.UpsertRobotParams{ID: second, RestaurantID: f.RestaurantID, Name: "Mars", Driver: robots.DriverFake, Trays: 4}); err != nil {
			return err
		}
		for _, p := range fake.DemoPoints(14) {
			if err := q.InsertRobotPoint(f.ctx, dbq.InsertRobotPointParams{
				RobotID: second, PointID: p.ID, Name: p.Name, Kind: string(p.Kind), MapID: p.MapID, X: p.Pose.X, Y: p.Pose.Y, Yaw: p.Pose.Yaw,
			}); err != nil {
				return err
			}
		}
		kitchen, home := fake.KitchenPointID, fake.ChargerPointID
		return q.SetRobotRoutePoints(f.ctx, dbq.SetRobotRoutePointsParams{RestaurantID: f.RestaurantID, ID: second, KitchenPointID: &kitchen, HomePointID: &home})
	})
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := f.readyOrder(3), f.readyOrder(3), f.readyOrder(5)
	if _, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: a.ID, Tray: 1}}, cook); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Create(f.ctx, f.r, second, []trips.Assignment{{OrderID: b.ID, Tray: 1}}, cook)
	wantCode(t, err, "table_has_trip")
	if _, err := f.svc.Create(f.ctx, f.r, second, []trips.Assignment{{OrderID: c.ID, Tray: 1}}, cook); err != nil {
		t.Fatalf("another table: %v", err)
	}
}
