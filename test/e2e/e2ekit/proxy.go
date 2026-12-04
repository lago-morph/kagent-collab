//go:build e2e

package e2ekit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/liveview"
)

// Proxy is a client for the collab proxy: /ui/api/*, its SSE stream and the
// external entry POST /agents/{ns}/{name}.
type Proxy struct {
	URL string
}

// Proxy returns the proxy client of the Env.
func (e *Env) Proxy() *Proxy { return &Proxy{URL: e.ProxyURL} }

var httpClient = &http.Client{Timeout: 30 * time.Second}

func (p *Proxy) raw(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return b, fmt.Errorf("GET %s: HTTP %d: %s", path, resp.StatusCode, bytes.TrimSpace(b))
	}
	return b, nil
}

func (p *Proxy) getJSON(ctx context.Context, path string, v any) error {
	b, err := p.raw(ctx, path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// Readyz returns the HTTP status and body of /readyz.
func (p *Proxy) Readyz(ctx context.Context) (int, string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/readyz", nil)
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b)), nil
}

// Health is GET /ui/api/health.
func (p *Proxy) Health(ctx context.Context) (*admin.HealthResponse, error) {
	var h admin.HealthResponse
	return &h, p.getJSON(ctx, "/ui/api/health", &h)
}

// Snapshot is GET /ui/api/snapshot.
func (p *Proxy) Snapshot(ctx context.Context) (*liveview.Snapshot, error) {
	var s liveview.Snapshot
	return &s, p.getJSON(ctx, "/ui/api/snapshot", &s)
}

// Message is GET /ui/api/messages/{id}, the forwarder's record of a message.
func (p *Proxy) Message(ctx context.Context, id string) (*liveview.Message, error) {
	var m liveview.Message
	return &m, p.getJSON(ctx, "/ui/api/messages/"+id, &m)
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("JSON-RPC %d %s %s", e.Code, e.Message, e.Data) }

// CollabCode is data.collab_code, the proxy's own error code, or "".
func (e *RPCError) CollabCode() string {
	var d struct {
		CollabCode string `json:"collab_code"`
	}
	_ = json.Unmarshal(e.Data, &d)
	return d.CollabCode
}

// Sent is the external entry's answer to SendMessage (a2a.md "External
// entry"): an A2A Message with no task, because the message may still wait
// in the session's queue. The task is in the proxy's turn record once the
// message is delivered (Turn.TaskID).
type Sent struct {
	MessageID string // collab.message_id: the proxy's id, sent to kagent as messageId
	SessionID string // contextId
	Queued    bool   // collab.queued
	Position  int    // collab.queue_position
	At        time.Time
}

// SendMessageBody builds an A2A 1.0 JSON-RPC SendMessage body.
func SendMessageBody(text, contextID string) []byte {
	msg := map[string]any{"messageId": uuid.NewString(), "role": "ROLE_USER", "parts": []any{map[string]any{"text": text}}}
	if contextID != "" {
		msg["contextId"] = contextID
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{"message": msg}})
	return b
}

// RPC posts a JSON-RPC body and decodes result or error. HTTP status other
// than 200 is an error with the body.
func RPC(ctx context.Context, url string, headers map[string]string, body []byte, result any) (*RPCError, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(b))}
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, fmt.Errorf("decode %s: %w", b, err)
	}
	if env.Error != nil {
		return env.Error, nil
	}
	if result != nil {
		if err := json.Unmarshal(env.Result, result); err != nil {
			return nil, fmt.Errorf("decode result %s: %w", env.Result, err)
		}
	}
	return nil, nil
}

// HTTPError is a non-200 answer.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body) }

