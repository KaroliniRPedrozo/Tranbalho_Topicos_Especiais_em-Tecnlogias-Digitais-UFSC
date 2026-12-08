package correlation

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseTraceparent(t *testing.T) {
	valid := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	tc, ok := ParseTraceparent(valid)
	if !ok || tc.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || tc.SpanID != "00f067aa0ba902b7" || !tc.Sampled {
		t.Fatalf("parse invalido: %+v %v", tc, ok)
	}
	if tc.Traceparent() != valid {
		t.Fatalf("round trip: %s", tc.Traceparent())
	}

	for _, bad := range []string{
		"",
		"lixo",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01", // trace zero
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01", // span zero
		"00-4bf92f3577b34da6a3ce929d0e0e473-00f067aa0ba902b7-01",  // curto
	} {
		if _, ok := ParseTraceparent(bad); ok {
			t.Errorf("deveria rejeitar %q", bad)
		}
	}
}

func TestMiddleware_ContinuaTraceERequestID(t *testing.T) {
	var got TraceContext
	var gotID string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = TraceFrom(r.Context())
		gotID = RequestIDFrom(r.Context())
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, "req-123")
	req.Header.Set(HeaderTraceparent, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if gotID != "req-123" || rec.Header().Get(HeaderRequestID) != "req-123" {
		t.Fatalf("request id nao foi reaproveitado: %q", gotID)
	}
	if got.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace id deveria continuar o recebido: %s", got.TraceID)
	}
	if got.ParentSpanID != "00f067aa0ba902b7" || got.SpanID == got.ParentSpanID {
		t.Fatalf("deveria criar span filho: %+v", got)
	}
}

func TestMiddleware_GeraIdsNaBorda(t *testing.T) {
	var got TraceContext
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = TraceFrom(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, "tem espaco e \n quebra") // invalido: e trocado
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	id := rec.Header().Get(HeaderRequestID)
	if !ValidRequestID(id) || id == "tem espaco e \n quebra" {
		t.Fatalf("deveria gerar id novo, veio %q", id)
	}
	if got.IsZero() || got.ParentSpanID != "" {
		t.Fatalf("deveria iniciar trace novo: %+v", got)
	}
}

func TestInject_PropagaParaChamadaDeSaida(t *testing.T) {
	tc := NewTrace()
	ctx := WithTrace(WithRequestID(context.Background(), "abc"), tc)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://x", nil)
	Inject(ctx, req)

	if req.Header.Get(HeaderRequestID) != "abc" {
		t.Fatal("X-Request-ID nao propagado")
	}
	parsed, ok := ParseTraceparent(req.Header.Get(HeaderTraceparent))
	if !ok || parsed.TraceID != tc.TraceID || parsed.SpanID != tc.SpanID {
		t.Fatalf("traceparent nao propagado: %q", req.Header.Get(HeaderTraceparent))
	}
}
