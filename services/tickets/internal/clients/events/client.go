// Package events e o client HTTP do tickets-service para o events-service.
//
// Toda chamada:
//   - usa context com timeout por tentativa e http.Client com Timeout;
//   - leva Authorization: Bearer <jwt> (identidade tickets-service, escopo
//     events:read), X-Request-ID e traceparent;
//   - fecha o Body e confere o StatusCode antes de decodificar;
//   - passa por circuit breaker + retry com backoff (so em erro transiente);
//   - tem fallback: ultimo evento conhecido (cache com TTL) quando o
//     events-service esta fora ou o circuito esta aberto.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
)

const target = "events-service"

// Origem do dado devolvido por GetEvent.
const (
	SourceLive  = "events-service"
	SourceCache = "cache"
)

// TokenProvider fornece o token de acesso (auth.TokenSource).
type TokenProvider interface {
	Token(ctx context.Context) (string, error)
	Invalidate()
}

type Config struct {
	BaseURL  string
	Timeout  time.Duration // por tentativa
	Retry    resilience.RetryPolicy
	Breaker  resilience.BreakerConfig
	CacheTTL time.Duration
	Metrics  *metrics.ExternalMetrics
	Logger   *slog.Logger
}

type Client struct {
	baseURL string
	timeout time.Duration
	http    *http.Client
	tokens  TokenProvider
	retry   resilience.RetryPolicy
	breaker *resilience.Breaker
	m       *metrics.ExternalMetrics
	cache   *eventCache
}

func New(tokens TokenProvider, cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 2 * time.Second
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	m := cfg.Metrics
	if m == nil {
		m = metrics.NewExternalMetrics(metrics.NewRegistry())
	}

	bc := cfg.Breaker
	bc.Name = target
	// Evento inexistente e resposta normal do servico: nao abre o circuito.
	bc.IsFailure = func(err error) bool {
		return err != nil && !errors.Is(err, domain.ErrEventNotFound) && !errors.Is(err, context.Canceled)
	}
	bc.OnStateChange = func(name string, from, to resilience.State) {
		log.Warn("circuit breaker mudou de estado",
			slog.String("target", name), slog.String("de", from.String()), slog.String("para", to.String()))
		m.BreakerState.Set(float64(to), name)
	}
	m.BreakerState.Set(float64(resilience.Closed), target)

	retry := cfg.Retry
	retry.Retryable = resilience.IsTransient

	return &Client{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		timeout: cfg.Timeout,
		// Segunda barreira alem do context: nunca um http.Client sem timeout.
		http:    &http.Client{Timeout: cfg.Timeout},
		tokens:  tokens,
		retry:   retry,
		breaker: resilience.NewBreaker(bc),
		m:       m,
		cache:   &eventCache{items: map[string]cachedEvent{}, ttl: cfg.CacheTTL, now: time.Now},
	}
}

// RetryAfter: quanto falta para o circuito aceitar nova tentativa.
func (c *Client) RetryAfter() time.Duration { return c.breaker.RetryAfter() }

// State expoe o estado do circuito.
func (c *Client) State() resilience.State { return c.breaker.State() }

