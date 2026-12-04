// The first four tests (TestActorJWTVerifier, ...RequiresTrustedDiscovery,
// ...AudienceViews, ...ClockSkew) and the testIssuer helper are ported from
// kagent v1.0.1 (commit 558e3d7): go/core/internal/substrate/actor_jwt_test.go
// and go/core/internal/jwttest/issuer.go. Copyright the kagent authors,
// licensed under the Apache License, Version 2.0
// (http://www.apache.org/licenses/LICENSE-2.0). Changes: the leeway argument,
// separate verifiers instead of ForAudience, and a test issuer that can also
// serve RSA keys, several keys, and broken discovery documents.
//
// The rest are the unit: identity/verify-* cases of ai/architecture/identity.md.
package authn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/lestrrat-go/jwx/jwk"
	"github.com/stretchr/testify/require"
)

const testAudience = "kagent-collab"

// testIssuer serves OIDC discovery and a JWKS over TLS (port of jwttest.Issuer).
type testIssuer struct {
	URL    string
	CAFile string
	Key    *ecdsa.PrivateKey

	keys      atomic.Value // []byte, the JWKS document
	discovery atomic.Value // func(url string) map[string]string
	redirect  atomic.Bool
	jwksHits  atomic.Int64
}

type publishedKey struct {
	public any
	kid    string
	alg    string
	use    string // "" leaves use unset
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	i := &testIssuer{Key: key}
	i.SetKey(t, &key.PublicKey, "test-key")
	i.discovery.Store(func(u string) map[string]string { return map[string]string{"issuer": u, "jwks_uri": u + "/keys"} })
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if i.redirect.Load() {
				http.Redirect(w, r, i.URL+"/elsewhere", http.StatusFound)
				return
			}
			doc := i.discovery.Load().(func(string) map[string]string)(i.URL)
			require.NoError(t, json.NewEncoder(w).Encode(doc))
		case "/elsewhere":
			require.NoError(t, json.NewEncoder(w).Encode(map[string]string{"issuer": i.URL, "jwks_uri": i.URL + "/keys"}))
		case "/keys":
			i.jwksHits.Add(1)
			_, err := w.Write(i.keys.Load().([]byte))
			require.NoError(t, err)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	i.URL = server.URL
	i.CAFile = filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(i.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	return i
}

// SetKey publishes one ES256 signing key, as jwttest.Issuer.SetKey does.
func (i *testIssuer) SetKey(t *testing.T, publicKey any, kid string) {
	t.Helper()
	i.SetKeys(t, publishedKey{public: publicKey, kid: kid, alg: "ES256", use: "sig"})
}

// SetKeys replaces the JWKS with the given keys.
func (i *testIssuer) SetKeys(t *testing.T, keys ...publishedKey) {
	t.Helper()
	set := jwk.NewSet()
	for _, k := range keys {
		key, err := jwk.New(k.public)
		require.NoError(t, err)
		require.NoError(t, key.Set(jwk.KeyIDKey, k.kid))
		require.NoError(t, key.Set(jwk.AlgorithmKey, k.alg))
		if k.use != "" {
			require.NoError(t, key.Set(jwk.KeyUsageKey, k.use))
		}
		set.Add(key)
	}
	data, err := json.Marshal(set)
	require.NoError(t, err)
	i.keys.Store(data)
}

// Claims are kagent's jwttest claims (audience kagent-runtime).
func (i *testIssuer) Claims(atespace, name, uid string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss": i.URL, "aud": []string{"kagent-runtime"}, "sub": "actor/" + atespace + "/" + name,
		"exp": now.Add(5 * time.Minute).Unix(), "iat": now.Unix(), "nbf": now.Add(-5 * time.Minute).Unix(),
		"actor.ate.dev": map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid},
	}
}

