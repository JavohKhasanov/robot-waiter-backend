package httpx

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("orders: list: %w", context.Canceled), statusClientClosed, "client_closed"},
		{fmt.Errorf("db: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, "timeout"},
		{apperr.RateLimited(0), http.StatusTooManyRequests, "too_many_attempts"},
		{apperr.Forbidden("forbidden", "no"), http.StatusForbidden, "forbidden"},
		{fmt.Errorf("boom"), http.StatusInternalServerError, "internal"},
	}
	for _, c := range cases {
		status, body := classify(c.err)
		if status != c.status || body.Error.Code != c.code {
			t.Errorf("%v: got %d %s, want %d %s", c.err, status, body.Error.Code, c.status, c.code)
		}
	}
}
