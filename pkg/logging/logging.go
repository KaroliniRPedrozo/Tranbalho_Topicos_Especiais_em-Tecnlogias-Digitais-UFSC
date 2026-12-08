// Package logging padroniza o log estruturado (JSON via log/slog) dos
// servicos novos. Toda linha de requisicao leva request_id e trace_id, que
// sao os mesmos em todos os servicos tocados pela mesma requisicao.
package logging

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
)

type ctxKey struct{}

// New devolve um logger JSON em stdout com service e env fixos.
func New(service, env, level string) *slog.Logger {
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: ParseLevel(level),
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				a.Key = "timestamp"
			}
			return a
		},
	})
	return slog.New(h).With(slog.String("service", service), slog.String("env", env))
}

// ParseLevel converte debug/info/warn/error; desconhecido vira info.
func ParseLevel(level string) slog.Level {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// WithLogger guarda o logger da requisicao no contexto.
func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// From devolve o logger da requisicao (com request_id/trace_id) ou o padrao.
func From(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok && l != nil {
		return l
	}
	return slog.Default()
}

// Correlated devolve base enriquecido com os ids de correlacao do contexto.
func Correlated(ctx context.Context, base *slog.Logger) *slog.Logger {
	tc := correlation.TraceFrom(ctx)
	return base.With(
		slog.String("request_id", correlation.RequestIDFrom(ctx)),
		slog.String("trace_id", tc.TraceID),
		slog.String("span_id", tc.SpanID),
		slog.String("parent_span_id", tc.ParentSpanID),
	)
}

// AccessLog coloca o logger correlacionado no contexto e escreve uma linha
// por requisicao. Deve rodar DEPOIS de correlation.Middleware. route devolve
// o padrao da rota (para agrupar no log sem precisar do path cru).
func AccessLog(base *slog.Logger, route func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			l := Correlated(r.Context(), base).With(
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
			)
			rec := &recorder{ResponseWriter: w}
			next.ServeHTTP(rec, r.WithContext(WithLogger(r.Context(), l)))

			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			attrs := []any{
				slog.String("route", route(r)),
				slog.Int("status", status),
				slog.Int("bytes", rec.bytes),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
				slog.String("remote_addr", r.RemoteAddr),
			}
			switch {
			case status >= 500:
				l.Error("requisicao concluida", attrs...)
			case status >= 400:
				l.Warn("requisicao concluida", attrs...)
			default:
				l.Info("requisicao concluida", attrs...)
			}
		})
	}
}

type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}
