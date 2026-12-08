// Package config le a configuracao do tickets-service do ambiente.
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
	DatabaseURL     string
	LogLevel        string
	ShutdownTimeout time.Duration
	DBConnectRetry  int

	// events-service (chamado com token JWT).
	EventsURL              string
	EventsTimeout          time.Duration // timeout de CADA tentativa
	EventsMaxAttempts      int
	EventsBreakerThreshold int
	EventsBreakerOpenFor   time.Duration
	// EventCacheTTL: idade maxima do "ultimo evento conhecido" usado como
	// fallback quando o events-service esta fora.
	EventCacheTTL time.Duration

	// auth-service (client_credentials). O segredo vem so do ambiente.
	AuthURL      string
	AuthTimeout  time.Duration
	ClientID     string
	ClientSecret string

	// De quanto em quanto tempo as reservas pendentes sao reconciliadas.
	ReconcileInterval time.Duration

	// Rate limit da compra (endpoint publico e sensivel a abuso).
	PurchaseRateLimitRPS   float64
	PurchaseRateLimitBurst int
}

func Load() (Config, error) {
	cfg := Config{
		ServiceName:     getenv("SERVICE_NAME", "tickets-service"),
		Env:             getenv("APP_ENV", "development"),
		HTTPPort:        getenv("HTTP_PORT", "8082"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		LogLevel:        getenv("LOG_LEVEL", "info"),
		ShutdownTimeout: getduration("SHUTDOWN_TIMEOUT", 10*time.Second),
		DBConnectRetry:  getint("DB_CONNECT_RETRY", 10),

		EventsURL:              getenv("EVENTS_URL", "http://localhost:8080"),
		EventsTimeout:          getduration("EVENTS_TIMEOUT", 2*time.Second),
		EventsMaxAttempts:      getint("EVENTS_MAX_ATTEMPTS", 3),
		EventsBreakerThreshold: getint("EVENTS_BREAKER_THRESHOLD", 3),
		EventsBreakerOpenFor:   getduration("EVENTS_BREAKER_OPEN_FOR", 15*time.Second),
		EventCacheTTL:          getduration("EVENT_CACHE_TTL", 5*time.Minute),

		AuthURL:      getenv("AUTH_URL", "http://localhost:8081"),
		AuthTimeout:  getduration("AUTH_TIMEOUT", 2*time.Second),
		ClientID:     getenv("CLIENT_ID", "tickets-service"),
		ClientSecret: os.Getenv("CLIENT_SECRET"),

		ReconcileInterval: getduration("RECONCILE_INTERVAL", 10*time.Second),

		PurchaseRateLimitRPS:   getfloat("PURCHASE_RATE_LIMIT_RPS", 2),
		PurchaseRateLimitBurst: getint("PURCHASE_RATE_LIMIT_BURST", 5),
	}

	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("variavel de ambiente obrigatoria nao definida: DATABASE_URL")
	}
	if cfg.ClientSecret == "" {
		return Config{}, fmt.Errorf("variavel de ambiente obrigatoria nao definida: CLIENT_SECRET (veja o .env.example)")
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
