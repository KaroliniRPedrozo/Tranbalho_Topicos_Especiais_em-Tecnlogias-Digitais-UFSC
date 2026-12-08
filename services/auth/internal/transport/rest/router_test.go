package rest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/authjwt"
	"github.com/KaroliniRPedrozo/ticketing/pkg/logging"
	"github.com/KaroliniRPedrozo/ticketing/pkg/ratelimit"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/credentials"
	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/token"
)

var jwtCfg = authjwt.Config{
	SigningKey: []byte("chave-de-teste-com-pelo-menos-32-bytes!!"),
	Issuer:     "auth-service",
	Audience:   "events-service",
}

func newRouter(t *testing.T, limiter *ratelimit.Limiter) http.Handler {
	t.Helper()
	reg, err := credentials.Load("tickets-service=events:read;reports-service=reports:read",
		func(k string) (string, bool) {
			return map[string]string{
				"CLIENT_SECRET_TICKETS_SERVICE": "segredo-do-tickets-123",
				"CLIENT_SECRET_REPORTS_SERVICE": "segredo-do-reports-123",
			}[k], true
		})
	if err != nil {
		t.Fatal(err)
	}
	iss, err := authjwt.NewIssuer(jwtCfg, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter(Deps{
		Logger:  logging.New("auth-test", "test", "error"),
		Tokens:  token.NewService(reg, iss),
		Limiter: limiter,
	})
}

func post(h http.Handler, form url.Values, basicUser, basicPass string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basicUser != "" {
		req.SetBasicAuth(basicUser, basicPass)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestToken_EmiteJWTVerificavelComEscopo(t *testing.T) {
	h := newRouter(t, nil)
	rec := post(h, url.Values{"grant_type": {"client_credentials"}}, "tickets-service", "segredo-do-tickets-123")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("resposta de token deve ter Cache-Control: no-store")
	}

	var body tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.TokenType != "Bearer" || body.ExpiresIn <= 0 || body.Scope != "events:read" {
		t.Fatalf("resposta inesperada: %+v", body)
	}

	v, _ := authjwt.NewVerifier(jwtCfg)
	claims, err := v.Verify(body.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if claims.ClientID() != "tickets-service" || !claims.HasScope("events:read") {
		t.Fatalf("claims erradas: %+v", claims)
	}
}

func TestToken_CredenciaisNoFormulario(t *testing.T) {
	h := newRouter(t, nil)
	rec := post(h, url.Values{
		"grant_type": {"client_credentials"}, "client_id": {"reports-service"},
		"client_secret": {"segredo-do-reports-123"},
	}, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestToken_Erros(t *testing.T) {
	h := newRouter(t, nil)
	cc := url.Values{"grant_type": {"client_credentials"}}
	casos := []struct {
		nome       string
		form       url.Values
		user, pass string
		status     int
		code       string
	}{
		{"segredo errado", cc, "tickets-service", "errado", 401, "invalid_client"},
		{"cliente inexistente", cc, "hacker", "segredo-do-tickets-123", 401, "invalid_client"},
		{"grant errado", url.Values{"grant_type": {"password"}}, "tickets-service", "segredo-do-tickets-123", 400, "unsupported_grant_type"},
		{"sem credencial", cc, "", "", 400, "invalid_request"},
		{"escopo nao permitido", url.Values{"grant_type": {"client_credentials"}, "scope": {"events:write"}},
			"tickets-service", "segredo-do-tickets-123", 400, "invalid_scope"},
	}
	for _, c := range casos {
		rec := post(h, c.form, c.user, c.pass)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != c.status || body["error"] != c.code {
			t.Errorf("%s: %d %q, esperado %d %q", c.nome, rec.Code, body["error"], c.status, c.code)
		}
		if body["request_id"] == "" {
			t.Errorf("%s: erro sem request_id", c.nome)
		}
	}
}

func TestToken_RateLimit(t *testing.T) {
	h := newRouter(t, ratelimit.New(0.01, 2))
	cc := url.Values{"grant_type": {"client_credentials"}}
	var last int
	for i := 0; i < 3; i++ {
		last = post(h, cc, "tickets-service", "errado").Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("3a tentativa deveria ser 429, veio %d", last)
	}
}
