// Package cloud talks to the AutoXing cloud API. Deliveries run here: a
// task created in the cloud is executed on the robot by AutoXing's delivery
// app (CarPad), which handles stops, tray lights, voice and the pickup gate.
// Needs internet. Facts behind this package: docs/03 §M2–M5.
package cloud

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// DefaultHosts are tried in order; the first that issues a token is kept.
var DefaultHosts = []string{"https://api.autoxing.com", "https://apiglobal.autoxing.com"}

const (
	requestTimeout = 15 * time.Second
	// Refresh this long before the token expires.
	tokenMargin = time.Minute
	// Used when the token response carries no expireTime.
	defaultTokenTTL = 10 * time.Minute
)

// Config holds the credentials from the AutoXing developer console. All
// three are required: AppCode authorises the token request itself.
type Config struct {
	AppID     string
	AppSecret string
	AppCode   string
	Hosts     []string // empty: DefaultHosts
}

func (c Config) Complete() bool { return c.AppID != "" && c.AppSecret != "" && c.AppCode != "" }

type Client struct {
	cfg   Config
	http  *http.Client
	clock clock.Clock

	mu      sync.Mutex
	host    string
	token   string
	expires time.Time
}

func New(cfg Config, clk clock.Clock) (*Client, error) {
	if !cfg.Complete() {
		return nil, errors.New("cloud: AppID, AppSecret and AppCode are all required")
	}
	if len(cfg.Hosts) == 0 {
		cfg.Hosts = DefaultHosts
	}
	return &Client{cfg: cfg, http: &http.Client{Timeout: requestTimeout}, clock: clk}, nil
}

// Host returns the API host that issued the current token.
func (c *Client) Host() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.host
}

// envelope wraps every cloud response.
type envelope struct {
	Status  int             `json:"status"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// APIError is a response the cloud rejected.
type APIError struct {
	HTTPStatus int
	Status     int
	Message    string
	Path       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("cloud: %s: http %d, status %d: %s", e.Path, e.HTTPStatus, e.Status, e.Message)
}

// Token returns a valid token, requesting a new one when needed.
func (c *Client) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.clock.Now().Add(tokenMargin).Before(c.expires) {
		return c.token, nil
	}
	return c.issueLocked(ctx)
}

func (c *Client) issueLocked(ctx context.Context) (string, error) {
	var errs []error
	hosts := c.cfg.Hosts
	if c.host != "" {
		hosts = append([]string{c.host}, hosts...)
	}
	tried := map[string]bool{}
	for _, host := range hosts {
		if tried[host] {
			continue
		}
		tried[host] = true
		ts := c.clock.Now().UnixMilli()
		sum := md5.Sum([]byte(fmt.Sprintf("%s%d%s", c.cfg.AppID, ts, c.cfg.AppSecret)))
		body := map[string]any{"appId": c.cfg.AppID, "timestamp": ts, "sign": hex.EncodeToString(sum[:])}
		var data struct {
			Token      string `json:"token"`
			ExpireTime int64  `json:"expireTime"` // seconds
		}
		err := c.send(ctx, host, http.MethodPost, "/auth/v1.1/token", body, map[string]string{"Authorization": appCode(c.cfg.AppCode)}, &data)
		if err == nil && data.Token == "" {
			err = errors.New("cloud: token response has no token")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", host, err))
			continue
		}
		ttl := time.Duration(data.ExpireTime) * time.Second
		if ttl <= 0 {
			ttl = defaultTokenTTL
		}
		c.host, c.token, c.expires = host, data.Token, c.clock.Now().Add(ttl)
		return c.token, nil
	}
	return "", fmt.Errorf("cloud: no host issued a token: %w", errors.Join(errs...))
}

// Do calls an API path with the current token. A rejected token is renewed
// once and the call repeated.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	for attempt := 0; ; attempt++ {
		token, err := c.Token(ctx)
		if err != nil {
			return err
		}
		headers := map[string]string{"X-Token": token, "Authorization": appCode(c.cfg.AppCode)}
		err = c.send(ctx, c.Host(), method, path, body, headers, out)
		var apiErr *APIError
		if attempt == 0 && errors.As(err, &apiErr) && (apiErr.HTTPStatus == 401 || apiErr.HTTPStatus == 403) {
			c.mu.Lock()
			c.token = ""
			c.mu.Unlock()
			continue
		}
		return err
	}
}

func (c *Client) send(ctx context.Context, host, method, path string, body any, headers map[string]string, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("cloud: encode %s: %w", path, err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, host+path, r)
	if err != nil {
		return fmt.Errorf("cloud: %s %s: %w", method, path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("cloud: %s %s: %w: %w", method, path, robot.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("cloud: read %s: %w", path, err)
	}
	var env envelope
	jsonErr := json.Unmarshal(raw, &env)
	if resp.StatusCode != http.StatusOK || jsonErr != nil || (env.Status != 0 && env.Status != 200) {
		msg := env.Message
		if msg == "" {
			msg = snippet(raw)
		}
		return &APIError{HTTPStatus: resp.StatusCode, Status: env.Status, Message: msg, Path: path}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("cloud: decode %s: %w (%s)", path, err, snippet(env.Data))
	}
	return nil
}

func appCode(code string) string {
	if strings.HasPrefix(strings.ToUpper(code), "APPCODE ") {
		return code
	}
	return "APPCODE " + code
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
