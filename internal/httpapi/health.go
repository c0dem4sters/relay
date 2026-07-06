package httpapi

import "net/http"

// HealthHandler is a liveness probe: it always reports that the process is up.
// It is deliberately dependency-free (no DB/broker checks) — readiness, which
// does check dependencies, lands in a later increment as GET /readyz.
func HealthHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}
