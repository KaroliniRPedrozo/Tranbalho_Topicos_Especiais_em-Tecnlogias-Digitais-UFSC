// Package correlation cuida dos identificadores que amarram uma mesma
// requisicao entre varios servicos:
//
//   - X-Request-ID: correlation id gerado na borda (primeiro servico que recebe
//     a chamada) e repassado sem alteracao para todos os servicos seguintes.
//   - traceparent (W3C Trace Context): trace-id unico da requisicao + span-id de
//     cada salto. O trace-id atravessa as chamadas HTTP; cada servico cria o
//     seu span filho do span de quem chamou.
//
// Os dois aparecem em todas as linhas de log, entao um "grep" pelo request_id
// ou pelo trace_id mostra a requisicao inteira em todos os servicos.
package correlation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
)

const (
	HeaderRequestID   = "X-Request-ID"
	HeaderTraceparent = "traceparent"
	// HeaderTraceID devolve o trace-id na resposta so para facilitar a demo
	// (o cliente ve o id e pode procurar nos logs).
	HeaderTraceID = "X-Trace-ID"
)

type ctxKey int

const (
	requestIDKey ctxKey = iota
	traceKey
)

// TraceContext e o pedaco do W3C Trace Context que propagamos.
type TraceContext struct {
	TraceID      string // 32 hex
	SpanID       string // 16 hex: span deste servico
	ParentSpanID string // 16 hex: span de quem chamou (vazio na borda)
	Sampled      bool
}

// IsZero indica se nao ha trace no contexto.
func (t TraceContext) IsZero() bool { return t.TraceID == "" }

// Traceparent monta o header no formato "00-<trace-id>-<span-id>-<flags>".
func (t TraceContext) Traceparent() string {
	flags := "00"
	if t.Sampled {
		flags = "01"
	}
	return "00-" + t.TraceID + "-" + t.SpanID + "-" + flags
}

// Child cria um span filho dentro do mesmo trace.
func (t TraceContext) Child() TraceContext {
	return TraceContext{
		TraceID:      t.TraceID,
		SpanID:       randomHex(8),
		ParentSpanID: t.SpanID,
		Sampled:      t.Sampled,
	}
}

// NewTrace inicia um trace novo (usado na borda, quando ninguem mandou
// traceparent).
func NewTrace() TraceContext {
	return TraceContext{TraceID: randomHex(16), SpanID: randomHex(8), Sampled: true}
}

var traceparentRe = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)

// ParseTraceparent valida e le o header traceparent. Ids todos zero sao
// invalidos pela especificacao.
func ParseTraceparent(h string) (TraceContext, bool) {
	m := traceparentRe.FindStringSubmatch(strings.TrimSpace(strings.ToLower(h)))
	if m == nil {
		return TraceContext{}, false
	}
	if m[1] == strings.Repeat("0", 32) || m[2] == strings.Repeat("0", 16) {
		return TraceContext{}, false
	}
	return TraceContext{TraceID: m[1], SpanID: m[2], Sampled: m[3] == "01"}, true
}

// requestIDRe limita o que aceitamos de fora: evita log injection e ids
// gigantes vindos do cliente.
var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9._\-]{1,64}$`)

// ValidRequestID diz se um X-Request-ID recebido pode ser reaproveitado.
func ValidRequestID(id string) bool { return requestIDRe.MatchString(id) }

// NewRequestID gera um id aleatorio de 24 caracteres hexadecimais.
func NewRequestID() string { return randomHex(12) }

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

func RequestIDFrom(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey).(string); ok {
		return id
	}
	return ""
}

func WithTrace(ctx context.Context, t TraceContext) context.Context {
	return context.WithValue(ctx, traceKey, t)
}

func TraceFrom(ctx context.Context) TraceContext {
	if t, ok := ctx.Value(traceKey).(TraceContext); ok {
		return t
	}
	return TraceContext{}
}

// Middleware e o ponto de entrada (borda) de cada servico:
//   - reaproveita o X-Request-ID recebido (se valido) ou gera um novo;
//   - continua o trace recebido em traceparent (criando um span filho) ou
//     inicia um trace novo;
//   - devolve X-Request-ID e X-Trace-ID na resposta.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderRequestID)
		if !ValidRequestID(id) {
			id = NewRequestID()
		}

		var tc TraceContext
		if parent, ok := ParseTraceparent(r.Header.Get(HeaderTraceparent)); ok {
			tc = parent.Child()
		} else {
			tc = NewTrace()
		}

		w.Header().Set(HeaderRequestID, id)
		w.Header().Set(HeaderTraceID, tc.TraceID)

		ctx := WithTrace(WithRequestID(r.Context(), id), tc)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Inject copia request id e trace do contexto para uma requisicao de saida.
// O traceparent enviado leva o span atual como pai: o servico chamado cria o
// proprio span filho dele. Use em TODA chamada HTTP de saida.
func Inject(ctx context.Context, req *http.Request) {
	if id := RequestIDFrom(ctx); id != "" {
		req.Header.Set(HeaderRequestID, id)
	}
	if tc := TraceFrom(ctx); !tc.IsZero() {
		req.Header.Set(HeaderTraceparent, tc.Traceparent())
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand praticamente nunca falha; se falhar, ainda devolvemos
		// algo valido em vez de derrubar a requisicao.
		return strings.Repeat("1", n*2)
	}
	return hex.EncodeToString(b)
}