// SubstrateClaims are shaped like the token measured in the actor-JWT spike
// (ai/spikes/README.md): both audiences, a session actor in atespace kagent,
// a 900 s lifetime and nbf = iat - 300 s.
func (i *testIssuer) SubstrateClaims() jwt.MapClaims {
	now := time.Now()
	name := "session-" + uuid.NewString()
	return jwt.MapClaims{
		"iss": i.URL, "aud": []string{"kagent-agent-info", "kagent-collab"}, "sub": "actor/kagent/" + name,
		"exp": now.Add(900 * time.Second).Unix(), "iat": now.Unix(), "nbf": now.Add(-300 * time.Second).Unix(),
		"actor.ate.dev": map[string]string{"atespace": "kagent", "actorName": name, "actorUID": uuid.NewString()},
	}
}

func (i *testIssuer) Token(t *testing.T, claims jwt.Claims) string {
	t.Helper()
	return sign(t, jwt.SigningMethodES256, i.Key, "test-key", claims)
}

func sign(t *testing.T, method jwt.SigningMethod, key any, kid string, claims jwt.Claims) string {
	t.Helper()
	token := jwt.NewWithClaims(method, claims)
	if kid != "" {
		token.Header["kid"] = kid
	}
	raw, err := token.SignedString(key)
	require.NoError(t, err)
	return raw
}

func newVerifier(t *testing.T, i *testIssuer, audience string, leeway time.Duration) *ActorJWTVerifier {
	t.Helper()
	v, err := NewActorJWTVerifier(t.Context(), i.URL, i.CAFile, audience, leeway)
	require.NoError(t, err)
	return v
}

// ---- ported from kagent actor_jwt_test.go ----

func TestActorJWTVerifier(t *testing.T) {
	i := newTestIssuer(t)
	v := newVerifier(t, i, RuntimeJWTAudience, 30*time.Second)
	for _, test := range []struct {
		name   string
		change func(jwt.MapClaims)
	}{
		{"wrong issuer", func(c jwt.MapClaims) { c["iss"] = "https://untrusted.example" }},
		{"wrong audience", func(c jwt.MapClaims) { c["aud"] = []string{"another-service"} }},
		{"missing audience", func(c jwt.MapClaims) { delete(c, "aud") }},
		{"expired", func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() }},
		{"missing expiration", func(c jwt.MapClaims) { delete(c, "exp") }},
		{"not yet valid", func(c jwt.MapClaims) { c["nbf"] = time.Now().Add(time.Minute).Unix() }},
		{"future issuance", func(c jwt.MapClaims) { c["iat"] = time.Now().Add(time.Minute).Unix() }},
		{"missing issuance", func(c jwt.MapClaims) { delete(c, "iat") }},
		{"missing not-before", func(c jwt.MapClaims) { delete(c, "nbf") }},
		{"wrong subject", func(c jwt.MapClaims) { c["sub"] = "actor/team-a/another-actor" }},
		{"missing actor", func(c jwt.MapClaims) { delete(c, "actor.ate.dev") }},
		{"missing UID", func(c jwt.MapClaims) { delete(c["actor.ate.dev"].(map[string]string), "actorUID") }},
		{"worker token", func(c jwt.MapClaims) {
			c["sub"] = "worker-for-actor/team-a/session-example"
			c["worker-for-actor.ate.dev"] = c["actor.ate.dev"]
			delete(c, "actor.ate.dev")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := i.Claims("team-a", "session-example", "actor-uid")
			test.change(claims)
			_, err := v.Verify(t.Context(), i.Token(t, claims))
			require.Error(t, err)
		})
	}
	claims := i.Claims("team-a", "session-example", "actor-uid")
	raw := i.Token(t, claims)
	identity, err := v.Verify(t.Context(), raw)
	require.NoError(t, err)
	require.Equal(t, ActorIdentity{Atespace: "team-a", ActorName: "session-example", ActorUID: "actor-uid"}, identity)
	other := newTestIssuer(t)
	_, err = v.Verify(t.Context(), other.Token(t, claims))
	require.Error(t, err, "a matching kid from another signer must not authenticate")
	for _, method := range []jwt.SigningMethod{jwt.SigningMethodNone, jwt.SigningMethodHS256} {
		token := jwt.NewWithClaims(method, claims)
		token.Header["kid"] = "test-key"
		var key any = []byte("secret")
		if method == jwt.SigningMethodNone {
			key = jwt.UnsafeAllowNoneSignatureType
		}
		forged, err := token.SignedString(key)
		require.NoError(t, err)
		_, err = v.Verify(t.Context(), forged)
		require.Error(t, err)
	}
	// A normal JWKS refresh replaces trust, including revocation of old keys.
	rotated, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	i.SetKey(t, &rotated.PublicKey, "test-key")
	_, err = v.keys.Refresh(t.Context(), v.jwksURL)
	require.NoError(t, err)
	_, err = v.Verify(t.Context(), raw)
	require.Error(t, err)
	i.Key = rotated
	_, err = v.Verify(t.Context(), i.Token(t, claims))
	require.NoError(t, err)
}

