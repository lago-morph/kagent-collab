// Package fakejwks is a test issuer for actor JWTs (ai/architecture/
// test-strategy.md, "Shared fakes and containers"): OIDC discovery and a JWKS
// over httptest with TLS, test-generated signing keys, and a minting helper.
//
// It serves what the verifier (internal/authn, ported from kagent's
// actor_jwt.go) reads from Substrate's IdP: GET
// /.well-known/openid-configuration with {issuer, jwks_uri}, and the JWKS at
// /openid/v1/jwks (the path measured on https://idp.ate-system.svc). Keys carry
// kid, alg and use=sig. The TLS CA is written to a PEM file (CAFile) for
// identity.caFile.
package fakejwks

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// JWKSPath is where the JWKS is served, as on Substrate's IdP.
const JWKSPath = "/openid/v1/jwks"

// DefaultAudience is the proxy's audience (identity.audience).
const DefaultAudience = "kagent-collab"

// DefaultKID is the key New creates.
const DefaultKID = "test-key-1"

// Key is one signing key.
type Key struct {
	KID string
	// Alg is the signing algorithm: ES256, RS256, RS384 or RS512.
	Alg     string
	Private crypto.Signer
	// PublishedAlg and Use are what the JWKS says about the key; they default
	// to Alg and "sig". Set them to test key alg mismatch or use != sig.
	PublishedAlg string
	Use          string
}

// DiscoveryOverride changes the discovery document or response, for verifier
// start-up failures.
type DiscoveryOverride struct {
	// Issuer and JWKSURI replace the advertised values when non-empty.
	Issuer, JWKSURI string
	// Status, if non-zero, is answered instead of the document.
	Status int
	// RedirectTo, if set, answers 302 to this URL.
	RedirectTo string
}

// Issuer is a running test issuer.
type Issuer struct {
	// URL is the issuer URL (https://127.0.0.1:port), the value for
	// identity.issuer and the default iss claim.
	URL string
	// CAFile is a PEM file with the server's certificate, for identity.caFile.
	CAFile string
	// Server is the underlying TLS server; Server.Client() trusts it.
	Server *httptest.Server

	mu        sync.Mutex
	keys      []*Key
	discovery DiscoveryOverride
	requests  map[string]int
}

// New starts an issuer with one ES256 key, DefaultKID. It stops when the test
// ends.
func New(t testing.TB) *Issuer {
	t.Helper()
	i := &Issuer{requests: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", i.serveDiscovery)
	mux.HandleFunc("GET "+JWKSPath, i.serveJWKS)
	i.Server = httptest.NewTLSServer(mux)
	t.Cleanup(i.Server.Close)
	i.URL = i.Server.URL
	i.CAFile = filepath.Join(t.TempDir(), "fakejwks-ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: i.Server.Certificate().Raw})
	if err := os.WriteFile(i.CAFile, certPEM, 0o600); err != nil {
		t.Fatalf("fakejwks: write CA file: %v", err)
	}
	i.AddKey(t, DefaultKID, "ES256")
	return i
}

// CertPool trusts the issuer's certificate.
func (i *Issuer) CertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(i.Server.Certificate())
	return pool
}

// JWKSURL is the advertised jwks_uri.
func (i *Issuer) JWKSURL() string { return i.URL + JWKSPath }

// Requests counts requests served per path (discovery and JWKS), for refresh
// tests.
func (i *Issuer) Requests(path string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.requests[path]
}

// AddKey generates and publishes a key (ES256, RS256, RS384 or RS512).
func (i *Issuer) AddKey(t testing.TB, kid, alg string) *Key {
	t.Helper()
	var signer crypto.Signer
	var err error
	switch alg {
	case "ES256":
		signer, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "RS256", "RS384", "RS512":
		signer, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("fakejwks: unsupported key alg %q", alg)
	}
	if err != nil {
		t.Fatalf("fakejwks: generate key: %v", err)
	}
	return i.PublishKey(&Key{KID: kid, Alg: alg, Private: signer})
}

// PublishKey publishes a key as given (for PublishedAlg or Use overrides).
func (i *Issuer) PublishKey(k *Key) *Key {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys = append(i.keys, k)
	return k
}

// RemoveKey stops publishing a key (rotation).
func (i *Issuer) RemoveKey(kid string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	kept := i.keys[:0]
	for _, k := range i.keys {
		if k.KID != kid {
			kept = append(kept, k)
		}
	}
	i.keys = kept
}

// Key returns a published key, or nil.
func (i *Issuer) Key(kid string) *Key {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, k := range i.keys {
		if k.KID == kid {
			return k
		}
	}
	return nil
}

// SetDiscovery overrides the discovery response; the zero value restores it.
func (i *Issuer) SetDiscovery(o DiscoveryOverride) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discovery = o
}

func (i *Issuer) count(r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.requests[r.URL.Path]++
}

