package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jryannel/json-server-go/internal/config"
	"golang.org/x/crypto/bcrypt"
)

type Claims struct {
	Subject string   `json:"sub"`
	Roles   []string `json:"roles,omitempty"`
	jwt.RegisteredClaims
}

type ctxKey struct{}

var ErrInvalidCredentials = errors.New("invalid credentials")

// Manager signs and verifies tokens using the configured secret.
type Manager struct {
	cfg     config.AuthConfig
	secret  []byte
	byUser  map[string]config.User
}

func NewManager(cfg config.AuthConfig) *Manager {
	m := &Manager{
		cfg:    cfg,
		secret: []byte(cfg.JWTSecret),
		byUser: make(map[string]config.User, len(cfg.Users)),
	}
	for _, u := range cfg.Users {
		m.byUser[u.Username] = u
	}
	return m
}

// Authenticate verifies username/password against configured bcrypt hashes.
// If no users are configured, it allows any login (useful for dev) — set
// auth.users in config to lock this down.
func (m *Manager) Authenticate(username, password string) ([]string, error) {
	if len(m.byUser) == 0 {
		return []string{"user"}, nil
	}
	u, ok := m.byUser[username]
	if !ok {
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	if len(u.Roles) == 0 {
		return []string{"user"}, nil
	}
	return u.Roles, nil
}

// Issue creates a signed token for the given user.
func (m *Manager) Issue(username string, roles []string) (string, time.Time, error) {
	ttl := m.cfg.TokenTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	exp := time.Now().Add(ttl)
	claims := Claims{
		Subject: username,
		Roles:   roles,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    m.cfg.JWTIssuer,
			Subject:   username,
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign token: %w", err)
	}
	return signed, exp, nil
}

// Verify parses + validates a bearer token.
func (m *Manager) Verify(token string) (*Claims, error) {
	parsed, err := jwt.ParseWithClaims(token, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method %v", t.Header["alg"])
		}
		return m.secret, nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := parsed.Claims.(*Claims)
	if !ok || !parsed.Valid {
		return nil, errors.New("invalid token")
	}
	return claims, nil
}

// Middleware returns an HTTP middleware that requires a valid bearer token
// when `required` is true. When false, it tries to attach claims if present
// but does not reject anonymous requests.
func (m *Manager) Middleware(required bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := bearerToken(r)
			if tok == "" {
				if required {
					writeJSONError(w, http.StatusUnauthorized, "missing bearer token")
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			claims, err := m.Verify(tok)
			if err != nil {
				if required {
					writeJSONError(w, http.StatusUnauthorized, "invalid token: "+err.Error())
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			ctx := context.WithValue(r.Context(), ctxKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ClaimsFrom returns claims attached by the middleware, or nil.
func ClaimsFrom(ctx context.Context) *Claims {
	c, _ := ctx.Value(ctxKey{}).(*Claims)
	return c
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" {
		return ""
	}
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"error":%q,"status":%d}`, msg, code)
}
