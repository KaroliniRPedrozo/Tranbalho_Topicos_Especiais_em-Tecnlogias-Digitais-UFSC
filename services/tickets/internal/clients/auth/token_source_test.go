package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestToken_PedeUmaVezEUsaCache(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		user, pass, ok := r.BasicAuth()
		if !ok || user != "tickets-service" || pass != "segredo" || r.FormValue("grant_type") != "client_credentials" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"jwt-1","token_type":"Bearer","expires_in":300}`))
	}))
	defer srv.Close()

	ts := NewTokenSource(srv.URL, "tickets-service", "segredo", time.Second)
	for i := 0; i < 3; i++ {
		tok, err := ts.Token(context.Background())
		if err != nil || tok != "jwt-1" {
			t.Fatalf("tok=%q err=%v", tok, err)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("token deveria vir do cache, pediu %d vezes", n.Load())
	}

	ts.Invalidate()
	if _, err := ts.Token(context.Background()); err != nil || n.Load() != 2 {
		t.Fatalf("apos Invalidate deveria pedir de novo (n=%d, err=%v)", n.Load(), err)
	}
}

func TestToken_RenovaAntesDeVencer(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"jwt","expires_in":60}`))
	}))
	defer srv.Close()

	now := time.Now()
	ts := NewTokenSource(srv.URL, "c", "s", time.Second)
	ts.now = func() time.Time { return now }
	_, _ = ts.Token(context.Background())

	now = now.Add(45 * time.Second) // faltam 15s (< 30s de margem)
	_, _ = ts.Token(context.Background())
	if n.Load() != 2 {
		t.Fatalf("deveria renovar perto do vencimento, pediu %d vezes", n.Load())
	}
}

func TestToken_CredencialRecusadaNaoRepete(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	_, err := NewTokenSource(srv.URL, "c", "errado", time.Second).Token(context.Background())
	if !errors.Is(err, ErrRejected) || n.Load() != 1 {
		t.Fatalf("401 do auth nao deve ser re-tentado: n=%d err=%v", n.Load(), err)
	}
}
