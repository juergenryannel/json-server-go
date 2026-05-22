package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/jryannel/json-server-go/internal/netfx"
)

type Config struct {
	Server ServerConfig `yaml:"server"`
	Log    LogConfig    `yaml:"log"`
	Store  StoreConfig  `yaml:"store"`
	Auth   AuthConfig   `yaml:"auth"`
	CORS   CORSConfig   `yaml:"cors"`
	NetFX  netfx.Config `yaml:"netfx"`
}

type ServerConfig struct {
	Host            string        `yaml:"host"`
	Port            int           `yaml:"port"`
	ReadTimeout     time.Duration `yaml:"read_timeout"`
	WriteTimeout    time.Duration `yaml:"write_timeout"`
	IdleTimeout     time.Duration `yaml:"idle_timeout"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
}

type LogConfig struct {
	Level      string `yaml:"level"`       // debug, info, warn, error
	Format     string `yaml:"format"`      // json, console
	File       string `yaml:"file"`        // path or empty for stdout-only
	MaxSizeMB  int    `yaml:"max_size_mb"` // lumberjack
	MaxBackups int    `yaml:"max_backups"`
	MaxAgeDays int    `yaml:"max_age_days"`
	Compress   bool   `yaml:"compress"`
	Console    bool   `yaml:"console"` // also log to stdout
}

type StoreConfig struct {
	File           string        `yaml:"file"`            // db.json path (CLI -db overrides)
	PersistMode    string        `yaml:"persist_mode"`    // "immediate", "debounced", "off"
	DebounceWindow time.Duration `yaml:"debounce_window"` // for persist_mode=debounced
	IDStrategy     string        `yaml:"id_strategy"`     // "int" or "uuid"
}

type AuthConfig struct {
	Enabled       bool          `yaml:"enabled"`
	JWTSecret     string        `yaml:"jwt_secret"`
	JWTIssuer     string        `yaml:"jwt_issuer"`
	TokenTTL      time.Duration `yaml:"token_ttl"`
	ProtectWrites bool          `yaml:"protect_writes"` // require auth on POST/PUT/PATCH/DELETE
	ProtectReads  bool          `yaml:"protect_reads"`  // require auth on GET
	ProtectAdmin  bool          `yaml:"protect_admin"`  // require auth on /_admin/*
	Users         []User        `yaml:"users"`          // bcrypt password hashes
}

type User struct {
	Username     string   `yaml:"username"`
	PasswordHash string   `yaml:"password_hash"` // bcrypt
	Roles        []string `yaml:"roles"`
}

type CORSConfig struct {
	Enabled        bool     `yaml:"enabled"`
	AllowedOrigins []string `yaml:"allowed_origins"`
	AllowedMethods []string `yaml:"allowed_methods"`
	AllowedHeaders []string `yaml:"allowed_headers"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Host:            "0.0.0.0",
			Port:            3000,
			ReadTimeout:     10 * time.Second,
			WriteTimeout:    30 * time.Second,
			IdleTimeout:     120 * time.Second,
			ShutdownTimeout: 10 * time.Second,
		},
		Log: LogConfig{
			Level:      "info",
			Format:     "json",
			File:       "logs/server.log",
			MaxSizeMB:  50,
			MaxBackups: 5,
			MaxAgeDays: 14,
			Compress:   true,
			Console:    true,
		},
		Store: StoreConfig{
			File:           "db.json",
			PersistMode:    "debounced",
			DebounceWindow: 500 * time.Millisecond,
			IDStrategy:     "int",
		},
		Auth: AuthConfig{
			Enabled:       false,
			JWTIssuer:     "json-server-go",
			TokenTTL:      24 * time.Hour,
			ProtectWrites: true,
			ProtectReads:  false,
			ProtectAdmin:  true,
		},
		CORS: CORSConfig{
			Enabled:        true,
			AllowedOrigins: []string{"*"},
			AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
			AllowedHeaders: []string{"Authorization", "Content-Type", "X-Request-Id", "X-Mock-Delay", "X-Mock-Status", "X-Mock-Fail", "X-Mock-Bandwidth"},
		},
		NetFX: netfx.Config{
			Enabled:      false,
			FailStatus:   500,
			AllowHeaders: true,
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	applyEnv(cfg)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("JSG_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Server.Port = n
		}
	}
	if v := os.Getenv("JSG_HOST"); v != "" {
		cfg.Server.Host = v
	}
	if v := os.Getenv("JSG_LOG_LEVEL"); v != "" {
		cfg.Log.Level = v
	}
	if v := os.Getenv("JSG_LOG_FILE"); v != "" {
		cfg.Log.File = v
	}
	if v := os.Getenv("JSG_JWT_SECRET"); v != "" {
		cfg.Auth.JWTSecret = v
	}
	if v := os.Getenv("JSG_AUTH_ENABLED"); v != "" {
		cfg.Auth.Enabled = v == "1" || v == "true"
	}
	if v := os.Getenv("JSG_DB"); v != "" {
		cfg.Store.File = v
	}
}

func (c *Config) Validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server.port %d", c.Server.Port)
	}
	if c.Auth.Enabled && c.Auth.JWTSecret == "" {
		return fmt.Errorf("auth.enabled=true but auth.jwt_secret is empty (set via config or JSG_JWT_SECRET)")
	}
	switch c.Store.PersistMode {
	case "", "immediate", "debounced", "off":
	default:
		return fmt.Errorf("invalid store.persist_mode %q", c.Store.PersistMode)
	}
	switch c.Store.IDStrategy {
	case "", "int", "uuid":
	default:
		return fmt.Errorf("invalid store.id_strategy %q", c.Store.IDStrategy)
	}
	if c.NetFX.FailRate < 0 || c.NetFX.FailRate > 1 {
		return fmt.Errorf("invalid netfx.fail_rate %v (must be in [0,1])", c.NetFX.FailRate)
	}
	if c.NetFX.BandwidthKBps < 0 {
		return fmt.Errorf("invalid netfx.bandwidth_kbps %d", c.NetFX.BandwidthKBps)
	}
	return nil
}

func (s ServerConfig) Addr() string {
	return fmt.Sprintf("%s:%d", s.Host, s.Port)
}
