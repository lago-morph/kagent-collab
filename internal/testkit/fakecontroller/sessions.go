package fakecontroller

import (
	"context"
	"encoding/base64"
	"net/http"
	"sort"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"kagent-collab/proxy/internal/kagent/apiv1"
)

const (
	defaultPageSize = 50  // kagent session service default
	maxPageSize     = 100 // kagent session service maximum
)

// The fake implements the copied kagent server interfaces, so a change in the
// generated API breaks the build here (contract: testkit/fakecontroller-fidelity).
var (
	_ apiv1.SessionServiceServer       = (*sessionServer)(nil)
	_ apiv1.AgentIdentityServiceServer = (*identityServer)(nil)

	// The generated interfaces must still declare exactly the methods the fake
	// serves, with these request and response types.
	_ interface {
		CreateSession(context.Context, *apiv1.CreateSessionRequest) (*apiv1.CreateSessionResponse, error)
		GetSession(context.Context, *apiv1.GetSessionRequest) (*apiv1.GetSessionResponse, error)
		ListSessions(context.Context, *apiv1.ListSessionsRequest) (*apiv1.ListSessionsResponse, error)
	} = apiv1.SessionServiceServer(nil)
	_ interface {
		ResolveAgentIdentity(context.Context, *apiv1.ResolveAgentIdentityRequest) (*apiv1.ResolveAgentIdentityResponse, error)
	} = apiv1.AgentIdentityServiceServer(nil)
)

type agent struct {
	namespace, name, uid string
	labels, annotations  map[string]string
}

type session struct {
	pb *apiv1.Session
}

// Agent describes a kagent Agent the fake knows about.
type Agent struct {
	Namespace, Name string
	// UID defaults to a random UUID.
	UID         string
	Labels      map[string]string
	Annotations map[string]string
}

// AddAgent registers an Agent; CreateSession and SendMessage only work for
// registered Agents (CreateSession for any other is FailedPrecondition "Agent
// does not have a ready prepared revision", as the real controller answers,
// measured by e2e: P0/fake-fidelity). It
// returns the Agent's UID.
func (c *Controller) AddAgent(a Agent) string {
	if a.UID == "" {
		a.UID = uuid.NewString()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.agents[a.Namespace+"/"+a.Name] = &agent{
		namespace: a.Namespace, name: a.Name, uid: a.UID,
		labels: a.Labels, annotations: a.Annotations,
	}
	return a.UID
}

// AddSession puts a session straight into the store, as if someone created it
// earlier (for example in the kagent UI). creator "" means the owner. The Agent
// must have been added. It returns the stored session.
func (c *Controller) AddSession(namespace, name, displayName, creator string) *apiv1.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	if creator == "" {
		creator = c.owner
	}
	a := c.agents[namespace+"/"+name]
	if a == nil {
		c.t.Fatalf("fakecontroller: AddSession for unknown Agent %s/%s", namespace, name)
	}
	return c.newSessionLocked(a, displayName, creator).pb
}

// Session returns a copy of a stored session, or nil.
func (c *Controller) Session(id string) *apiv1.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.sessions[id]; s != nil {
		return cloneSession(s.pb)
	}
	return nil
}

// SetSessionState changes a stored session's state (for example
// RUNTIME_STATE_DELETED).
func (c *Controller) SetSessionState(id string, state apiv1.RuntimeState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.sessions[id]; s != nil {
		s.pb.State = state
		s.pb.UpdatedAt = timestamppb.New(c.now())
	}
}

// IdentityResponse builds the ResolveAgentIdentity answer the real controller
// gives for a stored session: its Agent's namespace, name, UID, labels and
// annotations, the session ID and its runtime revision.
func (c *Controller) IdentityResponse(sessionID string) *apiv1.ResolveAgentIdentityResponse {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[sessionID]
	if s == nil {
		c.t.Fatalf("fakecontroller: IdentityResponse for unknown session %s", sessionID)
	}
	ref := s.pb.GetAgent().GetRef()
	a := c.agents[ref.GetNamespace()+"/"+ref.GetName()]
	return &apiv1.ResolveAgentIdentityResponse{
		Agent: &apiv1.AgentIdentity{
			Namespace: a.namespace, Name: a.name, Uid: a.uid,
			Labels: a.labels, Annotations: a.annotations,
		},
		SessionId:       s.pb.GetId(),
		RuntimeRevision: s.pb.GetPreparedRevision(),
	}
}

