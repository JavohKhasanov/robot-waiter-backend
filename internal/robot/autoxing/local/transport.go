package local

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// Transport carries calls to the robot's API: straight over the LAN, or
// through the robot's own app when the server sits outside the restaurant.
type Transport interface {
	// Do makes one REST call. A robot that cannot be reached is
	// robot.ErrUnavailable; an HTTP error status is not an error here.
	Do(ctx context.Context, method, path string, body []byte) (status int, data []byte, err error)
	// Topics subscribes to WebSocket topics and returns the first message
	// of each that arrives within wait.
	Topics(ctx context.Context, topics []string, wait time.Duration) (map[string]json.RawMessage, error)
}

// MaxBody caps a response read from the robot; maps are the largest.
const MaxBody = 32 << 20

// lan reaches the robot directly on the restaurant network.
type lan struct {
	base string // http://host:port
	http *http.Client
}

func (l *lan) Do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, r)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", robot.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
	if err != nil {
		return 0, nil, fmt.Errorf("read: %w", err)
	}
	return resp.StatusCode, data, nil
}

func (l *lan) Topics(ctx context.Context, topics []string, wait time.Duration) (map[string]json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(l.base, "http") + "/ws/v2/topics"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("local: websocket: %w: %w", robot.ErrUnavailable, err)
	}
	defer func() { _ = conn.CloseNow() }() // read-only probe; nothing to flush
	conn.SetReadLimit(4 << 20)             // map and costmap topics are large
	return CollectTopics(ctx, topics, func(m []byte) error {
		return conn.Write(ctx, websocket.MessageText, m)
	}, func() ([]byte, error) {
		_, b, err := conn.Read(ctx)
		return b, err
	})
}

// CollectTopics subscribes through send and reads with recv until each
// topic has delivered a message or ctx ends. The robot also pushes topics
// nobody asked for (/slam/state, /robot/footprint, …); only the requested
// ones count. Running out of time is not an error: what arrived is returned.
func CollectTopics(ctx context.Context, topics []string, send func([]byte) error, recv func() ([]byte, error)) (map[string]json.RawMessage, error) {
	sub, _ := json.Marshal(map[string][]string{"enable_topic": topics})
	if err := send(sub); err != nil {
		return nil, fmt.Errorf("local: subscribe: %w", err)
	}
	wanted := map[string]bool{}
	for _, t := range topics {
		wanted[t] = true
	}
	out := map[string]json.RawMessage{}
	for len(out) < len(wanted) {
		b, err := recv()
		if err != nil {
			if ctx.Err() != nil {
				return out, nil
			}
			return out, fmt.Errorf("local: read: %w", err)
		}
		var m struct {
			Topic string `json:"topic"`
		}
		if json.Unmarshal(b, &m) == nil && wanted[m.Topic] {
			if _, seen := out[m.Topic]; !seen {
				out[m.Topic] = b
			}
		}
	}
	return out, nil
}
