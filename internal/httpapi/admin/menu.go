package admin

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/media"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/menu"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

type categoryDTO struct {
	ID        uuid.UUID `json:"id"`
	Name      i18n.Text `json:"name"`
	SortOrder int       `json:"sort_order"`
	Active    bool      `json:"active"`
}

type dishDTO struct {
	ID          uuid.UUID    `json:"id"`
	CategoryID  uuid.UUID    `json:"category_id"`
	Name        i18n.Text    `json:"name"`
	Description i18n.Text    `json:"description"`
	Price       int64        `json:"price"`
	PrepMinutes *int         `json:"prep_minutes"`
	Image       *media.Image `json:"image"`
	Tags        []string     `json:"tags"`
	Available   bool         `json:"available"`
	Active      bool         `json:"active"`
	SortOrder   int          `json:"sort_order"`
}

type menuResponse struct {
	Categories    []categoryDTO `json:"categories"`
	Dishes        []dishDTO     `json:"dishes"`
	Currency      string        `json:"currency"`
	Exponent      int           `json:"currency_exponent"`
	Locales       []string      `json:"locales"`
	DefaultLocale string        `json:"default_locale"`
	Tags          []string      `json:"tags"`
}

func (h *Handler) getMenu(c *echo.Context) error {
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	cats, dishes, err := h.Menu.AdminMenu(c.Request().Context(), r.ID)
	if err != nil {
		return err
	}
	resp := menuResponse{
		Categories: make([]categoryDTO, 0, len(cats)), Dishes: make([]dishDTO, 0, len(dishes)),
		Currency: r.Currency, Exponent: r.CurrencyExponent, Locales: r.Locales, DefaultLocale: r.DefaultLocale, Tags: menu.KnownTags,
	}
	for _, cat := range cats {
		resp.Categories = append(resp.Categories, toCategory(cat))
	}
	for _, d := range dishes {
		resp.Dishes = append(resp.Dishes, toDish(d))
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *Handler) saveCategory(c *echo.Context) error {
	var body struct {
		Name   i18n.Text `json:"name"`
		Active *bool     `json:"active"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	id, err := optionalID(c, "category_not_found")
	if err != nil {
		return err
	}
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	cat, err := h.Menu.SaveCategory(c.Request().Context(), by(c), r, id, menu.CategoryInput{Name: body.Name, Active: orTrue(body.Active)})
	if err != nil {
		return err
	}
	return saved(c, id == nil, toCategory(cat))
}

type dishBody struct {
	CategoryID  uuid.UUID `json:"category_id"`
	Name        i18n.Text `json:"name"`
	Description i18n.Text `json:"description"`
	Price       int64     `json:"price"`
	PrepMinutes *int      `json:"prep_minutes"`
	Tags        []string  `json:"tags"`
	Available   *bool     `json:"available"`
	Active      *bool     `json:"active"`
}

func (h *Handler) saveDish(c *echo.Context) error {
	var body dishBody
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	id, err := optionalID(c, "dish_not_found")
	if err != nil {
		return err
	}
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	d, err := h.Menu.SaveDish(c.Request().Context(), by(c), r, id, menu.DishInput{
		CategoryID: body.CategoryID, Name: body.Name, Description: body.Description, Price: body.Price,
		PrepMinutes: body.PrepMinutes, Tags: body.Tags, Available: orTrue(body.Available), Active: orTrue(body.Active),
	})
	if err != nil {
		return err
	}
	return saved(c, id == nil, toDish(d))
}

func (h *Handler) setAvailability(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "dish_not_found")
	if err != nil {
		return err
	}
	var body struct {
		Available bool `json:"available"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	d, err := h.Menu.SetAvailable(c.Request().Context(), by(c), authmw.MustStaff(c).RestaurantID, id, body.Available)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toDish(d))
}

func (h *Handler) reorder(c *echo.Context) error {
	var body struct {
		Kind string      `json:"kind"`
		IDs  []uuid.UUID `json:"ids"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	if err := h.Menu.Reorder(c.Request().Context(), by(c), authmw.MustStaff(c).RestaurantID, body.Kind, body.IDs); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// uploadImage takes a multipart "image" file, stores it cropped and
// resized, and removes the dish's previous image.
func (h *Handler) uploadImage(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "dish_not_found")
	if err != nil {
		return err
	}
	fh, err := c.FormFile("image")
	if err != nil {
		return apperr.Validation(map[string]string{"image": "attach the photo as the \"image\" field"})
	}
	f, err := fh.Open()
	if err != nil {
		return err
	}
	defer f.Close()
	rel, err := media.SaveDishImage(h.MediaDir, f)
	if errors.Is(err, media.ErrNotImage) {
		return apperr.Validation(map[string]string{"image": "use a JPEG, PNG or WebP photo"})
	}
	if err != nil {
		return err
	}
	d, old, err := h.Menu.SetImage(c.Request().Context(), by(c), authmw.MustStaff(c).RestaurantID, id, rel)
	if err != nil {
		_ = media.Remove(h.MediaDir, rel) // the dish never pointed at it
		return err
	}
	if old != "" && old != rel {
		_ = media.Remove(h.MediaDir, old) // best effort; an orphan file harms nobody
	}
	return c.JSON(http.StatusOK, toDish(d))
}

func toCategory(c menu.AdminCategory) categoryDTO {
	return categoryDTO{ID: c.ID, Name: c.Name, SortOrder: c.SortOrder, Active: c.Active}
}

func toDish(d menu.AdminDish) dishDTO {
	return dishDTO{
		ID: d.ID, CategoryID: d.CategoryID, Name: d.Name, Description: d.Description, Price: d.Price,
		PrepMinutes: d.PrepMinutes, Image: media.ImageFor(d.ImagePath), Tags: d.Tags,
		Available: d.Available, Active: d.Active, SortOrder: d.SortOrder,
	}
}

// optionalID reads :id when the route has one (PUT) and nil for creates.
func optionalID(c *echo.Context, notFound string) (*uuid.UUID, error) {
	if c.Param("id") == "" {
		return nil, nil
	}
	id, err := httpio.PathUUID(c, "id", notFound)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// orTrue reads an omitted flag as true: new things are on by default.
func orTrue(b *bool) bool { return b == nil || *b }