func (c *Controller) newSessionLocked(a *agent, displayName, creator string) *session {
	id := uuid.Must(uuid.NewV7()).String()
	now := timestamppb.New(c.now())
	s := &session{pb: &apiv1.Session{
		Id:      id,
		Creator: creator,
		Agent: &apiv1.AgentProvenance{
			Ref: &apiv1.ResourceReference{Namespace: a.namespace, Name: a.name},
			Uid: a.uid,
		},
		PreparedRevision: a.name + "-rev-1",
		A2AAuthority:     "session-" + id + "." + a.namespace + ".actors.resources.substrate.ate.dev",
		State:            apiv1.RuntimeState_RUNTIME_STATE_READY,
		CreatedAt:        now,
		UpdatedAt:        now,
		Name:             displayName,
		ContextId:        id,
	}}
	c.sessions[id] = s
	return s
}

func cloneSession(s *apiv1.Session) *apiv1.Session {
	return proto.CloneOf(s)
}

func protoClone(m proto.Message) proto.Message { return proto.Clone(m) }

// recordAndGuard records every gRPC call, enforces trusted-proxy owner auth
// (actor-token header rules for ResolveAgentIdentity) and fails the test on a
// method the fake does not serve.
func (c *Controller) recordAndGuard(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	h := http.Header{}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		for _, key := range []string{"authorization", "x-user-id", "traceparent", "a2a-version"} {
			for _, v := range md.Get(key) {
				h.Add(key, v)
			}
		}
	}
	index := c.record(Request{Method: info.FullMethod, Path: info.FullMethod, Body: req}, h)
	switch info.FullMethod {
	case MethodResolveAgentIdentity:
		token, err := checkActorBearer(h)
		if err != nil {
			return nil, status.Error(codes.Unauthenticated, err.Error())
		}
		return handler(context.WithValue(ctx, actorTokenKey{}, token), req)
	case MethodCreateSession, MethodGetSession, MethodListSessions:
		principal, err := authenticateTrustedProxy(h, c.now())
		if err != nil || principal != c.owner {
			return nil, status.Error(codes.Unauthenticated, "invalid credentials")
		}
		c.setPrincipal(index, principal)
		return handler(context.WithValue(ctx, principalKey{}, principal), req)
	default:
		return nil, status.Error(codes.Unimplemented, c.unscripted(info.FullMethod, " (method not served by the fake)").Error())
	}
}

type principalKey struct{}
type actorTokenKey struct{}

// runStep pops the step for a gRPC method, waits its delay and returns its
// error. ok is false if the call should answer normally.
func (c *Controller) runStep(ctx context.Context, method string) (handled bool, err error) {
	step, ok := c.nextStep(method)
	if !ok {
		return true, status.Error(codes.Internal, c.unscripted(method, "").Error())
	}
	if err := wait(ctx, step.Delay); err != nil {
		return true, status.FromContextError(err).Err()
	}
	if step.Err != nil {
		return true, step.Err
	}
	return false, nil
}

type sessionServer struct {
	apiv1.UnimplementedSessionServiceServer
	c *Controller
}

func (s *sessionServer) CreateSession(ctx context.Context, req *apiv1.CreateSessionRequest) (*apiv1.CreateSessionResponse, error) {
	if handled, err := s.c.runStep(ctx, MethodCreateSession); handled {
		return nil, err
	}
	ref := req.GetAgent()
	if ref.GetNamespace() == "" || ref.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "agent is required")
	}
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.agents[ref.GetNamespace()+"/"+ref.GetName()]
	if a == nil {
		return nil, status.Error(codes.FailedPrecondition, "Agent does not have a ready prepared revision")
	}
	created := c.newSessionLocked(a, req.GetName(), ctx.Value(principalKey{}).(string))
	return &apiv1.CreateSessionResponse{Session: cloneSession(created.pb)}, nil
}

