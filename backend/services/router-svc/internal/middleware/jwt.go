package middleware

import (
	"errors"
	"fmt"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Claims represents the JWT payload used by bidwriter services.
// Tokens are HS256-signed by the api-gateway.
type Claims struct {
	jwt.RegisteredClaims
	TenantID string `json:"tenant_id"`
	Role     string `json:"role"`
	Email    string `json:"email"`
}

// parseJWT verifies an HS256 JWT signature and returns its claims.
//
// The signature check, the algorithm allowlist and the temporal claims
// (exp / nbf / iat) are delegated to golang-jwt — the same library the
// api-gateway and project-svc use — so every service applies identical
// rules.
//
// This replaces a hand-rolled HMAC parser that skipped the "not before"
// check and accepted a token whose exp claim was missing or zero, i.e.
// a token that never expires.
func parseJWT(token, secret string) (*Claims, error) {
	c := &Claims{}
	_, err := jwt.ParseWithClaims(token, c, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(secret), nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, err
	}
	// The tenant id is used to scope router-svc's own queries, so a
	// malformed one has to be rejected rather than silently ignored.
	if _, err := uuid.Parse(c.TenantID); err != nil {
		return nil, fmt.Errorf("invalid tenant_id in token: %w", err)
	}
	return c, nil
}
