// Package service tem a logica de negocio do events-service: orquestra o
// repositorio e as regras do dominio. O handler HTTP so traduz HTTP <-> chamada
// de servico; o repositorio so fala SQL.
package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/domain"
)

// EventStore e o acesso a dados de que o servico precisa. Declarada aqui (no
// consumidor): o Postgres de verdade e o fake dos testes a satisfazem.
type EventStore interface {
	Create(ctx context.Context, in domain.EventInput) (domain.Event, error)
	GetByID(ctx context.Context, id string) (domain.Event, error)
	List(ctx context.Context, f domain.ListFilter) (domain.Page, error)
	Update(ctx context.Context, id string, in domain.EventInput) (domain.Event, error)
	UpdateStatus(ctx context.Context, id string, status domain.Status) (domain.Event, error)
	Delete(ctx context.Context, id string) error
}

// EventService aplica as regras de negocio sobre o repositorio.
type EventService struct {
	store EventStore
}

func New(store EventStore) *EventService {
	return &EventService{store: store}
}

// Create normaliza e valida antes de gravar (erro de validacao vira
// *domain.ValidationError, que o handler responde com 422).
func (s *EventService) Create(ctx context.Context, in domain.EventInput) (domain.Event, error) {
	in.Normalize()
	if err := in.Validate(); err != nil {
		return domain.Event{}, err
	}
	return s.store.Create(ctx, in)
}

func (s *EventService) Get(ctx context.Context, id string) (domain.Event, error) {
	return s.store.GetByID(ctx, id)
}

func (s *EventService) List(ctx context.Context, f domain.ListFilter) (domain.Page, error) {
	return s.store.List(ctx, f)
}

func (s *EventService) Update(ctx context.Context, id string, in domain.EventInput) (domain.Event, error) {
	in.Normalize()
	if err := in.Validate(); err != nil {
		return domain.Event{}, err
	}
	return s.store.Update(ctx, id, in)
}

func (s *EventService) Delete(ctx context.Context, id string) error {
	return s.store.Delete(ctx, id)
}

// Transition e o resultado de publicar/cancelar: o evento novo e o status
// de onde ele saiu (para o log).
type Transition struct {
	Event domain.Event
	From  domain.Status
}

// Publish: draft -> published (so com data futura; publicar de novo e
// idempotente; cancelado nao volta).
func (s *EventService) Publish(ctx context.Context, id string) (Transition, error) {
	return s.transition(ctx, id, domain.StatusPublished)
}

// Cancel: qualquer estado -> cancelled.
func (s *EventService) Cancel(ctx context.Context, id string) (Transition, error) {
	return s.transition(ctx, id, domain.StatusCancelled)
}

func (s *EventService) transition(ctx context.Context, id string, target domain.Status) (Transition, error) {
	// 1. A regra depende do estado atual.
	current, err := s.store.GetByID(ctx, id)
	if err != nil {
		return Transition{}, err // ErrNotFound (negocio) ou erro de banco (infra)
	}

	// 2. O dominio decide se a transicao e permitida.
	var rule error
	switch target {
	case domain.StatusPublished:
		rule = current.CanPublish()
	case domain.StatusCancelled:
		rule = current.CanCancel()
	default:
		rule = fmt.Errorf("status de destino desconhecido: %s", target)
	}
	if rule != nil {
		// Todo veto do dominio sai como ErrInvalidTransition (o handler
		// responde 409), mantendo a mensagem especifica.
		if !errors.Is(rule, domain.ErrInvalidTransition) {
			rule = fmt.Errorf("%w: %v", domain.ErrInvalidTransition, rule)
		}
		return Transition{}, rule
	}

	// 3. Permitido: grava.
	ev, err := s.store.UpdateStatus(ctx, id, target)
	if err != nil {
		return Transition{}, err
	}
	return Transition{Event: ev, From: current.Status}, nil
}
