//go:build contract

package admin_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
	"kagent-collab/proxy/internal/testkit/fakecontroller"
)

// contract: admin/serving

func TestServingRedirect(t *testing.T) {
	e := newEnv(t, testUI)
	resp, _ := do(t, http.MethodGet, e.url+"/ui", nil)
	if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != "/ui/" {
		t.Fatalf("GET /ui: %d Location %q, want 308 /ui/", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestServingAssetsImmutable(t *testing.T) {
	e := newEnv(t, testUI)
	resp, body := do(t, http.MethodGet, e.url+"/ui/assets/index-3f2a.js", nil)
	if resp.StatusCode != 200 || string(body) != "console.log(1)" || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset: %d %q Cache-Control %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("asset Content-Type %q", ct)
	}
	// A missing hashed asset is a 404, not index.html.
	resp, body = do(t, http.MethodGet, e.url+"/ui/assets/index-old.js", nil)
	if resp.StatusCode != 404 || strings.Contains(string(body), "<!doctype html>") {
		t.Fatalf("missing asset: %d %q", resp.StatusCode, body)
	}
}

func TestServingSPAFallback(t *testing.T) {
	e := newEnv(t, testUI)
	for _, path := range []string{"/ui/", "/ui/system", "/ui/pr?session=3f2a0000-0000-0000-0000-000000000000", "/ui/index.html", "/ui/no/such/page"} {
		resp, body := do(t, http.MethodGet, e.url+path, nil)
		if resp.StatusCode != 200 || !strings.HasPrefix(string(body), "<!doctype html>") ||
			resp.Header.Get("Cache-Control") != "no-cache" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %q Cache-Control %q Content-Type %q", path, resp.StatusCode, body,
				resp.Header.Get("Cache-Control"), resp.Header.Get("Content-Type"))
		}
	}
	resp, body := do(t, http.MethodGet, e.url+"/ui/favicon.svg", nil)
	if resp.StatusCode != 200 || string(body) != "<svg/>" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("favicon: %d %q %q", resp.StatusCode, body, resp.Header.Get("Cache-Control"))
	}
}

func TestServingAPINeverFallsBackToHTML(t *testing.T) {
	e := newEnv(t, testUI)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/ui/api/"},
		{http.MethodGet, "/ui/api/nope"},
		{http.MethodGet, "/ui/api/snapshot/extra"},
		{http.MethodPost, "/ui/api/snapshot"},
		{http.MethodGet, "/ui/api/messages/unknown-id"},
	} {
		resp, body := do(t, c.method, e.url+c.path, nil)
		if resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%s %s: %d %q %s", c.method, c.path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		if d := decodeError(t, body); d.Code != "not_found" {
			t.Fatalf("%s %s: code %q", c.method, c.path, d.Code)
		}
	}
}

func TestServingUINotBuilt(t *testing.T) {
	e := newEnv(t, fstest.MapFS{".gitkeep": {}})
	resp, body := do(t, http.MethodGet, e.url+"/ui/", nil)
	if resp.StatusCode != 503 || decodeError(t, body).Code != "unavailable" {
		t.Fatalf("no UI: %d %s", resp.StatusCode, body)
	}
	// The embedded uidist in a plain checkout is the same case.
	e = newEnv(t, nil)
	if resp, _ := do(t, http.MethodGet, e.url+"/ui/system", nil); resp.StatusCode != 503 && resp.StatusCode != 200 {
		t.Fatalf("embedded UI: %d", resp.StatusCode)
	}
}

