package app

import (
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type actorClaims struct {
	jwt.RegisteredClaims
	Role string `json:"role"`
}

func (a *App) Token(actor Actor) (string, error) {
	now := time.Now()
	claims := actorClaims{jwt.RegisteredClaims{
		Subject: actor.ID, Issuer: "tomato-live", IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(24 * time.Hour)),
	}, actor.Role}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(a.JWTSecret))
}

func (a *App) Authenticate(r *http.Request) (Actor, error) {
	denied := fail(401, "UNAUTHORIZED", "A valid Bearer token is required")
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || a.JWTSecret == "" {
		return Actor{}, denied
	}
	var claims actorClaims
	token, err := jwt.ParseWithClaims(parts[1], &claims, func(*jwt.Token) (any, error) { return []byte(a.JWTSecret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuer("tomato-live"), jwt.WithIssuedAt())
	if err != nil || !token.Valid || !validID(claims.Subject) {
		return Actor{}, denied
	}
	switch claims.Role {
	case "customer", "restaurant", "rider", "admin":
		return Actor{ID: claims.Subject, Role: claims.Role}, nil
	}
	return Actor{}, denied
}
