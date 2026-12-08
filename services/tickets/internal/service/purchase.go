// Package service orquestra a compra: consulta o evento no events-service e
// grava o ingresso no banco proprio, aplicando as regras de negocio.
package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
)

// EventsClient busca o evento no events-service. source diz se veio ao vivo
// ("events-service") ou do fallback ("cache").
type EventsClient interface {
	GetEvent(ctx context.Context, id string) (ev domain.Event, source string, err error)
}

// TicketStore e o repositorio (Postgres em producao, fake nos testes).
type TicketStore interface {
	// CreateWithinCapacity grava o ingresso so se a soma vendida + quantidade
	// couber na capacidade; senao devolve domain.ErrSoldOut.
	CreateWithinCapacity(ctx context.Context, t domain.Ticket, capacity int32) (domain.Ticket, error)
	GetByID(ctx context.Context, id string) (domain.Ticket, error)
}

// Purchase e o resultado da compra.
type Purchase struct {
	Ticket      domain.Ticket `json:"ticket"`
	EventSource string        `json:"event_source"`
}

type PurchaseService struct {
	events EventsClient
	store  TicketStore
	now    func() time.Time
}

func NewPurchaseService(e EventsClient, s TicketStore) *PurchaseService {
	return &PurchaseService{events: e, store: s, now: time.Now}
}

// Purchase valida o pedido, confere o evento e reserva os ingressos.
func (s *PurchaseService) Purchase(ctx context.Context, in domain.PurchaseInput) (Purchase, error) {
	if err := in.Validate(); err != nil {
		return Purchase{}, err
	}

	ev, source, err := s.events.GetEvent(ctx, in.EventID)
	if err != nil {
		return Purchase{}, err // ErrEventNotFound (negocio) ou infra
	}
	if !ev.OnSale(s.now()) {
		return Purchase{}, domain.ErrEventNotOnSale
	}

	t, err := s.store.CreateWithinCapacity(ctx, domain.Ticket{
		EventID:        ev.ID,
		EventName:      ev.Name,
		Quantity:       in.Quantity,
		BuyerEmail:     in.BuyerEmail,
		UnitPriceCents: ev.PriceCents,
		TotalCents:     ev.PriceCents * int64(in.Quantity),
		Status:         "confirmed",
	}, ev.Capacity)
	if err != nil {
		return Purchase{}, err
	}

	logging.From(ctx).Info("ingresso vendido",
		slog.String("ticket_id", t.ID),
		slog.String("event_id", t.EventID),
		slog.Int("quantidade", int(t.Quantity)),
		slog.String("event_source", source),
	)
	return Purchase{Ticket: t, EventSource: source}, nil
}

// Get busca um ingresso pelo id.
func (s *PurchaseService) Get(ctx context.Context, id string) (domain.Ticket, error) {
	return s.store.GetByID(ctx, id)
}