// GetEvent busca o evento com breaker + retry + fallback de cache.
func (c *Client) GetEvent(ctx context.Context, id string) (domain.Event, string, error) {
	log := logging.From(ctx)
	start := time.Now()

	policy := c.retry
	policy.OnRetry = func(attempt int, err error, wait time.Duration) {
		c.m.Retries.Inc(target)
		log.Warn("events-service falhou, tentando de novo",
			slog.Int("tentativa", attempt), slog.Duration("espera", wait), slog.String("erro", err.Error()))
	}

	var ev domain.Event
	err := c.breaker.Execute(ctx, func(ctx context.Context) error {
		return resilience.Retry(ctx, policy, func(ctx context.Context) error {
			var callErr error
			ev, callErr = c.fetchWithAuth(ctx, id)
			return callErr
		})
	})
	c.m.Duration.Observe(time.Since(start).Seconds(), target)

	switch {
	case err == nil:
		c.m.Calls.Inc(target, "success")
		c.cache.put(ev)
		return ev, SourceLive, nil
	case errors.Is(err, domain.ErrEventNotFound):
		c.m.Calls.Inc(target, "business_error")
		return domain.Event{}, "", err
	}

	outcome := "infra_error"
	if errors.Is(err, resilience.ErrOpen) {
		outcome = "circuit_open"
	}
	c.m.Calls.Inc(target, outcome)

	// Fallback: ultimo estado conhecido do evento, se recente.
	if cached, ok := c.cache.get(id); ok {
		c.m.Calls.Inc(target, "fallback_cache")
		log.Warn("events-service indisponivel, usando ultimo evento conhecido",
			slog.String("motivo", outcome), slog.String("event_id", id), slog.String("erro", err.Error()))
		return cached, SourceCache, nil
	}
	return domain.Event{}, "", fmt.Errorf("%w: %w", domain.ErrEventsUnavailable, err)
}

// fetchWithAuth faz a chamada; se o token foi recusado (401, ex: expirou
// antes do previsto), descarta o cache de token e tenta UMA vez com um novo.
func (c *Client) fetchWithAuth(ctx context.Context, id string) (domain.Event, error) {
	ev, err := c.fetch(ctx, id)
	if errors.Is(err, errUnauthorized) {
		c.tokens.Invalidate()
		ev, err = c.fetch(ctx, id)
	}
	return ev, err
}

var (
	errUnauthorized = errors.New("events-service recusou o token (401)")
	errForbidden    = errors.New("events-service negou acesso: token sem o escopo events:read (403)")
)

func (c *Client) fetch(ctx context.Context, id string) (domain.Event, error) {
	tok, err := c.tokens.Token(ctx)
	if err != nil {
		return domain.Event{}, fmt.Errorf("obtendo token: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/events/"+id, nil)
	if err != nil {
		return domain.Event{}, fmt.Errorf("montando requisicao: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	correlation.Inject(ctx, req) // X-Request-ID + traceparent atravessam a chamada

	resp, err := c.http.Do(req)
	if err != nil {
		return domain.Event{}, fmt.Errorf("chamando events-service: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound:
		return domain.Event{}, domain.ErrEventNotFound
	case resp.StatusCode == http.StatusUnauthorized:
		return domain.Event{}, errUnauthorized
	case resp.StatusCode == http.StatusForbidden:
		return domain.Event{}, errForbidden
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return domain.Event{}, resilience.MarkTransient(fmt.Errorf("events-service respondeu %d", resp.StatusCode))
	default:
		// 400 etc: problema na nossa requisicao, repetir nao resolve.
		return domain.Event{}, fmt.Errorf("events-service respondeu %d", resp.StatusCode)
	}

	var ev domain.Event
	if err := json.NewDecoder(resp.Body).Decode(&ev); err != nil {
		return domain.Event{}, fmt.Errorf("resposta ilegivel do events-service: %w", err)
	}
	return ev, nil
}

// eventCache guarda o ultimo estado conhecido de cada evento.
type eventCache struct {
	mu    sync.Mutex
	items map[string]cachedEvent
	ttl   time.Duration
	now   func() time.Time
}

type cachedEvent struct {
	ev       domain.Event
	storedAt time.Time
}

const maxCachedEvents = 1000

func (c *eventCache) put(ev domain.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= maxCachedEvents {
		c.items = map[string]cachedEvent{} // simples: zera ao encher
	}
	c.items[ev.ID] = cachedEvent{ev: ev, storedAt: c.now()}
}

func (c *eventCache) get(id string) (domain.Event, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[id]
	if !ok || c.ttl <= 0 || c.now().Sub(it.storedAt) > c.ttl {
		return domain.Event{}, false
	}
	return it.ev, true
}
