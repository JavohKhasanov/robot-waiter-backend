package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

// statusClientClosed is nginx's code for a request the client abandoned.
const statusClientClosed = 499

// ErrorBody is the single error shape every endpoint returns.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

type ErrorDetail struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// ErrorHandler maps domain and framework errors to the JSON envelope.
// Unknown errors become 500 and are logged with their full chain; the
// client never sees internal details.
func ErrorHandler(log *slog.Logger, onServerError func(*http.Request, error)) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		// The request logger handles the error first (HandleError) and Echo
		// calls us again afterwards; the error is already in the request log.
		if resp, uerr := echo.UnwrapResponse(c.Response()); uerr == nil && resp.Committed {
			return
		}

		status, body := classify(err)
		if ae, ok := apperr.As(err); ok && ae.RetryAfter > 0 {
			c.Response().Header().Set("Retry-After", strconv.Itoa(int(ae.RetryAfter.Seconds()+0.999)))
		}
		if status >= 500 {
			log.Error("request failed", "err", err, "path", c.Request().URL.Path,
				"request_id", c.Response().Header().Get(echo.HeaderXRequestID))
			if onServerError != nil {
				onServerError(c.Request(), err)
			}
		}

		var werr error
		if c.Request().Method == http.MethodHead {
			werr = c.NoContent(status)
		} else {
			werr = c.JSON(status, body)
		}
		if werr != nil {
			log.Error("write error response", "err", werr)
		}
	}
}

func classify(err error) (int, ErrorBody) {
	if ae, ok := apperr.As(err); ok {
		return statusFor(ae.Kind), ErrorBody{ErrorDetail{Code: ae.Code, Message: ae.Message, Fields: ae.Fields}}
	}

	var sc echo.HTTPStatusCoder
	if errors.As(err, &sc) {
		status := sc.StatusCode()
		return status, ErrorBody{ErrorDetail{Code: codeForStatus(status), Message: http.StatusText(status)}}
	}

	// The client went away (navigated, closed the tab). Nothing failed on
	// our side; 499 keeps it out of the error log.
	if errors.Is(err, context.Canceled) {
		return statusClientClosed, ErrorBody{ErrorDetail{Code: "client_closed", Message: "client closed the request"}}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusServiceUnavailable, ErrorBody{ErrorDetail{Code: "timeout", Message: "request timed out"}}
	}
	return http.StatusInternalServerError, ErrorBody{ErrorDetail{Code: "internal", Message: "internal server error"}}
}

func statusFor(k apperr.Kind) int {
	switch k {
	case apperr.KindNotFound:
		return http.StatusNotFound
	case apperr.KindValidation:
		return http.StatusBadRequest
	case apperr.KindConflict:
		return http.StatusConflict
	case apperr.KindUnprocessable:
		return http.StatusUnprocessableEntity
	case apperr.KindUnauthorized:
		return http.StatusUnauthorized
	case apperr.KindForbidden:
		return http.StatusForbidden
	case apperr.KindRateLimited:
		return http.StatusTooManyRequests
	default:
		return http.StatusInternalServerError
	}
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusRequestEntityTooLarge:
		return "payload_too_large"
	case http.StatusServiceUnavailable:
		return "unavailable"
	default:
		if status >= 500 {
			return "internal"
		}
		return "http_error"
	}
}
