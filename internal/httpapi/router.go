// Package httpapi holds the chi router, HTTP handlers, and middleware for the
// api binary. Business logic lives in inner packages (internal/ingest); this
// layer only adapts HTTP to the domain ports it is injected with.
package httpapi

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/ingest"
)

// Deps bundles everything NewRouter needs, expressed as domain ports (plus the
// ingest service) so the router is wired by hand in main and constructed with
// fakes or real repositories in tests — no dependency on the store package.
type Deps struct {
	Logger     *slog.Logger
	APIKeys    domain.APIKeyRepository
	Endpoints  domain.EndpointRepository
	Messages   domain.MessageRepository
	Deliveries domain.DeliveryRepository
	Ingest     *ingest.Service
}

// server holds the injected dependencies and hangs the handler methods off them.
type server struct {
	logger     *slog.Logger
	apiKeys    domain.APIKeyRepository
	endpoints  domain.EndpointRepository
	messages   domain.MessageRepository
	deliveries domain.DeliveryRepository
	ingest     *ingest.Service
}

// NewRouter builds the api HTTP router: a public liveness probe plus the /v1 API
// surface guarded by the API-key auth middleware.
func NewRouter(deps Deps) http.Handler {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	s := &server{
		logger:     logger,
		apiKeys:    deps.APIKeys,
		endpoints:  deps.Endpoints,
		messages:   deps.Messages,
		deliveries: deps.Deliveries,
		ingest:     deps.Ingest,
	}

	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(requestLogger(logger))

	// JSON errors for chi's built-in 404/405 so clients get a uniform envelope.
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, codeNotFound, "resource not found")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, codeMethodNotAllowed, "method not allowed")
	})

	// Public liveness probe: no auth, no dependency checks.
	r.Get("/healthz", HealthHandler)

	// Everything under /v1 requires a valid API key.
	r.Route("/v1", func(r chi.Router) {
		r.Use(s.authMiddleware)

		r.Route("/endpoints", func(r chi.Router) {
			r.Post("/", s.createEndpoint)
			r.Get("/", s.listEndpoints)
			r.Get("/{id}", s.getEndpoint)
			r.Patch("/{id}", s.patchEndpoint)
			r.Delete("/{id}", s.deleteEndpoint)
		})

		r.Post("/events", s.createEvent)
		r.Get("/events/{id}", s.getEvent)
		r.Get("/deliveries/{id}", s.getDelivery)
	})

	return r
}

// requestLogger is a middleware that emits one structured access-log line per
// request using the provided slog logger.
func requestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

			next.ServeHTTP(ww, r)

			logger.Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", ww.Status(),
				"bytes", ww.BytesWritten(),
				"duration_ms", time.Since(start).Milliseconds(),
				"request_id", middleware.GetReqID(r.Context()),
			)
		})
	}
}
