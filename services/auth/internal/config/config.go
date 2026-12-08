// Package config le a configuracao do auth-service do ambiente.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	ServiceName     string
	Env             string
	HTTPPort        string
	LogLevel        string
	ShutdownTimeout time.Duration

	// JWT. A chave e SEGREDO: so via ambiente (.env fora do git).
	JWTSigningKey string
	JWTIssuer     string
	JWTAudience   string
	TokenTTL      time.Duration

	// Clientes e escopos permitidos, ex:
	//   AUTH_CLIENTS="tickets-service=events:read;reports-service=reports:read"
	// O segredo de cada um vem de CLIENT_SECRET_<ID> (ver credentials).
	ClientsSpec string

	// Rate limit do POST /oauth/token (protege contra forca bruta de segredo).
	TokenRateLimitRPS   float64
	TokenRateLimitBurst int
}

func Load() (Config, error) {
	cfg := Config{
		ServiceName:     getenv("SERVICE_NAME", "auth-service"),
		Env:             getenv("APP_ENV", "development"),
		HTTPPort:        getenv("HTTP_PORT", "8081"),
		LogLevel:        getenv("LOG_LEVEL", "info"),
		ShutdownTimeout: getduration("SHUTDOWN_TIMEOUT", 10*time.Second),

		JWTSigningKey: os.Getenv("JWT_SIGNING_KEY"),
		JWTIssuer:     getenv("JWT_ISSUER", "auth-service"),
		JWTAudience:   getenv("JWT_AUDIENCE", "events-service"),
		TokenTTL:      getduration("TOKEN_TTL", 5*time.Minute),

		ClientsSpec: os.Getenv("AUTH_CLIENTS"),

		TokenRateLimitRPS:   getfloat("TOKEN_RATE_LIMIT_RPS", 1),
		TokenRateLimitBurst: getint("TOKEN_RATE_LIMIT_BURST", 5),
	}

	if len(cfg.JWTSigningKey) < 32 {
		return Config{}, fmt.Errorf("JWT_SIGNING_KEY obrigatoria (minimo 32 caracteres); veja o .env.example")
	}
	if cfg.ClientsSpec == "" {
		return Config{}, fmt.Errorf("AUTH_CLIENTS obrigatoria (ex: tickets-service=events:read)")
	}
	return cfg, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getint(key string, fallback int) int {
	v, err := strconv.Atoi(os.Getenv(key))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func getfloat(key string, fallback float64) float64 {
	v, err := strconv.ParseFloat(os.Getenv(key), 64)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func getduration(key string, fallback time.Duration) time.Duration {
	v, err := time.ParseDuration(os.Getenv(key))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}