func TestActorJWTVerifierRequiresTrustedDiscovery(t *testing.T) {
	i := newTestIssuer(t)
	_, err := NewActorJWTVerifier(t.Context(), i.URL, "", RuntimeJWTAudience, 30*time.Second)
	require.Error(t, err, "untrusted TLS certificate")
	for _, issuer := range []string{"", "http://issuer.test", "https://user:password@issuer.test", "https://issuer.test#fragment", "https://issuer.test?query"} {
		_, err := NewActorJWTVerifier(t.Context(), issuer, i.CAFile, RuntimeJWTAudience, 30*time.Second)
		require.Error(t, err, issuer)
	}
}

// Upstream binds a second audience with ForAudience, which isn't ported; two
// verifiers on one issuer check the same audience separation.
func TestActorJWTVerifierAudienceViews(t *testing.T) {
	i := newTestIssuer(t)
	v := newVerifier(t, i, RuntimeJWTAudience, 30*time.Second)
	metadata := newVerifier(t, i, "kagent-agent-info", 30*time.Second)
	claims := i.Claims("team-a", "session-example", "actor-uid")
	runtimeToken := i.Token(t, claims)
	claims["aud"] = []string{"downstream-api", "kagent-agent-info"}
	metadataToken := i.Token(t, claims)
	_, err := v.Verify(t.Context(), metadataToken)
	require.Error(t, err)
	_, err = metadata.Verify(t.Context(), runtimeToken)
	require.Error(t, err)
	_, err = metadata.Verify(t.Context(), metadataToken)
	require.NoError(t, err)
	_, err = v.Verify(t.Context(), runtimeToken)
	require.NoError(t, err)
	for _, audience := range []string{"", " kagent-collab"} {
		_, err = NewActorJWTVerifier(t.Context(), i.URL, i.CAFile, audience, 30*time.Second)
		require.Error(t, err, "audience %q", audience)
	}
}

func TestActorJWTVerifierClockSkew(t *testing.T) {
	i := newTestIssuer(t)
	v := newVerifier(t, i, RuntimeJWTAudience, 30*time.Second)
	for _, test := range []struct {
		name    string
		claim   string
		offset  time.Duration
		wantErr error
	}{
		{name: "recent expiration", claim: "exp", offset: -15 * time.Second},
		{name: "expired beyond tolerance", claim: "exp", offset: -45 * time.Second, wantErr: jwt.ErrTokenExpired},
		{name: "issuance slightly ahead", claim: "iat", offset: 15 * time.Second},
		{name: "issuance beyond tolerance", claim: "iat", offset: 45 * time.Second, wantErr: jwt.ErrTokenUsedBeforeIssued},
		{name: "not-before slightly ahead", claim: "nbf", offset: 15 * time.Second},
		{name: "not-before beyond tolerance", claim: "nbf", offset: 45 * time.Second, wantErr: jwt.ErrTokenNotValidYet},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := i.Claims("team-a", "session-example", "actor-uid")
			now := time.Now()
			claims["iat"] = now.Add(-5 * time.Minute).Unix()
			claims[test.claim] = now.Add(test.offset).Unix()
			identity, err := v.Verify(t.Context(), i.Token(t, claims))
			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)
				require.Empty(t, identity)
				return
			}
			require.NoError(t, err)
			require.Equal(t, ActorIdentity{Atespace: "team-a", ActorName: "session-example", ActorUID: "actor-uid"}, identity)
		})
	}
}

