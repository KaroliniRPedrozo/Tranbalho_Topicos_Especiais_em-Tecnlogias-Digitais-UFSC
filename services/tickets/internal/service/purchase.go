// Package service orquestra a compra: consulta o evento no events-service e
// grava o ingresso no banco proprio, aplicando as regras de negocio.
package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
)

// SourceLive e a origem de um evento lido ao vivo do events-service; qualquer
// outra origem (ex: "cache") significa dado possivelmente desatualizado.
const SourceLive = "events-service"

// EventsClient busca o evento no events-service. source diz se veio ao vivo
// (SourceLive) ou do fallback ("cache").
type EventsClient interface {
	GetEvent(ctx context.Context, id string) (ev domain.Event, source string, err error)
}

// TicketStore e o repositorio (Postgres em producao, fake nos testes).
type TicketStore interface {
	// CreateWithinCapacity grava o ingresso so se a soma vendida + quantidade
	// couber na capacidade; senao devolve domain.ErrSoldOut.
	CreateWithinCapacity(ctx context.Context, t domain.Ticket, capacity int32) (domain.Ticket, error)
	GetByID(ctx context.Context, id string) (domain.Ticket, error)
	// ListPending devolve as reservas pendentes mais antigas (ate limit).
	ListPending(ctx context.Context, limit int) ([]domain.Ticket, error)
	// ResolvePending troca o status de uma reserva AINDA pendente.
	ResolvePending(ctx context.Context, id, status string) error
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

	// Falha fechada: sem confirmacao ATUAL do events-service (dado veio do
	// cache do fallback), a venda nao e confirmada. Os lugares ficam
	// reservados como "pending" e o Reconcile confirma ou cancela depois.
	status := domain.StatusConfirmed
	if source != SourceLive {
		status = domain.StatusPending
	}

	t, err := s.store.CreateWithinCapacity(ctx, domain.Ticket{
		EventID:        ev.ID,
		EventName:      ev.Name,
		Quantity:       in.Quantity,
		BuyerEmail:     in.BuyerEmail,
		UnitPriceCents: ev.PriceCents,
		TotalCents:     ev.PriceCents * int64(in.Quantity),
		Status:         status,
	}, ev.Capacity)
	if err != nil {
		return Purchase{}, err
	}

	logging.From(ctx).Info("compra registrada",
		slog.String("status", t.Status),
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

// ReconcileResult resume uma rodada de reconciliacao.
type ReconcileResult struct {
	Confirmed int
	Cancelled int
	Skipped   int // events-service ainda fora: ficam pendentes
}

// Reconcile resolve as reservas pendentes consultando o events-service AO
// VIVO. Evento a venda -> confirmed; evento cancelado/fora de venda/
// inexistente -> cancelled; events-service ainda fora -> continua pending.
// A capacidade ja foi garantida na reserva (pendentes contam como vendidos).
func (s *PurchaseService) Reconcile(ctx context.Context, limit int) (ReconcileResult, error) {
	var res ReconcileResult

	pending, err := s.store.ListPending(ctx, limit)
	if err != nil {
		return res, err
	}

	// Um evento por vez: varias reservas do mesmo evento usam uma consulta.
	type decision struct {
		status string
		skip   bool
	}
	decided := map[string]decision{}
	log := logging.From(ctx)

	for _, t := range pending {
		d, ok := decided[t.EventID]
		if !ok {
			ev, source, err := s.events.GetEvent(ctx, t.EventID)
			switch {
			case errors.Is(err, domain.ErrEventNotFound):
				d = decision{status: domain.StatusCancelled}
			case err != nil || source != SourceLive:
				d = decision{skip: true} // sem confirmacao ao vivo: espera
			case ev.OnSale(s.now()):
				d = decision{status: domain.StatusConfirmed}
			default:
				d = decision{status: domain.StatusCancelled}
			}
			decided[t.EventID] = d
		}

		if d.skip {
			res.Skipped++
			continue
		}
		if err := s.store.ResolvePending(ctx, t.ID, d.status); err != nil {
			return res, err
		}
		if d.status == domain.StatusConfirmed {
			res.Confirmed++
		} else {
			res.Cancelled++
		}
		log.Info("reserva pendente resolvida",
			slog.String("ticket_id", t.ID), slog.String("event_id", t.EventID), slog.String("status", d.status))
	}
	return res, nil
}
