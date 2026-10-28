package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/hall"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/admin"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/guest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/kitchen"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/linkapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/public"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/menu"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/dbtest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/httpx"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/realtime"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/reports"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robotlink"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/staff"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/tables"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

const password = "correct horse"

type api struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	store  *db.Store
	fx     dbtest.Fixture
}

// newAPI wires the real router the way cmd/server does, minus the relay.
func newAPI(t *testing.T) *api {
	t.Helper()
	store := dbtest.New(t)
	fx := dbtest.Seed(t, store)
	dbtest.SeedUser(t, store, fx.RestaurantID, "oshpaz", "cook", password)
	dbtest.SeedUser(t, store, fx.RestaurantID, "menejer", "manager", password)
	dbtest.SeedUser(t, store, fx.RestaurantID, "admin", "admin", password)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := clock.System{}
	tokens, err := auth.NewTokens("test-secret-test-secret-test-secret-123", 15*time.Minute, clk)
	if err != nil {
		t.Fatal(err)
	}
	authSvc := auth.NewService(store, tokens, clk, time.Hour, auth.NewLimiter(5, 15*time.Minute))
	devSvc := devices.NewService(store, authSvc, clk)
	restaurants := restaurant.NewService(store)
	ordersSvc := orders.NewService(store, clk)
	menuSvc, tablesSvc := menu.NewService(store), tables.NewService(store)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	robotsSvc := robots.NewService(store, clk)
	hallSvc := hall.NewService(store, restaurants, clk)
	callsSvc := calls.NewService(store, robotsSvc, clk, log)
	linkHub := robotlink.NewHub(clk, log)
	linkHub.CheckEvery = 50 * time.Millisecond
	robotsSvc.Links = linkHub
	links := robotlink.NewService(store, linkHub, devSvc, clk)

	mediaDir := t.TempDir()
	e := httpx.New(log, httpx.Options{RequestTimeout: 10 * time.Second, NoTimeoutPrefixes: []string{"/api/v1/ws", "/api/v1/robot-link"}})
	httpapi.Register(e, httpapi.Deps{
		DB: store, MediaDir: mediaDir, StaffAuth: authSvc, DeviceAuth: devSvc,
		Auth:    &authapi.Handler{Auth: authSvc, Devices: devSvc, Restaurants: restaurants, CookieSecure: "auto"},
		Guest:   &guest.Handler{Restaurants: restaurants, Hall: hallSvc, Calls: callsSvc, Menu: menuSvc, Tables: tablesSvc, Orders: ordersSvc, Clock: clk},
		Kitchen: &kitchen.Handler{Restaurants: restaurants, Hall: hallSvc, Calls: callsSvc, Orders: ordersSvc, Clock: clk},
		Admin: &admin.Handler{
			Restaurants: restaurants, Menu: menuSvc, Tables: tablesSvc, Staff: staff.NewService(store),
			Robots: robotsSvc, Links: links, Devices: devSvc, MediaDir: mediaDir,
			Orders: ordersSvc, Reports: reports.NewService(store), Journal: journal.NewService(store), Clock: clk,
			Trips: trips.NewService(store, ordersSvc, robotsSvc, restaurants, clk),
		},
		Link:   &linkapi.Handler{Links: links, Auth: devSvc, AppCtx: ctx, Log: log},
		Public: &public.Handler{Calls: callsSvc, Restaurants: restaurants},
		WS:     realtime.NewHub(log).Handler(ctx, realtime.HandlerOptions{Authorize: httpapi.WSAuthorizer(authSvc, devSvc)}),
	})
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &api{t: t, srv: srv, client: &http.Client{Jar: jar}, store: store, fx: fx}
}

