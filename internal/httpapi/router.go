// Package httpapi wires HTTP routes to services. Handlers parse, validate,
// call a service and render; business rules live in the services.
package httpapi

import (
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/admin"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/guest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/kitchen"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/linkapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/public"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/media"
)

const maxBodyBytes = 64 << 10

type Deps struct {
	DB         Pinger
	MediaDir   string
	StaffAuth  authmw.StaffAuthenticator
	DeviceAuth authmw.DeviceAuthenticator
	Auth       *authapi.Handler
	Guest      *guest.Handler
	Kitchen    *kitchen.Handler
	Admin      *admin.Handler
	Link       *linkapi.Handler
	Public     *public.Handler
	WS         echo.HandlerFunc
}

func Register(e *echo.Echo, d Deps) {
	e.GET("/api/health", health(d.DB))

	v1 := e.Group("/api/v1", middleware.BodyLimit(maxBodyBytes))
	d.Auth.Register(v1, authmw.Staff(d.StaffAuth))
	// Robot screens: paired device key. Every staff role works the board.
	d.Guest.Register(v1.Group("/guest", authmw.Device(d.DeviceAuth)))
	d.Kitchen.Register(v1.Group("/kitchen", authmw.Staff(d.StaffAuth)))
	if d.Admin != nil {
		d.Admin.Register(v1.Group("/admin", authmw.Staff(d.StaffAuth, auth.RoleManager, auth.RoleAdmin)))
		// A photo needs more room than the JSON limit above.
		d.Admin.RegisterUploads(e.Group("/api/v1/admin", middleware.BodyLimit(media.MaxUploadBytes+64<<10), authmw.Staff(d.StaffAuth, auth.RoleAdmin)))
	}
	v1.GET("/ws", d.WS)
	// No sign-in: the page behind a table's QR code.
	if d.Public != nil {
		d.Public.Register(v1.Group("/public"))
	}
	// A robot's own app: pairs with a code, then keeps its link open.
	if d.Link != nil {
		d.Link.Register(v1.Group("/robot-link"))
	}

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
