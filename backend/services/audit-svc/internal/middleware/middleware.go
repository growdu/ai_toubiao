package middleware

import (
	"log/slog"
	"net/http"

	"github.com/bidwriter/shared/pkg/httperr"
	"github.com/bidwriter/shared/pkg/logger"
	"github.com/bidwriter/shared/pkg/tenant"
	"github.com/google/uuid"
)

// RequestID middleware injects a unique request ID into the context.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := r.Header.Get("X-Request-ID")
		if rid == "" {
			rid = uuid.New().String()
		}
		// Store under the shared logger key so logger.RequestIDFrom can
		// read it back — a local contextKey was write-only.
		ctx := logger.WithRequest(r.Context(), rid)
		// Propagate tenant_id from the gateway-injected header. Without
		// it the store cannot scope its queries, and audit-svc would
		// happily read and write any tenant's audit data.
		if tid := r.Header.Get("X-Tenant-ID"); tid != "" {
			if _, err := uuid.Parse(tid); err == nil {
				ctx = tenant.WithTenant(ctx, tid)
			}
		}
		w.Header().Set("X-Request-ID", rid)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Recover middleware recovers from panics.
func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if err := recover(); err != nil {
					log.Error("panic recovered",
						slog.Any("error", err),
						slog.String("path", r.URL.Path),
						slog.String("method", r.Method),
						slog.String("rid", logger.RequestIDFrom(r.Context())),
					)
					httperr.InternalError(w, logger.RequestIDFrom(r.Context()))
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// Logger middleware logs incoming requests.
func Logger(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Info("request",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.String("rid", logger.RequestIDFrom(r.Context())),
			)
			next.ServeHTTP(w, r)
		})
	}
}
