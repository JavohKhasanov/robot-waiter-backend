package trips_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/dbtest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/fake"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

var cook = events.Actor{Type: events.ActorStaff}

type fixture struct {
	dbtest.Fixture
	t      *testing.T
	ctx    context.Context
	store  *db.Store
	clock  *clock.Manual
	r      restaurant.Restaurant
	orders *orders.Service
	robots *robots.Service
	svc    *trips.Service
	runner *trips.Runner
	robot  robots.Robot
	tables map[int]uuid.UUID // by number
	screen auth.Device
}

// setup builds a restaurant with tables 3, 5 and 7 and a simulated robot
// whose points T3, T5, T7 stand at those tables.
func setup(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	store := dbtest.New(t)
	f := &fixture{
		Fixture: dbtest.Seed(t, store), t: t, ctx: ctx, store: store,
		clock: clock.NewManual(time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)),
	}
	f.tables = map[int]uuid.UUID{7: f.Table, 3: uuid.New(), 5: uuid.New()}
	robotID := uuid.New()
	err := store.InTx(ctx, func(q *dbq.Queries) error {
		for _, n := range []int{3, 5} {
			if err := q.UpsertTable(ctx, dbq.UpsertTableParams{ID: f.tables[n], RestaurantID: f.RestaurantID, Number: int32(n), Name: i18n.Text{"uz": "Zal"}}); err != nil {
				return err
			}
		}
		if _, err := q.UpsertRobot(ctx, dbq.UpsertRobotParams{ID: robotID, RestaurantID: f.RestaurantID, Name: "Sim", Driver: robots.DriverFake, Trays: 4}); err != nil {
			return err
		}
		for _, p := range fake.DemoPoints(14) {
			if err := q.InsertRobotPoint(ctx, dbq.InsertRobotPointParams{
				RobotID: robotID, PointID: p.ID, Name: p.Name, Kind: string(p.Kind), MapID: p.MapID, X: p.Pose.X, Y: p.Pose.Y, Yaw: p.Pose.Yaw,
			}); err != nil {
				return err
			}
		}
		kitchen, home := fake.KitchenPointID, fake.ChargerPointID
		if err := q.SetRobotRoutePoints(ctx, dbq.SetRobotRoutePointsParams{RestaurantID: f.RestaurantID, ID: robotID, KitchenPointID: &kitchen, HomePointID: &home}); err != nil {
			return err
		}
		for n := range f.tables {
			p := fake.TablePointID(n)
			if _, err := q.SetTablePoint(ctx, dbq.SetTablePointParams{RestaurantID: f.RestaurantID, Number: int32(n), RobotPointID: &p}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	rest := restaurant.NewService(store)
	if f.r, err = rest.Current(ctx); err != nil {
		t.Fatalf("setup: restaurant: %v", err)
	}
	f.orders = orders.NewService(store, f.clock)
	f.robots = robots.NewService(store, f.clock)
	f.svc = trips.NewService(store, f.orders, f.robots, rest, f.clock)
	f.runner = trips.NewRunner(f.svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if f.robot, err = f.robots.Get(ctx, f.RestaurantID, robotID); err != nil {
		t.Fatalf("setup: robot: %v", err)
	}
	f.screen = auth.Device{ID: uuid.New(), RestaurantID: f.RestaurantID, RobotID: &robotID}
	return f
}

// readyOrder places an order at a table and cooks it.
func (f *fixture) readyOrder(table int) orders.Order {
	f.t.Helper()
	o, _, err := f.orders.Create(f.ctx, f.r, orders.CreateInput{
		TableID: f.tables[table], Locale: "uz", IdempotencyKey: uuid.NewString(),
		Items: []orders.CreateItem{{DishID: f.Plov, Quantity: 1}},
	})
	if err != nil {
		f.t.Fatalf("create order: %v", err)
	}
	for _, step := range []func(context.Context, uuid.UUID, uuid.UUID, events.Actor) (orders.Order, error){
		f.orders.Accept, f.orders.StartCooking, f.orders.MarkReady,
	} {
		if o, err = step(f.ctx, f.RestaurantID, o.ID, cook); err != nil {
			f.t.Fatalf("cook order: %v", err)
		}
	}
	return o
}

// run lets time pass and the runner catch up with it.
func (f *fixture) run(d time.Duration) trips.Trip {
	f.t.Helper()
	f.clock.Advance(d)
	for range 8 {
		f.runner.Tick(f.ctx)
	}
	return f.current()
}

func (f *fixture) current() trips.Trip {
	f.t.Helper()
	list, err := f.svc.Recent(f.ctx, f.RestaurantID)
	if err != nil || len(list) == 0 {
		f.t.Fatalf("recent trips: %v (%d)", err, len(list))
	}
	return list[0]
}

func (f *fixture) orderStatus(id uuid.UUID) orders.Status {
	f.t.Helper()
	o, err := f.orders.Get(f.ctx, f.RestaurantID, id)
	if err != nil {
		f.t.Fatalf("get order: %v", err)
	}
	return o.Status
}

func (f *fixture) loadAndSend(as ...trips.Assignment) trips.Trip {
	f.t.Helper()
	tr, err := f.svc.Create(f.ctx, f.r, f.robot.ID, as, cook)
	if err != nil {
		f.t.Fatalf("create trip: %v", err)
	}
	if _, err := f.svc.ConfirmLoading(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		f.t.Fatalf("confirm loading: %v", err)
	}
	if tr, err = f.svc.Dispatch(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		f.t.Fatalf("dispatch: %v", err)
	}
	return tr
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok || ae.Code != code {
		t.Fatalf("want error %s, got %v", code, err)
	}
}

// TestTripDeliversTwoTablesAndReturnsHome is the acceptance run (TZ 9):
// two orders for two tables in one trip, each on its own tray, the robot
// refuses to move before the loading is confirmed, a wrong tray is caught
// and logged, a guest who never comes is timed out, and the robot docks.
func TestTripDeliversTwoTablesAndReturnsHome(t *testing.T) {
	f := setup(t)
	far, near := f.readyOrder(7), f.readyOrder(3)

	tr, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: far.ID, Tray: 1}, {OrderID: near.ID, Tray: 2}}, cook)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(tr.Stops) != 2 || tr.Stops[0].TableNumber != 3 || tr.Stops[1].TableNumber != 7 {
		t.Fatalf("stops should go nearest first (3, then 7): %+v", tr.Stops)
	}
	_, err = f.svc.Dispatch(f.ctx, f.RestaurantID, tr.ID, cook)
	wantCode(t, err, "loading_not_confirmed")

	if _, err := f.svc.ConfirmLoading(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if got := f.orderStatus(far.ID); got != orders.StatusLoaded {
		t.Fatalf("order after loading = %s, want loaded", got)
	}
	if _, err := f.svc.Dispatch(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	tr = f.run(0)
	if tr.Stops[0].Status != trips.StopMoving {
		t.Fatalf("first stop = %s, want moving", tr.Stops[0].Status)
	}
	_, err = f.svc.CheckTray(f.ctx, f.screen, 2)
	wantCode(t, err, "robot_not_at_table")

	tr = f.run(time.Minute)
	if tr.Stops[0].Status != trips.StopArrived || f.orderStatus(near.ID) != orders.StatusAtTable {
		t.Fatalf("robot should wait at table 3: stop %s, order %s", tr.Stops[0].Status, f.orderStatus(near.ID))
	}

	wrong, err := f.svc.CheckTray(f.ctx, f.screen, 1)
	if err != nil || wrong.Correct || wrong.TableNumber != 7 {
		t.Fatalf("tray 1 belongs to table 7: %+v, %v", wrong, err)
	}
	right, err := f.svc.CheckTray(f.ctx, f.screen, 2)
	if err != nil || !right.Correct || right.OrderNumber != near.Number {
		t.Fatalf("tray 2 is table 3's: %+v, %v", right, err)
	}
	if _, err := f.svc.CompleteHandover(f.ctx, f.screen, tr.Stops[0].ID); err != nil {
		t.Fatalf("handover: %v", err)
	}
	if got := f.orderStatus(near.ID); got != orders.StatusDelivered {
		t.Fatalf("handed over order = %s, want delivered", got)
	}

	tr = f.run(0)
	if *tr.CurrentStop != 1 || tr.Stops[1].Status != trips.StopMoving {
		t.Fatalf("robot should be on its way to table 7: %+v", tr)
	}
	tr = f.run(time.Minute)
	if tr.Stops[1].Status != trips.StopArrived {
		t.Fatalf("second stop = %s, want arrived", tr.Stops[1].Status)
	}
	tr = f.run(119 * time.Second)
	if tr.Stops[1].Status != trips.StopArrived {
		t.Fatalf("robot left before the handover timeout")
	}
	tr = f.run(2 * time.Second)
	if tr.Status != trips.StatusReturning || f.orderStatus(far.ID) != orders.StatusNotReceived {
		t.Fatalf("after the timeout: trip %s, order %s", tr.Status, f.orderStatus(far.ID))
	}

	tr = f.run(time.Minute)
	if tr.Status != trips.StatusCompleted || tr.FinishedAt == nil {
		t.Fatalf("trip should be completed at home: %s", tr.Status)
	}
	d, err := f.robots.Driver(f.robot)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := d.Status(f.ctx); !st.Charging {
		t.Fatalf("robot should be docked on its charger: %+v", st)
	}

	counts, err := f.store.Q().CountHandovers(f.ctx, tr.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int32{}
	for _, c := range counts {
		got[c.Result] = c.N
	}
	if got["success"] != 1 || got["wrong_tray"] != 1 || got["timeout"] != 1 {
		t.Fatalf("handover log = %v, want one of each", got)
	}
	if _, err := f.robots.Errand(f.ctx, f.robot, fake.KitchenPointID); err != nil {
		t.Fatalf("an idle robot should take errands again: %v", err)
	}
}

func TestCreateRejectsBadLoads(t *testing.T) {
	f := setup(t)
	ready := f.readyOrder(3)
	cooking, _, err := f.orders.Create(f.ctx, f.r, orders.CreateInput{
		TableID: f.tables[5], Locale: "uz", IdempotencyKey: uuid.NewString(), Items: []orders.CreateItem{{DishID: f.Tea, Quantity: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, as := range map[string][]trips.Assignment{
		"no orders":         nil,
		"tray out of range": {{OrderID: ready.ID, Tray: 5}},
		"one tray twice":    {{OrderID: ready.ID, Tray: 1}, {OrderID: cooking.ID, Tray: 1}},
		"one order twice":   {{OrderID: ready.ID, Tray: 1}, {OrderID: ready.ID, Tray: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.svc.Create(f.ctx, f.r, f.robot.ID, as, cook)
			wantCode(t, err, "validation_failed")
		})
	}
	_, err = f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: cooking.ID, Tray: 1}}, cook)
	wantCode(t, err, "orders_not_loadable")

	if _, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: ready.ID, Tray: 1}}, cook); err != nil {
		t.Fatalf("create: %v", err)
	}
	other := f.readyOrder(5)
	_, err = f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: other.ID, Tray: 2}}, cook)
	wantCode(t, err, "robot_busy")
	_, err = f.robots.Errand(f.ctx, f.robot, fake.KitchenPointID)
	wantCode(t, err, "robot_busy")
}