func (i *Issuer) serveDiscovery(w http.ResponseWriter, r *http.Request) {
	i.count(r)
	i.mu.Lock()
	o := i.discovery
	i.mu.Unlock()
	switch {
	case o.RedirectTo != "":
		http.Redirect(w, r, o.RedirectTo, http.StatusFound)
		return
	case o.Status != 0:
		http.Error(w, http.StatusText(o.Status), o.Status)
		return
	}
	doc := map[string]any{"issuer": i.URL, "jwks_uri": i.JWKSURL()}
	if o.Issuer != "" {
		doc["issuer"] = o.Issuer
	}
	if o.JWKSURI != "" {
		doc["jwks_uri"] = o.JWKSURI
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

func (i *Issuer) serveJWKS(w http.ResponseWriter, r *http.Request) {
	i.count(r)
	i.mu.Lock()
	keys := make([]map[string]string, 0, len(i.keys))
	for _, k := range i.keys {
		keys = append(keys, jwkOf(k))
	}
	i.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func jwkOf(k *Key) map[string]string {
	alg, use := k.PublishedAlg, k.Use
	if alg == "" {
		alg = k.Alg
	}
	if use == "" {
		use = "sig"
	}
	out := map[string]string{"kid": k.KID, "alg": alg, "use": use}
	switch pub := k.Private.Public().(type) {
	case *ecdsa.PublicKey:
		ecdh, _ := pub.ECDH()
		raw := ecdh.Bytes() // 0x04 || X || Y
		size := (len(raw) - 1) / 2
		out["kty"], out["crv"] = "EC", "P-256"
		out["x"], out["y"] = b64(raw[1:1+size]), b64(raw[1+size:])
	case *rsa.PublicKey:
		out["kty"] = "RSA"
		out["n"] = b64(pub.N.Bytes())
		out["e"] = b64(big.NewInt(int64(pub.E)).Bytes())
	}
	return out
}

// Actor is the actor.ate.dev claim.
type Actor struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actorName"`
	ActorUID  string `json:"actorUID"`
}

// SessionActor is the actor of a kagent session: atespace = the Agent's
// namespace, actorName = "session-<sessionID>", a random actorUID.
func SessionActor(namespace, sessionID string) Actor {
	return Actor{Atespace: namespace, ActorName: "session-" + sessionID, ActorUID: uuid.NewString()}
}

// Claims describes a token to mint. Zero fields take valid defaults, so
// Claims{Actor: &a} mints a token the proxy's verifier accepts.
type Claims struct {
	// Issuer defaults to the issuer URL.
	Issuer string
	// Subject defaults to "actor/<atespace>/<actorName>" when Actor is set.
	Subject string
	// Audience defaults to [DefaultAudience].
	Audience []string
	// IssuedAt and NotBefore default to now, ExpiresAt to now + 10 minutes.
	IssuedAt, NotBefore, ExpiresAt time.Time
	// Actor is the actor.ate.dev claim; nil leaves it out.
	Actor *Actor
	// Extra claims are added last and win over the above.
	Extra map[string]any
	// Omit removes these claims (for example "exp", "nbf", "iat").
	Omit []string

	// KID is the signing key and the kid header; default DefaultKID.
	KID string
	// NoKID leaves the kid header out (still signed with KID's key).
	NoKID bool
	// Alg overrides the signing method: "none" (unsigned), "HS256" (HMAC
	// keyed with the key's public DER, the classic alg-confusion trick), or
	// an asymmetric alg the key does not have.
	Alg string
	// PadTo pads the token with an extra claim until it is at least this many
	// bytes (oversized-token tests).
	PadTo int
}

// Mint signs a token. It fails the test on error.
func (i *Issuer) Mint(t testing.TB, c Claims) string {
	t.Helper()
	token, err := i.mint(c)
	if err != nil {
		t.Fatalf("fakejwks: mint: %v", err)
	}
	if c.PadTo > len(token) {
		c.Extra = cloneMap(c.Extra)
		c.Extra["pad"] = strings.Repeat("x", c.PadTo-len(token))
		if token, err = i.mint(c); err != nil {
			t.Fatalf("fakejwks: mint: %v", err)
		}
	}
	return token
}

// MintSession mints a valid actor token for a session of an Agent in
// namespace; it returns the token and the actor used.
func (i *Issuer) MintSession(t testing.TB, namespace, sessionID string) (string, Actor) {
	t.Helper()
	a := SessionActor(namespace, sessionID)
	return i.Mint(t, Claims{Actor: &a}), a
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (i *Issuer) mint(c Claims) (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{}
	claims["iss"] = i.URL
	if c.Issuer != "" {
		claims["iss"] = c.Issuer
	}
	if c.Actor != nil {
		claims["actor.ate.dev"] = *c.Actor
		claims["sub"] = "actor/" + c.Actor.Atespace + "/" + c.Actor.ActorName
	}
	if c.Subject != "" {
		claims["sub"] = c.Subject
	}
	claims["aud"] = []string{DefaultAudience}
	if c.Audience != nil {
		claims["aud"] = c.Audience
	}
	at := func(v time.Time, d time.Time) int64 {
		if v.IsZero() {
			return d.Unix()
		}
		return v.Unix()
	}
	claims["iat"] = at(c.IssuedAt, now)
	claims["nbf"] = at(c.NotBefore, now)
	claims["exp"] = at(c.ExpiresAt, now.Add(10*time.Minute))
	for k, v := range c.Extra {
		claims[k] = v
	}
	for _, k := range c.Omit {
		delete(claims, k)
	}

	kid := c.KID
	if kid == "" {
		kid = DefaultKID
	}
	key := i.Key(kid)
	if key == nil {
		// An unpublished kid (unknown-kid tests): sign with the default key.
		key = i.Key(DefaultKID)
	}
	if key == nil {
		return "", fmt.Errorf("no key %q and no default key to sign with", kid)
	}
	alg := c.Alg
	if alg == "" {
		alg = key.Alg
	}
	var method jwt.SigningMethod
	var signKey any
	switch alg {
	case "none":
		method, signKey = jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType
	case "HS256":
		method = jwt.SigningMethodHS256
		der, err := x509.MarshalPKIXPublicKey(key.Private.Public())
		if err != nil {
			return "", err
		}
		signKey = der
	default:
		method = jwt.GetSigningMethod(alg)
		if method == nil {
			return "", fmt.Errorf("unknown alg %q", alg)
		}
		signKey = key.Private
	}
	token := jwt.NewWithClaims(method, claims)
	if !c.NoKID {
		token.Header["kid"] = kid
	}
	return token.SignedString(signKey)
}
