package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/service"
)

type fakeSvc struct {
	err    error
	status string
}

func (f fakeSvc) Purchase(context.Context, domain.PurchaseInput) (service.Purchase, error) {
	if f.err != nil {
		return service.Purchase{}, f.err
	}
	st := f.status
	if st == "" {
		st = domain.StatusConfirmed
	}
	return service.Purchase{Ticket: domain.Ticket{ID: "abc", Status: st}, EventSource: "events-service"}, nil
}
func (f fakeSvc) Get(context.Context, string) (domain.Ticket, error) { return domain.Ticket{}, f.err }

type okPinger struct{}

func (okPinger) Ping(context.Context) error { return nil }

type fixedRetryAfter struct{}

func (fixedRetryAfter) RetryAfter() time.Duration { return 9 * time.Second }

func router(err error, limiter *ratelimit.Limiter) http.Handler {
	return NewRouter(Deps{
		Logger: logging.New("t", "test", "error"), Tickets: fakeSvc{err: err},
		Pinger: okPinger{}, Breaker: fixedRetryAfter{}, Limiter: limiter,
	})
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("corpo nao e o envelope de erro: %s", rec.Body)
	}
	return b.Error.Code
}

const body = `{"event_id":"11111111-1111-1111-1111-111111111111","quantity":1,"buyer_email":"a@b.com"}`

func TestPurchase_201ComLocation(t *testing.T) {
	rec := do(router(nil, nil), http.MethodPost, "/api/v1/tickets", body)
	if rec.Code != http.StatusCreated || rec.Header().Get("Location") != "/api/v1/tickets/abc" {
		t.Fatalf("status %d location %q", rec.Code, rec.Header().Get("Location"))
	}
}

// 4.1: erro de negocio (4xx) x erro de infraestrutura (5xx).
func TestPurchase_MapeamentoDeErros(t *testing.T) {
	casos := []struct {
		nome   string
		err    error
		status int
		code   string
	}{
		{"validacao", &domain.ValidationError{Fields: map[string]string{"quantity": "x"}}, 422, "validation_error"},
		{"evento inexistente", domain.ErrEventNotFound, 422, "event_not_found"},
		{"evento fora de venda", domain.ErrEventNotOnSale, 409, "event_not_on_sale"},
		{"esgotado", domain.ErrSoldOut, 409, "sold_out"},
		{"events fora", fmt.Errorf("%w: conexao recusada", domain.ErrEventsUnavailable), 502, "events_unavailable"},
		{"events timeout", fmt.Errorf("%w: %w", domain.ErrEventsUnavailable, context.DeadlineExceeded), 504, "events_unavailable"},
		{"circuito aberto", fmt.Errorf("%w: %w", domain.ErrEventsUnavailable, resilience.ErrOpen), 503, "events_unavailable"},
		{"inesperado", fmt.Errorf("bug"), 500, "internal_error"},
	}
	for _, c := range casos {
		rec := do(router(c.err, nil), http.MethodPost, "/api/v1/tickets", body)
		if rec.Code != c.status || code(t, rec) != c.code {
			t.Errorf("%s: %d %s, esperado %d %s", c.nome, rec.Code, code(t, rec), c.status, c.code)
		}
		if c.status == 503 && rec.Header().Get("Retry-After") != "9" {
			t.Errorf("503 deveria ter Retry-After=9, veio %q", rec.Header().Get("Retry-After"))
		}
	}
}

func TestPurchase_CorpoInvalido400(t *testing.T) {
	for _, b := range []string{"", "{", `{"campo_desconhecido":1}`, body + body, body + " lixo"} {
		if rec := do(router(nil, nil), http.MethodPost, "/api/v1/tickets", b); rec.Code != 400 {
			t.Errorf("corpo %q: esperado 400, veio %d", b, rec.Code)
		}
	}
}

func TestGet_IdInvalidoENaoEncontrado(t *testing.T) {
	if rec := do(router(nil, nil), http.MethodGet, "/api/v1/tickets/xyz", ""); rec.Code != 400 {
		t.Errorf("id invalido: %d", rec.Code)
	}
	rec := do(router(domain.ErrNotFound, nil), http.MethodGet, "/api/v1/tickets/11111111-1111-1111-1111-111111111111", "")
	if rec.Code != 404 || code(t, rec) != "not_found" {
		t.Errorf("nao encontrado: %d", rec.Code)
	}
}

func TestPurchase_RateLimit(t *testing.T) {
	h := router(nil, ratelimit.New(0.01, 1))
	if rec := do(h, http.MethodPost, "/api/v1/tickets", body); rec.Code != 201 {
		t.Fatalf("primeira: %d", rec.Code)
	}
	rec := do(h, http.MethodPost, "/api/v1/tickets", body)
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("segunda deveria ser 429: %d", rec.Code)
	}
	// Consulta nao e limitada.
	if rec := do(h, http.MethodGet, "/api/v1/tickets/xyz", ""); rec.Code == 429 {
		t.Fatal("GET nao deveria ter rate limit")
	}
}

func TestMetricsEHealth(t *testing.T) {
	h := router(nil, nil)
	do(h, http.MethodGet, "/api/v1/tickets/11111111-1111-1111-1111-111111111111", "")
	rec := do(h, http.MethodGet, "/metrics", "")
	if !strings.Contains(rec.Body.String(), `route="/api/v1/tickets/{id}"`) {
		t.Fatalf("metrica sem padrao de rota:\n%s", rec.Body)
	}
	if do(h, http.MethodGet, "/readyz", "").Code != 200 {
		t.Fatal("readyz")
	}
}

func TestPurchase_ReservaPendenteVira202(t *testing.T) {
	h := NewRouter(Deps{Logger: logging.New("t", "test", "error"),
		Tickets: fakeSvc{status: domain.StatusPending}, Pinger: okPinger{}})
	rec := do(h, http.MethodPost, "/api/v1/tickets", body)
	if rec.Code != http.StatusAccepted || rec.Header().Get("Location") == "" {
		t.Fatalf("reserva pendente deveria ser 202 com Location, veio %d", rec.Code)
	}
}
