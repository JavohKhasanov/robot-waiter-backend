package httpapi

import (
	"net/http"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/realtime"
)

// WSAuthorizer checks socket subscriptions. Browsers cannot set headers on
// a WebSocket, so credentials come as query parameters: access_token for
// the kitchen channel, device_key for guest channels. The request log
// records the path only, never the query.
func WSAuthorizer(staff authmw.StaffAuthenticator, devices authmw.DeviceAuthenticator) realtime.Authorizer {
	return func(r *http.Request, channels []string) error {
		var needStaff, needDevice bool
		for _, ch := range channels {
			switch {
			case ch == realtime.ChannelKitchen:
				needStaff = true
			case realtime.IsGuestChannel(ch):
				needDevice = true
			default:
				return apperr.Forbidden("forbidden", "channel not allowed")
			}
		}
		q := r.URL.Query()
		if needStaff {
			if _, err := staff.Authenticate(q.Get("access_token")); err != nil {
				return err
			}
		}
		if needDevice {
			if _, err := devices.Authenticate(r.Context(), q.Get("device_key")); err != nil {
				return err
			}
		}
		return nil
	}
}
