package token

import (
	"errors"
	"testing"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/credentials"
)

type fakeAuth struct{ client credentials.Client }

func (f fakeAuth) Authenticate(id, secret string) (credentials.Client, error) {
	if id != f.client.ID || secret != "ok" {
		return credentials.Client{}, credentials.ErrInvalidClient
	}
	return f.client, nil
}

type fakeSigner struct{ scopes []string }

func (f *fakeSigner) Issue(_ string, scopes []string) (string, time.Time, error) {
	f.scopes = scopes
	return "jwt", time.Now().Add(time.Minute), nil
}

func TestClientCredentials(t *testing.T) {
	auth := fakeAuth{credentials.Client{ID: "tickets-service", Scopes: []string{"events:read", "tickets:write"}}}

	t.Run("sem scope pedido recebe todos os permitidos", func(t *testing.T) {
		s := &fakeSigner{}
		tok, err := NewService(auth, s).ClientCredentials("tickets-service", "ok", "")
		if err != nil || len(s.scopes) != 2 || tok.AccessToken != "jwt" {
			t.Fatalf("err=%v scopes=%v", err, s.scopes)
		}
	})

	t.Run("pede subconjunto (menor privilegio)", func(t *testing.T) {
		s := &fakeSigner{}
		_, err := NewService(auth, s).ClientCredentials("tickets-service", "ok", "events:read")
		if err != nil || len(s.scopes) != 1 || s.scopes[0] != "events:read" {
			t.Fatalf("err=%v scopes=%v", err, s.scopes)
		}
	})

	t.Run("escopo nao permitido", func(t *testing.T) {
		_, err := NewService(auth, &fakeSigner{}).ClientCredentials("tickets-service", "ok", "events:write")
		if !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("esperado ErrInvalidScope, veio %v", err)
		}
	})

	t.Run("credencial invalida", func(t *testing.T) {
		_, err := NewService(auth, &fakeSigner{}).ClientCredentials("tickets-service", "errado", "")
		if !errors.Is(err, credentials.ErrInvalidClient) {
			t.Fatalf("esperado ErrInvalidClient, veio %v", err)
		}
	})
}
