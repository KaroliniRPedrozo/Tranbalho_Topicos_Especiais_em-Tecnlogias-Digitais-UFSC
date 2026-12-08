package rest

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/clients/viacep"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/observability"
)

// AddressLookup e a dependencia externa do handler; o client do ViaCEP a
// satisfaz e os testes usam um fake.
type AddressLookup interface {
	Lookup(ctx context.Context, cep string) (viacep.Address, error)
}

// retryAfterer e opcional: o client resiliente informa quanto falta para o
// circuito aceitar nova tentativa.
type retryAfterer interface {
	RetryAfter() time.Duration
}

type AddressHandler struct {
	lookup AddressLookup
}

func NewAddressHandler(l AddressLookup) *AddressHandler {
	return &AddressHandler{lookup: l}
}

// Get consulta o endereco de um CEP. Erro de negocio vira 4xx; falha do
// servico externo vira 502 (ou 504 em timeout) e circuito aberto vira 503,
// nunca 500. Se houver endereco em cache, o client ja devolveu sucesso com
// source="cache" (fallback) e nem chegamos aqui com erro.
func (h *AddressHandler) Get(w http.ResponseWriter, r *http.Request) {
	// Pega o CEP da URL (/addresses/{cep}) e delega a consulta ao client.
	addr, err := h.lookup.Lookup(r.Context(), chi.URLParam(r, "cep"))
	switch {
	// Sucesso: 200 com o endereco em JSON.
	case err == nil:
		writeJSON(w, r, http.StatusOK, addr)
	// Erro de negocio: CEP mal formado -> 400.
	case errors.Is(err, viacep.ErrInvalidCEP):
		writeError(w, r, http.StatusBadRequest, "invalid_cep", err.Error(), nil)
	// Erro de negocio: CEP nao existe -> 404.
	case errors.Is(err, viacep.ErrCEPNotFound):
		writeError(w, r, http.StatusNotFound, "cep_not_found", err.Error(), nil)
	// Circuito aberto e sem endereco em cache para usar de fallback: responde
	// rapido com 503 + Retry-After, sem nem chamar o ViaCEP.
	case errors.Is(err, resilience.ErrOpen):
		observability.LoggerFrom(r.Context()).Warn("circuito do viacep aberto, sem cache para este cep")
		secs := 1
		if ra, ok := h.lookup.(retryAfterer); ok {
			if s := int(math.Ceil(ra.RetryAfter().Seconds())); s > 1 {
				secs = s
			}
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeError(w, r, http.StatusServiceUnavailable, "circuit_open",
			"servico de cep temporariamente indisponivel, tente novamente mais tarde", nil)
	// Erro de infraestrutura: ViaCEP fora do ar ou lento. Registra no log
	// e responde 502 (ou 504 se foi timeout), sem expor detalhes ao cliente.
	case errors.Is(err, viacep.ErrUnavailable):
		observability.LoggerFrom(r.Context()).Error("servico de cep falhou", slog.String("erro", err.Error()))
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeError(w, r, status, "external_service_unavailable", "servico de cep indisponivel", nil)
	// Qualquer outro erro inesperado -> 500.
	default:
		observability.LoggerFrom(r.Context()).Error("erro nao tratado", slog.String("erro", err.Error()))
		writeError(w, r, http.StatusInternalServerError, "internal_error", "erro interno inesperado", nil)
	}
}
