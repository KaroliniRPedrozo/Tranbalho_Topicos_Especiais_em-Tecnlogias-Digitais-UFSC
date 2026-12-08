package viacep

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
)

// fakeLookup devolve os erros da fila, um por chamada; depois, sucesso.
type fakeLookup struct {
	calls atomic.Int32
	errs  []error
}

func (f *fakeLookup) Lookup(_ context.Context, cep string) (Address, error) {
	n := int(f.calls.Add(1)) - 1
	if n < len(f.errs) && f.errs[n] != nil {
		return Address{}, f.errs[n]
	}
	return Address{CEP: cep, City: "Florianopolis"}, nil
}

var errInfra = resilience.MarkTransient(fmt.Errorf("%w: status 503", ErrUnavailable))

func newTestResilient(inner lookuper, threshold int) *ResilientClient {
	return NewResilient(inner, ResilientConfig{
		Retry:   resilience.RetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond},
		Breaker: resilience.BreakerConfig{FailureThreshold: threshold, OpenTimeout: time.Hour},
	})
}

func TestResilient_RetryEmErroTransiente(t *testing.T) {
	f := &fakeLookup{errs: []error{errInfra, errInfra}}
	c := newTestResilient(f, 5)

	addr, err := c.Lookup(context.Background(), "88010000")
	require.NoError(t, err)
	assert.Equal(t, "viacep", addr.Source)
	assert.EqualValues(t, 3, f.calls.Load(), "2 falhas transientes + 1 sucesso")
}

func TestResilient_SemRetryEmErroDeNegocio(t *testing.T) {
	f := &fakeLookup{errs: []error{ErrCEPNotFound, ErrCEPNotFound, ErrCEPNotFound}}
	c := newTestResilient(f, 1)

	_, err := c.Lookup(context.Background(), "00000000")
	assert.ErrorIs(t, err, ErrCEPNotFound)
	assert.EqualValues(t, 1, f.calls.Load(), "erro de negocio nao e re-tentado")
	assert.Equal(t, resilience.Closed, c.State(), "erro de negocio nao abre o circuito")

	// CEP mal formado nem chega ao ViaCEP.
	_, err = c.Lookup(context.Background(), "123")
	assert.ErrorIs(t, err, ErrInvalidCEP)
	assert.EqualValues(t, 1, f.calls.Load())
}

func TestResilient_CircuitoAbreEFallbackDeCache(t *testing.T) {
	// 1a chamada OK (popula o cache), depois ViaCEP fora do ar.
	f := &fakeLookup{errs: []error{nil, errInfra, errInfra, errInfra, errInfra, errInfra, errInfra}}
	c := newTestResilient(f, 2)
	ctx := context.Background()

	_, err := c.Lookup(ctx, "88010000")
	require.NoError(t, err)

	// Falha (3 tentativas) -> cai no cache. Conta 1 falha no breaker.
	addr, err := c.Lookup(ctx, "88010000")
	require.NoError(t, err)
	assert.Equal(t, "cache", addr.Source)

	// Segunda operacao com falha -> circuito abre.
	_, _ = c.Lookup(ctx, "88010000")
	assert.Equal(t, resilience.Open, c.State())

	chamadas := f.calls.Load()

	// Aberto + CEP em cache: responde do cache SEM chamar o ViaCEP.
	addr, err = c.Lookup(ctx, "88010000")
	require.NoError(t, err)
	assert.Equal(t, "cache", addr.Source)
	assert.Equal(t, chamadas, f.calls.Load(), "circuito aberto nao chama o servico")

	// Aberto + CEP sem cache: erro de circuito aberto (handler -> 503).
	_, err = c.Lookup(ctx, "01001000")
	assert.ErrorIs(t, err, resilience.ErrOpen)
	assert.ErrorIs(t, err, ErrUnavailable)
	assert.Greater(t, c.RetryAfter(), time.Duration(0))
}

func TestResilient_PropagaCorrelacaoParaOViaCEP(t *testing.T) {
	var gotReqID, gotTrace string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReqID = r.Header.Get(correlation.HeaderRequestID)
		gotTrace = r.Header.Get(correlation.HeaderTraceparent)
		_, _ = w.Write([]byte(`{"cep":"88010-000","localidade":"Florianopolis","uf":"SC"}`))
	}))
	t.Cleanup(srv.Close)

	tc := correlation.NewTrace()
	ctx := correlation.WithTrace(correlation.WithRequestID(context.Background(), "req-42"), tc)
	_, err := New(srv.URL, time.Second).Lookup(ctx, "88010000")
	require.NoError(t, err)
	assert.Equal(t, "req-42", gotReqID)
	assert.Contains(t, gotTrace, tc.TraceID)
}

func TestClient_TemTimeoutNoHTTPClient(t *testing.T) {
	c := New("http://x", 3*time.Second)
	assert.Equal(t, 3*time.Second, c.http.Timeout, "http.Client nunca sem timeout")
}

func TestClient_5xxETransienteE4xxNao(t *testing.T) {
	c503 := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	_, err := c503.Lookup(context.Background(), "88010000")
	assert.True(t, resilience.IsTransient(err), "503 deve ser re-tentavel")

	c400 := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) })
	_, err = c400.Lookup(context.Background(), "88010000")
	assert.False(t, resilience.IsTransient(err), "400 nunca e re-tentado")
	assert.True(t, errors.Is(err, ErrInvalidCEP))
}
