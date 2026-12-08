// Package domain tem as entidades e regras do tickets-service.
package domain

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// Erros de negocio (viram 4xx) e de infraestrutura (viram 5xx).
var (
	ErrNotFound          = errors.New("ingresso nao encontrado")
	ErrEventNotFound     = errors.New("evento nao encontrado")
	ErrEventNotOnSale    = errors.New("evento nao esta a venda (precisa estar publicado e com data futura)")
	ErrSoldOut           = errors.New("ingressos esgotados para a quantidade pedida")
	ErrEventsUnavailable = errors.New("servico de eventos indisponivel")
)

// Status do ingresso.
const (
	// StatusConfirmed: venda confirmada com o events-service no ar.
	StatusConfirmed = "confirmed"
	// StatusPending: reserva feita com o events-service FORA (fallback do
	// circuit breaker). Os lugares ficam guardados, mas a venda so e
	// confirmada (ou cancelada) quando o events-service responder de novo.
	StatusPending = "pending"
	// StatusCancelled: reserva pendente recusada na reconciliacao (o evento
	// foi cancelado, saiu de venda ou nao existe mais).
	StatusCancelled = "cancelled"
)

// MaxPerPurchase limita a quantidade por compra.
const MaxPerPurchase = 10

// Ticket e uma compra confirmada.
type Ticket struct {
	ID             string    `json:"id"`
	EventID        string    `json:"event_id"`
	EventName      string    `json:"event_name"`
	Quantity       int32     `json:"quantity"`
	BuyerEmail     string    `json:"buyer_email"`
	UnitPriceCents int64     `json:"unit_price_cents"`
	TotalCents     int64     `json:"total_cents"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

// Event e o que o tickets-service precisa saber de um evento (copia lida do
// events-service; a fonte da verdade continua sendo o outro servico).
type Event struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	StartsAt   time.Time `json:"starts_at"`
	Capacity   int32     `json:"capacity"`
	PriceCents int64     `json:"price_cents"`
}

// OnSale: so evento publicado e com data futura vende ingresso.
func (e Event) OnSale(now time.Time) bool {
	return e.Status == "published" && e.StartsAt.After(now)
}

// PurchaseInput e o corpo do POST /api/v1/tickets.
type PurchaseInput struct {
	EventID    string `json:"event_id"`
	Quantity   int32  `json:"quantity"`
	BuyerEmail string `json:"buyer_email"`
}

// ValidationError acumula os campos invalidos (mesmo formato do events).
type ValidationError struct{ Fields map[string]string }

func (v *ValidationError) Error() string { return "payload invalido" }

var (
	uuidRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

// ValidUUID diz se o texto e um UUID.
func ValidUUID(s string) bool { return uuidRe.MatchString(s) }

// Validate normaliza e confere o pedido de compra.
func (in *PurchaseInput) Validate() error {
	in.EventID = strings.TrimSpace(in.EventID)
	in.BuyerEmail = strings.ToLower(strings.TrimSpace(in.BuyerEmail))

	f := map[string]string{}
	if !ValidUUID(in.EventID) {
		f["event_id"] = "deve ser um UUID valido"
	}
	if in.Quantity < 1 || in.Quantity > MaxPerPurchase {
		f["quantity"] = "deve estar entre 1 e 10"
	}
	if len(in.BuyerEmail) > 254 || !emailRe.MatchString(in.BuyerEmail) {
		f["buyer_email"] = "email invalido"
	}
	if len(f) > 0 {
		return &ValidationError{Fields: f}
	}
	return nil
}
