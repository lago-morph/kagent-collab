//go:build contract

package admin_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"kagent-collab/proxy/internal/admin"
	"kagent-collab/proxy/internal/config"
	"kagent-collab/proxy/internal/liveview"
	"kagent-collab/proxy/internal/reconciler"
)

const actorIssuer = "https://idp.ate-system.svc"

// testUI is a built SPA as Vite writes it.
var testUI = fstest.MapFS{
	"index.html":            {Data: []byte("<!doctype html><title>kagent-collab</title>")},
	"favicon.svg":           {Data: []byte("<svg/>")},
	"assets/index-3f2a.js":  {Data: []byte("console.log(1)")},
	"assets/index-9b1c.css": {Data: []byte("body{}")},
}

type env struct {
	view   *liveview.View
	health *admin.Health
	url    string
}

func newEnv(t *testing.T, ui admin.UIFiles, metas ...reconciler.Meta) *env {
	t.Helper()
	view := liveview.New(liveview.Options{})
	health := admin.NewHealth(admin.HealthOptions{Epoch: view.Epoch(), GrafanaBaseURL: "http://localhost:3000/grafana"})
	mux := http.NewServeMux()
	admin.Register(mux, admin.Options{
		View: view, Cache: reconciler.NewStaticCache(metas...), Config: config.Defaults(), Health: health, UI: ui,
	})
	// /v1/* stands in for the later /v1 handlers, to show the guard covers them.
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, _ *http.Request) { admin.WriteJSON(w, map[string]bool{"reached": true}) })
	srv := httptest.NewServer(admin.Guard(actorIssuer, mux))
	t.Cleanup(srv.Close)
	return &env{view: view, health: health, url: srv.URL}
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func do(t *testing.T, method, url string, header http.Header) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	for k, vs := range header {
		req.Header[k] = vs
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func decodeError(t *testing.T, body []byte) admin.ErrorDetail {
	t.Helper()
	var e admin.ErrorBody
	if err := json.Unmarshal(body, &e); err != nil || e.Error.Code == "" {
		t.Fatalf("not an error body: %s (%v)", body, err)
	}
	return e.Error
}
