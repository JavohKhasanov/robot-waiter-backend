// Package httpapi wires HTTP routes to services. Handlers parse, validate,
// call a service and render; business rules live in the services.
package httpapi

import (
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/guest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/media"
)

type Deps struct {
	DB       Pinger
	MediaDir string
	Guest    *guest.Handler
}

func Register(e *echo.Echo, d Deps) {
	e.GET("/api/health", health(d.DB))

	v1 := e.Group("/api/v1")
	d.Guest.Register(v1.Group("/guest"))

	e.Static(media.URLPrefix, d.MediaDir, cacheFor("public, max-age=3600"))
}

func cacheFor(value string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Response().Header().Set("Cache-Control", value)
			return next(c)
		}
	}
}
