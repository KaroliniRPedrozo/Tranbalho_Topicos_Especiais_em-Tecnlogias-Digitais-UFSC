package events

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
)

const evID = "11111111-1111-1111-1111-111111111111"

type fakeTokens struct {
	tok         atomic.Value
	invalidated atomic.Int32
}

func newFakeTokens(tok string) *fakeTokens {
	f := &fakeTokens{}
	f.tok.Store(tok)
	return f
}
func (f *fakeTokens) Token(context.Context) (string, error) { return f.tok.Load().(string), nil }
func (f *fakeTokens) Invalidate()                           { f.invalidated.Add(1); f.tok.Store("token-novo") }

func newClient(url string, tokens TokenProvider, threshold int) *Client {
	return New(tokens, Config{
		BaseURL: url, Timeout: 200 * time.Millisecond,
		Retry:    resilience.RetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond},
		Breaker:  resilience.BreakerConfig{FailureThreshold: threshold, OpenTimeout: time.Hour},
		CacheTTL: time.Minute,
	})
}

func writeEvent(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(domain.Event{ID: evID, Name: "Show", Status: "published", Capacity: 100})
}

// 8.2 / 8.4 / 9.1: request id, traceparent e token atravessam a chamada.
func TestGetEvent_PropagaCorrelacaoEToken(t *testing.T) {
	var gotReq *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReq = r
		writeEvent(w)
	}))
	defer srv.Close()

	tc := correlation.NewTrace()
	ctx := correlation.WithTrace(correlation.WithRequestID(context.Background(), "req-borda"), tc)

	ev, source, err := newClient(srv.URL, newFakeTokens("jwt-abc"), 5).GetEvent(ctx, evID)
	if err != nil || ev.Name != "Show" || source != SourceLive {
		t.Fatalf("ev=%+v source=%s err=%v", ev, source, err)
	}
	if gotReq.URL.Path != "/internal/v1/events/"+evID {
		t.Errorf("rota errada: %s", gotReq.URL.Path)
	}
	if gotReq.Header.Get("Authorization") != "Bearer jwt-abc" {
		t.Errorf("sem bearer token: %q", gotReq.Header.Get("Authorization"))
	}
	if gotReq.Header.Get("X-Request-ID") != "req-borda" {
		t.Errorf("request id nao propagado")
	}
	parsed, ok := correlation.ParseTraceparent(gotReq.Header.Get("traceparent"))
	if !ok || parsed.TraceID != tc.TraceID {
		t.Errorf("traceparent nao atravessou a chamada: %q", gotReq.Header.Get("traceparent"))
	}
}

// 7.3: retry so em erro transiente.
func TestGetEvent_RetrySoEmTransiente(t *testing.T) {
	t.Run("503 duas vezes e depois ok", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeEvent(w)
		}))
		defer srv.Close()
		if _, _, err := newClient(srv.URL, newFakeTokens("t"), 5).GetEvent(context.Background(), evID); err != nil {
			t.Fatal(err)
		}
		if n.Load() != 3 {
			t.Fatalf("esperava 3 tentativas, foram %d", n.Load())
		}
	})

	t.Run("404 nao repete e nao abre circuito", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		c := newClient(srv.URL, newFakeTokens("t"), 1)
		for i := 0; i < 3; i++ {
			if _, _, err := c.GetEvent(context.Background(), evID); !errors.Is(err, domain.ErrEventNotFound) {
				t.Fatalf("esperava ErrEventNotFound, veio %v", err)
			}
		}
		if n.Load() != 3 || c.State() != resilience.Closed {
			t.Fatalf("404 deve ser 1 chamada cada e nao abrir circuito: n=%d estado=%s", n.Load(), c.State())
		}
	})

	t.Run("timeout repete", func(t *testing.T) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			time.Sleep(400 * time.Millisecond) // maior que o timeout de 200ms
		}))
		defer srv.Close()
		_, _, err := newClient(srv.URL, newFakeTokens("t"), 5).GetEvent(context.Background(), evID)
		if !errors.Is(err, domain.ErrEventsUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("esperava infra com timeout, veio %v", err)
		}
		if n.Load() != 3 {
			t.Fatalf("timeout deveria ser re-tentado (3x), foram %d", n.Load())
		}
	})
}

// 7.2: circuito abre e o fallback usa o ultimo evento conhecido.
func TestGetEvent_CircuitBreakerEFallback(t *testing.T) {
	var down atomic.Bool
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeEvent(w)
	}))
	defer srv.Close()
	c := newClient(srv.URL, newFakeTokens("t"), 2)
	ctx := context.Background()

	if _, _, err := c.GetEvent(ctx, evID); err != nil { // popula o cache
		t.Fatal(err)
	}

	down.Store(true)
	for i := 0; i < 2; i++ {
		_, source, err := c.GetEvent(ctx, evID)
		if err != nil || source != SourceCache {
			t.Fatalf("falha deveria cair no cache: source=%s err=%v", source, err)
		}
	}
	if c.State() != resilience.Open {
		t.Fatalf("2 falhas seguidas deveriam abrir o circuito, estado=%s", c.State())
	}

	antes := n.Load()
	_, source, err := c.GetEvent(ctx, evID)
	if err != nil || source != SourceCache || n.Load() != antes {
		t.Fatalf("aberto: deveria responder do cache sem chamar o servico (n %d->%d)", antes, n.Load())
	}

	// Evento nunca visto + circuito aberto: erro de circuito aberto.
	_, _, err = c.GetEvent(ctx, "22222222-2222-2222-2222-222222222222")
	if !errors.Is(err, resilience.ErrOpen) || !errors.Is(err, domain.ErrEventsUnavailable) {
		t.Fatalf("esperava ErrOpen, veio %v", err)
	}
}

// Token recusado (401): descarta o token e tenta uma vez com um novo.
func TestGetEvent_401RenovaToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token-novo" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeEvent(w)
	}))
	defer srv.Close()
	tokens := newFakeTokens("token-velho")
	if _, _, err := newClient(srv.URL, tokens, 5).GetEvent(context.Background(), evID); err != nil {
		t.Fatal(err)
	}
	if tokens.invalidated.Load() != 1 {
		t.Fatal("deveria invalidar o token uma vez")
	}
}

func TestClient_TemTimeoutNoHTTPClient(t *testing.T) {
	c := newClient("http://x", newFakeTokens("t"), 1)
	if c.http.Timeout != 200*time.Millisecond {
		t.Fatalf("http.Client sem timeout: %s", c.http.Timeout)
	}
}
