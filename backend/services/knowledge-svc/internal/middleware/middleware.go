// Package middleware provides HTTP middleware for knowledge-svc.
package middleware

import (
	"log/slog"
	"net/http"

	"github.com/bidwriter/shared/pkg/httperr"
	"github.com/bidwriter/shared/pkg/logger"
	"github.com/google/uuid"
)

// RequestID middleware extracts or generates a request ID.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := r.Header.Get("X-Request-ID")
		if rid == "" {
			rid = uuid.NewString()
		}
		// Store under the shared logger key — logger.RequestIDFrom can
		// only read that one. Writing to a local contextKey left every
		// log line with an empty "rid" field.
		ctx := logger.WithRequest(r.Context(), rid)
		w.Header().Set("X-Request-ID", rid)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Logger middleware logs request details.
func Logger(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rid := logger.RequestIDFrom(r.Context())
			log.Info("request",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.String("rid", rid),
			)
			next.ServeHTTP(w, r)
		})
	}
}

// Recover middleware recovers from panics.
func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if p := recover(); p != nil {
					log.Error("panic recovered", slog.Any("panic", p))
					httperr.InternalError(w, logger.RequestIDFrom(r.Context()))
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
