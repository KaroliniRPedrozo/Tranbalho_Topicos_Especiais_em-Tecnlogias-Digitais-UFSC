package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLimiter_RajadaERecarga(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(1, 3) // 1 req/s, rajada de 3
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("ip"); !ok {
			t.Fatalf("requisicao %d da rajada deveria passar", i+1)
		}
	}
	ok, wait := l.Allow("ip")
	if ok || wait <= 0 || wait > time.Second {
		t.Fatalf("4a deveria ser barrada com espera ate 1s: ok=%v wait=%s", ok, wait)
	}

	// Outra chave tem bucket proprio.
	if ok, _ := l.Allow("outro-ip"); !ok {
		t.Fatal("chaves diferentes nao compartilham limite")
	}

	now = now.Add(time.Second)
	if ok, _ := l.Allow("ip"); !ok {
		t.Fatal("depois de 1s deveria ter recarregado 1 ficha")
	}
}

func TestMiddleware_Responde429ComRetryAfter(t *testing.T) {
	l := New(0.5, 1)
	h := Middleware(l, ClientIP, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("primeira deveria passar, veio %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("segunda deveria ser 429 com Retry-After, veio %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}