func (a *api) do(method, path string, body any, headers map[string]string) (int, map[string]any) {
	a.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, a.srv.URL+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func errCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestGuestAPINeedsPairedDevice(t *testing.T) {
	a := newAPI(t)

	if st, body := a.do("GET", "/api/v1/guest/menu", nil, nil); st != 401 || errCode(body) != "device_unauthorized" {
		t.Fatalf("menu without key: %d %v", st, body)
	}
	if st, body := a.do("POST", "/api/v1/devices/pair", map[string]string{"login": "oshpaz", "password": password, "name": "Robot 1"}, nil); st != 403 {
		t.Errorf("cook pairing: %d %v, want 403", st, body)
	}
	st, body := a.do("POST", "/api/v1/devices/pair", map[string]string{"login": "menejer", "password": password, "name": "Robot 1"}, nil)
	if st != 201 {
		t.Fatalf("pair: %d %v", st, body)
	}
	key := body["key"].(string)
	device := body["device"].(map[string]any)["id"].(string)

	if st, _ := a.do("GET", "/api/v1/guest/menu", nil, map[string]string{"X-Device-Key": key}); st != 200 {
		t.Errorf("menu with key: %d", st)
	}

	// The order records the device as its actor.
	st, body = a.do("POST", "/api/v1/guest/orders", map[string]any{
		"table_id": a.fx.Table, "locale": "uz",
		"items": []map[string]any{{"dish_id": a.fx.Plov, "quantity": 1}},
	}, map[string]string{"X-Device-Key": key, "Idempotency-Key": "http-test-0001"})
	if st != 201 {
		t.Fatalf("create order: %d %v", st, body)
	}
	hist, err := a.store.Q().ListOrderStatusHistory(context.Background(), uuid.MustParse(body["id"].(string)))
	if err != nil || len(hist) != 1 || hist[0].ActorID == nil || hist[0].ActorID.String() != device {
		t.Errorf("history actor: %+v %v, want device %s", hist, err, device)
	}
}

func TestKitchenNeedsStaffAndRefreshRotatesCookie(t *testing.T) {
	a := newAPI(t)

	if st, body := a.do("GET", "/api/v1/kitchen/orders", nil, nil); st != 401 || errCode(body) != "unauthorized" {
		t.Fatalf("board without token: %d %v", st, body)
	}
	if st, body := a.do("POST", "/api/v1/auth/login", map[string]string{"login": "oshpaz", "password": "nope-nope"}, nil); st != 401 || errCode(body) != "invalid_credentials" {
		t.Fatalf("bad login: %d %v", st, body)
	}
	st, body := a.do("POST", "/api/v1/auth/login", map[string]string{"login": "oshpaz", "password": password}, nil)
	if st != 200 {
		t.Fatalf("login: %d %v", st, body)
	}
	token := body["access_token"].(string)

	u, _ := http.NewRequest("GET", a.srv.URL+"/api/v1/auth/refresh", nil)
	cookies := a.client.Jar.Cookies(u.URL)
	if len(cookies) != 1 || cookies[0].Name != "rw_refresh" {
		t.Fatalf("refresh cookie: %+v", cookies)
	}
	firstCookie := cookies[0].Value

	if st, body := a.do("GET", "/api/v1/kitchen/orders", nil, map[string]string{"Authorization": "Bearer " + token}); st != 200 {
		t.Errorf("board with token: %d %v", st, body)
	}
	if st, body := a.do("GET", "/api/v1/auth/me", nil, map[string]string{"Authorization": "Bearer " + token}); st != 200 || body["role"] != "cook" {
		t.Errorf("me: %d %v", st, body)
	}

	st, body = a.do("POST", "/api/v1/auth/refresh", nil, nil)
	if st != 200 || body["access_token"] == "" {
		t.Fatalf("refresh: %d %v", st, body)
	}
	if c := a.client.Jar.Cookies(u.URL); len(c) != 1 || c[0].Value == firstCookie {
		t.Errorf("refresh cookie not rotated")
	}

	if st, _ := a.do("POST", "/api/v1/auth/logout", nil, nil); st != 204 {
		t.Errorf("logout: %d", st)
	}
	if st, body := a.do("POST", "/api/v1/auth/refresh", nil, nil); st != 401 {
		t.Errorf("refresh after logout: %d %v", st, body)
	}
}

func TestWebSocketChecksCredentialsBeforeUpgrade(t *testing.T) {
	a := newAPI(t)
	ws := "ws" + strings.TrimPrefix(a.srv.URL, "http") + "/api/v1/ws?channels="
	ctx := context.Background()

	_, resp, err := websocket.Dial(ctx, ws+"kitchen", nil)
	if err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatalf("kitchen without token: err=%v resp=%v, want 401", err, resp)
	}

	_, body := a.do("POST", "/api/v1/auth/login", map[string]string{"login": "oshpaz", "password": password}, nil)
	conn, _, err := websocket.Dial(ctx, ws+"kitchen&access_token="+body["access_token"].(string), nil)
	if err != nil {
		t.Fatalf("kitchen with token: %v", err)
	}
	_ = conn.CloseNow()

	_, resp, err = websocket.Dial(ctx, ws+"guest:"+uuid.NewString(), nil)
	if err == nil || resp == nil || resp.StatusCode != 401 {
		t.Errorf("guest channel without device key: err=%v, want 401", err)
	}
}
