package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// Machine-readable error codes returned in the JSON error envelope. They are
// stable identifiers clients can branch on, independent of the human message.
const (
	codeUnauthorized     = "unauthorized"
	codeNotFound         = "not_found"
	codeInvalidRequest   = "invalid_request"
	codePayloadTooLarge  = "payload_too_large"
	codeMethodNotAllowed = "method_not_allowed"
	codeInternal         = "internal"
)

// errorEnvelope is the single error response shape for the whole API:
// {"error":{"code":"...","message":"..."}}.
type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON serializes v as JSON with the given status. On an encoding failure
// (which should not happen for our own response types) it falls back to 500.
func writeJSON(w http.ResponseWriter, logger *slog.Logger, status int, v any) {
	buf, err := json.Marshal(v)
	if err != nil {
		if logger != nil {
			logger.Error("encode response", "error", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"internal error"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf)
}

// writeError sends a JSON error envelope with the given status, code and message.
func writeError(w http.ResponseWriter, status int, code, message string) {
	// The logger is not needed here: the envelope always marshals cleanly.
	writeJSON(w, nil, status, errorEnvelope{Error: errorBody{Code: code, Message: message}})
}
