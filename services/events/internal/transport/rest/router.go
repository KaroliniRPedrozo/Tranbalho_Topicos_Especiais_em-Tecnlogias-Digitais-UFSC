package rest

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/KaroliniRPedrozo/ticketing/pkg/authjwt"
	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/observability"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/transport/apidocs"
)

// Escopo exigido nas rotas internas (servico-a-servico).
const ScopeEventsRead = "events:read"

// Pinger e implementado pelo repositorio; usado no /readyz.
type Pinger interface {
	Ping(ctx context.Context) error
}

// RouterDeps reune tudo que o roteador precisa, injetado pelo main.
type RouterDeps struct {
	Logger      *slog.Logger
	EventStore  EventStore
	Addresses   AddressLookup
	Pinger      Pinger
	ServiceName string
	Version     string

	// Parte 2. Todos opcionais para os testes antigos continuarem simples:
	// Metrics nil cria um registro proprio; AddressLimiter nil desliga o
	// limite; Verifier nil deixa as rotas /internal respondendo 401 sempre.
	Metrics        *metrics.Registry
	AddressLimiter *ratelimit.Limiter
	Verifier       *authjwt.Verifier
}

// NewRouter monta a superficie REST publica do servico. Esta e a unica porta
// exposta para fora do cluster. As rotas em /internal sao para outros
// servicos e exigem token JWT com escopo (emitido pelo auth-service).
func NewRouter(deps RouterDeps) http.Handler {
	// chi e o roteador: liga cada endereco (URL + metodo) a uma funcao.
	r := chi.NewRouter()

	// Middlewares sao funcoes que rodam em TODA requisicao, antes do handler.
	// Ordem importa: o id nasce primeiro para o log e o panic ja o usarem.
	//   1. RequestID: cria/le o X-Request-ID
	//   2. StructuredLogger: escreve uma linha de log por requisicao
	//   3. Recoverer: se algo der panic, responde 500 em vez de derrubar o servico
	//   4. metricas: conta requisicoes e mede latencia por PADRAO de rota
	reg := deps.Metrics
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	httpMetrics := metrics.NewHTTPMetrics(reg)

	r.Use(RequestID)
	r.Use(StructuredLogger(deps.Logger))
	r.Use(Recoverer)
	r.Use(httpMetrics.Middleware(routePattern))

	// Metricas no formato Prometheus.
	r.Method(http.MethodGet, "/metrics", reg.Handler())

	// Liveness: o processo esta de pe.
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, map[string]string{
			"status":  "ok",
			"service": deps.ServiceName,
			"version": deps.Version,
		})
	})

	// Readiness: o processo esta de pe E o banco responde.
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := deps.Pinger.Ping(ctx); err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "database_unavailable",
				"banco de dados indisponivel", nil)
			return
		}
		writeJSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
	})

	// Documentacao: Swagger UI em /docs e a spec OpenAPI em /openapi.yaml.
	r.Get("/openapi.yaml", apidocs.OpenAPISpec)
	r.Get("/docs", apidocs.SwaggerUI)

	// Rotas REST de eventos (CRUD + publicar/cancelar).
	// O handler recebe o repositorio (EventStore) pronto: o router nao sabe
	// se por tras ha Postgres ou um fake de teste.
	h := NewEventHandler(deps.EventStore)

	// "/api/v1" -> o v1 permite lancar uma v2 no futuro sem quebrar quem usa a v1.
	// {id} e um parametro de URL, lido no handler com chi.URLParam.
	r.Route("/api/v1/events", func(r chi.Router) {
		r.Post("/", h.Create)              // C - cria (201)
		r.Get("/", h.List)                 // R - lista com filtros e paginacao
		r.Get("/{id}", h.Get)              // R - busca um
		r.Put("/{id}", h.Update)           // U - atualiza
		r.Delete("/{id}", h.Delete)        // D - remove (204)
		r.Post("/{id}/publish", h.Publish) // transicao: draft -> published
		r.Post("/{id}/cancel", h.Cancel)   // transicao: qualquer -> cancelled
	})

	// Rota de consulta de CEP (usa a API externa ViaCEP).
	// Esta rota chama uma API externa a cada requisicao, entao e a mais
	// sensivel a abuso: tem rate limit por IP (429 + Retry-After).
	ah := NewAddressHandler(deps.Addresses)
	r.Group(func(r chi.Router) {
		if deps.AddressLimiter != nil {
			r.Use(ratelimit.Middleware(deps.AddressLimiter, ratelimit.ClientIP, writeRateLimited))
		}
		r.Get("/api/v1/addresses/{cep}", ah.Get)
	})

	// Rotas internas, usadas por outros microsservicos (ex: tickets-service).
	// Exigem "Authorization: Bearer <jwt>" com o escopo events:read:
	//   sem token / invalido / expirado -> 401
	//   token valido sem o escopo       -> 403
	r.Route("/internal/v1/events", func(r chi.Router) {
		r.Use(requireScope(deps.Verifier, ScopeEventsRead))
		r.Get("/{id}", h.Get)
	})

	// Respostas padrao para rota inexistente (404) e metodo errado (405, ex:
	// POST em /healthz). Sem isso o chi devolveria texto puro, fora do nosso
	// formato JSON de erro.
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusNotFound, "route_not_found", "rota nao existe", nil)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "metodo nao permitido nesta rota", nil)
	})

	return r
}

// requireScope aplica o middleware de autenticacao. Sem Verifier configurado
// a rota fica fechada (401), nunca aberta por engano.
func requireScope(v *authjwt.Verifier, scope string) func(http.Handler) http.Handler {
	if v == nil {
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeAuthError(w, r, http.StatusUnauthorized, authjwt.ErrInvalidToken)
			})
		}
	}
	return v.Require(scope, writeAuthError)
}

// writeAuthError responde 401/403 no envelope padrao. O motivo detalhado
// (ex: "signature is invalid") vai so para o log.
func writeAuthError(w http.ResponseWriter, r *http.Request, status int, err error) {
	code, msg := authjwt.Code(err)
	observability.LoggerFrom(r.Context()).Warn("acesso negado",
		slog.Int("status", status), slog.String("motivo", err.Error()))
	writeError(w, r, status, code, msg, nil)
}

// writeRateLimited responde 429 no envelope padrao (Retry-After ja definido).
func writeRateLimited(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusTooManyRequests, "rate_limited",
		"muitas requisicoes, tente novamente em instantes", nil)
}
