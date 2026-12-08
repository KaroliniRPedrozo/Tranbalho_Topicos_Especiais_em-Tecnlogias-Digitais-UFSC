package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config concentra toda a configuracao do servico. Tudo vem de variavel de
// ambiente, que e o que o docker-compose injeta.
type Config struct {
	ServiceName     string
	Env             string
	HTTPPort        string
	DatabaseURL     string
	LogLevel        string
	ShutdownTimeout time.Duration
	DBConnectRetry  int
	ViaCEPURL       string
	ViaCEPTimeout   time.Duration

	// Resiliencia da chamada ao ViaCEP.
	ViaCEPMaxAttempts      int           // tentativas por consulta (1 + retries)
	ViaCEPBreakerThreshold int           // falhas seguidas que abrem o circuito
	ViaCEPBreakerOpenFor   time.Duration // tempo aberto antes do meio-aberto

	// Rate limit da consulta de CEP (bate numa API externa: sensivel a abuso).
	AddressRateLimitRPS   float64
	AddressRateLimitBurst int

	// Autenticacao servico-a-servico (rotas /internal). A chave e SEGREDO:
	// vem so do ambiente (.env, nunca versionado).
	JWTSigningKey string
	JWTIssuer     string
	JWTAudience   string
}

// Load le as variaveis de ambiente, aplicando um valor padrao quando a
// variavel nao existe. DATABASE_URL e JWT_SIGNING_KEY sao obrigatorias.
func Load() (Config, error) {
	cfg := Config{
		ServiceName:     getenv("SERVICE_NAME", "events-service"),
		Env:             getenv("APP_ENV", "development"),
		HTTPPort:        getenv("HTTP_PORT", "8080"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
		LogLevel:        getenv("LOG_LEVEL", "info"),
		ShutdownTimeout: getduration("SHUTDOWN_TIMEOUT", 10*time.Second),
		DBConnectRetry:  getint("DB_CONNECT_RETRY", 10),
		ViaCEPURL:       getenv("VIACEP_URL", "https://viacep.com.br"),
		ViaCEPTimeout:   getduration("VIACEP_TIMEOUT", 5*time.Second),

		ViaCEPMaxAttempts:      getint("VIACEP_MAX_ATTEMPTS", 3),
		ViaCEPBreakerThreshold: getint("VIACEP_BREAKER_THRESHOLD", 5),
		ViaCEPBreakerOpenFor:   getduration("VIACEP_BREAKER_OPEN_FOR", 30*time.Second),

		AddressRateLimitRPS:   getfloat("ADDRESS_RATE_LIMIT_RPS", 1),
		AddressRateLimitBurst: getint("ADDRESS_RATE_LIMIT_BURST", 5),

		JWTSigningKey: os.Getenv("JWT_SIGNING_KEY"),
		JWTIssuer:     getenv("JWT_ISSUER", "auth-service"),
		JWTAudience:   getenv("JWT_AUDIENCE", "events-service"),
	}

	// Sem banco o servico nao funciona: falha logo na partida.
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("variavel de ambiente obrigatoria nao definida: DATABASE_URL")
	}
	// Sem chave nao da para validar tokens: melhor nao subir do que subir com
	// as rotas internas abertas ou com uma chave padrao conhecida.
	if len(cfg.JWTSigningKey) < 32 {
		return Config{}, fmt.Errorf("JWT_SIGNING_KEY obrigatoria (minimo 32 caracteres); veja o .env.example")
	}

	return cfg, nil
}

// getenv devolve a variavel de ambiente ou o valor padrao se estiver vazia.
func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getint le um inteiro; se faltar ou for invalido, usa o padrao.
func getint(key string, fallback int) int {
	v, err := strconv.Atoi(os.Getenv(key))
	if err != nil {
		return fallback
	}
	return v
}

// getfloat le um numero decimal; se faltar ou for invalido, usa o padrao.
func getfloat(key string, fallback float64) float64 {
	v, err := strconv.ParseFloat(os.Getenv(key), 64)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

// getduration le uma duracao (ex: 5s, 2m); se faltar ou for invalida, usa o padrao.
func getduration(key string, fallback time.Duration) time.Duration {
	v, err := time.ParseDuration(os.Getenv(key))
	if err != nil {
		return fallback
	}
	return v
}
