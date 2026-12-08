// auth-service: emite tokens JWT para chamadas servico-a-servico usando o
// grant OAuth2 client_credentials. Cada servico chamador tem identidade
// propria (client_id), segredo proprio e escopos proprios.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/authjwt"
	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/config"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/credentials"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/token"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/transport/rest"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("servico encerrado com erro", slog.String("erro", err.Error()))
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := logging.New(cfg.ServiceName, cfg.Env, cfg.LogLevel)
	slog.SetDefault(log)

	registry, err := credentials.Load(cfg.ClientsSpec, os.LookupEnv)
	if err != nil {
		return err
	}

	issuer, err := authjwt.NewIssuer(authjwt.Config{
		SigningKey: []byte(cfg.JWTSigningKey),
		Issuer:     cfg.JWTIssuer,
		Audience:   cfg.JWTAudience,
	}, cfg.TokenTTL)
	if err != nil {
		return err
	}

	log.Info("iniciando servico",
		slog.String("version", version),
		slog.String("http_port", cfg.HTTPPort),
		slog.Any("clientes", registry.IDs()), // so os ids, nunca segredos
		slog.Duration("token_ttl", cfg.TokenTTL),
	)

	handler := rest.NewRouter(rest.Deps{
		Logger:      log,
		Tokens:      token.NewService(registry, issuer),
		Limiter:     ratelimit.New(cfg.TokenRateLimitRPS, cfg.TokenRateLimitBurst),
		ServiceName: cfg.ServiceName,
		Version:     version,
	})

	server := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serverErr := make(chan error, 1)
	go func() {
		log.Info("servidor http ouvindo", slog.String("addr", server.Addr))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		return err
	case <-ctx.Done():
		log.Info("sinal de encerramento recebido")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return err
	}
	log.Info("servico encerrado com sucesso")
	return nil
}
