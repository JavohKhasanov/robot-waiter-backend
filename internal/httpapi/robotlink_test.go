package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/sim"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robotlink/linktest"
)

// TestRobotLinkPairing: an administrator hands out a code, the robot's app
// trades it for a key and dials in, and the server reaches the robot's API
// through it. The key opens nothing else; pairing again ends the old link.
func TestRobotLinkPairing(t *testing.T) {
	a := newAPI(t)
	admin := a.login("admin")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	st, body := a.do("POST", "/api/v1/admin/robots", map[string]any{"name": "Mars", "driver": "autoxing_link", "address": "10.0.0.9", "trays": 4}, admin)
	if st != 201 {
		t.Fatalf("add a robot reached through its app: %d %v", st, body)
	}
	rb := body["robot"].(map[string]any)
	id := rb["id"].(string)
	if rb["address"] != "" || rb["link"] != nil || body["sync_error"] == nil {
		t.Fatalf("no address, no link and nothing to sync yet: %v", body)
	}

	codePath := "/api/v1/admin/robots/" + id + "/link-code"
	if st, _ := a.do("POST", codePath, nil, a.login("menejer")); st != 403 {
		t.Fatalf("a manager asks for a pairing code: %d, want 403", st)
	}
	code := func() string {
		st, body := a.do("POST", codePath, nil, admin)
		if st != 200 || len(body["code"].(string)) != 8 || body["expires_at"] == nil {
			t.Fatalf("pairing code: %d %v", st, body)
		}
		return body["code"].(string)
	}
	pair := func(code string) (int, map[string]any) {
		return a.do("POST", "/api/v1/robot-link/pair", map[string]string{"code": code, "name": "Mars head unit"}, nil)
	}

	c1 := code()
	if st, body := pair("ABCD-EFGH"); st != 400 {
		t.Fatalf("wrong code: %d %v", st, body)
	}
	// Typed on the robot: lower case, with a dash.
	st, body = pair(strings.ToLower(c1[:4] + "-" + c1[4:]))
	if st != 201 || body["robot_id"] != id {
		t.Fatalf("pair: %d %v", st, body)
	}
	key := body["key"].(string)
	if st, _ := pair(c1); st != 400 {
		t.Fatalf("a code works once: %d", st)
	}

	if st, body := a.do("GET", "/api/v1/guest/menu", nil, map[string]string{"X-Device-Key": key}); st != 401 {
		t.Fatalf("a link key opens the guest API: %d %v", st, body)
	}
	_, body = a.do("POST", "/api/v1/devices/pair", map[string]string{"login": "menejer", "password": password, "name": "Screen"}, nil)
	linkURL := "ws" + strings.TrimPrefix(a.srv.URL, "http") + "/api/v1/robot-link"
	if _, resp, err := websocket.Dial(ctx, linkURL, &websocket.DialOptions{HTTPHeader: http.Header{"X-Device-Key": {body["key"].(string)}}}); err == nil || resp.StatusCode != 401 {
		t.Fatalf("a screen's key opens a robot link: %v", err)
	}

	tr, err := sim.LoadTrace(sim.DefaultTrace)
	if err != nil {
		t.Fatal(err)
	}
	robotAPI := httptest.NewServer(sim.New(sim.Config{Trace: tr, Clock: clock.System{}}).Handler())
	t.Cleanup(robotAPI.Close)
	first := make(chan error, 1)
	go func() { first <- linktest.Run(ctx, linkURL, key, robotAPI.URL) }()

	waitFor(t, "the link to show in the panel", func() bool {
		_, body := a.do("GET", "/api/v1/admin/robots", nil, admin)
		for _, r := range body["robots"].([]any) {
			if r := r.(map[string]any); r["id"] == id && r["link"] != nil {
				return r["link"].(map[string]any)["app"] == "linktest"
			}
		}
		return false
	})
	st, body = a.do("POST", "/api/v1/admin/robots/"+id+"/sync", nil, admin)
	if st != 200 || len(body["points"].([]any)) == 0 {
		t.Fatalf("read the robot's points through its app: %d %v", st, body)
	}

	// The head unit is replaced: pairing again revokes the first key.
	if st, _ := pair(code()); st != 201 {
		t.Fatal("pair again")
	}
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("the old key's link stays open")
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
