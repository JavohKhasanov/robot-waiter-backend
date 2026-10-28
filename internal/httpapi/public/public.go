// Package public serves what needs no sign-in: the page behind a table's
// QR code, where a guest calls a robot. The code's secret is the only key.
package public

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

type Handler struct {
	Calls       *calls.Service
	Restaurants *restaurant.Service
}

func (h *Handler) Register(g *echo.Group) {
	g.GET("/calls/:token", h.get)
	g.POST("/calls/:token", h.call)
	g.DELETE("/calls/:token", h.cancel)
}

type tableDTO struct {
	Number int       `json:"number"`
	Name   i18n.Text `json:"name"`
}

type pageDTO struct {
	Restaurant    string     `json:"restaurant"`
	Locales       []string   `json:"locales"`
	DefaultLocale string     `json:"default_locale"`
	Table         tableDTO   `json:"table"`
	Call          *view.Call `json:"call"`
}

func (h *Handler) get(c *echo.Context) error {
	ctx := c.Request().Context()
	t, err := h.Calls.TableByToken(ctx, c.Param("token"))
	if err != nil {
		return err
	}
	r, err := h.Restaurants.Get(ctx, t.RestaurantID)
	if err != nil {
		return err
	}
	page := pageDTO{Restaurant: r.Name, Locales: r.Locales, DefaultLocale: r.DefaultLocale, Table: tableDTO{Number: t.Number, Name: t.Name}}
	last, err := h.Calls.Latest(ctx, t)
	if err != nil {
		return err
	}
	if last != nil {
		v := view.FromCall(*last)
		page.Call = &v
	}
	return c.JSON(http.StatusOK, page)
}

func (h *Handler) call(c *echo.Context) error {
	call, err := h.Calls.CallFromQR(c.Request().Context(), c.Param("token"), c.RealIP())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, view.FromCall(call))
}

func (h *Handler) cancel(c *echo.Context) error {
	if err := h.Calls.CancelFromQR(c.Request().Context(), c.Param("token")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}
