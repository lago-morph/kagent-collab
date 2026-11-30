package identity

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/metadata"

	"kagent-collab/proxy/internal/kagent"
	"kagent-collab/proxy/internal/telemetry"
)

// OwnerAuth adds the owner (kagent UI user) credential to a controller call
// (identity.md "Owner credentials: trusted-proxy only"). It satisfies
// kagent.OwnerAuth.
type OwnerAuth interface {
	HTTP(req *http.Request) error                      // A2A JSON-RPC calls
	GRPC(ctx context.Context) (context.Context, error) // outgoing metadata
	PrincipalID() string                               // what kagent stores as Session.creator
}

var _ kagent.OwnerAuth = OwnerAuth(nil)

// ownerCredentialError is a problem with the owner token file. Its text never
// contains the token.
type ownerCredentialError struct{ reason string }

func (e *ownerCredentialError) Error() string { return "owner token: " + e.reason }

// TokenFileOwner is the trusted-proxy OwnerAuth: it sends "Authorization:
// Bearer <owner JWT>", where the JWT is the shared unsigned token of Secret
// kagent-collab-identity mounted at owner.tokenFile. There is no other owner
// mode (owner decision 9).
//
// The file is read on every call and the token swapped when its content
// changes, so a rewritten Secret takes effect without a restart. Every token
// loaded is registered with telemetry.RegisterSecret so loggers redact it.
type TokenFileOwner struct {
	path string
	now  func() time.Time

	mu        sync.Mutex
	raw       []byte // file content as last read
	token     string
	principal string
}

var _ OwnerAuth = (*TokenFileOwner)(nil)

// NewTokenFileOwner reads and checks owner.tokenFile. It refuses a token that
// kagent's trusted-proxy authenticator would not accept as a user: not a JWT,
// no sub, an exp in the past, or claims that make kagent route it to
// TokenReview instead (a kubernetes.io claim, or a sub starting
// "system:serviceaccount:").
func NewTokenFileOwner(path string) (*TokenFileOwner, error) {
	o := &TokenFileOwner{path: path, now: time.Now}
	if _, _, err := o.current(); err != nil {
		return nil, err
	}
	return o, nil
}

// current returns the token and principal, re-reading the file and swapping
// the token if its content changed.
func (o *TokenFileOwner) current() (string, string, error) {
	raw, err := os.ReadFile(o.path)
	if err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err // the path is config, the content is not in the error
		}
		return "", "", &ownerCredentialError{reason: fmt.Sprintf("read %s: %v", o.path, err)}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.token != "" && bytes.Equal(raw, o.raw) {
		return o.token, o.principal, nil
	}
	token := strings.TrimSpace(string(raw))
	telemetry.RegisterSecret(token)
	principal, err := trustedProxyPrincipal(token, o.now())
	if err != nil {
		return "", "", err
	}
	o.raw, o.token, o.principal = raw, token, principal
	return token, principal, nil
}

// HTTP sets the owner Authorization header on an A2A request.
func (o *TokenFileOwner) HTTP(req *http.Request) error {
	token, _, err := o.current()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// GRPC returns ctx with "authorization: Bearer <owner JWT>" replacing any
// authorization already in its outgoing metadata.
func (o *TokenFileOwner) GRPC(ctx context.Context) (context.Context, error) {
	token, _, err := o.current()
	if err != nil {
		return nil, err
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set("authorization", "Bearer "+token)
	return metadata.NewOutgoingContext(ctx, md), nil
}

// PrincipalID is kagent's auth.PrincipalID("trusted-proxy:"+iss, sub) for the
// current token: the creator kagent stores on sessions the proxy creates. It
// is "" if the token file can no longer be read or checked.
func (o *TokenFileOwner) PrincipalID() string {
	_, principal, err := o.current()
	if err != nil {
		return ""
	}
	return principal
}

// PrincipalID is kagent's auth.PrincipalID (go/core/pkg/auth/credential.go @
// 558e3d7): base64url(authority) + "." + base64url(user), unpadded.
func PrincipalID(authority, user string) string {
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(authority)) + "." + enc.EncodeToString([]byte(user))
}

// trustedProxyPrincipal checks an owner token the way kagent's trusted-proxy
// authenticator reads it (proxy_authn.go, serviceaccount.go @ 558e3d7; the
// signature is never checked) and returns its principal ID. Errors never
// contain the token.
func trustedProxyPrincipal(token string, now time.Time) (string, error) {
	parts := strings.Split(token, ".")
	if token == "" || len(parts) != 3 {
		return "", &ownerCredentialError{reason: "not a JWT"}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", &ownerCredentialError{reason: "payload is not base64url"}
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", &ownerCredentialError{reason: "payload is not a JSON object"}
	}
	sub, _ := claims["sub"].(string)
	iss, _ := claims["iss"].(string)
	switch {
	case sub == "":
		return "", &ownerCredentialError{reason: "no sub claim"}
	case strings.HasPrefix(sub, "system:serviceaccount:"):
		return "", &ownerCredentialError{reason: "sub is a service account; kagent would send it to TokenReview"}
	}
	if _, ok := claims["kubernetes.io"]; ok {
		return "", &ownerCredentialError{reason: "has a kubernetes.io claim; kagent would send it to TokenReview"}
	}
	if raw, ok := claims["exp"]; ok {
		seconds, isNum := raw.(float64)
		if !isNum || seconds <= float64(now.Unix()) {
			return "", &ownerCredentialError{reason: "expired or invalid exp"}
		}
	}
	return PrincipalID("trusted-proxy:"+iss, sub), nil
}
