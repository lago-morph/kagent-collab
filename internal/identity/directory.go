package identity

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/kagent/apiv1"
)

// Directory is the port to the controller, so tests can fake it.
type Directory interface {
	// ResolveAgentIdentity forwards this request's actor token, and only it,
	// to AgentIdentityService/ResolveAgentIdentity. The Principal has the
	// Agent, session ID and runtime revision as the controller answered;
	// ActorUID and Atespace are left for the Resolver to fill from the token.
	ResolveAgentIdentity(ctx context.Context, bearer string) (Principal, error)
	// LookupSession is the owner lookup shim: does session sessionID exist,
	// and does it belong to agent?
	LookupSession(ctx context.Context, agent AgentRef, sessionID string) (SessionInfo, error)
}

// SessionInfo is a session found by LookupSession.
type SessionInfo struct {
	ID       string
	Agent    AgentRef
	AgentUID string
	Creator  string // opaque kagent principal ID
	State    string // RUNTIME_STATE_*
	Name     string
}

// Owner lookup shim parameters (identity.md "Owner lookup shim", "Caching").
const (
	lookupPageSize = 100
	lookupCacheTTL = 10 * time.Second
)

// controllerClient is the part of *kagent.Client the directory uses.
type controllerClient interface {
	ResolveAgentIdentity(ctx context.Context, actorToken string) (*apiv1.ResolveAgentIdentityResponse, error)
	ListSessions(ctx context.Context, req kagent.ListSessionsRequest) ([]*apiv1.Session, string, error)
}

// ControllerDirectory is the Directory on the kagent controller. Owner calls
// carry the owner credential through the kagent client's OwnerAuth;
// ResolveAgentIdentity carries only the actor's own token.
type ControllerDirectory struct {
	client controllerClient
	owner  OwnerAuth
	cache  *ttlCache[SessionInfo]
}

var _ Directory = (*ControllerDirectory)(nil)

// NewDirectory builds a ControllerDirectory. client must have been built with
// owner as its kagent.Config.Owner; owner is used here only for
// PrincipalID() (the creator check). now is the lookup-cache clock; nil means
// time.Now.
func NewDirectory(client *kagent.Client, owner OwnerAuth, now func() time.Time) *ControllerDirectory {
	if now == nil {
		now = time.Now
	}
	return &ControllerDirectory{client: client, owner: owner, cache: newTTLCache[SessionInfo](now)}
}

// ResolveAgentIdentity implements Directory. Errors are mapped (identity.md
// "Error mapping"); nothing here caches.
func (d *ControllerDirectory) ResolveAgentIdentity(ctx context.Context, bearer string) (Principal, error) {
	resp, err := d.client.ResolveAgentIdentity(ctx, bearer)
	if err != nil {
		return Principal{}, mapResolveError(err)
	}
	a := resp.GetAgent()
	return Principal{
		SessionID: resp.GetSessionId(),
		Agent: Agent{
			AgentRef: AgentRef{Namespace: a.GetNamespace(), Name: a.GetName()},
			UID:      a.GetUid(),
			Labels:   a.GetLabels(), // live; annotations are ignored on purpose
		},
		RuntimeRevision: resp.GetRuntimeRevision(),
	}, nil
}

// LookupSession implements Directory with the owner lookup shim:
// ListSessions{all_creators, agent, limit 100} as the owner, following pages
// until sessionID turns up. Not found, another Agent's, DELETING or DELETED
// is ErrNotFound. Positive answers are cached for 10 s, single-flight. The
// controller refusing the owner token is ErrUpstream, not retryable, logged
// as "owner token rejected".
//
// In core this lookup becomes "owner or allowed by policy" on the normal
// session lookup, and the shim goes away.
func (d *ControllerDirectory) LookupSession(ctx context.Context, agent AgentRef, sessionID string) (SessionInfo, error) {
	key := agent.Namespace + "/" + agent.Name + "/" + sessionID
	if info, ok := d.cache.get(key); ok {
		return info, nil
	}
	info, err := d.cache.fill(ctx, key, func(ctx context.Context) (SessionInfo, time.Time, error) {
		info, err := d.scan(ctx, agent, sessionID)
		return info, d.cache.now().Add(lookupCacheTTL), err
	})
	if err != nil {
		var ie *Error
		if !errors.As(err, &ie) {
			err = unavailable("session lookup unavailable", true, err) // the caller's ctx ended
		}
		return SessionInfo{}, err
	}
	return info, nil
}

func (d *ControllerDirectory) scan(ctx context.Context, agent AgentRef, sessionID string) (SessionInfo, error) {
	req := kagent.ListSessionsRequest{AllCreators: true, Namespace: agent.Namespace, Agent: agent.Name, Limit: lookupPageSize}
	for {
		sessions, next, err := d.client.ListSessions(ctx, req)
		if err != nil {
			ie := mapOwnerError(err)
			if !ie.Retryable {
				slog.ErrorContext(ctx, ie.Message, "call", "ListSessions", "error", err.Error())
			}
			return SessionInfo{}, ie
		}
		for _, s := range sessions {
			if s.GetId() == sessionID {
				return d.found(ctx, agent, s)
			}
		}
		if next == "" {
			return SessionInfo{}, notFound("session not found for this agent")
		}
		req.PageToken = next
	}
}

func (d *ControllerDirectory) found(ctx context.Context, agent AgentRef, s *apiv1.Session) (SessionInfo, error) {
	ref := s.GetAgent().GetRef()
	if ref.GetNamespace() != agent.Namespace || ref.GetName() != agent.Name {
		return SessionInfo{}, notFound("session not found for this agent")
	}
	switch s.GetState() {
	case apiv1.RuntimeState_RUNTIME_STATE_DELETING, apiv1.RuntimeState_RUNTIME_STATE_DELETED:
		return SessionInfo{}, notFound("session not found for this agent")
	}
	if owner := d.owner.PrincipalID(); s.GetCreator() != owner {
		slog.WarnContext(ctx, "identity: session created by a different principal than the owner",
			"session_id", s.GetId(), "creator", s.GetCreator(), "owner", owner)
	}
	return SessionInfo{
		ID:       s.GetId(),
		Agent:    AgentRef{Namespace: ref.GetNamespace(), Name: ref.GetName()},
		AgentUID: s.GetAgent().GetUid(),
		Creator:  s.GetCreator(),
		State:    s.GetState().String(),
		Name:     s.GetName(),
	}, nil
}

// ProbeOwner is the startup owner check (identity.md "Readiness"): one
// ListSessions{limit: 1} as the owner. If the controller refuses the owner
// token it logs "owner token rejected by the controller; it must run in
// trusted-proxy mode" and returns a non-retryable ErrUpstream.
func (d *ControllerDirectory) ProbeOwner(ctx context.Context) error {
	if _, _, err := d.client.ListSessions(ctx, kagent.ListSessionsRequest{Limit: 1}); err != nil {
		ie := mapOwnerError(err)
		if !ie.Retryable {
			slog.ErrorContext(ctx, ie.Message, "call", "ListSessions", "error", err.Error())
		}
		return ie
	}
	return nil
}