func (s *sessionServer) GetSession(ctx context.Context, req *apiv1.GetSessionRequest) (*apiv1.GetSessionResponse, error) {
	if handled, err := s.c.runStep(ctx, MethodGetSession); handled {
		return nil, err
	}
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	found := c.sessions[req.GetSessionId()]
	if found == nil || found.pb.GetCreator() != ctx.Value(principalKey{}).(string) {
		return nil, status.Error(codes.NotFound, "session not found")
	}
	return &apiv1.GetSessionResponse{Session: cloneSession(found.pb)}, nil
}

func (s *sessionServer) ListSessions(ctx context.Context, req *apiv1.ListSessionsRequest) (*apiv1.ListSessionsResponse, error) {
	if handled, err := s.c.runStep(ctx, MethodListSessions); handled {
		return nil, err
	}
	limit := int(req.GetPage().GetLimit())
	if limit == 0 {
		limit = defaultPageSize
	}
	if limit < 0 || limit > maxPageSize {
		return nil, status.Errorf(codes.InvalidArgument, "page limit must be between 1 and %d", maxPageSize)
	}
	afterID := ""
	if token := req.GetPage().GetPageToken(); token != "" {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "page token is invalid")
		}
		afterID = string(raw)
	}
	principal := ctx.Value(principalKey{}).(string)
	c := s.c
	c.mu.Lock()
	var matched []*apiv1.Session
	for _, stored := range c.sessions {
		pb := stored.pb
		if !req.GetAllCreators() && pb.GetCreator() != principal {
			continue
		}
		if f := req.GetAgent(); f != nil && (pb.GetAgent().GetRef().GetNamespace() != f.GetNamespace() || pb.GetAgent().GetRef().GetName() != f.GetName()) {
			continue
		}
		if pb.GetId() <= afterID {
			continue
		}
		matched = append(matched, cloneSession(pb))
	}
	c.mu.Unlock()
	sort.Slice(matched, func(i, j int) bool { return matched[i].GetId() < matched[j].GetId() })
	resp := &apiv1.ListSessionsResponse{Sessions: []*apiv1.Session{}, Page: &apiv1.PageResponse{}}
	if len(matched) > limit {
		matched = matched[:limit]
		resp.Page.NextPageToken = base64.RawURLEncoding.EncodeToString([]byte(matched[limit-1].GetId()))
	}
	resp.Sessions = append(resp.Sessions, matched...)
	return resp, nil
}

// ResolveStep scripts one ResolveAgentIdentity call.
type ResolveStep struct {
	// Token, if set, is the actor token the call must carry; another token
	// fails the test and gets Unauthenticated.
	Token string
	Delay time.Duration
	// Err (a gRPC status error, for example PermissionDenied, NotFound,
	// Unauthenticated or Unavailable) is returned instead of Response.
	Err      error
	Response *apiv1.ResolveAgentIdentityResponse
}

// OnResolveAgentIdentity scripts the next ResolveAgentIdentity calls, one step
// each. A call with a malformed Authorization header gets Unauthenticated
// without using a step, like the real controller's interceptor.
func (c *Controller) OnResolveAgentIdentity(steps ...ResolveStep) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resolves = append(c.resolves, steps...)
}

type identityServer struct {
	apiv1.UnimplementedAgentIdentityServiceServer
	c *Controller
}

func (s *identityServer) ResolveAgentIdentity(ctx context.Context, _ *apiv1.ResolveAgentIdentityRequest) (*apiv1.ResolveAgentIdentityResponse, error) {
	c := s.c
	c.mu.Lock()
	if len(c.resolves) == 0 {
		c.mu.Unlock()
		return nil, status.Error(codes.Internal, c.unscripted(MethodResolveAgentIdentity, "").Error())
	}
	step := c.resolves[0]
	c.resolves = c.resolves[1:]
	c.mu.Unlock()
	if err := wait(ctx, step.Delay); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if token := ctx.Value(actorTokenKey{}).(string); step.Token != "" && token != step.Token {
		c.t.Errorf("fakecontroller: ResolveAgentIdentity got a different actor token than scripted")
		return nil, status.Error(codes.Unauthenticated, "Invalid Agent identity credential")
	}
	if step.Err != nil {
		return nil, step.Err
	}
	if step.Response == nil {
		return nil, status.Error(codes.Internal, "fakecontroller: ResolveStep has neither Err nor Response")
	}
	return protoClone(step.Response).(*apiv1.ResolveAgentIdentityResponse), nil
}
