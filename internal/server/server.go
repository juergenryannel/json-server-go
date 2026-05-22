package server

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"
	"github.com/jryannel/json-server-go/internal/auth"
	"github.com/jryannel/json-server-go/internal/config"
	"github.com/jryannel/json-server-go/internal/handlers"
	mw "github.com/jryannel/json-server-go/internal/middleware"
	"github.com/jryannel/json-server-go/internal/netfx"
	"github.com/jryannel/json-server-go/internal/store"
)

// New builds the HTTP handler with all routes mounted.
func New(cfg *config.Config, st *store.Store, log *slog.Logger) http.Handler {
	r := chi.NewRouter()

	r.Use(mw.RequestID)
	r.Use(mw.Recoverer(log))
	r.Use(mw.Logger(log))

	if cfg.CORS.Enabled {
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins: cfg.CORS.AllowedOrigins,
			AllowedMethods: cfg.CORS.AllowedMethods,
			AllowedHeaders: cfg.CORS.AllowedHeaders,
			ExposedHeaders: []string{"X-Total-Count", "X-Page", "X-Limit", "X-Request-Id", "Location"},
			MaxAge:         300,
		}))
	}

	rest := handlers.NewREST(st)
	adm := handlers.NewAdmin(st)

	// Public endpoints
	r.Get("/healthz", handlers.Health)
	r.Get("/readyz", handlers.Health)
	r.Get("/", rest.Resources)

	// Auth endpoints (always mounted; reject login if auth is disabled in config?
	// We keep login available so JS clients can still flow through it — tokens
	// just won't be enforced when auth.enabled=false.)
	var mgr *auth.Manager
	if cfg.Auth.JWTSecret != "" || cfg.Auth.Enabled {
		mgr = auth.NewManager(cfg.Auth)
		ah := handlers.NewAuth(mgr)
		r.Post("/auth/login", ah.Login)
		r.Group(func(g chi.Router) {
			g.Use(mgr.Middleware(true))
			g.Get("/auth/me", ah.Me)
		})
	}

	// Admin endpoints — protected when auth is enabled & ProtectAdmin
	r.Group(func(g chi.Router) {
		if cfg.Auth.Enabled && cfg.Auth.ProtectAdmin && mgr != nil {
			g.Use(mgr.Middleware(true))
		}
		g.Post("/_admin/reset", adm.Reset)
		g.Get("/_admin/snapshot", adm.Snapshot)
	})

	// REST resource endpoints with per-method auth requirements.
	// netfx (delay/failure/throttle) is applied only on REST routes so it
	// can't interfere with /healthz, /readyz, /_admin/*, or /auth/*.
	fx := netfx.Middleware(cfg.NetFX)
	requireRead := cfg.Auth.Enabled && cfg.Auth.ProtectReads && mgr != nil
	requireWrite := cfg.Auth.Enabled && cfg.Auth.ProtectWrites && mgr != nil

	r.Group(func(g chi.Router) {
		g.Use(fx)
		if requireRead {
			g.Use(mgr.Middleware(true))
		}
		g.Get("/{resource}", rest.List)
		g.Get("/{resource}/{id}", rest.Get)
	})

	r.Group(func(g chi.Router) {
		g.Use(fx)
		if requireWrite {
			g.Use(mgr.Middleware(true))
		}
		g.Post("/{resource}", rest.Create)
		g.Put("/{resource}/{id}", rest.Replace)
		g.Patch("/{resource}/{id}", rest.Patch)
		g.Delete("/{resource}/{id}", rest.Delete)
	})

	return r
}
