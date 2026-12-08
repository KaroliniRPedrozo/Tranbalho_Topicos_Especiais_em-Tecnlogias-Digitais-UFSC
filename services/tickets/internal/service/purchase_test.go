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
	ev  domain.Event
	err error
}

func (f fakeEvents) GetEvent(context.Context, string) (domain.Event, string, error) {
	return f.ev, "events-service", f.err
}

type fakeStore struct {
	sold    int32
	created *domain.Ticket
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
	if p.Ticket.TotalCents != 10000 || p.Ticket.BuyerEmail != "ana@email.com" || p.EventSource != "events-service" {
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
