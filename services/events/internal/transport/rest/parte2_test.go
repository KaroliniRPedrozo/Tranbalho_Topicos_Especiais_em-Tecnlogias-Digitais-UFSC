package rest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/KaroliniRPedrozo/ticketing/pkg/authjwt"
	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/clients/viacep"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/domain"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/observability"
)

var jwtCfg = authjwt.Config{
	SigningKey: []byte("chave-de-teste-com-pelo-menos-32-bytes!!"),
	Issuer:     "auth-service",
	Audience:   "events-service",
}

func token(t *testing.T, client string, scopes ...string) string {
	t.Helper()
	iss, err := authjwt.NewIssuer(jwtCfg, time.Minute)
	require.NoError(t, err)
	tok, _, err := iss.Issue(client, scopes)
	require.NoError(t, err)
	return tok
}

func routerParte2(t *testing.T, deps RouterDeps) http.Handler {
	t.Helper()
	v, err := authjwt.NewVerifier(jwtCfg)
	require.NoError(t, err)
	deps.Logger = observability.NewLogger("test", "test", "error")
	if deps.EventStore == nil {
		deps.EventStore = &fakeStore{event: domain.Event{ID: validID, Name: "Show"}}
	}
	if deps.Addresses == nil {
		deps.Addresses = fakeLookup{}
	}
	deps.Pinger = fakePinger{}
	deps.Verifier = v
	return NewRouter(deps)
}

// 9.2: 401 (autenticacao) e 403 (autorizacao) sao respostas diferentes.
func TestRotaInterna_401x403x200(t *testing.T) {
	router := routerParte2(t, RouterDeps{})

	casos := []struct {
		nome, auth string
		status     int
		code       string
	}{
		{"sem token", "", 401, "missing_token"},
		{"token invalido", "Bearer abc.def.ghi", 401, "invalid_token"},
		{"sem escopo", "Bearer " + token(t, "reports-service", "reports:read"), 403, "insufficient_scope"},
		{"com escopo", "Bearer " + token(t, "tickets-service", ScopeEventsRead), 200, ""},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/internal/v1/events/"+validID, nil)
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			assert.Equal(t, c.status, rec.Code)
			if c.code != "" {
				assert.Equal(t, c.code, errorCode(t, rec))
			}
		})
	}
}

func TestRotaInterna_SemVerifierFicaFechada(t *testing.T) {
	router := NewRouter(RouterDeps{
		Logger: observability.NewLogger("test", "test", "error"), EventStore: &fakeStore{},
		Addresses: fakeLookup{}, Pinger: fakePinger{},
	})
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/events/"+validID, nil)
	req.Header.Set("Authorization", "Bearer "+token(t, "tickets-service", ScopeEventsRead))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// 7.2: circuito aberto sem cache -> 503 com Retry-After (fallback definido).
type circuitOpenLookup struct{ fakeLookup }

func (circuitOpenLookup) RetryAfter() time.Duration { return 12 * time.Second }

func TestCEP_CircuitoAbertoVira503(t *testing.T) {
	lookup := circuitOpenLookup{fakeLookup{err: fmt.Errorf("%w: %w", viacep.ErrUnavailable, resilience.ErrOpen)}}
	router := routerParte2(t, RouterDeps{Addresses: lookup})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/addresses/01001000", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "12", rec.Header().Get("Retry-After"))
	assert.Equal(t, "circuit_open", errorCode(t, rec))
}

// 7.4: rate limit por IP na consulta de CEP.
func TestCEP_RateLimit429(t *testing.T) {
	router := routerParte2(t, RouterDeps{AddressLimiter: ratelimit.New(0.1, 2)})

	var codes []int
	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/addresses/01001000", nil))
		codes = append(codes, rec.Code)
		if rec.Code == http.StatusTooManyRequests {
			assert.NotEmpty(t, rec.Header().Get("Retry-After"))
			assert.Equal(t, "rate_limited", errorCode(t, rec))
		}
	}
	assert.Equal(t, []int{200, 200, 429}, codes)

	// Outras rotas nao sao afetadas pelo limite do CEP.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}

// 8.3: metricas por padrao de rota (sem id na label).
func TestMetricas_UsamPadraoDaRota(t *testing.T) {
	reg := metrics.NewRegistry()
	router := routerParte2(t, RouterDeps{Metrics: reg})

	for _, id := range []string{validID, "22222222-2222-2222-2222-222222222222"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/events/"+id, nil))
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()

	assert.Contains(t, body, `http_requests_total{method="GET",route="/api/v1/events/{id}",status="200"} 2`)
	assert.Contains(t, body, `http_request_duration_seconds_count{method="GET",route="/api/v1/events/{id}"} 2`)
	assert.NotContains(t, body, validID, "id nunca vira label")
}

// 8.2/8.4: o servico continua o trace e o request id recebidos.
func TestCorrelacao_ContinuaTraceRecebido(t *testing.T) {
	router := routerParte2(t, RouterDeps{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set(correlation.HeaderRequestID, "req-do-tickets")
	req.Header.Set(correlation.HeaderTraceparent, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, "req-do-tickets", rec.Header().Get(correlation.HeaderRequestID))
	assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", rec.Header().Get(correlation.HeaderTraceID))
	assert.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"))
}

// 3.3: o corpo precisa ser UM objeto JSON; conteudo extra depois dele e 400.
func TestCreate_RecusaJSONComConteudoExtra(t *testing.T) {
	for _, extra := range []string{validBody(), " lixo", `{"name":"x"}`} {
		rec := do(t, &fakeStore{}, nil, http.MethodPost, "/api/v1/events", validBody()+extra)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "invalid_body", errorCode(t, rec))
	}
	// Espaco/quebra de linha no fim continua valido.
	rec := do(t, &fakeStore{}, nil, http.MethodPost, "/api/v1/events", validBody()+"\n  ")
	assert.Equal(t, http.StatusCreated, rec.Code)
}
