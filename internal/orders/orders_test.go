package orders_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/dbtest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

var (
	tashkent  = mustLoc("Asia/Tashkent")
	morning   = time.Date(2026, 10, 26, 10, 0, 0, 0, tashkent)
	staff     = events.Actor{Type: events.ActorStaff}
	plovPrice = dbtest.PlovPrice
	teaPrice  = dbtest.TeaPrice
)

type fixture struct {
	dbtest.Fixture
	store *db.Store
	r     restaurant.Restaurant
	svc   *orders.Service
}

func setup(t *testing.T, now time.Time) fixture {
	t.Helper()
	store := dbtest.New(t)
	f := fixture{Fixture: dbtest.Seed(t, store), store: store}
	var err error
	f.r, err = restaurant.NewService(store).Current(context.Background())
	if err != nil {
		t.Fatalf("fixture: restaurant: %v", err)
	}
	f.svc = orders.NewService(store, clock.Fixed{T: now})
	return f
}

func (f fixture) input(key string) orders.CreateInput {
	return orders.CreateInput{
		TableID:        f.Table,
		Locale:         "uz",
		IdempotencyKey: key,
		Items: []orders.CreateItem{
			{DishID: f.Plov, Quantity: 2, Note: "piyozsiz"},
			{DishID: f.Tea, Quantity: 1},
		},
	}
}

func (f fixture) events(t *testing.T, orderID uuid.UUID) []string {
	t.Helper()
	rows, err := f.store.Q().ListAggregateEvents(context.Background(), dbq.ListAggregateEventsParams{
		AggregateType: events.AggregateOrder, AggregateID: orderID,
	})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Type
	}
	return out
}

