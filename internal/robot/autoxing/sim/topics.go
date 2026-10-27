package sim

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	pushEvery      = 100 * time.Millisecond
	poseIdleEvery  = time.Second // the recording shows about one pose a second at rest
	poseMoveEvery  = 250 * time.Millisecond
	planMoveEvery  = 500 * time.Millisecond
	topicWriteWait = 2 * time.Second
)

// pushedUnasked are sent to every new connection whether enabled or not,
// as the robot did in the recording.
var pushedUnasked = []string{"/robot/footprint", "/ws_connections"}

// subscriber is one WebSocket connection and what it has been sent.
type subscriber struct {
	mu       sync.Mutex
	enabled  map[string]bool
	replayed time.Duration // replay time up to which trace frames went out
	poseAt   time.Time
	planAt   time.Time
	planSent string // action id and state of the last /planning_state
}

// serveTopics speaks the robot's topic protocol: {"enable_topic": name or
// [names]} and {"disable_topic": …}, answered with {"enabled_topics": […]}
// and the topic's current value, then updates as they happen.
func (s *Sim) serveTopics(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // a LAN robot checks no origin
	if err != nil {
		return // Accept has answered the client
	}
	defer func() { _ = conn.CloseNow() }()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	sub := &subscriber{enabled: map[string]bool{}, replayed: s.elapsed(s.clock.Now())}
	s.mu.Lock()
	var hello []json.RawMessage
	for _, t := range pushedUnasked {
		if raw, ok := s.trace.first(t); ok {
			hello = append(hello, raw)
		}
	}
	s.mu.Unlock()
	if !write(ctx, conn, hello...) {
		return
	}
	go s.push(ctx, cancel, conn, sub)

	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			Enable  json.RawMessage `json:"enable_topic"`
			Disable json.RawMessage `json:"disable_topic"`
		}
		if json.Unmarshal(b, &req) != nil {
			continue
		}
		on, off := topicList(req.Enable), topicList(req.Disable)
		now := s.clock.Now()
		s.mu.Lock()
		s.advanceLocked(now)
		var out []json.RawMessage
		sub.mu.Lock()
		for _, t := range off {
			delete(sub.enabled, t)
		}
		var fresh []string
		for _, t := range on {
			if !sub.enabled[t] {
				sub.enabled[t] = true
				fresh = append(fresh, t)
			}
		}
		names := make([]string, 0, len(sub.enabled))
		for t := range sub.enabled {
			names = append(names, t)
		}
		sort.Strings(names)
		ack, _ := json.Marshal(map[string]any{"enabled_topics": names})
		out = append(out, ack)
		for _, t := range fresh {
			if raw := s.messageLocked(now, t); raw != nil {
				out = append(out, raw)
				sub.noteSentLocked(s, now, t)
			}
		}
		sub.mu.Unlock()
		s.mu.Unlock()
		if !write(ctx, conn, out...) {
			return
		}
	}
}

// push sends what changed since the last round: replayed trace frames on
// enabled topics and the simulator's own pose and planning state.
func (s *Sim) push(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, sub *subscriber) {
	defer cancel()
	t := time.NewTicker(pushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := s.clock.Now()
		s.mu.Lock()
		s.advanceLocked(now)
		sub.mu.Lock()
		var out []json.RawMessage
		to := s.elapsed(now)
		for _, f := range s.trace.between(sub.replayed, to) {
			if sub.enabled[f.Topic] && f.Topic != topicPose && f.Topic != topicPlan {
				out = append(out, s.adjustLocked(f.Topic, f.Raw))
			}
		}
		sub.replayed = max(sub.replayed, to)
		moving := s.movingLocked()
		if sub.enabled[topicPose] && now.Sub(sub.poseAt) >= cond(moving, poseMoveEvery, poseIdleEvery) {
			out = append(out, s.poseMessageLocked())
			sub.poseAt = now
		}
		if sub.enabled[topicPlan] && (sub.planSent != s.planKeyLocked() || moving && now.Sub(sub.planAt) >= planMoveEvery) {
			out = append(out, s.planMessageLocked())
			sub.noteSentLocked(s, now, topicPlan)
		}
		sub.mu.Unlock()
		s.mu.Unlock()
		if !write(ctx, conn, out...) {
			return
		}
	}
}

func (sub *subscriber) noteSentLocked(s *Sim, now time.Time, topic string) {
	switch topic {
	case topicPose:
		sub.poseAt = now
	case topicPlan:
		sub.planAt, sub.planSent = now, s.planKeyLocked()
	}
}

// planKeyLocked changes whenever /planning_state has news beyond the
// remaining distance.
func (s *Sim) planKeyLocked() string {
	if s.cur == nil {
		return ""
	}
	b, _ := json.Marshal([]any{s.cur.ID, s.cur.State})
	return string(b)
}

func topicList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(raw, &many) // anything else enables nothing
	return many
}

func write(ctx context.Context, conn *websocket.Conn, msgs ...json.RawMessage) bool {
	for _, m := range msgs {
		wctx, cancel := context.WithTimeout(ctx, topicWriteWait)
		err := conn.Write(wctx, websocket.MessageText, m)
		cancel()
		if err != nil {
			return false
		}
	}
	return true
}

func cond[T any](ok bool, a, b T) T {
	if ok {
		return a
	}
	return b
}
