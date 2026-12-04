package admin

import (
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

// Guard is the actor-JWT accident guard (ui.md "Auth to the proxy"). It
// rejects with permission_denied any /ui/api/* or /v1/* request whose
// Authorization bearer parses as an actor JWT, that is a JWT whose iss is the
// Substrate actor-JWT issuer (config identity.issuer). The one exception is
// POST /v1/claims/{token}, the upload claim check, which carries no bearer.
//
// This stops agent sessions, which reach the proxy through the egress gateway
// with an injected actor JWT, from pressing demo buttons or clearing KV. It is
// not security: the signature is not checked, and a request without a bearer
// passes. The token is never logged or echoed.
func Guard(actorIssuer string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if guarded(r) && hasActorJWT(r.Header.Values("Authorization"), actorIssuer) {
			WriteError(w, CodePermissionDenied, "agent sessions may not call this endpoint")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func guarded(r *http.Request) bool {
	p := r.URL.Path
	if r.Method == http.MethodPost && strings.HasPrefix(p, "/v1/claims/") {
		return false
	}
	return strings.HasPrefix(p, "/ui/api/") || p == "/ui/api" || strings.HasPrefix(p, "/v1/") || p == "/v1"
}

// hasActorJWT reports whether any Authorization value is "Bearer <JWT>" with
// iss equal to issuer. The JWT is only decoded, never verified.
func hasActorJWT(values []string, issuer string) bool {
	for _, v := range values {
		scheme, token, ok := strings.Cut(strings.TrimSpace(v), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			continue
		}
		claims := jwt.MapClaims{}
		if _, _, err := jwt.NewParser().ParseUnverified(strings.TrimSpace(token), claims); err != nil {
			continue
		}
		if iss, _ := claims.GetIssuer(); iss != "" && iss == issuer {
			return true
		}
	}
	return false
}
