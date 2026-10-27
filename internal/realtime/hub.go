// Package realtime pushes changes to screens over WebSocket. Messages are
// hints, not the source of truth: clients reload state over REST after a
// reconnect, so a lost message costs a refresh, never data.
package realtime

import (
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	ChannelKitchen = "kitchen"
	guestPrefix    = "guest:"
	robotPrefix    = "robot:"

	// MessageResync asks clients to reload everything over REST.
	MessageResync = "resync"
	messageHello  = "hello"

	sendBuffer = 64
)

// GuestChannel carries updates for one order to the guest screen.
func GuestChannel(orderID uuid.UUID) string { return guestPrefix + orderID.String() }

// IsGuestChannel reports whether ch is a guest:<order-id> channel.
func IsGuestChannel(ch string) bool { return strings.HasPrefix(ch, guestPrefix) }

// RobotChannel carries one robot's trips to the screen mounted on it.
func RobotChannel(robotID uuid.UUID) string { return robotPrefix + robotID.String() }

// RobotChannelID returns the robot of a robot:<id> channel.
func RobotChannelID(ch string) (uuid.UUID, bool) {
	rest, ok := strings.CutPrefix(ch, robotPrefix)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rest)
	return id, err == nil
}

// validChannel accepts the channels a client may subscribe to; who may
// subscribe is the Authorizer's decision.
func validChannel(ch string) bool {
	if ch == ChannelKitchen {
		return true
	}
	if rest, ok := strings.CutPrefix(ch, guestPrefix); ok {
		_, err := uuid.Parse(rest)
		return err == nil
	}
	_, ok := RobotChannelID(ch)
	return ok
}

type Message struct {
	Type    string    `json:"type"`
	Channel string    `json:"channel,omitempty"`
	EventID int64     `json:"event_id,omitempty"`
	Time    time.Time `json:"ts"`
	Data    any       `json:"data,omitempty"`
	// Detail is the event's own payload where the client needs more than
	// the new state, e.g. which tray a guest touched by mistake.
	Detail json.RawMessage `json:"detail,omitempty"`
}

type client struct {
	send      chan []byte
	channels  []string
	closeSlow func()
}

type Hub struct {
	log  *slog.Logger
	mu   sync.RWMutex
	subs map[string]map[*client]struct{}
	all  map[*client]struct{}
}

func NewHub(log *slog.Logger) *Hub {
	return &Hub{log: log, subs: map[string]map[*client]struct{}{}, all: map[*client]struct{}{}}
}

func (h *Hub) subscribe(channels []string, closeSlow func()) *client {
	c := &client{send: make(chan []byte, sendBuffer), channels: channels, closeSlow: closeSlow}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.all[c] = struct{}{}
	for _, ch := range channels {
		if h.subs[ch] == nil {
			h.subs[ch] = map[*client]struct{}{}
		}
		h.subs[ch][c] = struct{}{}
	}
	return c
}

func (h *Hub) unsubscribe(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.all, c)
	for _, ch := range c.channels {
		delete(h.subs[ch], c)
		if len(h.subs[ch]) == 0 {
			delete(h.subs, ch)
		}
	}
}

// Publish sends m to every subscriber of m.Channel without blocking. A
// client whose buffer is full is disconnected; it reconnects and reloads.
func (h *Hub) Publish(m Message) {
	h.mu.RLock()
	targets := make([]*client, 0, len(h.subs[m.Channel]))
	for c := range h.subs[m.Channel] {
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	h.deliver(m, targets)
}

// Broadcast sends m to every connected client.
func (h *Hub) Broadcast(m Message) {
	h.mu.RLock()
	targets := make([]*client, 0, len(h.all))
	for c := range h.all {
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	h.deliver(m, targets)
}

func (h *Hub) deliver(m Message, targets []*client) {
	if len(targets) == 0 {
		return
	}
	if m.Time.IsZero() {
		m.Time = time.Now().UTC()
	}
	b, err := json.Marshal(m)
	if err != nil {
		h.log.Error("realtime: marshal message", "type", m.Type, "err", err)
		return
	}
	for _, c := range targets {
		select {
		case c.send <- b:
		default:
			h.log.Warn("realtime: client too slow, disconnecting", "channel", m.Channel)
			c.closeSlow()
		}
	}
}

// Clients reports the number of connected clients.
func (h *Hub) Clients() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.all)
}