// Send posts SendMessage to the proxy's external entry: the phase-0 demo
// action (owner decision 8). contextID "" lets the proxy create the session.
func (p *Proxy) Send(ctx context.Context, ns, agent, text, contextID string) (*Sent, *RPCError, error) {
	var res struct {
		Message struct {
			ContextID string         `json:"contextId"`
			Metadata  map[string]any `json:"metadata"`
		} `json:"message"`
	}
	at := time.Now()
	rpcErr, err := RPC(ctx, fmt.Sprintf("%s/agents/%s/%s", p.URL, ns, agent), nil, SendMessageBody(text, contextID), &res)
	if err != nil || rpcErr != nil {
		return nil, rpcErr, err
	}
	s := &Sent{SessionID: res.Message.ContextID, At: at}
	s.MessageID, _ = res.Message.Metadata["collab.message_id"].(string)
	s.Queued, _ = res.Message.Metadata["collab.queued"].(bool)
	position, _ := res.Message.Metadata["collab.queue_position"].(float64)
	s.Position = int(position)
	if s.MessageID == "" || s.SessionID == "" {
		return nil, nil, fmt.Errorf("external entry answer lacks message id or contextId: %+v", res)
	}
	return s, nil, nil
}

// Turn is one finished turn, as the proxy recorded it.
type Turn struct {
	Sent
	TaskID  string // kagent's task, from the proxy's turn record
	TraceID string
	State   string
	Start   time.Time // delivery accepted
	End     time.Time // the task watcher saw the task end
	Session liveview.Session
}

// WaitTurn waits until the proxy's snapshot has the turn this send started
// ended (the task watcher's own record, matched by message ID), within
// TurnTimeout.
func (p *Proxy) WaitTurn(ctx context.Context, s *Sent) (*Turn, error) {
	var turn *Turn
	err := Eventually(ctx, TurnTimeout, Poll, func() error {
		snap, err := p.Snapshot(ctx)
		if err != nil {
			return err
		}
		for _, tr := range snap.Turns {
			if tr.MessageID != s.MessageID || tr.Session != s.SessionID {
				continue
			}
			if tr.End == nil {
				return fmt.Errorf("turn %s still %s", tr.TaskID, tr.State)
			}
			turn = &Turn{Sent: *s, TaskID: tr.TaskID, TraceID: tr.TraceID, State: tr.State, Start: time.Time(tr.Start), End: time.Time(*tr.End)}
			for _, ss := range snap.Sessions {
				if ss.ID == s.SessionID {
					turn.Session = ss
				}
			}
			return nil
		}
		return fmt.Errorf("no turn for message %s in the snapshot yet", s.MessageID)
	})
	return turn, err
}

// RunTurn sends through the external entry and waits for the turn to end.
func (c *Case) RunTurn(agent, text string) (*Turn, error) {
	ctx := context.Background()
	p := c.Proxy()
	s, rpcErr, err := p.Send(ctx, NSKagent, agent, text, "")
	if err != nil {
		return nil, err
	}
	if rpcErr != nil {
		return nil, rpcErr
	}
	turn, err := p.WaitTurn(ctx, s)
	if turn != nil {
		c.Action(turn.TraceID)
	}
	return turn, err
}

// Event is one SSE event of /ui/api/events.
type Event struct {
	ID    string
	Event string
	Data  json.RawMessage
}

// Events subscribes to /ui/api/events (live only, from now) and sends each
// event on the channel until ctx ends.
func (p *Proxy) Events(ctx context.Context) (<-chan Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/ui/api/events", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET /ui/api/events: HTTP %d", resp.StatusCode)
	}
	ch := make(chan Event, 256)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		var ev Event
		var data []string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.Event != "" || len(data) > 0 {
					ev.Data = json.RawMessage(strings.Join(data, "\n"))
					select {
					case ch <- ev:
					case <-ctx.Done():
						return
					}
				}
				ev, data = Event{}, nil
			case strings.HasPrefix(line, "id:"):
				ev.ID = strings.TrimSpace(line[3:])
			case strings.HasPrefix(line, "event:"):
				ev.Event = strings.TrimSpace(line[6:])
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(line[5:], " "))
			}
		}
	}()
	return ch, nil
}
