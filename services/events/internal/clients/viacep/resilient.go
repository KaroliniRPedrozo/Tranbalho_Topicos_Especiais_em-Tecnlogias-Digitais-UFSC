package viacep

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/observability"
)

// target e o nome do destino em logs e metricas.
const target = "viacep"

// lookuper e a chamada "crua" (uma tentativa so), feita pelo *Client.
type lookuper interface {
	Lookup(ctx context.Context, cep string) (Address, error)
}

// ResilientConfig configura as protecoes em volta do ViaCEP.
type ResilientConfig struct {
	Retry   resilience.RetryPolicy
	Breaker resilience.BreakerConfig
	// CacheTTL: por quanto tempo um endereco ja consultado serve de fallback.
	// Endereco de CEP quase nunca muda, entao um TTL longo e aceitavel.
	CacheTTL time.Duration
	// CacheSize limita a memoria usada pelo cache.
	CacheSize int
	Metrics   *metrics.ExternalMetrics
	Logger    *slog.Logger
}

// ResilientClient envolve o client do ViaCEP com, nesta ordem:
//
//  1. circuit breaker: se o ViaCEP falhou muitas vezes seguidas, nem tenta
//     (estado aberto) por um tempo;
//  2. retry com backoff exponencial + jitter, so para erro transiente
//     (timeout, conexao recusada, 5xx/429). CEP invalido/inexistente nunca e
//     re-tentado;
//  3. fallback: se a chamada falhar por infraestrutura OU o circuito estiver
//     aberto, devolve o ultimo endereco conhecido daquele CEP (cache) com
//     source="cache". Sem cache, devolve erro e o handler responde 503 com
//     Retry-After (circuito aberto) ou 502/504.
type ResilientClient struct {
	inner   lookuper
	breaker *resilience.Breaker
	retry   resilience.RetryPolicy
	m       *metrics.ExternalMetrics
	log     *slog.Logger

	cache *addressCache
}

// NewResilient monta o client resiliente.
func NewResilient(inner lookuper, cfg ResilientConfig) *ResilientClient {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	m := cfg.Metrics
	if m == nil {
		m = metrics.NewExternalMetrics(metrics.NewRegistry())
	}

	rc := &ResilientClient{inner: inner, m: m, log: log, retry: cfg.Retry,
		cache: newAddressCache(cfg.CacheSize, cfg.CacheTTL)}

	bc := cfg.Breaker
	bc.Name = target
	// So falha de infraestrutura conta para abrir o circuito. CEP invalido ou
	// inexistente significa que o ViaCEP esta respondendo normalmente; e
	// cancelamento pelo proprio cliente nao e culpa do ViaCEP.
	bc.IsFailure = func(err error) bool {
		return errors.Is(err, ErrUnavailable) && !errors.Is(err, context.Canceled)
	}
	bc.OnStateChange = func(name string, from, to resilience.State) {
		log.Warn("circuit breaker mudou de estado",
			slog.String("target", name), slog.String("de", from.String()), slog.String("para", to.String()))
		m.BreakerState.Set(float64(to), name)
	}
	rc.breaker = resilience.NewBreaker(bc)
	m.BreakerState.Set(float64(resilience.Closed), target)

	rc.retry.Retryable = resilience.IsTransient
	return rc
}

// RetryAfter devolve quanto falta para o circuito aceitar nova tentativa.
func (c *ResilientClient) RetryAfter() time.Duration { return c.breaker.RetryAfter() }

// State expoe o estado do circuito (usado no /readyz e nos testes).
func (c *ResilientClient) State() resilience.State { return c.breaker.State() }

// Lookup consulta o CEP com breaker + retry + fallback.
func (c *ResilientClient) Lookup(ctx context.Context, rawCEP string) (Address, error) {
	// CEP mal formado nem passa pelo breaker: erro de negocio local.
	cep, err := NormalizeCEP(rawCEP)
	if err != nil {
		c.m.Calls.Inc(target, "business_error")
		return Address{}, err
	}

	log := observability.LoggerFrom(ctx)
	start := time.Now()

	var addr Address
	policy := c.retry
	policy.OnRetry = func(attempt int, err error, wait time.Duration) {
		c.m.Retries.Inc(target)
		log.Warn("viacep falhou, tentando de novo",
			slog.Int("tentativa", attempt), slog.Duration("espera", wait), slog.String("erro", err.Error()))
	}

	err = c.breaker.Execute(ctx, func(ctx context.Context) error {
		return resilience.Retry(ctx, policy, func(ctx context.Context) error {
			var callErr error
			addr, callErr = c.inner.Lookup(ctx, cep)
			return callErr
		})
	})
	c.m.Duration.Observe(time.Since(start).Seconds(), target)

	switch {
	case err == nil:
		c.m.Calls.Inc(target, "success")
		addr.Source = "viacep"
		c.cache.put(cep, addr)
		return addr, nil

	case errors.Is(err, ErrInvalidCEP), errors.Is(err, ErrCEPNotFound):
		c.m.Calls.Inc(target, "business_error")
		return Address{}, err
	}

	// Daqui para baixo e falha de infraestrutura ou circuito aberto.
	outcome := "infra_error"
	if errors.Is(err, resilience.ErrOpen) {
		outcome = "circuit_open"
		err = fmt.Errorf("%w: %w", ErrUnavailable, resilience.ErrOpen)
	}
	c.m.Calls.Inc(target, outcome)

	if cached, ok := c.cache.get(cep); ok {
		c.m.Calls.Inc(target, "fallback_cache")
		log.Warn("viacep indisponivel, respondendo com cache",
			slog.String("motivo", outcome), slog.String("erro", err.Error()))
		cached.Source = "cache"
		return cached, nil
	}
	return Address{}, err
}

// addressCache e um cache em memoria simples, com TTL e tamanho maximo.
type addressCache struct {
	mu    sync.Mutex
	items map[string]cacheItem
	max   int
	ttl   time.Duration
	now   func() time.Time
}

type cacheItem struct {
	addr     Address
	storedAt time.Time
}

func newAddressCache(max int, ttl time.Duration) *addressCache {
	if max <= 0 {
		max = 1000
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &addressCache{items: map[string]cacheItem{}, max: max, ttl: ttl, now: time.Now}
}

func (c *addressCache) put(cep string, a Address) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.items[cep]; !exists && len(c.items) >= c.max {
		// Remove o item mais antigo para abrir espaco.
		var oldestKey string
		var oldest time.Time
		for k, v := range c.items {
			if oldestKey == "" || v.storedAt.Before(oldest) {
				oldestKey, oldest = k, v.storedAt
			}
		}
		delete(c.items, oldestKey)
	}
	c.items[cep] = cacheItem{addr: a, storedAt: c.now()}
}

func (c *addressCache) get(cep string) (Address, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[cep]
	if !ok || c.now().Sub(it.storedAt) > c.ttl {
		return Address{}, false
	}
	return it.addr, true
}
