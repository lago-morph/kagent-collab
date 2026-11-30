package authn

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Header handling (ai/architecture/identity.md): no header, two headers, Basic,
// empty token, 131073 bytes -> unauthenticated, with the fixed message.
func TestBearerToken(t *testing.T) {
	maxToken := strings.Repeat("a", MaxTokenBytes)
	for _, test := range []struct {
		name  string
		authz []string
		want  string // "" means rejected
	}{
		{"no header", nil, ""},
		{"empty list", []string{}, ""},
		{"two headers", []string{"Bearer abc", "Bearer abc"}, ""},
		{"Basic scheme", []string{"Basic dXNlcjpwYXNz"}, ""},
		{"empty token", []string{"Bearer "}, ""},
		{"scheme only", []string{"Bearer"}, ""},
		{"empty value", []string{""}, ""},
		{"131073-byte token", []string{"Bearer " + maxToken + "a"}, ""},
		{"Bearer", []string{"Bearer abc.def.ghi"}, "abc.def.ghi"},
		{"bearer lowercase", []string{"bearer abc"}, "abc"},
		{"BEARER uppercase", []string{"BEARER abc"}, "abc"},
		{"131072-byte token", []string{"Bearer " + maxToken}, maxToken},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := BearerToken(test.authz)
			if test.want != "" {
				require.NoError(t, err)
				require.Equal(t, test.want, got)
				return
			}
			require.ErrorIs(t, err, ErrInvalidCredential)
			require.Equal(t, "invalid actor credential", err.Error())
			require.Empty(t, got)
		})
	}
}

type fakeVerifier struct {
	identity ActorIdentity
	err      error
	got      []string
}

func (f *fakeVerifier) Verify(_ context.Context, raw string) (ActorIdentity, error) {
	f.got = append(f.got, raw)
	return f.identity, f.err
}

func TestAuthenticate(t *testing.T) {
	id := uuid.NewString()
	session := ActorIdentity{Atespace: "kagent", ActorName: "session-" + id, ActorUID: "uid-1"}

	t.Run("ok", func(t *testing.T) {
		f := &fakeVerifier{identity: session}
		identity, sessionID, token, err := Authenticate(t.Context(), f, []string{"Bearer tok"})
		require.NoError(t, err)
		require.Equal(t, session, identity)
		require.Equal(t, id, sessionID)
		require.Equal(t, "tok", token)
		require.Equal(t, []string{"tok"}, f.got, "Verify gets the bare token")
	})
	t.Run("header failure never calls Verify", func(t *testing.T) {
		f := &fakeVerifier{identity: session}
		_, _, _, err := Authenticate(t.Context(), f, []string{"Bearer a", "Bearer b"})
		require.ErrorIs(t, err, ErrInvalidCredential)
		require.Empty(t, f.got)
	})
	t.Run("verify failure", func(t *testing.T) {
		cause := errors.New("verify Actor JWT: token has invalid claims: token is expired")
		_, _, _, err := Authenticate(t.Context(), &fakeVerifier{err: cause}, []string{"Bearer tok"})
		require.ErrorIs(t, err, ErrInvalidCredential)
		require.Equal(t, "invalid actor credential", err.Error())
		var ce *CredentialError
		require.ErrorAs(t, err, &ce)
		require.Equal(t, cause, ce.Cause())
	})
	t.Run("not a session actor", func(t *testing.T) {
		f := &fakeVerifier{identity: ActorIdentity{Atespace: "kagent", ActorName: "worker-1", ActorUID: "u"}}
		_, sessionID, _, err := Authenticate(t.Context(), f, []string{"Bearer tok"})
		require.ErrorIs(t, err, ErrInvalidCredential)
		require.Empty(t, sessionID)
	})
}

// The token never appears in the error text or its cause, for header,
// verifier and SessionID failures with a real verifier.
func TestCredentialErrorsNeverContainToken(t *testing.T) {
	i := newTestIssuer(t)
	v := newVerifier(t, i, testAudience, 30*time.Second)

	expired := i.SubstrateClaims()
	expired["exp"] = time.Now().Add(-time.Hour).Unix()
	wrongAud := i.SubstrateClaims()
	wrongAud["aud"] = []string{"kagent-agent-info"}
	nonSession := i.SubstrateClaims()
	nonSession["sub"] = "actor/kagent/session-example"
	nonSession["actor.ate.dev"] = map[string]string{"atespace": "kagent", "actorName": "session-example", "actorUID": "u"}

	for name, raw := range map[string]string{
		"expired":           i.Token(t, expired),
		"wrong audience":    i.Token(t, wrongAud),
		"non-session actor": i.Token(t, nonSession),
		"malformed":         "not-a-jwt-SECRETVALUE",
		"bad segments":      "eyJhbGciOiJFUzI1NiJ9.SECRETVALUE.c2ln",
		"oversized":         strings.Repeat("S", MaxTokenBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, err := Authenticate(t.Context(), v, []string{"Bearer " + raw})
			require.ErrorIs(t, err, ErrInvalidCredential)
			require.Equal(t, "invalid actor credential", err.Error())
			var ce *CredentialError
			require.ErrorAs(t, err, &ce)
			require.NotContains(t, ce.Cause().Error(), raw)
			require.NotContains(t, ce.Cause().Error(), "SECRETVALUE")
		})
	}
}
