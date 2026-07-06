// Command relay-receiver is a tiny webhook sink used ONLY by the local
// docker-compose smoke test. It accepts any POST (the delivered webhook),
// records it, and returns 200 so the relay worker marks the delivery
// successful. It also exposes /count and /last so the smoke script can verify
// the delivery actually arrived. Not for production use.
package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
)

// maxBody bounds how much of a webhook body we read, so a misbehaving sender
// cannot make the receiver allocate without limit.
const maxBody = 1 << 20 // 1 MiB

// record holds the last webhook seen plus a running count, guarded by a mutex
// because net/http serves each request on its own goroutine.
type record struct {
	mu       sync.Mutex
	count    int
	lastPath string
	lastCT   string
	lastUA   string
	lastBody string
}

func main() {
	addr := os.Getenv("RECEIVER_ADDR")
	if addr == "" {
		addr = ":8090"
	}
	r := &record{}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	mux.HandleFunc("GET /count", func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		c := r.count
		r.mu.Unlock()
		writeJSON(w, map[string]int{"count": c})
	})

	mux.HandleFunc("GET /last", func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		writeJSON(w, map[string]any{
			"count":             r.count,
			"last_path":         r.lastPath,
			"last_content_type": r.lastCT,
			"last_user_agent":   r.lastUA,
			"last_body":         r.lastBody,
		})
	})

	// Any other path (the webhook target, e.g. POST /hook) records the hit and
	// returns 200 so relay considers the delivery successful.
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(req.Body, maxBody))
		ua := req.Header.Get("User-Agent")
		r.mu.Lock()
		r.count++
		r.lastPath = req.URL.Path
		r.lastCT = req.Header.Get("Content-Type")
		r.lastUA = ua
		r.lastBody = string(body)
		n := r.count
		r.mu.Unlock()

		log.Printf("received webhook #%d %s %s ua=%q body=%s", n, req.Method, req.URL.Path, ua, string(body))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	log.Printf("relay-receiver listening on %s", addr)
	srv := &http.Server{Addr: addr, Handler: mux}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("receiver: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
