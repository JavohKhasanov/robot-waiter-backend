// Package robotlink lets a robot reach a server outside the restaurant. Our
// app on the robot's head unit dials out to the server over a WebSocket and
// relays the robot's LAN API (docs/03, section 6) for it, so nothing
// listens on the restaurant's network and no router is configured. The
// LAN driver runs unchanged on top: Hub.Transport stands in for the LAN.
//
// Frames are JSON text.
//
//	app → server  {"op":"hello","app":"0.2.0","device":"…","api":"http://127.0.0.1:8090"}
//	server → app  {"id":1,"op":"http","method":"GET","path":"/chassis/moves","body":{…}}
//	              {"id":2,"op":"topics","topics":["/tracked_pose"],"wait_ms":3000}
//	app → server  {"id":1,"status":200,"body":"<response text>"}
//	              {"id":2,"topics":{"/tracked_pose":{…}}}
//	              {"id":3,"error":"connection refused"}  the app could not reach the robot
//
// The app runs only the calls the LAN driver makes (see the app's
// allowlist), so a compromised server cannot reach the rest of the API.
package robotlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/local"
)

const (
	helloTimeout = 10 * time.Second
	// CheckEvery is how often a link is pinged and its key checked again.
	CheckEvery = 20 * time.Second
	// A topics call waits this much longer than its own wait for the reply.
	topicsGrace = 5 * time.Second
	// Responses carry maps; JSON escaping can double their size.
	readLimit = 2*local.MaxBody + 1<<20
)

// Hello is what the app reports about itself when it connects.
type Hello struct {
	App    string `json:"app"`    // app version
	Device string `json:"device"` // head unit model and Android version
	API    string `json:"api"`    // where the app reaches the robot's API
}

// Info describes a robot's live link.
type Info struct {
	Hello
	Since time.Time
}

