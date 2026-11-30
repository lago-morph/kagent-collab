// Package identity answers, for every agent request, which session of which
// Agent is calling, and holds the owner credential the proxy uses for its own
// controller calls (ai/architecture/identity.md, phase 0 (foundations) T6).
//
//   - Resolver (CachingResolver): verify the actor JWT locally
//     (internal/authn), forward the same token to ResolveAgentIdentity, check
//     the answer, cache by (session_id, actorUID).
//   - Directory (ControllerDirectory): ResolveAgentIdentity and the owner
//     lookup shim LookupSession.
//   - OwnerAuth (TokenFileOwner): the trusted-proxy owner JWT from
//     owner.tokenFile. There is no other owner mode (owner decision 9).
//
// Errors are *Error values matching ErrUnauthenticated, ErrNotFound or
// ErrUpstream, with the proxy error code and retryable flag already set.
// Tokens never appear in logs, spans or errors.
package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"kagent-collab/proxy/internal/authn"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/readiness"
)

// Identity is the wired identity component.
type Identity struct {
	Resolver  *CachingResolver
	Directory *ControllerDirectory
	Owner     *TokenFileOwner
	// Kagent is the controller client, built with Owner; the A2A forwarder
	// uses it for CreateSession, SendMessage and GetTask.
	Kagent *kagent.Client
}

// ownerProbeInterval is how often the startup owner probe repeats while the
// controller can't be reached yet.
const ownerProbeInterval = 2 * time.Second

// Setup builds the identity component and registers its readiness inputs on
// gate (which must not be sealed yet):
//   - readiness.InputJWKS, done here once the verifier's first JWKS load
//     succeeds (a failure is returned, and the proxy exits);
//   - readiness.InputOwnerProbe, done by a background probe once one owner
//     ListSessions{limit: 1} succeeds. If the controller refuses the owner
//     token, the probe logs "owner token rejected by the controller; it must
//     run in trusted-proxy mode" and stops: the proxy stays not ready.
//
// ctx owns the JWKS refresh and the probe.
func Setup(ctx context.Context, cfg config.Config, gate *readiness.Gate) (*Identity, error) {
	jwksInput := gate.Register(readiness.InputJWKS)
	ownerInput := gate.Register(readiness.InputOwnerProbe)

	owner, err := NewTokenFileOwner(cfg.Owner.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	client, err := kagent.New(kagent.Config{
		ControllerAddr:  cfg.Kagent.ControllerAddr,
		Owner:           owner,
		IdentityTimeout: cfg.Identity.ControllerTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	verifier, err := authn.NewActorJWTVerifier(ctx, cfg.Identity.Issuer, cfg.Identity.CAFile, cfg.Identity.Audience, cfg.Identity.ClockLeeway)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("identity: %w", err)
	}
	jwksInput.Done()

	directory := NewDirectory(client, owner, nil)
	resolver, err := NewResolver(ResolverConfig{Verifier: verifier, Directory: directory, CacheTTL: cfg.Identity.CacheTTL})
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	go RunOwnerProbe(ctx, directory, ownerProbeInterval, ownerInput.Done)
	return &Identity{Resolver: resolver, Directory: directory, Owner: owner, Kagent: client}, nil
}

// Close closes the controller client.
func (i *Identity) Close() error { return i.Kagent.Close() }

// RunOwnerProbe runs ProbeOwner until it succeeds, then calls done. A
// retryable failure (controller not reachable yet) is tried again after
// interval; a refused owner token ends the probe without calling done, so
// readiness never turns true. It returns when the probe ends or ctx does.
func RunOwnerProbe(ctx context.Context, d *ControllerDirectory, interval time.Duration, done func()) {
	for {
		err := d.ProbeOwner(ctx)
		if err == nil {
			done()
			return
		}
		var ie *Error
		if errors.As(err, &ie) && !ie.Retryable {
			return // ProbeOwner has logged why
		}
		slog.WarnContext(ctx, "identity: owner probe failed; retrying", "error", err.Error())
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