func TestCancelWhileLoadingPutsOrdersBack(t *testing.T) {
	f := setup(t)
	o := f.readyOrder(3)
	tr, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: o.ID, Tray: 1}}, cook)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ConfirmLoading(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.Cancel(f.ctx, f.RestaurantID, tr.ID, " ", cook)
	wantCode(t, err, "validation_failed")
	if tr, err = f.svc.Cancel(f.ctx, f.RestaurantID, tr.ID, "wrong dish", cook); err != nil {
		t.Fatal(err)
	}
	if tr.Status != trips.StatusCancelled || f.orderStatus(o.ID) != orders.StatusReady {
		t.Fatalf("trip %s, order %s; want cancelled and ready", tr.Status, f.orderStatus(o.ID))
	}
	if _, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: o.ID, Tray: 1}}, cook); err != nil {
		t.Fatalf("the order should be loadable again: %v", err)
	}
}

func TestCancelOnTheWaySendsRobotHome(t *testing.T) {
	f := setup(t)
	o := f.readyOrder(7)
	tr := f.loadAndSend(trips.Assignment{OrderID: o.ID, Tray: 1})
	f.run(0)

	tr, err := f.svc.Cancel(f.ctx, f.RestaurantID, tr.ID, "guest left", cook)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Status != trips.StatusReturning || tr.Stops[0].Status != trips.StopFailed || f.orderStatus(o.ID) != orders.StatusNotReceived {
		t.Fatalf("trip %s, stop %s, order %s", tr.Status, tr.Stops[0].Status, f.orderStatus(o.ID))
	}
	f.run(0) // the runner sends it home
	if tr = f.run(time.Minute); tr.Status != trips.StatusCompleted {
		t.Fatalf("robot should be home: %s", tr.Status)
	}
}

