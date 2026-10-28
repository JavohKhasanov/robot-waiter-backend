// Package guest serves the guest-facing API used by the robot screen.
package guest

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/hall"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/media"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/menu"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/tables"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

type Handler struct {
	Restaurants *restaurant.Service
	Hall        *hall.Service
	Calls       *calls.Service
	Menu        *menu.Service
	Tables      *tables.Service
	Orders      *orders.Service
	Devices     *devices.Service
	Robots      *robots.Service
	Trips       *trips.Service
	Clock       clock.Clock
}

func (h *Handler) Register(g *echo.Group) {
	g.GET("/menu", h.getMenu)
	g.GET("/tables", h.listTables)
	g.POST("/orders", h.createOrder)
	g.GET("/orders/:id", h.getOrder)
	h.registerRobot(g)
}

type restaurantDTO struct {
	Name          string      `json:"name"`
	Currency      currencyDTO `json:"currency"`
	DefaultLocale string      `json:"default_locale"`
	Locales       []string    `json:"locales"`
	IdleSeconds   int         `json:"idle_seconds"`
}

type currencyDTO struct {
	Code     string `json:"code"`
	Exponent int    `json:"exponent"`
}

type categoryDTO struct {
	ID   uuid.UUID `json:"id"`
	Name i18n.Text `json:"name"`
}

type dishDTO struct {
	ID          uuid.UUID    `json:"id"`
	CategoryID  uuid.UUID    `json:"category_id"`
	Name        i18n.Text    `json:"name"`
	Description i18n.Text    `json:"description"`
	Price       int64        `json:"price"`
	PrepMinutes *int         `json:"prep_minutes"`
	Tags        []string     `json:"tags"`
	Available   bool         `json:"available"`
	Image       *media.Image `json:"image"`
}

type menuResponse struct {
	Restaurant restaurantDTO `json:"restaurant"`
	Categories []categoryDTO `json:"categories"`
	Dishes     []dishDTO     `json:"dishes"`
	ServerTime time.Time     `json:"server_time"`
}

func (h *Handler) getMenu(c *echo.Context) error {
	ctx := c.Request().Context()
	r, err := h.Restaurants.Get(ctx, authmw.MustDevice(c).RestaurantID)
	if err != nil {
		return err
	}
	m, err := h.Menu.GuestMenu(ctx, r.ID)
	if err != nil {
		return err
	}

	resp := menuResponse{
		Restaurant: restaurantDTO{
			Name:          r.Name,
			Currency:      currencyDTO{Code: r.Currency, Exponent: r.CurrencyExponent},
			DefaultLocale: r.DefaultLocale,
			Locales:       r.Locales,
			IdleSeconds:   r.Settings.GuestIdleSeconds,
		},
		Categories: make([]categoryDTO, 0, len(m.Categories)),
		Dishes:     make([]dishDTO, 0, len(m.Dishes)),
		ServerTime: h.Clock.Now().UTC(),
	}
	for _, cat := range m.Categories {
		resp.Categories = append(resp.Categories, categoryDTO{ID: cat.ID, Name: cat.Name})
	}
	for _, d := range m.Dishes {
		resp.Dishes = append(resp.Dishes, dishDTO{
			ID:          d.ID,
			CategoryID:  d.CategoryID,
			Name:        d.Name,
			Description: d.Description,
			Price:       d.Price,
			PrepMinutes: d.PrepMinutes,
			Tags:        d.Tags,
			Available:   d.Available,
			Image:       media.ImageFor(d.ImagePath),
		})
	}
	return c.JSON(http.StatusOK, resp)
}

type tableDTO struct {
	ID     uuid.UUID `json:"id"`
	Number int       `json:"number"`
	Name   i18n.Text `json:"name"`
	Seats  *int      `json:"seats"`
	Status string    `json:"status"` // package hall
}

func (h *Handler) listTables(c *echo.Context) error {
	ctx := c.Request().Context()
	r, err := h.Restaurants.Get(ctx, authmw.MustDevice(c).RestaurantID)
	if err != nil {
		return err
	}
	// Staff pick the screen's table here; the status shows which are busy.
	ts, err := h.Hall.Tables(ctx, r.ID)
	if err != nil {
		return err
	}
	out := make([]tableDTO, 0, len(ts))
	for _, t := range ts {
		out = append(out, tableDTO{ID: t.ID, Number: t.Number, Name: t.Name, Seats: t.Seats, Status: string(t.Status)})
	}
	return c.JSON(http.StatusOK, map[string]any{"tables": out})
}
