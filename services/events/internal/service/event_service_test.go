package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/domain"
)

// fakeStore guarda um evento em memoria e conta as gravacoes.
type fakeStore struct {
	ev      domain.Event
	err     error
	updates int
}

func (f *fakeStore) Create(_ context.Context, in domain.EventInput) (domain.Event, error) {
	return domain.Event{ID: "x", Name: in.Name, Status: domain.StatusDraft}, f.err
}
func (f *fakeStore) GetByID(context.Context, string) (domain.Event, error) { return f.ev, f.err }
func (f *fakeStore) List(context.Context, domain.ListFilter) (domain.Page, error) {
	return domain.Page{}, f.err
}
func (f *fakeStore) Update(context.Context, string, domain.EventInput) (domain.Event, error) {
	return f.ev, f.err
}
func (f *fakeStore) UpdateStatus(_ context.Context, _ string, s domain.Status) (domain.Event, error) {
	f.updates++
	e := f.ev
	e.Status = s
	return e, f.err
}
func (f *fakeStore) Delete(context.Context, string) error { return f.err }

var future = time.Now().Add(24 * time.Hour)

func TestPublish(t *testing.T) {
	ctx := context.Background()

	t.Run("rascunho com data futura publica", func(t *testing.T) {
		st := &fakeStore{ev: domain.Event{Status: domain.StatusDraft, StartsAt: future}}
		tr, err := New(st).Publish(ctx, "id")
		if err != nil || tr.Event.Status != domain.StatusPublished || tr.From != domain.StatusDraft {
			t.Fatalf("tr=%+v err=%v", tr, err)
		}
	})

	t.Run("cancelado nao publica e nao grava", func(t *testing.T) {
		st := &fakeStore{ev: domain.Event{Status: domain.StatusCancelled, StartsAt: future}}
		_, err := New(st).Publish(ctx, "id")
		if !errors.Is(err, domain.ErrInvalidTransition) || st.updates != 0 {
			t.Fatalf("err=%v updates=%d", err, st.updates)
		}
	})

	t.Run("data no passado vira ErrInvalidTransition", func(t *testing.T) {
		st := &fakeStore{ev: domain.Event{Status: domain.StatusDraft, StartsAt: time.Now().Add(-time.Hour)}}
		_, err := New(st).Publish(ctx, "id")
		if !errors.Is(err, domain.ErrInvalidTransition) {
			t.Fatalf("esperado ErrInvalidTransition, veio %v", err)
		}
	})

	t.Run("evento inexistente propaga ErrNotFound", func(t *testing.T) {
		_, err := New(&fakeStore{err: domain.ErrNotFound}).Publish(ctx, "id")
		if !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("esperado ErrNotFound, veio %v", err)
		}
	})
}

func TestCancel_DeQualquerEstado(t *testing.T) {
	for _, s := range []domain.Status{domain.StatusDraft, domain.StatusPublished, domain.StatusCancelled} {
		tr, err := New(&fakeStore{ev: domain.Event{Status: s}}).Cancel(context.Background(), "id")
		if err != nil || tr.Event.Status != domain.StatusCancelled {
			t.Errorf("de %s: err=%v", s, err)
		}
	}
}

func TestCreate_ValidaAntesDeGravar(t *testing.T) {
	_, err := New(&fakeStore{}).Create(context.Background(), domain.EventInput{Name: "  "})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Fields["name"] == "" {
		t.Fatalf("esperado ValidationError com name, veio %v", err)
	}
}