// ---- unit: identity/verify-* (ai/architecture/identity.md) ----

// identity/verify-methods: ES256 and RS256 pass; HS256 and none fail.
func TestVerifyMethods(t *testing.T) {
	i := newTestIssuer(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	i.SetKeys(t,
		publishedKey{public: &i.Key.PublicKey, kid: "test-key", alg: "ES256", use: "sig"},
		publishedKey{public: &rsaKey.PublicKey, kid: "rsa-key", alg: "RS256", use: "sig"},
	)
	v := newVerifier(t, i, testAudience, 30*time.Second)
	claims := i.SubstrateClaims()
	want := ActorIdentity{Atespace: "kagent", ActorName: claims["actor.ate.dev"].(map[string]string)["actorName"],
		ActorUID: claims["actor.ate.dev"].(map[string]string)["actorUID"]}

	got, err := v.Verify(t.Context(), i.Token(t, claims))
	require.NoError(t, err, "ES256")
	require.Equal(t, want, got)
	got, err = v.Verify(t.Context(), sign(t, jwt.SigningMethodRS256, rsaKey, "rsa-key", claims))
	require.NoError(t, err, "RS256")
	require.Equal(t, want, got)

	_, err = v.Verify(t.Context(), sign(t, jwt.SigningMethodHS256, []byte("secret"), "test-key", claims))
	require.Error(t, err, "HS256")
	_, err = v.Verify(t.Context(), sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, "test-key", claims))
	require.Error(t, err, "none")
}

// identity/verify-keys: missing kid, unknown kid, key alg mismatch, use != sig.
func TestVerifyKeys(t *testing.T) {
	i := newTestIssuer(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	i.SetKeys(t,
		publishedKey{public: &i.Key.PublicKey, kid: "test-key", alg: "ES256", use: "sig"},
		publishedKey{public: &i.Key.PublicKey, kid: "es384-label", alg: "ES384", use: "sig"},
		publishedKey{public: &rsaKey.PublicKey, kid: "rsa-key", alg: "RS256", use: "sig"},
		publishedKey{public: &i.Key.PublicKey, kid: "enc-key", alg: "ES256", use: "enc"},
		publishedKey{public: &i.Key.PublicKey, kid: "no-use", alg: "ES256"},
	)
	v := newVerifier(t, i, testAudience, 30*time.Second)
	claims := i.SubstrateClaims()
	_, err = v.Verify(t.Context(), i.Token(t, claims))
	require.NoError(t, err, "control: the valid key passes")

	for name, raw := range map[string]string{
		"missing kid":                       sign(t, jwt.SigningMethodES256, i.Key, "", claims),
		"unknown kid":                       sign(t, jwt.SigningMethodES256, i.Key, "nobody", claims),
		"key alg ES384, token ES256":        sign(t, jwt.SigningMethodES256, i.Key, "es384-label", claims),
		"key alg RS256, token RS384":        sign(t, jwt.SigningMethodRS384, rsaKey, "rsa-key", claims),
		"key use enc":                       sign(t, jwt.SigningMethodES256, i.Key, "enc-key", claims),
		"key use missing":                   sign(t, jwt.SigningMethodES256, i.Key, "no-use", claims),
		"ES256 token under the RSA key kid": sign(t, jwt.SigningMethodES256, i.Key, "rsa-key", claims),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := v.Verify(t.Context(), raw)
			require.Error(t, err)
		})
	}
}

