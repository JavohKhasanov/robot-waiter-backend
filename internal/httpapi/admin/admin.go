// Package admin serves the admin panel (TZ 5.3, 8.3). Managers see the
// menu, switch dishes on and off, follow orders and reports and manage
// paired screens; everything else is for administrators. Every change is
// audited with its author.
package admin

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/menu"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/reports"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robotlink"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/staff"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/tables"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

type Handler struct {
	Restaurants *restaurant.Service
	Menu        *menu.Service
	Tables      *tables.Service
	Staff       *staff.Service
	Robots      *robots.Service
	Links       *robotlink.Service // nil: robots are only reached on the LAN
	Devices     *devices.Service
	Orders      *orders.Service
	Trips       *trips.Service
	Reports     *reports.Service
	Journal     *journal.Service
	Clock       clock.Clock
	MediaDir    string
}

// Register mounts the JSON routes on a group that already requires a
// manager or an administrator.
func (h *Handler) Register(g *echo.Group) {
	adminOnly := requireRole(auth.RoleAdmin)

	g.GET("/menu", h.getMenu)
	g.POST("/categories", h.saveCategory, adminOnly)
	g.PUT("/categories/:id", h.saveCategory, adminOnly)
	g.POST("/dishes", h.saveDish, adminOnly)
	g.PUT("/dishes/:id", h.saveDish, adminOnly)
	g.PATCH("/dishes/:id/availability", h.setAvailability)
	g.POST("/menu/order", h.reorder, adminOnly)

	g.GET("/tables", h.listTables, adminOnly)
	g.POST("/tables", h.saveTable, adminOnly)
	g.PUT("/tables/:id", h.saveTable, adminOnly)
	g.POST("/tables/:id/call-token", h.newCallToken, adminOnly)

	g.GET("/robots", h.listRobots, adminOnly)
	g.POST("/robots", h.addRobot, adminOnly)
	g.PUT("/robots/:id", h.updateRobot, adminOnly)
	g.POST("/robots/:id/sync", h.syncRobot, adminOnly)
	g.POST("/robots/:id/test", h.testRobot, adminOnly)
	g.POST("/robots/:id/link-code", h.linkCode, adminOnly)

	g.GET("/users", h.listUsers, adminOnly)
	g.POST("/users", h.createUser, adminOnly)
	g.PUT("/users/:id", h.updateUser, adminOnly)
	g.POST("/users/:id/password", h.setPassword, adminOnly)

	g.GET("/orders", h.listOrders)
	g.GET("/orders/:id", h.getOrder)
	g.GET("/reports", h.getReport)
	g.GET("/logs/errors", h.listErrors)
	g.GET("/logs/handovers", h.listHandovers)
	g.GET("/logs/audit", h.listActions, adminOnly)

	g.GET("/devices", h.listDevices)
	g.DELETE("/devices/:id", h.revokeDevice)

	g.GET("/settings", h.getSettings, adminOnly)
	g.PUT("/settings", h.saveSettings, adminOnly)
}

// RegisterUploads mounts the image upload on a group with a body limit
// large enough for a photo and the administrator role.
func (h *Handler) RegisterUploads(g *echo.Group) {
	g.POST("/dishes/:id/image", h.uploadImage)
}

func requireRole(roles ...auth.Role) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if !authmw.MustStaff(c).Is(roles...) {
				return apperr.Forbidden("forbidden", "your role cannot do this")
			}
			return next(c)
		}
	}
}

// by is the signed-in staff member as the author of a change.
func by(c *echo.Context) audit.By {
	st := authmw.MustStaff(c)
	return audit.By{RestaurantID: st.RestaurantID, UserID: &st.UserID, IP: c.RealIP()}
}

func (h *Handler) restaurant(c *echo.Context) (restaurant.Restaurant, error) {
	return h.Restaurants.Get(c.Request().Context(), authmw.MustStaff(c).RestaurantID)
}

// saved answers 201 for a new object and 200 for a change.
func saved(c *echo.Context, created bool, v any) error {
	if created {
		return c.JSON(http.StatusCreated, v)
	}
	return c.JSON(http.StatusOK, v)
}