type request struct {
	ID     uint64          `json:"id"`
	Op     string          `json:"op"`
	Method string          `json:"method,omitempty"`
	Path   string          `json:"path,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
	Topics []string        `json:"topics,omitempty"`
	WaitMS int64           `json:"wait_ms,omitempty"`
}

type reply struct {
	ID     uint64                     `json:"id"`
	Op     string                     `json:"op"`
	Status int                        `json:"status"`
	Body   string                     `json:"body"`
	Topics map[string]json.RawMessage `json:"topics"`
	Error  string                     `json:"error"`
	Hello
}

// Hub holds the live link of each robot.
type Hub struct {
	clock clock.Clock
	log   *slog.Logger
	// CheckEvery overrides the package default; tests shorten it.
	CheckEvery time.Duration

	mu    sync.Mutex
	links map[uuid.UUID]*link
}

func NewHub(clk clock.Clock, log *slog.Logger) *Hub {
	return &Hub{clock: clk, log: log, CheckEvery: CheckEvery, links: map[uuid.UUID]*link{}}
}

type link struct {
	conn  *websocket.Conn
	info  Info
	next  atomic.Uint64
	done  chan struct{}
	mu    sync.Mutex
	calls map[uint64]chan reply
}

var errNoLink = fmt.Errorf("%w: the robot's app is not connected", robot.ErrUnavailable)

// Serve runs a robot's link until the connection ends. A newer link for
// the same robot replaces the older one. valid is asked again every
// CheckEvery, so a revoked or replaced key ends its link; nil skips it.
func (h *Hub) Serve(ctx context.Context, robotID uuid.UUID, conn *websocket.Conn, valid func(context.Context) error) error {
	conn.SetReadLimit(readLimit)
	hctx, cancel := context.WithTimeout(ctx, helloTimeout)
	_, b, err := conn.Read(hctx)
	cancel()
	if err != nil {
		return fmt.Errorf("robotlink: hello: %w", err)
	}
	var hello reply
	if err := json.Unmarshal(b, &hello); err != nil || hello.Op != "hello" {
		_ = conn.Close(websocket.StatusPolicyViolation, "expected hello")
		return errors.New("robotlink: first frame is not hello")
	}

	l := &link{conn: conn, info: Info{Hello: hello.Hello, Since: h.clock.Now()}, done: make(chan struct{}), calls: map[uint64]chan reply{}}
	h.mu.Lock()
	old := h.links[robotID]
	h.links[robotID] = l
	h.mu.Unlock()
	if old != nil {
		_ = old.conn.Close(websocket.StatusPolicyViolation, "replaced by a newer connection")
	}
	h.log.Info("robot link up", "robot_id", robotID, "app", hello.App, "device", hello.Device, "api", hello.API)

	defer func() {
		h.mu.Lock()
		if h.links[robotID] == l {
			delete(h.links, robotID)
		}
		h.mu.Unlock()
		close(l.done)
		_ = conn.CloseNow()
		h.log.Info("robot link down", "robot_id", robotID)
	}()

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go h.keepAlive(ctx, conn, valid, stop)

	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return nil // closed, replaced or timed out: the robot is offline
		}
		var r reply
		if err := json.Unmarshal(b, &r); err != nil || r.ID == 0 {
			continue
		}
		l.mu.Lock()
		ch := l.calls[r.ID]
		delete(l.calls, r.ID)
		l.mu.Unlock()
		if ch != nil {
			ch <- r
		}
	}
}

func (h *Hub) keepAlive(ctx context.Context, conn *websocket.Conn, valid func(context.Context) error, stop func()) {
	t := time.NewTicker(h.CheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cctx, cancel := context.WithTimeout(ctx, h.CheckEvery/2)
			err := conn.Ping(cctx)
			if err == nil && valid != nil {
				if err = valid(cctx); err != nil {
					_ = conn.Close(websocket.StatusPolicyViolation, "key no longer valid")
				}
			}
			cancel()
			if err != nil {
				stop()
				return
			}
		}
	}
}

// Link reports a robot's live link, if its app is connected.
func (h *Hub) Link(robotID uuid.UUID) (Info, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l, ok := h.links[robotID]
	if !ok {
		return Info{}, false
	}
	return l.info, true
}

func (h *Hub) call(ctx context.Context, robotID uuid.UUID, req request) (reply, error) {
	h.mu.Lock()
	l := h.links[robotID]
	h.mu.Unlock()
	if l == nil {
		return reply{}, errNoLink
	}
	req.ID = l.next.Add(1)
	ch := make(chan reply, 1)
	l.mu.Lock()
	l.calls[req.ID] = ch
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		delete(l.calls, req.ID)
		l.mu.Unlock()
	}()

	b, err := json.Marshal(req)
	if err != nil {
		return reply{}, err
	}
	if err := l.conn.Write(ctx, websocket.MessageText, b); err != nil {
		return reply{}, fmt.Errorf("%w: %w", robot.ErrUnavailable, err)
	}
	select {
	case r := <-ch:
		if r.Error != "" {
			return r, fmt.Errorf("%w: %s", robot.ErrUnavailable, r.Error)
		}
		return r, nil
	case <-l.done:
		return reply{}, errNoLink
	case <-ctx.Done():
		return reply{}, fmt.Errorf("%w: %w", robot.ErrUnavailable, ctx.Err())
	}
}

// Transport is the robot's API as the LAN driver sees it, carried by the
// robot's app.
func (h *Hub) Transport(robotID uuid.UUID) local.Transport { return transport{h, robotID} }

type transport struct {
	h       *Hub
	robotID uuid.UUID
}

func (t transport) Do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	r, err := t.h.call(ctx, t.robotID, request{Op: "http", Method: method, Path: path, Body: body})
	if err != nil {
		return 0, nil, err
	}
	return r.Status, []byte(r.Body), nil
}

func (t transport) Topics(ctx context.Context, topics []string, wait time.Duration) (map[string]json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+topicsGrace)
	defer cancel()
	r, err := t.h.call(ctx, t.robotID, request{Op: "topics", Topics: topics, WaitMS: wait.Milliseconds()})
	if err != nil {
		return nil, err
	}
	if r.Topics == nil {
		r.Topics = map[string]json.RawMessage{}
	}
	return r.Topics, nil
}
