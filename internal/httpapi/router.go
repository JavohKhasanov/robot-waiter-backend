// Package httpapi wires HTTP routes to services. Handlers parse, validate,
// call a service and render; business rules live in the services.
package httpapi

import (
	"github.com/labstack/echo/v5"
)

type Deps struct {
	DB Pinger
}

func Register(e *echo.Echo, d Deps) {
	e.GET("/api/health", health(d.DB))
}
