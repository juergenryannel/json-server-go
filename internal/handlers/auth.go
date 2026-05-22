package handlers

import (
	"encoding/json"
	"net/http"

	"github.com/jryannel/json-server-go/internal/auth"
)

type AuthHandler struct {
	Mgr *auth.Manager
}

func NewAuth(m *auth.Manager) *AuthHandler { return &AuthHandler{Mgr: m} }

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type loginResponse struct {
	Token     string   `json:"token"`
	TokenType string   `json:"token_type"`
	ExpiresAt string   `json:"expires_at"`
	Username  string   `json:"username"`
	Roles     []string `json:"roles,omitempty"`
}

// Login authenticates user/password and returns a JWT.
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if req.Username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "username and password required")
		return
	}
	roles, err := h.Mgr.Authenticate(req.Username, req.Password)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	tok, exp, err := h.Mgr.Issue(req.Username, roles)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, loginResponse{
		Token:     tok,
		TokenType: "Bearer",
		ExpiresAt: exp.UTC().Format("2006-01-02T15:04:05Z"),
		Username:  req.Username,
		Roles:     roles,
	})
}

// Me echoes back the current token's claims.
func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	c := auth.ClaimsFrom(r.Context())
	if c == nil {
		writeError(w, http.StatusUnauthorized, "no claims in context")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sub":   c.Subject,
		"roles": c.Roles,
		"iss":   c.Issuer,
		"exp":   c.ExpiresAt,
	})
}
