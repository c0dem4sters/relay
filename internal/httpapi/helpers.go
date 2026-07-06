package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// maxBodyBytes caps request bodies to keep a client from exhausting memory.
const maxBodyBytes = 1 << 20 // 1 MiB

// authedTenant returns the tenant id the auth middleware stored on the context.
// Behind the middleware ok is always true; a false here means the route was
// mounted without auth (a wiring bug), which we surface as a 500 rather than
// silently acting tenant-less.
func (s *server) authedTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	tenantID, ok := TenantFromContext(r.Context())
	if !ok {
		s.logger.Error("missing authenticated tenant on a guarded route", "path", r.URL.Path)
		writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
		return uuid.Nil, false
	}
	return tenantID, true
}

// decodeJSON reads and decodes a single JSON object from the request body into
// dst, enforcing a size limit and rejecting trailing garbage. On any problem it
// writes a 400 and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		// A body over the cap is a distinct condition from malformed JSON: report
		// it as 413 rather than a misleading 400.
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, codePayloadTooLarge, "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "request body is not valid JSON")
		return false
	}
	// Reject a second JSON value after the first (e.g. `{}{}`).
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "request body must contain a single JSON object")
		return false
	}
	return true
}

// parseIDParam parses the {id} path parameter as a UUID. A malformed id cannot
// name any real resource, so it is reported as 404 (not 400) — consistent with
// the IDOR guard's "don't leak existence" stance.
func parseIDParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, codeNotFound, "resource not found")
		return uuid.Nil, false
	}
	return id, true
}