func TestServingSnapshot(t *testing.T) {
	e := newEnv(t, testUI,
		reconciler.Meta{Namespace: "kagent", Name: "echo-b"},
		reconciler.Meta{Namespace: "kagent", Name: "echo-a"},
	)
	e.view.Trace(liveview.RecentTrace{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", Root: "POST /agents/kagent/echo-a", Start: liveview.Now()})
	resp, body := do(t, http.MethodGet, e.url+"/ui/api/snapshot", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("snapshot: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var snap liveview.Snapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		t.Fatal(err)
	}
	// seq 2: the policy event from Register, then the trace.
	if snap.Epoch != e.view.Epoch() || snap.Seq != 2 || snap.Phase != 0 || snap.Policy.A2A != "open" || snap.Build.Kagent != "v1.0.1" || snap.Build.Proxy == "" {
		t.Fatalf("snapshot header = %s", body)
	}
	if strings.Join(snap.Catalog.Agents, ",") != "kagent/echo-a,kagent/echo-b" {
		t.Fatalf("catalog.agents = %v", snap.Catalog.Agents)
	}
	if len(snap.RecentTraces) != 1 || snap.RecentTraces[0].TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("recentTraces = %+v", snap.RecentTraces)
	}
	for _, list := range []string{`"sessions":[]`, `"edges":[]`, `"turns":[]`, `"kv":[]`, `"objects":[]`, `"reviews":[]`,
		`"denials":[]`, `"warnings":[]`, `"rules":[]`, `"channels":[]`, `"kvStores":[]`, `"objectStores":[]`} {
		if !strings.Contains(string(body), list) {
			t.Fatalf("snapshot lacks %s: %s", list, body)
		}
	}
}

func TestServingActorJWTRejected(t *testing.T) {
	e := newEnv(t, testUI)
	actor := fakecontroller.TokenWithClaims(map[string]any{"iss": actorIssuer, "sub": "actor/kagent/session-3f2a", "aud": []string{"kagent-collab"}})
	owner := fakecontroller.OwnerToken("kagent-collab-demo", "admin@kagent.dev")

	for _, path := range []string{"/ui/api/snapshot", "/ui/api/health", "/ui/api/events", "/ui/api/nope", "/v1/kv/kagent/pr-tips"} {
		for _, scheme := range []string{"Bearer ", "bearer "} {
			resp, body := do(t, http.MethodGet, e.url+path, http.Header{"Authorization": {scheme + actor}})
			if resp.StatusCode != 403 || decodeError(t, body).Code != "permission_denied" {
				t.Fatalf("%s with an actor JWT: %d %s", path, resp.StatusCode, body)
			}
			if strings.Contains(string(body), actor) {
				t.Fatal("the error body echoes the token")
			}
		}
	}
	// An actor JWT among several Authorization values is still rejected.
	if resp, _ := do(t, http.MethodGet, e.url+"/ui/api/snapshot", http.Header{"Authorization": {"Bearer " + owner, "Bearer " + actor}}); resp.StatusCode != 403 {
		t.Fatalf("second Authorization value: %d", resp.StatusCode)
	}
	// Passed: no credential, the owner JWT, a non-JWT bearer, other schemes,
	// the static UI, and the upload claim check.
	for _, c := range []struct {
		method, path, authz string
	}{
		{http.MethodGet, "/ui/api/snapshot", ""},
		{http.MethodGet, "/ui/api/snapshot", "Bearer " + owner},
		{http.MethodGet, "/ui/api/snapshot", "Bearer not-a-jwt"},
		{http.MethodGet, "/ui/api/snapshot", "Basic " + actor},
		{http.MethodGet, "/ui/system", "Bearer " + actor},
		{http.MethodPost, "/v1/claims/tok123", "Bearer " + actor},
	} {
		h := http.Header{}
		if c.authz != "" {
			h.Set("Authorization", c.authz)
		}
		if resp, body := do(t, c.method, e.url+c.path, h); resp.StatusCode != 200 {
			t.Fatalf("%s %s %q: %d %s", c.method, c.path, c.authz, resp.StatusCode, body)
		}
	}
	// GET /v1/claims/... is guarded (only the POST is exempt).
	if resp, _ := do(t, http.MethodGet, e.url+"/v1/claims/tok123", http.Header{"Authorization": {"Bearer " + actor}}); resp.StatusCode != 403 {
		t.Fatalf("GET /v1/claims with an actor JWT: %d", resp.StatusCode)
	}
}

func TestServingErrorShape(t *testing.T) {
	for _, c := range []struct {
		code   string
		status int
	}{
		{admin.CodeInvalidArgument, 400}, {admin.CodeUnauthenticated, 401}, {admin.CodePermissionDenied, 403},
		{admin.CodeNotFound, 404}, {admin.CodeConflict, 409}, {admin.CodeFailedPrecondition, 412},
		{admin.CodeInternal, 500}, {admin.CodeUnavailable, 503},
	} {
		rec := httptest.NewRecorder()
		admin.WriteError(rec, c.code, "msg")
		if rec.Code != c.status || rec.Body.String() != `{"error":{"code":"`+c.code+`","message":"msg"}}`+"\n" {
			t.Fatalf("%s: %d %q", c.code, rec.Code, rec.Body.String())
		}
	}
}
