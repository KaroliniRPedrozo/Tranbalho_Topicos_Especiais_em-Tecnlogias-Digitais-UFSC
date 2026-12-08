// tickets-service: vende ingressos. Consulta o evento no events-service
// (chamada autenticada com JWT, com retry, circuit breaker e fallback) e grava
// a compra no proprio banco (tickets-db).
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

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/clients/auth"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/clients/events"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/config"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/service"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/storage"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/transport/rest"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/migrations"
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
	log.Info("iniciando servico", slog.String("version", version), slog.String("http_port", cfg.HTTPPort),
		slog.String("events_url", cfg.EventsURL), slog.String("auth_url", cfg.AuthURL))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Banco proprio, com tentativas e backoff (sobe mesmo se o Postgres
	// demorar; se nao vier, sai com erro claro e o compose reinicia).
	pool, err := storage.Connect(ctx, cfg.DatabaseURL, cfg.DBConnectRetry, log)
	if err != nil {
		return err
	}
	defer pool.Close()

	migCtx, cancelMig := context.WithTimeout(ctx, 30*time.Second)
	defer cancelMig()
	if err := migrations.Apply(migCtx, pool, log); err != nil {
		return err
	}

	reg := metrics.NewRegistry()
	repo := storage.NewTicketRepository(pool)

	tokens := auth.NewTokenSource(cfg.AuthURL, cfg.ClientID, cfg.ClientSecret, cfg.AuthTimeout)
	eventsClient := events.New(tokens, events.Config{
		BaseURL: cfg.EventsURL,
		Timeout: cfg.EventsTimeout,
		Retry: resilience.RetryPolicy{
			MaxAttempts: cfg.EventsMaxAttempts,
			BaseDelay:   200 * time.Millisecond,
			MaxDelay:    2 * time.Second,
		},
		Breaker: resilience.BreakerConfig{
			FailureThreshold: cfg.EventsBreakerThreshold,
			OpenTimeout:      cfg.EventsBreakerOpenFor,
		},
		CacheTTL: cfg.EventCacheTTL,
		Metrics:  metrics.NewExternalMetrics(reg),
		Logger:   log,
	})

	purchases := service.NewPurchaseService(eventsClient, repo)

	// Reconciliacao das reservas pendentes (criadas com o events-service
	// fora). Roda em segundo plano ate o servico ser encerrado.
	go reconcileLoop(ctx, purchases, cfg.ReconcileInterval, log)

	handler := rest.NewRouter(rest.Deps{
		Logger:      log,
		Tickets:     purchases,
		Pinger:      repo,
		Breaker:     eventsClient,
		Limiter:     ratelimit.New(cfg.PurchaseRateLimitRPS, cfg.PurchaseRateLimitBurst),
		Metrics:     reg,
		ServiceName: cfg.ServiceName,
		Version:     version,
	})

	server := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second, // cobre retries + backoff da chamada ao events
		IdleTimeout:       60 * time.Second,
	}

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
		log.Info("sinal de encerramento recebido, drenando conexoes")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return err
	}
	log.Info("servico encerrado com sucesso")
	return nil
}

// reconcileLoop chama Reconcile a cada intervalo. Erro so vai para o log: a
// proxima rodada tenta de novo.
func reconcileLoop(ctx context.Context, svc *service.PurchaseService, every time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Cada rodada tem seu proprio request id/trace, como uma requisicao.
			rctx := correlation.WithTrace(
				correlation.WithRequestID(ctx, "reconcile-"+correlation.NewRequestID()), correlation.NewTrace())
			rctx = logging.WithLogger(rctx, logging.Correlated(rctx, log))
			res, err := svc.Reconcile(rctx, 100)
			if err != nil {
				log.Error("falha na reconciliacao de reservas", slog.String("erro", err.Error()))
				continue
			}
			if res.Confirmed+res.Cancelled+res.Skipped > 0 {
				log.Info("reconciliacao de reservas",
					slog.Int("confirmadas", res.Confirmed),
					slog.Int("canceladas", res.Cancelled),
					slog.Int("ainda_pendentes", res.Skipped))
			}
		}
	}
}
