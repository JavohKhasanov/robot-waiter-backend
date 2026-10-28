package guest

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
)

type createOrderRequest struct {
	TableID uuid.UUID `json:"table_id"`
	Locale  string    `json:"locale"`
	Note    string    `json:"note"`
	Items   []struct {
		DishID   uuid.UUID `json:"dish_id"`
		Quantity int       `json:"quantity"`
		Note     string    `json:"note"`
	} `json:"items"`
}

// createOrder: 201 for a new order, 200 with Idempotent-Replayed when the
// same Idempotency-Key was already used for this exact order.
func (h *Handler) createOrder(c *echo.Context) error {
	var req createOrderRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	device := authmw.MustDevice(c)
	in := orders.CreateInput{
		TableID:        req.TableID,
		Locale:         req.Locale,
		Note:           req.Note,
		IdempotencyKey: c.Request().Header.Get("Idempotency-Key"),
		Actor:          events.Actor{Type: events.ActorGuest, ID: &device.ID},
	}
	for _, it := range req.Items {
		in.Items = append(in.Items, orders.CreateItem{DishID: it.DishID, Quantity: it.Quantity, Note: it.Note})
	}

	ctx := c.Request().Context()
	r, err := h.Restaurants.Get(ctx, device.RestaurantID)
	if err != nil {
		return err
	}
	o, replayed, err := h.Orders.Create(ctx, r, in)
	if err != nil {
		return err
	}
	if replayed {
		c.Response().Header().Set("Idempotent-Replayed", "true")
		return c.JSON(http.StatusOK, view.FromOrder(o))
	}
	// A robot called to this table may leave once the guest has ordered.
	if err := h.Calls.OrderPlaced(ctx, device, req.TableID); err != nil {
		c.Logger().Warn("guest: release the called robot", "err", err)
	}
	return c.JSON(http.StatusCreated, view.FromOrder(o))
}

// getOrder lets the guest screen follow its order. Order ids are UUID v7
// with 74 random bits, so they cannot be guessed from another table.
func (h *Handler) getOrder(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "order_not_found")
	if err != nil {
		return err
	}
	o, err := h.Orders.Get(c.Request().Context(), authmw.MustDevice(c).RestaurantID, id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view.FromOrder(o))
}
