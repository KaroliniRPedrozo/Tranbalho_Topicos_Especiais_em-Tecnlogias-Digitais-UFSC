// Package rest expoe o auth-service por HTTP.
package rest

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/metrics"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/credentials"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/token"
)

// TokenIssuer e a regra de negocio (token.Service).
type TokenIssuer interface {
	ClientCredentials(clientID, secret, scope string) (token.Token, error)
	ExpiresIn(t token.Token) int
}

type Deps struct {
	Logger      *slog.Logger
	Tokens      TokenIssuer
	Limiter     *ratelimit.Limiter // nil = sem limite
	Metrics     *metrics.Registry  // nil = registro proprio
	ServiceName string
	Version     string
}

// NewRouter monta as rotas:
//
//	POST /oauth/token  grant client_credentials (RFC 6749 4.4)
//	GET  /healthz      liveness
//	GET  /metrics      Prometheus
func NewRouter(d Deps) http.Handler {
	reg := d.Metrics
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	httpMetrics := metrics.NewHTTPMetrics(reg)
	h := &tokenHandler{
		tokens: d.Tokens,
		// client_id tem cardinalidade limitada: so clientes cadastrados
		// chegam a receber token.
		issued: reg.Counter("auth_tokens_issued_total", "Tokens emitidos por cliente.", "client_id"),
		failed: reg.Counter("auth_token_failures_total", "Pedidos de token recusados por motivo.", "reason"),
	}

	r := chi.NewRouter()
	r.Use(correlation.Middleware)
	r.Use(logging.AccessLog(d.Logger, routePattern))
	r.Use(recoverer)
	r.Use(httpMetrics.Middleware(routePattern))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": d.ServiceName, "version": d.Version})
	})
	r.Method(http.MethodGet, "/metrics", reg.Handler())

	r.Group(func(r chi.Router) {
		// Endpoint de emissao de token e alvo classico de forca bruta.
		if d.Limiter != nil {
			r.Use(ratelimit.Middleware(d.Limiter, ratelimit.ClientIP, func(w http.ResponseWriter, r *http.Request) {
				h.failed.Inc("rate_limited")
				oauthError(w, r, http.StatusTooManyRequests, "rate_limited", "muitas tentativas, aguarde")
			}))
		}
		r.Post("/oauth/token", h.issue)
	})

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		oauthError(w, r, http.StatusNotFound, "not_found", "rota nao existe")
	})
	return r
}

type tokenHandler struct {
	tokens TokenIssuer
	issued *metrics.Counter
	failed *metrics.Counter
}

// tokenResponse segue a RFC 6749 5.1.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
	Scope       string `json:"scope"`
}

// issue aceita as credenciais por HTTP Basic (recomendado pela RFC) ou nos
// campos client_id/client_secret do formulario.
func (h *tokenHandler) issue(w http.ResponseWriter, r *http.Request) {
	log := logging.From(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		h.failed.Inc("invalid_request")
		oauthError(w, r, http.StatusBadRequest, "invalid_request", "corpo deve ser application/x-www-form-urlencoded")
		return
	}
	if gt := r.PostForm.Get("grant_type"); gt != "client_credentials" {
		h.failed.Inc("unsupported_grant_type")
		oauthError(w, r, http.StatusBadRequest, "unsupported_grant_type", "use grant_type=client_credentials")
		return
	}

	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id == "" || secret == "" {
		h.failed.Inc("invalid_request")
		oauthError(w, r, http.StatusBadRequest, "invalid_request", "informe client_id e client_secret")
		return
	}

	tok, err := h.tokens.ClientCredentials(id, secret, r.PostForm.Get("scope"))
	switch {
	case err == nil:
	case errors.Is(err, credentials.ErrInvalidClient):
		h.failed.Inc("invalid_client")
		// client_id vai para o log (ajuda a depurar); o segredo nunca.
		log.Warn("credencial de cliente recusada", slog.String("client_id", id))
		if basic {
			w.Header().Set("WWW-Authenticate", `Basic realm="auth-service"`)
		}
		oauthError(w, r, http.StatusUnauthorized, "invalid_client", "credenciais do cliente invalidas")
		return
	case errors.Is(err, token.ErrInvalidScope):
		h.failed.Inc("invalid_scope")
		log.Warn("escopo nao permitido", slog.String("client_id", id), slog.String("erro", err.Error()))
		oauthError(w, r, http.StatusBadRequest, "invalid_scope", err.Error())
		return
	default:
		h.failed.Inc("internal_error")
		log.Error("falha ao emitir token", slog.String("erro", err.Error()))
		oauthError(w, r, http.StatusInternalServerError, "server_error", "erro interno inesperado")
		return
	}

	h.issued.Inc(id)
	log.Info("token emitido", slog.String("client_id", id), slog.String("scope", strings.Join(tok.Scopes, " ")))

	// Token nao pode ficar em cache de proxy/navegador (RFC 6749 5.1).
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, tokenResponse{
		AccessToken: tok.AccessToken,
		TokenType:   "Bearer",
		ExpiresIn:   h.tokens.ExpiresIn(tok),
		Scope:       strings.Join(tok.Scopes, " "),
	})
}

// oauthError segue a RFC 6749 5.2, com o request_id para cruzar com o log.
func oauthError(w http.ResponseWriter, r *http.Request, status int, code, desc string) {
	writeJSON(w, status, map[string]string{
		"error":             code,
		"error_description": desc,
		"request_id":        correlation.RequestIDFrom(r.Context()),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Default().Error("falha ao escrever resposta", slog.String("erro", err.Error()))
	}
}

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logging.From(r.Context()).Error("panic recuperado", slog.Any("panic", rec))
				oauthError(w, r, http.StatusInternalServerError, "server_error", "erro interno inesperado")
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
