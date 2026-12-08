// Package rest expoe o tickets-service por HTTP.
package rest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/service"
)

// Purchaser e a regra de negocio (service.PurchaseService).
type Purchaser interface {
	Purchase(ctx context.Context, in domain.PurchaseInput) (service.Purchase, error)
	Get(ctx context.Context, id string) (domain.Ticket, error)
}

// Pinger e o banco (para o /readyz).
type Pinger interface {
	Ping(ctx context.Context) error
}

// RetryAfterer informa quanto falta para o circuito do events reabrir.
type RetryAfterer interface {
	RetryAfter() time.Duration
}

type Deps struct {
	Logger      *slog.Logger
	Tickets     Purchaser
	Pinger      Pinger
	Breaker     RetryAfterer       // opcional
	Limiter     *ratelimit.Limiter // nil = sem limite
	Metrics     *metrics.Registry  // nil = registro proprio
	ServiceName string
	Version     string
}

// NewRouter monta as rotas publicas do tickets-service:
//
//	POST /api/v1/tickets       compra (201 confirmada / 202 reserva pendente)
//	GET  /api/v1/tickets/{id}  consulta (200 / 404)
//	GET  /healthz /readyz /metrics
func NewRouter(d Deps) http.Handler {
	reg := d.Metrics
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	hm := metrics.NewHTTPMetrics(reg)
	h := &handler{svc: d.Tickets, breaker: d.Breaker}

	r := chi.NewRouter()
	r.Use(correlation.Middleware)
	r.Use(logging.AccessLog(d.Logger, routePattern))
	r.Use(recoverer)
	r.Use(hm.Middleware(routePattern))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, map[string]string{"status": "ok", "service": d.ServiceName, "version": d.Version})
	})
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := d.Pinger.Ping(ctx); err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "database_unavailable", "banco de dados indisponivel", nil)
			return
		}
		writeJSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
	})
	r.Method(http.MethodGet, "/metrics", reg.Handler())

	r.Route("/api/v1/tickets", func(r chi.Router) {
		r.Get("/{id}", h.get)
		r.Group(func(r chi.Router) {
			// Compra e o endpoint mais sensivel a abuso (robo comprando tudo).
			if d.Limiter != nil {
				r.Use(ratelimit.Middleware(d.Limiter, ratelimit.ClientIP, func(w http.ResponseWriter, r *http.Request) {
					writeError(w, r, http.StatusTooManyRequests, "rate_limited", "muitas requisicoes, tente novamente em instantes", nil)
				}))
			}
			r.Post("/", h.purchase)
		})
	})

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "route_not_found", "rota nao existe", nil)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "metodo nao permitido nesta rota", nil)
	})
	return r
}

type handler struct {
	svc     Purchaser
	breaker RetryAfterer
}

func (h *handler) purchase(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	var in domain.PurchaseInput
	if err := dec.Decode(&in); err != nil {
		msg := "corpo da requisicao invalido: " + err.Error()
		if errors.Is(err, io.EOF) {
			msg = "corpo da requisicao vazio"
		}
		writeError(w, r, http.StatusBadRequest, "invalid_body", msg, nil)
		return
	}
	// O corpo deve ter UM objeto JSON: qualquer coisa depois dele e recusada.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, r, http.StatusBadRequest, "invalid_body", "corpo deve conter um unico objeto JSON", nil)
		return
	}

	p, err := h.svc.Purchase(r.Context(), in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/tickets/"+p.Ticket.ID)
	// 201: venda confirmada. 202: reserva aceita, mas ainda NAO confirmada
	// (events-service fora); o status final aparece no GET do Location.
	status := http.StatusCreated
	if p.Ticket.Status == domain.StatusPending {
		status = http.StatusAccepted
	}
	writeJSON(w, r, status, p)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !domain.ValidUUID(id) {
		writeError(w, r, http.StatusBadRequest, "invalid_id", "id deve ser um UUID valido", nil)
		return
	}
	t, err := h.svc.Get(r.Context(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, t)
}

// fail separa erro de negocio (4xx, culpa do pedido) de erro de
// infraestrutura (5xx, culpa de uma dependencia).
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	log := logging.From(r.Context())
	var ve *domain.ValidationError

	switch {
	// --- negocio ---
	case errors.As(err, &ve):
		writeError(w, r, http.StatusUnprocessableEntity, "validation_error", "payload invalido", ve.Fields)
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "not_found", err.Error(), nil)
	case errors.Is(err, domain.ErrEventNotFound):
		// O recurso da URL existe; o que nao existe e o evento citado no corpo.
		writeError(w, r, http.StatusUnprocessableEntity, "event_not_found", err.Error(), nil)
	case errors.Is(err, domain.ErrEventNotOnSale):
		writeError(w, r, http.StatusConflict, "event_not_on_sale", err.Error(), nil)
	case errors.Is(err, domain.ErrSoldOut):
		writeError(w, r, http.StatusConflict, "sold_out", err.Error(), nil)

	// --- infraestrutura ---
	case errors.Is(err, resilience.ErrOpen):
		// Circuito aberto e sem evento em cache: resposta rapida e honesta.
		log.Warn("events-service com circuito aberto e sem cache", slog.String("erro", err.Error()))
		secs := 1
		if h.breaker != nil {
			secs = max(1, int(math.Ceil(h.breaker.RetryAfter().Seconds())))
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, r, http.StatusServiceUnavailable, "events_unavailable",
			"servico de eventos temporariamente indisponivel, tente novamente mais tarde", nil)
	case errors.Is(err, domain.ErrEventsUnavailable):
		log.Error("falha ao consultar events-service", slog.String("erro", err.Error()))
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeError(w, r, status, "events_unavailable", "servico de eventos indisponivel", nil)
	default:
		log.Error("erro nao tratado", slog.String("erro", err.Error()))
		writeError(w, r, http.StatusInternalServerError, "internal_error", "erro interno inesperado", nil)
	}
}

// ErrorBody e o mesmo envelope de erro do events-service.
type ErrorBody struct {
	Error struct {
		Code      string            `json:"code"`
		Message   string            `json:"message"`
		Fields    map[string]string `json:"fields,omitempty"`
		RequestID string            `json:"request_id,omitempty"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, fields map[string]string) {
	var b ErrorBody
	b.Error.Code, b.Error.Message, b.Error.Fields = code, msg, fields
	b.Error.RequestID = correlation.RequestIDFrom(r.Context())
	writeJSON(w, r, status, b)
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		logging.From(r.Context()).Error("falha ao escrever resposta", slog.String("erro", err.Error()))
	}
}

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logging.From(r.Context()).Error("panic recuperado", slog.Any("panic", rec))
				writeError(w, r, http.StatusInternalServerError, "internal_error", "erro interno inesperado", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func routePattern(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
		return rc.RoutePattern()
	}
	return "unmatched"
}
