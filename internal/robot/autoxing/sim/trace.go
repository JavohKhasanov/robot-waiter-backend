package sim

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// Recorded traces shipped with the simulator, from the field test at the
// client's office on 26.10.2026 (capture/ in the project folder):
//
//	charger-ok           trace-20261026-104529: docked after a recharge, healthy
//	charger-motor-fault  trace-20261026-104153: docked with the motor
//	                     DISCONNECT_ERROR, then switched to remote control
//
//go:embed traces/*.jsonl
var builtin embed.FS

// DefaultTrace is the healthy robot.
const DefaultTrace = "charger-ok"

// Frame is one topic message of a trace and when it arrived, counted from
// the start of the recording.
type Frame struct {
	At    time.Duration
	Topic string
	Raw   json.RawMessage
}

type Trace struct {
	Name   string
	Frames []Frame
	// Length is one loop of the replay.
	Length time.Duration
}

// BuiltinTraces lists the traces shipped with the simulator.
func BuiltinTraces() []string {
	entries, _ := builtin.ReadDir("traces") // embedded at build time, cannot fail
	var out []string
	for _, e := range entries {
		out = append(out, strings.TrimSuffix(e.Name(), ".jsonl"))
	}
	sort.Strings(out)
	return out
}

// LoadTrace opens a built-in trace by name or a .jsonl file by path.
func LoadTrace(nameOrPath string) (*Trace, error) {
	if b, err := builtin.ReadFile("traces/" + nameOrPath + ".jsonl"); err == nil {
		return ParseTrace(nameOrPath, bytes.NewReader(b))
	}
	f, err := os.Open(nameOrPath)
	if err != nil {
		return nil, fmt.Errorf("sim: trace %q is neither built in (%s) nor a file: %w", nameOrPath, strings.Join(BuiltinTraces(), ", "), err)
	}
	defer f.Close()
	return ParseTrace(strings.TrimSuffix(path.Base(nameOrPath), ".jsonl"), f)
}

// ParseTrace reads one JSON message per line as robot-watch.py writes it.
// Lines without a topic (the robot's "enabled_topics" replies) are skipped.
// Timing comes from "_rx", the receive time newer recordings add. Older
// ones have none, so the robot's own 1 Hz /battery_state "secs" paces them
// and the messages between two battery ticks are spread evenly between
// them, keeping their recorded order.
func ParseTrace(name string, r io.Reader) (*Trace, error) {
	type line struct {
		raw   []byte
		topic string
		rx    *float64
		secs  *float64
	}
	var lines []line
	useRx := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for n := 1; sc.Scan(); n++ {
		b := bytes.TrimSpace(sc.Bytes())
		if len(b) == 0 {
			continue
		}
		var m struct {
			Topic string   `json:"topic"`
			Rx    *float64 `json:"_rx"`
			Secs  *float64 `json:"secs"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("sim: trace %s line %d: %w", name, n, err)
		}
		if m.Topic == "" {
			continue
		}
		useRx = useRx || m.Rx != nil
		lines = append(lines, line{raw: bytes.Clone(b), topic: m.Topic, rx: m.Rx, secs: m.Secs})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("sim: read trace %s: %w", name, err)
	}

	// Offsets of the lines that carry a clock reading.
	at := make([]time.Duration, len(lines))
	var ticks []int
	var t0 float64
	for i, l := range lines {
		c := l.secs
		if useRx {
			c = l.rx
		} else if l.topic != "/battery_state" {
			c = nil
		}
		if c == nil {
			continue
		}
		if len(ticks) == 0 {
			t0 = *c
		}
		at[i] = time.Duration((*c - t0) * float64(time.Second))
		if len(ticks) > 0 {
			at[i] = max(at[i], at[ticks[len(ticks)-1]])
		}
		ticks = append(ticks, i)
	}
	// Lines without one share the gap to the next tick (a second after the
	// last tick); lines before the first tick start the replay.
	for k := -1; k < len(ticks); k++ {
		from, to := 0, len(lines)
		var start, end time.Duration
		if k >= 0 {
			from, start, end = ticks[k]+1, at[ticks[k]], at[ticks[k]]+time.Second
		}
		if k+1 < len(ticks) {
			to, end = ticks[k+1], at[ticks[k+1]] // the first tick is at 0
		}
		for i := from; i < to; i++ {
			at[i] = start + (end-start)*time.Duration(i-from+1)/time.Duration(to-from+1)
		}
	}

	t := &Trace{Name: name}
	for i, l := range lines {
		raw := json.RawMessage(l.raw)
		if l.rx != nil {
			raw = withoutRx(raw) // the robot never sends it
		}
		t.Frames = append(t.Frames, Frame{At: at[i], Topic: l.topic, Raw: raw})
	}
	if len(t.Frames) == 0 {
		return nil, fmt.Errorf("sim: trace %s has no topic messages", name)
	}
	t.Length = t.Frames[len(t.Frames)-1].At + time.Second
	return t, nil
}

func withoutRx(raw json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	delete(m, "_rx")
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}

// latest returns the newest message of each topic at pos within one loop.
// A topic not yet seen at pos takes its first message: the robot was in
// that state before the recording began.
func (t *Trace) latest(pos time.Duration) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, f := range t.Frames {
		if _, seen := out[f.Topic]; f.At <= pos || !seen {
			out[f.Topic] = f.Raw
		}
	}
	return out
}

// pos maps time since the replay began to a position in the loop.
func (t *Trace) pos(elapsed time.Duration) time.Duration {
	return elapsed % t.Length
}

// between returns the frames that play in the replay window (from, to],
// both measured from the start of the replay. A window longer than one
// loop is cut to the last loop rather than flooding the client.
func (t *Trace) between(from, to time.Duration) []Frame {
	if to <= from {
		return nil
	}
	from = max(from, to-t.Length)
	var out []Frame
	for loop := from / t.Length; loop <= to/t.Length; loop++ {
		base := loop * t.Length
		for _, f := range t.Frames {
			if at := base + f.At; at > from && at <= to {
				out = append(out, f)
			}
		}
	}
	return out
}

// first returns the first message of topic, if the trace has one.
func (t *Trace) first(topic string) (json.RawMessage, bool) {
	for _, f := range t.Frames {
		if f.Topic == topic {
			return f.Raw, true
		}
	}
	return nil, false
}
