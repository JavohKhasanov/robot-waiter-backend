package realtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/dbtest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/httpx"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/realtime"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

type wsMessage struct {
	Type    string          `json:"type"`
	Channel string          `json:"channel"`
	Data    json.RawMessage `json:"data"`
}

// TestOrderReachesKitchenOverWebSocket covers the realtime path end to end:
// a committed order arrives on the kitchen socket well under the 2 s target
// (TZ 2.3), and an event from a rolled-back transaction never does.
func TestOrderReachesKitchenOverWebSocket(t *testing.T) {
	store := dbtest.New(t)
	fx := dbtest.Seed(t, store)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	r, err := restaurant.NewService(store).Current(ctx)
	if err != nil {
		t.Fatalf("restaurant: %v", err)
	}
	svc := orders.NewService(store, clock.System{})
	robotsSvc := robots.NewService(store, clock.System{})
	tripsSvc := trips.NewService(store, svc, robotsSvc, restaurant.NewService(store), clock.System{})
	hub := realtime.NewHub(log)
	projector := realtime.NewProjector(hub, svc, tripsSvc, robotsSvc, log)
	relay := events.NewRelay(store.ConnConfig(), log)
	relay.Subscribe(projector.Handle)
	go func() {
		if err := relay.Run(ctx); err != nil {
			t.Errorf("relay: %v", err)
		}
	}()
	select {
	case <-relay.Listening():
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not start listening")
	}

	e := echo.New()
	e.GET("/ws", hub.Handler(ctx, realtime.HandlerOptions{Authorize: allowAll}))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws?channels=kitchen", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if m := read(t, ctx, conn); m.Type != "hello" {
		t.Fatalf("first message %q, want hello", m.Type)
	}

	// An event inside a transaction that rolls back must never be pushed.
	rollback := errors.New("rollback")
	err = store.InTx(ctx, func(q *dbq.Queries) error {
		if _, err := events.Record(ctx, q, events.Event{
			RestaurantID: fx.RestaurantID, Type: events.OrderCreated, AggregateType: events.AggregateOrder,
			AggregateID: fx.Table, AggregateVersion: 1, Payload: map[string]any{}, Actor: events.Actor{Type: events.ActorSystem},
		}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rolled back tx: %v", err)
	}

	start := time.Now()
	o, _, err := svc.Create(ctx, r, orders.CreateInput{
		TableID: fx.Table, Locale: "uz", IdempotencyKey: "ws-test-0001",
		Items: []orders.CreateItem{{DishID: fx.Plov, Quantity: 1}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	m := read(t, ctx, conn)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("order took %s to reach the kitchen, want < 2s", elapsed)
	}
	if m.Type != events.OrderCreated || m.Channel != realtime.ChannelKitchen {
		t.Fatalf("got %s on %s, want order.created on kitchen", m.Type, m.Channel)
	}
	var got struct {
		ID     string `json:"id"`
		Number int    `json:"number"`
	}
	if err := json.Unmarshal(m.Data, &got); err != nil {
		t.Fatalf("decode data: %v", err)
	}
	if got.ID != o.ID.String() || got.Number != o.Number {
		t.Errorf("pushed order %+v, want id %s number %d", got, o.ID, o.Number)
	}
}

func TestHubRoutesByChannel(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hub := realtime.NewHub(log)
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler(log, nil)
	e.GET("/ws", hub.Handler(ctx, realtime.HandlerOptions{Authorize: allowAll}))
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	base := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?channels="

	guestCh := "guest:0199a0b2-0000-7000-8000-000000000001"
	guest, _, err := websocket.Dial(ctx, base+guestCh, nil)
	if err != nil {
		t.Fatalf("dial guest: %v", err)
	}
	t.Cleanup(func() { _ = guest.CloseNow() })
	read(t, ctx, guest) // hello

	waitClients(t, hub, 1)
	hub.Publish(realtime.Message{Type: "order.accepted", Channel: realtime.ChannelKitchen})
	hub.Publish(realtime.Message{Type: "order.ready", Channel: guestCh})
	if m := read(t, ctx, guest); m.Type != "order.ready" {
		t.Errorf("guest got %q, want only its own channel's order.ready", m.Type)
	}

	resp, err := srv.Client().Get(srv.URL + "/ws?channels=admin")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("unknown channel: status %d, want 400", resp.StatusCode)
	}
}

func read(t *testing.T, ctx context.Context, conn *websocket.Conn) wsMessage {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, b, err := conn.Read(rctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var m wsMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return m
}

func waitClients(t *testing.T, hub *realtime.Hub, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for hub.Clients() < n {
		if time.Now().After(deadline) {
			t.Fatalf("hub has %d clients, want %d", hub.Clients(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func allowAll(*http.Request, []string) error { return nil }
