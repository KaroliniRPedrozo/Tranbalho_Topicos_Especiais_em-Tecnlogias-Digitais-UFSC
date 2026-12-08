package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/services/tickets/internal/domain"
)

const evID = "11111111-1111-1111-1111-111111111111"

type fakeEvents struct {
	ev     domain.Event
	err    error
	source string // vazio = ao vivo
}

func (f fakeEvents) GetEvent(context.Context, string) (domain.Event, string, error) {
	src := f.source
	if src == "" {
		src = SourceLive
	}
	return f.ev, src, f.err
}

type fakeStore struct {
	sold     int32
	created  *domain.Ticket
	pending  []domain.Ticket
	resolved map[string]string
}

func (f *fakeStore) ListPending(context.Context, int) ([]domain.Ticket, error) { return f.pending, nil }
func (f *fakeStore) ResolvePending(_ context.Context, id, status string) error {
	if f.resolved == nil {
		f.resolved = map[string]string{}
	}
	f.resolved[id] = status
	return nil
}

func (f *fakeStore) CreateWithinCapacity(_ context.Context, t domain.Ticket, capacity int32) (domain.Ticket, error) {
	if f.sold+t.Quantity > capacity {
		return domain.Ticket{}, domain.ErrSoldOut
	}
	t.ID = "t-1"
	f.created = &t
	return t, nil
}
func (f *fakeStore) GetByID(context.Context, string) (domain.Ticket, error) {
	return domain.Ticket{}, domain.ErrNotFound
}

func published() domain.Event {
	return domain.Event{ID: evID, Name: "Show", Status: "published",
		StartsAt: time.Now().Add(24 * time.Hour), Capacity: 10, PriceCents: 5000}
}

func validInput() domain.PurchaseInput {
	return domain.PurchaseInput{EventID: evID, Quantity: 2, BuyerEmail: " Ana@Email.com "}
}

func TestPurchase_Sucesso(t *testing.T) {
	store := &fakeStore{}
	p, err := NewPurchaseService(fakeEvents{ev: published()}, store).Purchase(context.Background(), validInput())
	if err != nil {
		t.Fatal(err)
	}
	if p.Ticket.TotalCents != 10000 || p.Ticket.BuyerEmail != "ana@email.com" ||
		p.EventSource != SourceLive || p.Ticket.Status != domain.StatusConfirmed {
		t.Fatalf("compra errada: %+v", p)
	}
}

func TestPurchase_ErrosDeNegocio(t *testing.T) {
	rascunho := published()
	rascunho.Status = "draft"
	passado := published()
	passado.StartsAt = time.Now().Add(-time.Hour)

	casos := map[string]struct {
		events fakeEvents
		store  *fakeStore
		in     domain.PurchaseInput
		want   error
	}{
		"evento inexistente": {fakeEvents{err: domain.ErrEventNotFound}, &fakeStore{}, validInput(), domain.ErrEventNotFound},
		"evento rascunho":    {fakeEvents{ev: rascunho}, &fakeStore{}, validInput(), domain.ErrEventNotOnSale},
		"evento passado":     {fakeEvents{ev: passado}, &fakeStore{}, validInput(), domain.ErrEventNotOnSale},
		"esgotado":           {fakeEvents{ev: published()}, &fakeStore{sold: 9}, validInput(), domain.ErrSoldOut},
	}
	for nome, c := range casos {
		_, err := NewPurchaseService(c.events, c.store).Purchase(context.Background(), c.in)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: esperado %v, veio %v", nome, c.want, err)
		}
	}
}

func TestPurchase_ValidacaoNemChamaOEvents(t *testing.T) {
	chamou := false
	ev := eventsFunc(func() { chamou = true })
	_, err := NewPurchaseService(ev, &fakeStore{}).Purchase(context.Background(),
		domain.PurchaseInput{EventID: "x", Quantity: 0, BuyerEmail: "sem-arroba"})

	var ve *domain.ValidationError
	if !errors.As(err, &ve) || len(ve.Fields) != 3 {
		t.Fatalf("esperava 3 campos invalidos, veio %v", err)
	}
	if chamou {
		t.Fatal("payload invalido nao deve gerar chamada ao events-service")
	}
}

type eventsFunc func()

func (f eventsFunc) GetEvent(context.Context, string) (domain.Event, string, error) {
	f()
	return domain.Event{}, "", nil
}

// Falha fechada: com o evento vindo do cache (events-service fora), a compra
// NAO e confirmada; vira reserva pendente.
func TestPurchase_ComCacheViraReservaPendente(t *testing.T) {
	store := &fakeStore{}
	p, err := NewPurchaseService(fakeEvents{ev: published(), source: "cache"}, store).
		Purchase(context.Background(), validInput())
	if err != nil {
		t.Fatal(err)
	}
	if p.Ticket.Status != domain.StatusPending || store.created.Status != domain.StatusPending {
		t.Fatalf("esperava pending, veio %q", p.Ticket.Status)
	}
}

func TestPurchase_CacheDizCanceladoRecusa(t *testing.T) {
	cancelado := published()
	cancelado.Status = "cancelled"
	_, err := NewPurchaseService(fakeEvents{ev: cancelado, source: "cache"}, &fakeStore{}).
		Purchase(context.Background(), validInput())
	if !errors.Is(err, domain.ErrEventNotOnSale) {
		t.Fatalf("esperado ErrEventNotOnSale, veio %v", err)
	}
}

func TestReconcile(t *testing.T) {
	pend := []domain.Ticket{{ID: "a", EventID: evID}, {ID: "b", EventID: evID}}
	cancelado := published()
	cancelado.Status = "cancelled"

	casos := []struct {
		nome   string
		events fakeEvents
		want   string // status final; "" = continua pendente
	}{
		{"evento a venda confirma", fakeEvents{ev: published()}, domain.StatusConfirmed},
		{"evento cancelado cancela", fakeEvents{ev: cancelado}, domain.StatusCancelled},
		{"evento sumiu cancela", fakeEvents{err: domain.ErrEventNotFound}, domain.StatusCancelled},
		{"events ainda fora espera", fakeEvents{err: domain.ErrEventsUnavailable}, ""},
		{"so cache disponivel espera", fakeEvents{ev: published(), source: "cache"}, ""},
	}
	for _, c := range casos {
		store := &fakeStore{pending: pend}
		res, err := NewPurchaseService(c.events, store).Reconcile(context.Background(), 100)
		if err != nil {
			t.Fatalf("%s: %v", c.nome, err)
		}
		if c.want == "" {
			if len(store.resolved) != 0 || res.Skipped != 2 {
				t.Errorf("%s: nao deveria resolver nada: %+v", c.nome, store.resolved)
			}
			continue
		}
		if store.resolved["a"] != c.want || store.resolved["b"] != c.want {
			t.Errorf("%s: esperado %s, veio %+v", c.nome, c.want, store.resolved)
		}
	}
}
