//go:build contract

package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

// staticOwner is a test kagent.OwnerAuth: a fixed trusted-proxy bearer.
type staticOwner struct{ token string }

func (o staticOwner) HTTP(req *http.Request) error {
	req.Header.Set("Authorization", "Bearer "+o.token)
	return nil
}

func (o staticOwner) GRPC(ctx context.Context) (context.Context, error) {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+o.token), nil
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newFake(t *testing.T) (*fakecontroller.Controller, *kagent.Client, *clock) {
	t.Helper()
	clk := &clock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	fake := fakecontroller.New(t, fakecontroller.WithClock(clk.Now))
	fake.AddAgent(fakecontroller.Agent{Namespace: "kagent", Name: "echo-a", UID: "uid-echo-a"})
	client, err := kagent.New(kagent.Config{ControllerAddr: fake.Addr(), Owner: staticOwner{token: fake.OwnerToken()}, IdentityTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return fake, client, clk
}

func getMessage(t *testing.T, e *env, id string) liveview.Message {
	t.Helper()
	resp, body := do(t, http.MethodGet, e.url+"/ui/api/messages/"+id, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("message %s: %d %s", id, resp.StatusCode, body)
	}
	var m liveview.Message
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// contract: liveview/messages. GET /ui/api/messages/{id} returns the
// forwarder's text, and for a reply the text parts the (fake) GetTask
// returned, joined for display; then not_found once the message is past the
// newest 2,000.
func TestLiveviewMessages(t *testing.T) {
	e := newEnv(t, testUI)
	fake, client, clk := newFake(t)
	sess := fake.AddSession("kagent", "echo-a", "echo-a-3f2a0000", fake.OwnerPrincipalID())

	// The forwarder's record of a send: the text it delivered.
	sendText := "[collab] from agent=external session=- kind=send message=m-send\nPlease call collab_whoami.\n"
	e.view.Message(liveview.Message{ID: "m-send", Text: sendText, TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"})
	e.view.Edge(liveview.Edge{ID: "m-send", Kind: liveview.KindSend, From: liveview.Endpoint{Actor: liveview.ActorVisualizer},
		To: liveview.Endpoint{Session: sess.GetId(), Agent: "kagent/echo-a"}, Status: liveview.StatusQueued, Preview: liveview.Preview(sendText)})

	// The callee's turn ends with a tool call: text, data parts, text.
	fake.OnSendMessage(fakecontroller.Accept(fakecontroller.Completes(time.Second,
		fakecontroller.ToolCallReply("c1", "collab_whoami", map[string]any{}, map[string]any{"session_id": sess.GetId()}, "Checking. ", "You are echo-a.\n"))))
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(sendText))
	msg.ContextID = sess.GetId()
	task, err := client.SendMessage(context.Background(), "kagent", "echo-a", msg)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Second)
	done, err := client.GetTask(context.Background(), "kagent", "echo-a", string(task.ID), nil)
	if err != nil || done.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("GetTask: %v %v", done, err)
	}
	parts := kagent.ResultParts(done)
	e.view.Message(liveview.Message{ID: "m-reply", Text: liveview.DisplayText(parts), TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"})

	if m := getMessage(t, e, "m-send"); m.ID != "m-send" || m.Text != sendText || m.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("send message = %+v", m)
	}
	if m := getMessage(t, e, "m-reply"); m.Text != "Checking. You are echo-a.\n" {
		t.Fatalf("reply text = %q", m.Text)
	}
	if len(parts) != 4 || parts[1].Text() != "" {
		t.Fatalf("the reply parts changed: %d parts", len(parts))
	}

	// Past the cap: the oldest is gone.
	for i := range liveview.MaxMessages {
		e.view.Message(liveview.Message{ID: fmt.Sprintf("filler-%d", i)})
	}
	resp, body := do(t, http.MethodGet, e.url+"/ui/api/messages/m-send", nil)
	if resp.StatusCode != 404 || decodeError(t, body).Code != "not_found" {
		t.Fatalf("old message: %d %s", resp.StatusCode, body)
	}
}

// contract: admin/health. The checks: controller (owner ListSessions limit
// 1), agentgateway (TCP connect), collector and otel-lgtm (GET, 2xx).
func TestHealth(t *testing.T) {
	fake, client, _ := newFake(t)
	gw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	go func() {
		for {
			c, err := gw.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	var lgtmPath string
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(collector.Close)
	lgtm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lgtmPath = r.URL.Path
		w.WriteHeader(503)
	}))
	t.Cleanup(lgtm.Close)

	h := admin.NewHealth(admin.HealthOptions{
		Epoch: "e1", GrafanaBaseURL: "http://localhost:3000/grafana", Controller: client,
		AgentgatewayAddr: gw.Addr().String(), CollectorURL: collector.URL + "/", OtelLgtmURL: lgtm.URL + "/grafana/api/health",
	})
	before := h.Current()
	if before.OK || before.Checks["controller"].OK || before.Checks["controller"].Detail != "not checked yet" || !before.Checks["proxy"].OK {
		t.Fatalf("before the first round: %+v", before)
	}

	fake.OnListSessions(fakecontroller.Step{})
	h.CheckOnce(context.Background())
	got := h.Current()
	for _, name := range []string{"proxy", "controller", "agentgateway", "collector"} {
		if !got.Checks[name].OK {
			t.Fatalf("%s: %+v", name, got.Checks[name])
		}
	}
	if got.Checks["otelLgtm"].OK || got.OK || lgtmPath != "/grafana/api/health" || got.Epoch != "e1" || got.GrafanaBaseURL != "http://localhost:3000/grafana" {
		t.Fatalf("health = %+v (lgtm path %q)", got, lgtmPath)
	}
	var ls *fakecontroller.Request
	for _, r := range fake.Requests() {
		if r.Method == fakecontroller.MethodListSessions {
			ls = &r
		}
	}
	if ls == nil || len(ls.Authorization) != 1 || ls.Authorization[0] != "Bearer "+fake.OwnerToken() {
		t.Fatalf("ListSessions request = %+v, want one with the owner bearer", ls)
	}

	// Everything down: the controller unavailable, the gateway closed.
	fake.OnListSessions(fakecontroller.Step{Err: status.Error(codes.Unavailable, "down")})
	_ = gw.Close()
	collector.Close()
	h.CheckOnce(context.Background())
	got = h.Current()
	for _, name := range []string{"controller", "agentgateway", "collector", "otelLgtm"} {
		if got.Checks[name].OK || got.Checks[name].Detail == "" {
			t.Fatalf("%s should be down with a detail: %+v", name, got.Checks[name])
		}
	}

	// Not wired: the controller check says so.
	nw := admin.NewHealth(admin.HealthOptions{AgentgatewayAddr: "127.0.0.1:1", CollectorURL: "http://127.0.0.1:1/", OtelLgtmURL: "http://127.0.0.1:1/", Timeout: 200 * time.Millisecond})
	nw.CheckOnce(context.Background())
	if c := nw.Current().Checks["controller"]; c.OK || c.Detail != "owner credential not wired" {
		t.Fatalf("unwired controller check = %+v", c)
	}
}

// The health endpoint serves the same thing over HTTP.
func TestHealthEndpoint(t *testing.T) {
	e := newEnv(t, testUI)
	resp, body := do(t, http.MethodGet, e.url+"/ui/api/health", nil)
	var h admin.HealthResponse
	if resp.StatusCode != 200 || json.Unmarshal(body, &h) != nil || h.Epoch != e.view.Epoch() || len(h.Checks) != 5 || h.GrafanaBaseURL == "" {
		t.Fatalf("health: %d %s", resp.StatusCode, body)
	}
}
