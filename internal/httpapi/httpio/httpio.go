// Package httpio holds request parsing helpers shared by handlers.
package httpio

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

// DecodeJSON reads the body into v strictly: unknown fields and trailing
// data are rejected, so client typos surface instead of being ignored.
func DecodeJSON(c *echo.Context, v any) error {
	dec := json.NewDecoder(c.Request().Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return apperr.Validation(map[string]string{"body": "request body is empty"})
		}
		var tooLarge interface{ StatusCode() int }
		if errors.As(err, &tooLarge) {
			return err
		}
		return apperr.Validation(map[string]string{"body": describe(err)})
	}
	if dec.More() {
		return apperr.Validation(map[string]string{"body": "unexpected data after the JSON object"})
	}
	return nil
}

// PathUUID parses a path parameter. A malformed id cannot exist, so it is
// reported as not found.
func PathUUID(c *echo.Context, name, notFoundCode string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		return uuid.Nil, apperr.NotFound(notFoundCode, "not found")
	}
	return id, nil
}

func describe(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return fmt.Sprintf("field %q must be %s", typeErr.Field, typeErr.Type)
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "json: unknown field") {
		return strings.TrimPrefix(msg, "json: ")
	}
	return "malformed JSON"
}
