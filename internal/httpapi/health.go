package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"
)

type Pinger interface {
	Ping(ctx context.Context) error
}

type healthResponse struct {
	Status string `json:"status"`
	DB     string `json:"db"`
	Time   string `json:"time"`
}

// health is for external monitoring (TZ 11.2). 503 when the database is down.
func health(db Pinger) echo.HandlerFunc {
	return func(c *echo.Context) error {
		ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()

		resp := healthResponse{Status: "ok", DB: "ok", Time: time.Now().UTC().Format(time.RFC3339)}
		if err := db.Ping(ctx); err != nil {
			c.Logger().Error("health: db ping failed", "err", err)
			resp.Status, resp.DB = "degraded", "unreachable"
			return c.JSON(http.StatusServiceUnavailable, resp)
		}
		return c.JSON(http.StatusOK, resp)
	}
}
