package authjwt

import (
	"context"
	"net/http"
	"strings"
)

type ctxKey struct{}

// WithClaims guarda as claims validadas no contexto.
func WithClaims(ctx context.Context, c Claims) context.Context {
	return context.WithValue(ctx, ctxKey{}, c)
}

// ClaimsFrom recupera as claims (ok=false se a rota nao for protegida).
func ClaimsFrom(ctx context.Context) (Claims, bool) {
	c, ok := ctx.Value(ctxKey{}).(Claims)
	return c, ok
}

// ErrorWriter escreve a resposta de erro no formato do servico.
// status e 401 ou 403; err e um dos erros sentinela deste pacote.
type ErrorWriter func(w http.ResponseWriter, r *http.Request, status int, err error)

// Require devolve um middleware que exige token valido COM o escopo pedido.
//
//	sem token / token invalido / expirado -> 401 + WWW-Authenticate
//	token valido mas sem o escopo          -> 403
func (v *Verifier) Require(scope string, writeErr ErrorWriter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := bearer(r)
			if !ok {
				w.Header().Set("WWW-Authenticate", `Bearer realm="ticketing"`)
				writeErr(w, r, http.StatusUnauthorized, ErrMissingToken)
				return
			}

			claims, err := v.Verify(raw)
			if err != nil {
				w.Header().Set("WWW-Authenticate", `Bearer realm="ticketing", error="invalid_token"`)
				// Expirado e invalido sao 401; quem escreve a resposta usa
				// errors.Is para mandar a mensagem certa ao cliente.
				writeErr(w, r, http.StatusUnauthorized, err)
				return
			}

			if !claims.HasScope(scope) {
				w.Header().Set("WWW-Authenticate",
					`Bearer realm="ticketing", error="insufficient_scope", scope="`+scope+`"`)
				writeErr(w, r, http.StatusForbidden, ErrInsufficientScope)
				return
			}

			next.ServeHTTP(w, r.WithContext(WithClaims(r.Context(), claims)))
		})
	}
}

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	tok := strings.TrimSpace(h[len(prefix):])
	return tok, tok != ""
}
