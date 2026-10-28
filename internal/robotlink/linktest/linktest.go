// Package linktest is a robot's app in Go for tests: it dials a server's
// robot link and relays to a robot API, such as the simulator. The Android
// app (robot-waiter-mobile) speaks the same protocol.
package linktest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/local"
)

type frame struct {
	ID     uint64          `json:"id,omitempty"`
	Op     string          `json:"op,omitempty"`
	Method string          `json:"method,omitempty"`
	Path   string          `json:"path,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
	Topics []string        `json:"topics,omitempty"`
	WaitMS int64           `json:"wait_ms,omitempty"`
}

// Run connects to linkURL (ws://…/api/v1/robot-link) with key and serves
// calls against api (http://host:port) until ctx ends or the link drops.
func Run(ctx context.Context, linkURL, key, api string) error {
	conn, _, err := websocket.Dial(ctx, linkURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Device-Key": {key}},
	})
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(4 << 20)

	hello, _ := json.Marshal(map[string]string{"op": "hello", "app": "linktest", "device": "go", "api": api})
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		return err
	}
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var req frame
		if err := json.Unmarshal(b, &req); err != nil {
			continue
		}
		go func() {
			out := serve(ctx, api, req)
			_ = conn.Write(ctx, websocket.MessageText, out)
		}()
	}
}

func serve(ctx context.Context, api string, req frame) []byte {
	reply := map[string]any{"id": req.ID}
	switch req.Op {
	case "http":
		var body io.Reader
		if len(req.Body) > 0 {
			body = bytes.NewReader(req.Body)
		}
		hr, err := http.NewRequestWithContext(ctx, req.Method, api+req.Path, body)
		if err == nil {
			var resp *http.Response
			if resp, err = http.DefaultClient.Do(hr); err == nil {
				data, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				reply["status"], reply["body"] = resp.StatusCode, string(data)
			}
		}
		if err != nil {
			reply["error"] = err.Error()
		}
	case "topics":
		tctx, cancel := context.WithTimeout(ctx, time.Duration(req.WaitMS)*time.Millisecond)
		defer cancel()
		conn, _, err := websocket.Dial(tctx, "ws"+strings.TrimPrefix(api, "http")+"/ws/v2/topics", nil)
		if err != nil {
			reply["error"] = err.Error()
			break
		}
		defer func() { _ = conn.CloseNow() }()
		msgs, err := local.CollectTopics(tctx, req.Topics, func(m []byte) error {
			return conn.Write(tctx, websocket.MessageText, m)
		}, func() ([]byte, error) {
			_, b, err := conn.Read(tctx)
			return b, err
		})
		if err != nil {
			reply["error"] = err.Error()
			break
		}
		reply["topics"] = msgs
	default:
		reply["error"] = "unknown op " + req.Op
	}
	b, _ := json.Marshal(reply)
	return b
}
