// Package kagent holds the proxy's clients for the kagent controller
// (kagent.controllerAddr, kagent-controller.kagent:8083): gRPC over h2c for
// SessionService and AgentIdentityService, and A2A JSON-RPC over HTTP for
// SendMessage and GetTask on the same listener (ai/plans/phase-0.md T5,
// ai/architecture/identity.md and ai/architecture/a2a.md).
//
// Credentials. Owner calls (CreateSession, ListSessions, SendMessage, GetTask)
// carry only the owner credential, added by the OwnerAuth the caller passes in
// (trusted-proxy bearer only, owner decision 9). ResolveAgentIdentity carries
// only the actor token it is given; it is the one call that ever sends an
// actor token, and it never sends the owner credential.
//
// Telemetry. gRPC is instrumented with otelgrpc and HTTP with otelhttp; both
// inject W3C traceparent from the caller's context.
//
// This is a demo client: no retries, no fallbacks. Errors come back as the
// controller answered them (gRPC status errors, *RPCError, *HTTPError).
package kagent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"kagent-collab/proxy/internal/kagent/apiv1"
)

// OwnerAuth adds the owner (kagent UI user) credential to a controller call.
// identity.OwnerAuth (T6) satisfies it.
type OwnerAuth interface {
	// HTTP sets the owner Authorization header on an A2A request.
	HTTP(req *http.Request) error
	// GRPC returns ctx with the owner authorization in its outgoing metadata.
	GRPC(ctx context.Context) (context.Context, error)
}

// Config configures a Client.
type Config struct {
	// ControllerAddr is kagent.controllerAddr, host:port of the controller's
	// shared gRPC (h2c) and HTTP listener.
	ControllerAddr string
	// Owner adds the owner credential to every owner call. Required.
	Owner OwnerAuth
	// IdentityTimeout is identity.controllerTimeout, the deadline of
	// ResolveAgentIdentity. Required.
	IdentityTimeout time.Duration
	// TracerProvider defaults to the OTel global.
	TracerProvider trace.TracerProvider
	// HTTPTransport is the base round tripper for A2A calls, under otelhttp.
	// Default: a clone of http.DefaultTransport.
	HTTPTransport http.RoundTripper
}

// Client talks to the kagent controller. It is safe for concurrent use.
type Client struct {
	conn            *grpc.ClientConn
	sessions        apiv1.SessionServiceClient
	identity        apiv1.AgentIdentityServiceClient
	owner           OwnerAuth
	identityTimeout time.Duration
	http            *http.Client
	baseURL         string
}

// propagator is the W3C trace context, set explicitly so the traceparent goes
// out even if no global propagator is installed.
var propagator = propagation.TraceContext{}

// New builds a Client. The gRPC connection is lazy: New does not dial.
func New(cfg Config) (*Client, error) {
	switch {
	case cfg.ControllerAddr == "":
		return nil, errors.New("kagent: ControllerAddr is required")
	case cfg.Owner == nil:
		return nil, errors.New("kagent: Owner is required")
	case cfg.IdentityTimeout <= 0:
		return nil, errors.New("kagent: IdentityTimeout must be positive")
	}
	tp := cfg.TracerProvider
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	conn, err := grpc.NewClient(cfg.ControllerAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(tp),
			otelgrpc.WithPropagators(propagator),
		)),
	)
	if err != nil {
		return nil, fmt.Errorf("kagent: grpc client for %s: %w", cfg.ControllerAddr, err)
	}
	base := cfg.HTTPTransport
	if base == nil {
		base = http.DefaultTransport.(*http.Transport).Clone()
	}
	return &Client{
		conn:            conn,
		sessions:        apiv1.NewSessionServiceClient(conn),
		identity:        apiv1.NewAgentIdentityServiceClient(conn),
		owner:           cfg.Owner,
		identityTimeout: cfg.IdentityTimeout,
		http: &http.Client{Transport: otelhttp.NewTransport(base,
			otelhttp.WithTracerProvider(tp),
			otelhttp.WithPropagators(propagator),
		)},
		baseURL: "http://" + cfg.ControllerAddr,
	}, nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error { return c.conn.Close() }

// ownerContext returns ctx with outgoing metadata holding only the owner
// credential: any metadata already on ctx is dropped, so an actor token can
// never ride along on an owner call.
func (c *Client) ownerContext(ctx context.Context) (context.Context, error) {
	ctx, err := c.owner.GRPC(metadata.NewOutgoingContext(ctx, metadata.MD{}))
	if err != nil {
		return nil, fmt.Errorf("kagent: owner credential: %w", err)
	}
	return ctx, nil
}

// CreateSessionRequest is SessionService.CreateSession{agent, request_id, name}.
type CreateSessionRequest struct {
	Namespace, Agent string
	// RequestID (1..128 chars) deduplicates creates per creator; the A2A
	// forwarder uses the first message's ID.
	RequestID string
	// Name is the display name in the kagent sidebar (at most 200 chars).
	Name string
}

// CreateSession creates a session as the owner. It returns once the
// controller has created the runtime. The caller bounds the wait with ctx
// (a2a.createTimeout).
func (c *Client) CreateSession(ctx context.Context, req CreateSessionRequest) (*apiv1.Session, error) {
	ctx, err := c.ownerContext(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := c.sessions.CreateSession(ctx, &apiv1.CreateSessionRequest{
		Agent:     &apiv1.ResourceReference{Namespace: req.Namespace, Name: req.Agent},
		RequestId: req.RequestID,
		Name:      req.Name,
	})
	if err != nil {
		return nil, err
	}
	return resp.GetSession(), nil
}

// ListSessionsRequest is SessionService.ListSessions{all_creators, agent, page}.
type ListSessionsRequest struct {
	AllCreators bool
	// Namespace and Agent filter by Agent when both are set.
	Namespace, Agent string
	// Limit is the page size, 1..100 (0 means the controller default, 50).
	Limit int32
	// PageToken continues from a previous page's next token.
	PageToken string
}

// ListSessions lists one page of sessions as the owner. next is "" on the
// last page.
func (c *Client) ListSessions(ctx context.Context, req ListSessionsRequest) (sessions []*apiv1.Session, next string, err error) {
	ctx, err = c.ownerContext(ctx)
	if err != nil {
		return nil, "", err
	}
	pb := &apiv1.ListSessionsRequest{
		AllCreators: req.AllCreators,
		Page:        &apiv1.PageRequest{Limit: req.Limit, PageToken: req.PageToken},
	}
	if req.Namespace != "" || req.Agent != "" {
		pb.Agent = &apiv1.ResourceReference{Namespace: req.Namespace, Name: req.Agent}
	}
	resp, err := c.sessions.ListSessions(ctx, pb)
	if err != nil {
		return nil, "", err
	}
	return resp.GetSessions(), resp.GetPage().GetNextPageToken(), nil
}

// ResolveAgentIdentity asks the controller which session and Agent the actor
// token belongs to: an empty request, metadata "authorization: Bearer
// <actorToken>" and nothing else, under the identity.controllerTimeout
// deadline. The owner credential is never sent here. The token is never
// logged or put in errors.
func (c *Client) ResolveAgentIdentity(ctx context.Context, actorToken string) (*apiv1.ResolveAgentIdentityResponse, error) {
	if actorToken == "" {
		return nil, errors.New("kagent: ResolveAgentIdentity needs an actor token")
	}
	ctx, cancel := context.WithTimeout(ctx, c.identityTimeout)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs("authorization", "Bearer "+actorToken))
	return c.identity.ResolveAgentIdentity(ctx, &apiv1.ResolveAgentIdentityRequest{})
}
