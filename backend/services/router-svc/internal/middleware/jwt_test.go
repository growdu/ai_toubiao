package middleware

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "test-secret-do-not-use"

func mintToken(t *testing.T, mutate func(c *jwt.RegisteredClaims)) string {
	t.Helper()
	c := jwt.RegisteredClaims{
		Subject:   "11111111-1111-1111-1111-111111111111",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		IssuedAt:  jwt.NewNumericDate(time.Now()),
		Issuer:    "bidwriter",
	}
	if mutate != nil {
		mutate(&c)
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":       c.Subject,
		"tenant_id": "22222222-2222-2222-2222-222222222222",
		"role":      "owner",
		"email":     "a@b.test",
		"exp":       c.ExpiresAt.Unix(),
		"iat":       c.IssuedAt.Unix(),
		"iss":       c.Issuer,
	}).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return tok
}

func TestParseJWTAcceptsAValidToken(t *testing.T) {
	tok := mintToken(t, nil)
	claims, err := parseJWT(tok, testSecret)
	if err != nil {
		t.Fatalf("parseJWT: %v", err)
	}
	if claims.TenantID != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("tenant_id = %q", claims.TenantID)
	}
	if claims.Role != "owner" {
		t.Errorf("role = %q", claims.Role)
	}
}

func TestParseJWTRejectsExpiredToken(t *testing.T) {
	tok := mintToken(t, func(c *jwt.RegisteredClaims) {
		c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
	})
	if _, err := parseJWT(tok, testSecret); err == nil {
		t.Fatal("expired token accepted")
	}
}

// The hand-rolled parser this replaced treated a missing exp as "never
// expires" and skipped the not-before check entirely.
func TestParseJWTRejectsTokenWithoutExpiry(t *testing.T) {
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":       "11111111-1111-1111-1111-111111111111",
		"tenant_id": "22222222-2222-2222-2222-222222222222",
		"role":      "owner",
	}).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	if _, err := parseJWT(tok, testSecret); err == nil {
		t.Fatal("token without exp accepted")
	}
}

func TestParseJWTRejectsTokenNotYetValid(t *testing.T) {
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":       "11111111-1111-1111-1111-111111111111",
		"tenant_id": "22222222-2222-2222-2222-222222222222",
		"role":      "owner",
		"exp":       time.Now().Add(time.Hour).Unix(),
		"nbf":       time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	if _, err := parseJWT(tok, testSecret); err == nil {
		t.Fatal("token with nbf in the future accepted")
	}
}

func TestParseJWTRejectsWrongSecret(t *testing.T) {
	tok := mintToken(t, nil)
	if _, err := parseJWT(tok, "another-secret"); err == nil {
		t.Fatal("token signed with a different secret accepted")
	}
}

func TestParseJWTRejectsMalformedTenantID(t *testing.T) {
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":       "11111111-1111-1111-1111-111111111111",
		"tenant_id": "not-a-uuid",
		"role":      "owner",
		"exp":       time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	if _, err := parseJWT(tok, testSecret); err == nil {
		t.Fatal("token with a malformed tenant_id accepted")
	}
}

func TestParseJWTRejectsGarbage(t *testing.T) {
	for _, tok := range []string{"", "a.b", "a.b.c", "...."} {
		if _, err := parseJWT(tok, testSecret); err == nil {
			t.Errorf("garbage token %q accepted", tok)
		}
	}
}
