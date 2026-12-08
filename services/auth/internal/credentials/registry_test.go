package credentials

import (
	"errors"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadEAuthenticate(t *testing.T) {
	r, err := Load("tickets-service=events:read; reports-service=reports:read,reports:write", env(map[string]string{
		"CLIENT_SECRET_TICKETS_SERVICE": "segredo-do-tickets-123",
		"CLIENT_SECRET_REPORTS_SERVICE": "segredo-do-reports-123",
	}))
	if err != nil {
		t.Fatal(err)
	}

	c, err := r.Authenticate("tickets-service", "segredo-do-tickets-123")
	if err != nil || !c.Allows("events:read") || c.Allows("reports:read") {
		t.Fatalf("autenticacao/escopos errados: %+v %v", c, err)
	}

	rep, _ := r.Authenticate("reports-service", "segredo-do-reports-123")
	if !rep.Allows("reports:write") {
		t.Fatal("escopos separados por virgula deveriam ser aceitos")
	}

	// Segredo errado e cliente inexistente: mesmo erro.
	if _, err := r.Authenticate("tickets-service", "errado"); !errors.Is(err, ErrInvalidClient) {
		t.Fatalf("segredo errado: %v", err)
	}
	if _, err := r.Authenticate("nao-existe", "qualquer-coisa-123"); !errors.Is(err, ErrInvalidClient) {
		t.Fatalf("cliente inexistente: %v", err)
	}
	// Segredo de um cliente nao vale para outro (identidade por chamador).
	if _, err := r.Authenticate("reports-service", "segredo-do-tickets-123"); !errors.Is(err, ErrInvalidClient) {
		t.Fatal("segredo de outro cliente nao pode autenticar")
	}
}

func TestLoad_Erros(t *testing.T) {
	casos := map[string]struct {
		spec string
		env  map[string]string
		msg  string
	}{
		"sem segredo":   {"tickets-service=events:read", nil, "CLIENT_SECRET_TICKETS_SERVICE"},
		"segredo curto": {"tickets-service=events:read", map[string]string{"CLIENT_SECRET_TICKETS_SERVICE": "123"}, "curto"},
		"sem escopo":    {"tickets-service=", nil, "sem escopos"},
		"formato":       {"tickets-service", nil, "entrada invalida"},
		"vazio":         {" ; ", nil, "nenhum cliente"},
	}
	for nome, c := range casos {
		if _, err := Load(c.spec, env(c.env)); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: esperado erro com %q, veio %v", nome, c.msg, err)
		}
	}
}
