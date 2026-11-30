// Command collab-proxy is the kagent-collab proxy. Phase 0 (foundations) T1:
// it serves /healthz only; later tasks add config, the manager, /readyz, /mcp
// and /ui.
package main

import (
	"flag"
	"log"
	"net/http"
)

func newMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

func main() {
	addr := flag.String("addr", ":8090", "HTTP listen address")
	flag.Parse()
	log.Printf("collab-proxy listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, newMux()))
}
