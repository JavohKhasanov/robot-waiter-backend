package cloud

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
)

// A fake AutoXing cloud: checks the token signature and headers, and
// rejects the first data call to exercise the token refresh.
func TestTokenSignatureAndRefreshOn401(t *testing.T) {
	var tokens, listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v1.1/token":
			var body struct {
				AppID     string `json:"appId"`
				Timestamp int64  `json:"timestamp"`
				Sign      string `json:"sign"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			sum := md5.Sum([]byte(fmt.Sprintf("%s%d%s", "app", body.Timestamp, "secret")))
			if r.Header.Get("Authorization") != "APPCODE code" || body.Sign != hex.EncodeToString(sum[:]) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			n := tokens.Add(1)
			_, _ = fmt.Fprintf(w, `{"status":200,"data":{"token":"t%d","expireTime":3600}}`, n)
		case "/robot/v1.1/list":
			if listCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized) // stale token
				_, _ = w.Write([]byte(`{"status":401,"message":"token expired"}`))
				return
			}
			if r.Header.Get("X-Token") != "t2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"status":200,"data":{"list":[{"robotId":"SN1","isOnLine":true,"battery":87}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Config{AppID: "app", AppSecret: "secret", AppCode: "code", Hosts: []string{srv.URL}}, clock.Fixed{T: time.UnixMilli(1_790_000_000_000)})
	if err != nil {
		t.Fatal(err)
	}
	rs, err := c.Robots(context.Background())
	if err != nil {
		t.Fatalf("robots: %v", err)
	}
	if len(rs) != 1 || rs[0].RobotID != "SN1" || !rs[0].IsOnLine {
		t.Errorf("robots: %+v", rs)
	}
	if tokens.Load() != 2 {
		t.Errorf("tokens issued: %d, want 2 (initial + refresh after 401)", tokens.Load())
	}
}

func TestAPIErrorCarriesMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/v1.1/token" {
			_, _ = w.Write([]byte(`{"status":200,"data":{"token":"t","expireTime":600}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":500,"message":"robot not bound to app"}`))
	}))
	defer srv.Close()
	c, _ := New(Config{AppID: "a", AppSecret: "s", AppCode: "APPCODE c", Hosts: []string{srv.URL}}, clock.System{})
	_, err := c.Businesses(context.Background())
	var apiErr *APIError
	if !errorsAs(err, &apiErr) || apiErr.Message != "robot not bound to app" {
		t.Errorf("err = %v, want APIError with the cloud's message", err)
	}
}

func errorsAs(err error, target **APIError) bool {
	e, ok := err.(*APIError)
	if ok {
		*target = e
	}
	return ok
}