// identity/verify-time: expired, nbf in the future, missing exp/nbf/iat, and
// the configured leeway. Claims are whole seconds, so "within leeway" uses
// leeway - 1 s: exactly leeway would land on the boundary and flake.
func TestVerifyTimeClaims(t *testing.T) {
	i := newTestIssuer(t)
	for _, leeway := range []time.Duration{30 * time.Second, 60 * time.Second} {
		v := newVerifier(t, i, testAudience, leeway)
		within, beyond := leeway-time.Second, leeway+time.Second
		for _, test := range []struct {
			name    string
			change  func(c jwt.MapClaims, now time.Time)
			wantErr error // nil means pass
		}{
			{"expired", func(c jwt.MapClaims, now time.Time) { c["exp"] = now.Add(-time.Hour).Unix() }, jwt.ErrTokenExpired},
			{"nbf in the future", func(c jwt.MapClaims, now time.Time) { c["nbf"] = now.Add(time.Hour).Unix() }, jwt.ErrTokenNotValidYet},
			{"missing exp", func(c jwt.MapClaims, _ time.Time) { delete(c, "exp") }, jwt.ErrTokenRequiredClaimMissing},
			{"missing nbf", func(c jwt.MapClaims, _ time.Time) { delete(c, "nbf") }, errAny},
			{"missing iat", func(c jwt.MapClaims, _ time.Time) { delete(c, "iat") }, errAny},
			{"exp past, within leeway", func(c jwt.MapClaims, now time.Time) { c["exp"] = now.Add(-within).Unix() }, nil},
			{"exp past, beyond leeway", func(c jwt.MapClaims, now time.Time) { c["exp"] = now.Add(-beyond).Unix() }, jwt.ErrTokenExpired},
			{"nbf ahead, within leeway", func(c jwt.MapClaims, now time.Time) { c["nbf"] = now.Add(within).Unix() }, nil},
			{"nbf ahead, beyond leeway", func(c jwt.MapClaims, now time.Time) { c["nbf"] = now.Add(beyond).Unix() }, jwt.ErrTokenNotValidYet},
			{"iat ahead, within leeway", func(c jwt.MapClaims, now time.Time) { c["iat"] = now.Add(within).Unix() }, nil},
			{"iat ahead, beyond leeway", func(c jwt.MapClaims, now time.Time) { c["iat"] = now.Add(beyond).Unix() }, jwt.ErrTokenUsedBeforeIssued},
		} {
			t.Run(leeway.String()+"/"+test.name, func(t *testing.T) {
				claims := i.SubstrateClaims()
				test.change(claims, time.Now())
				_, err := v.Verify(t.Context(), i.Token(t, claims))
				switch test.wantErr {
				case nil:
					require.NoError(t, err)
				case errAny:
					require.Error(t, err)
				default:
					require.ErrorIs(t, err, test.wantErr)
				}
			})
		}
	}
	_, err := NewActorJWTVerifier(t.Context(), i.URL, i.CAFile, testAudience, -time.Second)
	require.Error(t, err, "negative leeway")
}

var errAny = errors.New("marker: any error")

