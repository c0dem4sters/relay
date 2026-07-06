package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
)

// bearerScheme is the required Authorization scheme. Per RFC 7235/6750 the
// scheme token is compared case-insensitively (the token itself stays exact).
const bearerScheme = "Bearer"

// tenantContextKey is an unexported type for the authenticated-tenant context
// value, so no other package can collide with or read the key.
type tenantContextKey struct{}

// HashAPIKey returns the hex-encoded SHA-256 of a plaintext API key. Only this
// hash is ever stored or compared; the plaintext is shown to the client once at
// creation time and never persisted. Exported so key-provisioning code (and
// tests) hash keys the exact same way the auth middleware does.
func HashAPIKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// TenantFromContext returns the authenticated tenant id placed on the request
// context by the auth middleware, and whether it was present. Handlers behind
// the middleware can rely on ok being true.
func TenantFromContext(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(tenantContextKey{}).(uuid.UUID)
	return id, ok
}

// authMiddleware authenticates requests via `Authorization: Bearer <api_key>`.
// It hashes the presented key with SHA-256, looks it up by hash, and stores the
// owning tenant id on the request context. A missing/malformed header or unknown
// key yields 401; a repository failure yields 500.
func (s *server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		scheme, token, found := strings.Cut(header, " ")
		if !found || !strings.EqualFold(scheme, bearerScheme) {
			writeError(w, http.StatusUnauthorized, codeUnauthorized, "missing or malformed Authorization header")
			return
		}
		presented := strings.TrimSpace(token)
		if presented == "" {
			writeError(w, http.StatusUnauthorized, codeUnauthorized, "empty bearer token")
			return
		}

		key, err := s.apiKeys.GetByHash(r.Context(), HashAPIKey(presented))
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				writeError(w, http.StatusUnauthorized, codeUnauthorized, "invalid API key")
				return
			}
			s.logger.Error("api key lookup", "error", err)
			writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
			return
		}

		ctx := context.WithValue(r.Context(), tenantContextKey{}, key.TenantID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