func TestCreatePricesFromMenuAndNumbersDaily(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()

	o, replayed, err := f.svc.Create(ctx, f.r, f.input("key-first-0001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if replayed {
		t.Error("first create reported as replay")
	}
	if want := 2*plovPrice + teaPrice; o.Total != want {
		t.Errorf("total = %d, want %d", o.Total, want)
	}
	if o.Number != 1 || o.Status != orders.StatusNew || o.Version != 1 {
		t.Errorf("number/status/version = %d/%s/%d, want 1/new/1", o.Number, o.Status, o.Version)
	}
	if o.Table.Number != 7 || len(o.Items) != 2 || o.Items[0].Note != "piyozsiz" || o.Items[0].Name["uz"] != "Osh" {
		t.Errorf("unexpected order shape: %+v", o)
	}
	if got := f.events(t, o.ID); len(got) != 1 || got[0] != events.OrderCreated {
		t.Errorf("events = %v, want [order.created]", got)
	}

	second, _, err := f.svc.Create(ctx, f.r, f.input("key-second-002"))
	if err != nil {
		t.Fatalf("second create: %v", err)
	}
	if second.Number != 2 {
		t.Errorf("second number = %d, want 2", second.Number)
	}
}

func TestBusinessDayStartsAtConfiguredHour(t *testing.T) {
	// 02:30 on the 27th belongs to the 26th when the day starts at 04:00.
	f := setup(t, time.Date(2026, 10, 27, 2, 30, 0, 0, tashkent))
	o, _, err := f.svc.Create(context.Background(), f.r, f.input("key-night-0001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := o.BusinessDate.Format("2006-01-02"); got != "2026-10-26" {
		t.Errorf("business date = %s, want 2026-10-26", got)
	}
}

func TestCreateIsIdempotent(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()

	first, _, err := f.svc.Create(ctx, f.r, f.input("key-retry-0001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	again, replayed, err := f.svc.Create(ctx, f.r, f.input("key-retry-0001"))
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !replayed || again.ID != first.ID {
		t.Errorf("retry replayed=%v id=%s, want true %s", replayed, again.ID, first.ID)
	}

	changed := f.input("key-retry-0001")
	changed.Items[0].Quantity = 3
	_, _, err = f.svc.Create(ctx, f.r, changed)
	if e, ok := apperr.As(err); !ok || e.Code != "idempotency_key_reused" {
		t.Errorf("reused key with new body: err = %v, want idempotency_key_reused", err)
	}
	if got := f.events(t, first.ID); len(got) != 1 {
		t.Errorf("events = %v, want exactly one order.created", got)
	}
}

func TestConcurrentCreatesWithSameKeyMakeOneOrder(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()

	const n = 8
	ids := make(chan uuid.UUID, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			o, _, err := f.svc.Create(ctx, f.r, f.input("key-race-00001"))
			if err != nil {
				t.Errorf("create: %v", err)
				return
			}
			ids <- o.ID
		})
	}
	wg.Wait()
	close(ids)

	seen := map[uuid.UUID]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != 1 {
		t.Fatalf("got %d distinct orders, want 1", len(seen))
	}
	// The losers' order numbers rolled back with their transactions.
	next, _, err := f.svc.Create(ctx, f.r, f.input("key-after-race1"))
	if err != nil {
		t.Fatalf("create after race: %v", err)
	}
	if next.Number != 2 {
		t.Errorf("number after race = %d, want 2", next.Number)
	}
}

func TestCreateRejectsUnavailableDishAndBadInput(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()

	in := f.input("key-soldout-01")
	in.Items = append(in.Items, orders.CreateItem{DishID: f.SoldOut, Quantity: 1})
	_, _, err := f.svc.Create(ctx, f.r, in)
	if e, ok := apperr.As(err); !ok || e.Kind != apperr.KindValidation || e.Fields["items[2].dish_id"] == "" {
		t.Errorf("sold-out dish: err = %v, want validation on items[2].dish_id", err)
	}

	bad := f.input("short")
	bad.Items = []orders.CreateItem{{DishID: f.Plov, Quantity: 0}}
	_, _, err = f.svc.Create(ctx, f.r, bad)
	e, ok := apperr.As(err)
	if !ok || e.Fields["idempotency_key"] == "" || e.Fields["items[0].quantity"] == "" {
		t.Errorf("bad input: err = %v, want key and quantity problems", err)
	}
}

func TestRepeatedTransitionWritesOneEvent(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()
	o, _, err := f.svc.Create(ctx, f.r, f.input("key-accept-001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// Two cooks tap "accept" at the same moment, several times.
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := f.svc.Accept(ctx, f.r.ID, o.ID, staff); err != nil {
				t.Errorf("accept: %v", err)
			}
		})
	}
	wg.Wait()

	got, err := f.svc.Get(ctx, f.r.ID, o.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status != orders.StatusAccepted || got.Version != 2 {
		t.Errorf("status/version = %s/%d, want accepted/2", got.Status, got.Version)
	}
	if ev := f.events(t, o.ID); len(ev) != 2 || ev[1] != events.OrderAccepted {
		t.Errorf("events = %v, want [order.created order.accepted]", ev)
	}
	hist, err := f.store.Q().ListOrderStatusHistory(ctx, o.ID)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist) != 2 {
		t.Errorf("history rows = %d, want 2", len(hist))
	}
}

func TestItemReadyFlow(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()
	o, _, err := f.svc.Create(ctx, f.r, f.input("key-items-0001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := f.svc.Accept(ctx, f.r.ID, o.ID, staff); err != nil {
		t.Fatalf("accept: %v", err)
	}

	// First item ready on an accepted order starts cooking.
	got, err := f.svc.MarkItemReady(ctx, f.r.ID, o.ID, o.Items[0].ID, staff)
	if err != nil {
		t.Fatalf("item ready: %v", err)
	}
	if got.Status != orders.StatusCooking || got.Items[0].ReadyAt == nil {
		t.Errorf("after first item: status %s, ready_at %v", got.Status, got.Items[0].ReadyAt)
	}

	// Marking it again changes nothing.
	again, err := f.svc.MarkItemReady(ctx, f.r.ID, o.ID, o.Items[0].ID, staff)
	if err != nil || again.Version != got.Version {
		t.Errorf("repeat item ready: version %d -> %d, err %v", got.Version, again.Version, err)
	}

	// Last item makes the order ready.
	got, err = f.svc.MarkItemReady(ctx, f.r.ID, o.ID, o.Items[1].ID, staff)
	if err != nil {
		t.Fatalf("last item ready: %v", err)
	}
	if got.Status != orders.StatusReady {
		t.Errorf("after last item: status %s, want ready", got.Status)
	}

	// Undo a mistaken tap: back to cooking.
	got, err = f.svc.UnmarkItemReady(ctx, f.r.ID, o.ID, o.Items[1].ID, staff)
	if err != nil {
		t.Fatalf("unmark: %v", err)
	}
	if got.Status != orders.StatusCooking || got.Items[1].ReadyAt != nil {
		t.Errorf("after undo: status %s, ready_at %v", got.Status, got.Items[1].ReadyAt)
	}

	want := []string{
		events.OrderCreated, events.OrderAccepted, events.OrderCookingStarted, events.OrderItemReady,
		events.OrderItemReady, events.OrderReady, events.OrderItemUnready,
	}
	if ev := f.events(t, o.ID); !equal(ev, want) {
		t.Errorf("events = %v\nwant     %v", ev, want)
	}
}

// TestOneTapFromNew: the board has no "accepted" column, so starting a new
// order, ticking one of its dishes or marking it all ready accepts it in
// the same step, and the history still shows every step.
func TestOneTapFromNew(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()
	cases := []struct {
		key  string
		act  func(o orders.Order) (orders.Order, error)
		want orders.Status
		evs  []string
	}{
		{"key-onetap-start", func(o orders.Order) (orders.Order, error) {
			return f.svc.StartCooking(ctx, f.r.ID, o.ID, staff)
		}, orders.StatusCooking, []string{events.OrderCreated, events.OrderAccepted, events.OrderCookingStarted}},
		{"key-onetap-item", func(o orders.Order) (orders.Order, error) {
			return f.svc.MarkItemReady(ctx, f.r.ID, o.ID, o.Items[0].ID, staff)
		}, orders.StatusCooking, []string{events.OrderCreated, events.OrderAccepted, events.OrderCookingStarted, events.OrderItemReady}},
		{"key-onetap-ready", func(o orders.Order) (orders.Order, error) {
			return f.svc.MarkReady(ctx, f.r.ID, o.ID, staff)
		}, orders.StatusReady, []string{
			events.OrderCreated, events.OrderAccepted, events.OrderCookingStarted,
			events.OrderItemReady, events.OrderItemReady, events.OrderReady,
		}},
	}
	for _, c := range cases {
		t.Run(c.key, func(t *testing.T) {
			o, _, err := f.svc.Create(ctx, f.r, f.input(c.key))
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			got, err := c.act(o)
			if err != nil || got.Status != c.want {
				t.Fatalf("status %s, err %v; want %s", got.Status, err, c.want)
			}
			if ev := f.events(t, o.ID); !equal(ev, c.evs) {
				t.Errorf("events = %v\nwant     %v", ev, c.evs)
			}
		})
	}
}

func TestMarkReadyEmitsEveryItem(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()
	o, _, err := f.svc.Create(ctx, f.r, f.input("key-allready-1"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := f.svc.Accept(ctx, f.r.ID, o.ID, staff); err != nil {
		t.Fatalf("accept: %v", err)
	}
	got, err := f.svc.MarkReady(ctx, f.r.ID, o.ID, staff)
	if err != nil {
		t.Fatalf("mark ready: %v", err)
	}
	if got.Status != orders.StatusReady {
		t.Errorf("status %s, want ready", got.Status)
	}
	want := []string{
		events.OrderCreated, events.OrderAccepted, events.OrderCookingStarted,
		events.OrderItemReady, events.OrderItemReady, events.OrderReady,
	}
	if ev := f.events(t, o.ID); !equal(ev, want) {
		t.Errorf("events = %v\nwant     %v", ev, want)
	}
}

func TestCancelRules(t *testing.T) {
	f := setup(t, morning)
	ctx := context.Background()
	o, _, err := f.svc.Create(ctx, f.r, f.input("key-cancel-001"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := f.svc.Cancel(ctx, f.r.ID, o.ID, "  ", staff); !isKind(err, apperr.KindValidation) {
		t.Errorf("cancel without reason: err = %v, want validation", err)
	}
	got, err := f.svc.Cancel(ctx, f.r.ID, o.ID, "guest left", staff)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if got.Status != orders.StatusCancelled || got.CancelReason != "guest left" || got.ClosedAt == nil {
		t.Errorf("cancelled order: %+v", got)
	}
	if _, err := f.svc.Accept(ctx, f.r.ID, o.ID, staff); !isKind(err, apperr.KindConflict) {
		t.Errorf("accept cancelled: err = %v, want conflict", err)
	}

	// A ready order can no longer be cancelled from the kitchen.
	r, _, err := f.svc.Create(ctx, f.r, f.input("key-cancel-002"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := f.svc.Accept(ctx, f.r.ID, r.ID, staff); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, err := f.svc.MarkReady(ctx, f.r.ID, r.ID, staff); err != nil {
		t.Fatalf("ready: %v", err)
	}
	if _, err := f.svc.Cancel(ctx, f.r.ID, r.ID, "too late", staff); !isKind(err, apperr.KindConflict) {
		t.Errorf("cancel ready: err = %v, want conflict", err)
	}

	rows, err := f.store.Q().ListAggregateEvents(ctx, dbq.ListAggregateEventsParams{AggregateType: events.AggregateOrder, AggregateID: o.ID})
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	last := rows[len(rows)-1]
	var payload map[string]any
	if err := json.Unmarshal(last.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if last.Type != events.OrderCancelled || payload["reason"] != "guest left" {
		t.Errorf("last event %s %v, want order.cancelled with reason", last.Type, payload)
	}
}

func TestStateMachine(t *testing.T) {
	cases := []struct {
		from, to orders.Status
		ok       bool
	}{
		{orders.StatusNew, orders.StatusAccepted, true},
		{orders.StatusNew, orders.StatusCooking, false},
		{orders.StatusReady, orders.StatusCooking, true},
		{orders.StatusReady, orders.StatusCancelled, false},
		{orders.StatusAtTable, orders.StatusNotReceived, true},
		{orders.StatusClosed, orders.StatusNew, false},
		{orders.StatusCancelled, orders.StatusAccepted, false},
	}
	for _, c := range cases {
		if got := orders.CanTransition(c.from, c.to); got != c.ok {
			t.Errorf("%s -> %s = %v, want %v", c.from, c.to, got, c.ok)
		}
	}
	if !orders.StatusCooking.Reached(orders.StatusAccepted) || orders.StatusCancelled.Reached(orders.StatusAccepted) {
		t.Error("Reached is wrong")
	}
}

func isKind(err error, k apperr.Kind) bool {
	e, ok := apperr.As(err)
	return ok && e.Kind == k
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mustLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}