// identity/verify-issuer-audience.
func TestVerifyIssuerAndAudience(t *testing.T) {
	i := newTestIssuer(t)
	v := newVerifier(t, i, testAudience, 30*time.Second)
	for _, test := range []struct {
		name   string
		change func(jwt.MapClaims)
		ok     bool
	}{
		{"spike-shaped token", func(jwt.MapClaims) {}, true},
		{"aud kagent-collab only", func(c jwt.MapClaims) { c["aud"] = []string{"kagent-collab"} }, true},
		{"wrong issuer", func(c jwt.MapClaims) { c["iss"] = "https://idp.ate-system.svc" }, false},
		{"aud without kagent-collab", func(c jwt.MapClaims) { c["aud"] = []string{"another-service"} }, false},
		{"aud kagent-agent-info only", func(c jwt.MapClaims) { c["aud"] = []string{"kagent-agent-info"} }, false},
		{"aud also contains kagent-runtime", func(c jwt.MapClaims) {
			c["aud"] = []string{"kagent-agent-info", "kagent-collab", "kagent-runtime"}
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := i.SubstrateClaims()
			test.change(claims)
			_, err := v.Verify(t.Context(), i.Token(t, claims))
			if test.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// identity/verify-actor: sub and actorName shapes, through Authenticate
// (Verify, then SessionID).
func TestVerifyActorClaims(t *testing.T) {
	i := newTestIssuer(t)
	v := newVerifier(t, i, testAudience, 30*time.Second)
	id := uuid.NewString()
	setActor := func(c jwt.MapClaims, atespace, name, uid string) {
		c["sub"] = "actor/" + atespace + "/" + name
		c["actor.ate.dev"] = map[string]string{"atespace": atespace, "actorName": name, "actorUID": uid}
	}
	for _, test := range []struct {
		name   string
		change func(jwt.MapClaims)
		ok     bool
	}{
		{"session actor", func(c jwt.MapClaims) { setActor(c, "kagent", "session-"+id, "uid-1") }, true},
		{"sub is not actor/<atespace>/<actorName>", func(c jwt.MapClaims) { c["sub"] = "actor/kagent/session-" + uuid.NewString() }, false},
		{"slash in atespace", func(c jwt.MapClaims) { setActor(c, "kag/ent", "session-"+id, "uid-1") }, false},
		{"slash in actorName", func(c jwt.MapClaims) { setActor(c, "kagent", "x/session-"+id, "uid-1") }, false},
		{"empty actorUID", func(c jwt.MapClaims) { setActor(c, "kagent", "session-"+id, "") }, false},
		{"empty atespace", func(c jwt.MapClaims) { setActor(c, "", "session-"+id, "uid-1") }, false},
		{"session- uppercase UUID", func(c jwt.MapClaims) { setActor(c, "kagent", "session-"+strings.ToUpper(id), "uid-1") }, false},
		{"session- non-UUID", func(c jwt.MapClaims) { setActor(c, "kagent", "session-example", "uid-1") }, false},
		{"session- braced UUID", func(c jwt.MapClaims) { setActor(c, "kagent", "session-{"+id+"}", "uid-1") }, false},
		{"not a session actor", func(c jwt.MapClaims) { setActor(c, "kagent", "worker-"+id, "uid-1") }, false},
		{"worker-for-actor claims", func(c jwt.MapClaims) {
			c["sub"] = "worker-for-actor/kagent/session-" + id
			c["worker-for-actor.ate.dev"] = c["actor.ate.dev"]
			delete(c, "actor.ate.dev")
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := i.SubstrateClaims()
			test.change(claims)
			raw := i.Token(t, claims)
			identity, sessionID, token, err := Authenticate(t.Context(), v, []string{"Bearer " + raw})
			if test.ok {
				require.NoError(t, err)
				require.Equal(t, id, sessionID)
				require.Equal(t, raw, token)
				require.Equal(t, ActorIdentity{Atespace: "kagent", ActorName: "session-" + id, ActorUID: "uid-1"}, identity)
				return
			}
			require.ErrorIs(t, err, ErrInvalidCredential)
			require.Equal(t, "invalid actor credential", err.Error())
			require.Empty(t, sessionID)
			require.Empty(t, token)
		})
	}
}

// SessionID ported as is; its own table.
func TestSessionID(t *testing.T) {
	id := uuid.NewString()
	got, err := ActorIdentity{Atespace: "kagent", ActorName: "session-" + id, ActorUID: "u"}.SessionID()
	require.NoError(t, err)
	require.Equal(t, id, got)
	for _, a := range []ActorIdentity{
		{Atespace: "", ActorName: "session-" + id, ActorUID: "u"},
		{Atespace: "kagent", ActorName: "session-" + id, ActorUID: ""},
		{Atespace: "kagent", ActorName: id, ActorUID: "u"},
		{Atespace: "kagent", ActorName: "session-" + strings.ToUpper(id), ActorUID: "u"},
		{Atespace: "kagent", ActorName: "session-" + strings.ReplaceAll(id, "-", ""), ActorUID: "u"},
		{Atespace: "kagent", ActorName: "session-urn:uuid:" + id, ActorUID: "u"},
		{Atespace: "kagent", ActorName: "session-", ActorUID: "u"},
	} {
		_, err := a.SessionID()
		require.Error(t, err, "%+v", a)
	}
}

// identity/verify-discovery: issuer mismatch, redirect, non-HTTPS jwks_uri and
// other discovery faults stop the verifier from starting.
func TestVerifyDiscoveryFailures(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(i *testIssuer)
	}{
		{"issuer mismatch", func(i *testIssuer) {
			i.discovery.Store(func(u string) map[string]string {
				return map[string]string{"issuer": u + "/other", "jwks_uri": u + "/keys"}
			})
		}},
		{"issuer with trailing slash", func(i *testIssuer) {
			i.discovery.Store(func(u string) map[string]string { return map[string]string{"issuer": u + "/", "jwks_uri": u + "/keys"} })
		}},
		{"redirect", func(i *testIssuer) { i.redirect.Store(true) }},
		{"non-HTTPS jwks_uri", func(i *testIssuer) {
			i.discovery.Store(func(u string) map[string]string {
				return map[string]string{"issuer": u, "jwks_uri": "http" + strings.TrimPrefix(u, "https") + "/keys"}
			})
		}},
		{"jwks_uri with query", func(i *testIssuer) {
			i.discovery.Store(func(u string) map[string]string { return map[string]string{"issuer": u, "jwks_uri": u + "/keys?x=1"} })
		}},
		{"jwks_uri 404", func(i *testIssuer) {
			i.discovery.Store(func(u string) map[string]string {
				return map[string]string{"issuer": u, "jwks_uri": u + "/.well-known/jwks.json"}
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			i := newTestIssuer(t)
			test.setup(i)
			_, err := NewActorJWTVerifier(t.Context(), i.URL, i.CAFile, testAudience, 30*time.Second)
			require.Error(t, err)
		})
	}
	t.Run("missing CA file", func(t *testing.T) {
		i := newTestIssuer(t)
		_, err := NewActorJWTVerifier(t.Context(), i.URL, filepath.Join(t.TempDir(), "absent.pem"), testAudience, 30*time.Second)
		require.Error(t, err)
	})
}

// The refresh interval is upstream's fixed minute.
func TestJWKSRefreshIntervalIsOneMinute(t *testing.T) {
	require.Equal(t, time.Minute, jwksRefreshInterval)
}

// identity/verify-rotation: a key published ahead is picked up by the fixed
// refresh (an unknown kid never triggers a fetch), and old tokens fail once the
// old key is removed. The minute is shortened here so the test runs fast;
// TestJWKSRefreshIntervalIsOneMinute pins the real value.
func TestVerifyJWKSRotation(t *testing.T) {
	saved := jwksRefreshInterval
	jwksRefreshInterval = 300 * time.Millisecond
	t.Cleanup(func() { jwksRefreshInterval = saved })

	i := newTestIssuer(t)
	oldKey := i.Key
	v := newVerifier(t, i, testAudience, 30*time.Second)
	claims := i.SubstrateClaims()
	oldToken := i.Token(t, claims)
	_, err := v.Verify(t.Context(), oldToken)
	require.NoError(t, err)

	newKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	newToken := sign(t, jwt.SigningMethodES256, newKey, "new-key", claims)

	// Before publication, the unknown kid fails and doesn't fetch the JWKS.
	hits := i.jwksHits.Load()
	_, err = v.Verify(t.Context(), newToken)
	require.Error(t, err)
	require.Equal(t, hits, i.jwksHits.Load(), "an unknown kid must not trigger a JWKS fetch")

	// Publish the new key ahead, next to the old one.
	i.SetKeys(t,
		publishedKey{public: &oldKey.PublicKey, kid: "test-key", alg: "ES256", use: "sig"},
		publishedKey{public: &newKey.PublicKey, kid: "new-key", alg: "ES256", use: "sig"},
	)
	require.Eventually(t, func() bool {
		_, err := v.Verify(t.Context(), newToken)
		return err == nil
	}, 5*time.Second, 50*time.Millisecond, "the new key is picked up by the fixed refresh")
	_, err = v.Verify(t.Context(), oldToken)
	require.NoError(t, err, "the old key still verifies while it is published")

	// Remove the old key.
	i.SetKeys(t, publishedKey{public: &newKey.PublicKey, kid: "new-key", alg: "ES256", use: "sig"})
	require.Eventually(t, func() bool {
		_, err := v.Verify(t.Context(), oldToken)
		return err != nil
	}, 5*time.Second, 50*time.Millisecond, "old tokens fail after the old key is removed")
	_, err = v.Verify(t.Context(), newToken)
	require.NoError(t, err)
}