// TestRunnerAdoptsMoveAfterRestart: the server sent the robot off but died
// before saving the move. The next runner finds the move on the robot and
// follows it instead of sending a second one.
func TestRunnerAdoptsMoveAfterRestart(t *testing.T) {
	f := setup(t)
	o := f.readyOrder(5)
	tr := f.loadAndSend(trips.Assignment{OrderID: o.ID, Tray: 3})

	d, err := f.robots.Driver(f.robot)
	if err != nil {
		t.Fatal(err)
	}
	points, err := f.robots.Points(f.ctx, f.robot.ID)
	if err != nil {
		t.Fatal(err)
	}
	mv, err := d.StartMove(f.ctx, robot.MoveRequest{Point: points[fake.TablePointID(5)]})
	if err != nil {
		t.Fatal(err)
	}
	one := int32(1)
	if _, err := f.store.Q().UpdateTripStop(f.ctx, dbq.UpdateTripStopParams{
		ID: tr.Stops[0].ID, ExpectedStatus: string(trips.StopPending), Status: string(trips.StopStarting), Attempts: &one,
	}); err != nil {
		t.Fatal(err)
	}

	tr = f.run(0)
	if tr.Stops[0].Status != trips.StopMoving || tr.Stops[0].MoveRef != mv.ID {
		t.Fatalf("stop should follow move %s: %+v", mv.ID, tr.Stops[0])
	}
	if tr = f.run(time.Minute); tr.Stops[0].Status != trips.StopArrived {
		t.Fatalf("stop = %s, want arrived", tr.Stops[0].Status)
	}
}

