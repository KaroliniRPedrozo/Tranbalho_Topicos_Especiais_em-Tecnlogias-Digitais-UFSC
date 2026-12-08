package authjwt

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var testCfg = Config{
	SigningKey: []byte("chave-de-teste-com-pelo-menos-32-bytes!!"),
	Issuer:     "auth-service",
	Audience:   "events-service",
}

func mustIssuer(t *testing.T, cfg Config, ttl time.Duration) *Issuer {
	t.Helper()
	i, err := NewIssuer(cfg, ttl)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func mustVerifier(t *testing.T) *Verifier {
	t.Helper()
	v, err := NewVerifier(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestIssueEVerify(t *testing.T) {
	tok, exp, err := mustIssuer(t, testCfg, 5*time.Minute).Issue("tickets-service", []string{"events:read"})
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) <= 0 {
		t.Fatal("expiracao no passado")
	}
	c, err := mustVerifier(t).Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	if c.ClientID() != "tickets-service" || !c.HasScope("events:read") || c.HasScope("events:write") {
		t.Fatalf("claims inesperadas: %+v", c)
	}
}

func TestVerify_Rejeicoes(t *testing.T) {
	v := mustVerifier(t)
	good, _, _ := mustIssuer(t, testCfg, time.Minute).Issue("x", []string{"events:read"})

	// Token expirado (TTL negativo nao e aceito pelo Issuer; forjamos o now).
	old := mustIssuer(t, testCfg, time.Minute)
	old.now = func() time.Time { return time.Now().Add(-10 * time.Minute) }
	expired, _, _ := old.Issue("x", []string{"events:read"})

	// Outra chave.
	otherKey := testCfg
	otherKey.SigningKey = []byte("outra-chave-com-pelo-menos-32-bytes-aqui!")
	wrongSig, _, _ := mustIssuer(t, otherKey, time.Minute).Issue("x", nil)

	// Outra audiencia.
	otherAud := testCfg
	otherAud.Audience = "payments-service"
	wrongAud, _, _ := mustIssuer(t, otherAud, time.Minute).Issue("x", nil)

	// alg:none: cabecalho e payload validos, sem assinatura.
	parts := strings.Split(good, ".")
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	algNone := noneHeader + "." + parts[1] + "."

	// HS512 com a mesma chave: algoritmo diferente do imposto.
	hs512, _ := jwt.NewWithClaims(jwt.SigningMethodHS512, Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: testCfg.Issuer, Subject: "x", Audience: jwt.ClaimStrings{testCfg.Audience},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		},
	}).SignedString(testCfg.SigningKey)

	casos := map[string]struct {
		tok  string
		want error
	}{
		"expirado":    {expired, ErrExpiredToken},
		"assinatura":  {wrongSig, ErrInvalidToken},
		"audiencia":   {wrongAud, ErrInvalidToken},
		"alg none":    {algNone, ErrInvalidToken},
		"alg trocado": {hs512, ErrInvalidToken},
		"lixo":        {"abc.def.ghi", ErrInvalidToken},
	}
	for nome, c := range casos {
		if _, err := v.Verify(c.tok); !errors.Is(err, c.want) {
			t.Errorf("%s: esperado %v, veio %v", nome, c.want, err)
		}
	}
}

func TestNewIssuer_ChaveCurta(t *testing.T) {
	cfg := testCfg
	cfg.SigningKey = []byte("curta")
	if _, err := NewIssuer(cfg, time.Minute); err == nil {
		t.Fatal("chave curta deveria ser recusada")
	}
}

func TestRequire_401x403(t *testing.T) {
	v := mustVerifier(t)
	iss := mustIssuer(t, testCfg, time.Minute)
	reader, _, _ := iss.Issue("tickets-service", []string{"events:read"})
	other, _, _ := iss.Issue("reports-service", []string{"reports:read"})

	var gotErr error
	h := v.Require("events:read", func(w http.ResponseWriter, r *http.Request, status int, err error) {
		gotErr = err
		w.WriteHeader(status)
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := ClaimsFrom(r.Context())
		w.Header().Set("X-Client", c.ClientID())
	}))

	casos := []struct {
		nome, auth string
		status     int
		err        error
	}{
		{"sem header", "", 401, ErrMissingToken},
		{"esquema errado", "Basic abc", 401, ErrMissingToken},
		{"token invalido", "Bearer abc.def.ghi", 401, ErrInvalidToken},
		{"sem escopo", "Bearer " + other, 403, ErrInsufficientScope},
		{"ok", "Bearer " + reader, 200, nil},
	}
	for _, c := range casos {
		gotErr = nil
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, esperado %d", c.nome, rec.Code, c.status)
		}
		if c.err != nil && !errors.Is(gotErr, c.err) {
			t.Errorf("%s: erro %v, esperado %v", c.nome, gotErr, c.err)
		}
		if c.status == 401 && rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: 401 sem WWW-Authenticate", c.nome)
		}
		if c.status == 200 && rec.Header().Get("X-Client") != "tickets-service" {
			t.Errorf("%s: claims nao chegaram ao handler", c.nome)
		}
	}
}