// TestReorderStops: the cook sends the robot to the far table first; the
// order holds until the robot leaves and cannot change after.
func TestReorderStops(t *testing.T) {
	f := setup(t)
	far, near := f.readyOrder(7), f.readyOrder(3)
	tr, err := f.svc.Create(f.ctx, f.r, f.robot.ID, []trips.Assignment{{OrderID: far.ID, Tray: 1}, {OrderID: near.ID, Tray: 2}}, cook)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Stops[0].TableNumber != 3 {
		t.Fatalf("proposed order starts at table %d, want 3", tr.Stops[0].TableNumber)
	}
	_, err = f.svc.ReorderStops(f.ctx, f.RestaurantID, tr.ID, []uuid.UUID{tr.Stops[0].ID}, cook)
	wantCode(t, err, "validation_failed")

	tr, err = f.svc.ReorderStops(f.ctx, f.RestaurantID, tr.ID, []uuid.UUID{tr.Stops[1].ID, tr.Stops[0].ID}, cook)
	if err != nil || tr.Stops[0].TableNumber != 7 || tr.Stops[1].TableNumber != 3 {
		t.Fatalf("reordered: %+v, %v", tr.Stops, err)
	}
	if _, err := f.svc.ConfirmLoading(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Dispatch(f.ctx, f.RestaurantID, tr.ID, cook); err != nil {
		t.Fatal(err)
	}
	if tr = f.run(0); tr.Stops[0].TableNumber != 7 || tr.Stops[0].Status != trips.StopMoving {
		t.Fatalf("the robot should head to table 7 first: %+v", tr.Stops[0])
	}
	_, err = f.svc.ReorderStops(f.ctx, f.RestaurantID, tr.ID, []uuid.UUID{tr.Stops[1].ID, tr.Stops[0].ID}, cook)
	wantCode(t, err, "invalid_trip_state")
}
