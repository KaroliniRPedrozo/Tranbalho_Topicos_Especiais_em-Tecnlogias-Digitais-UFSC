package rest

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/services/events/internal/observability"
)

// statusRecorder captura o status code para o log de acesso.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

// WriteHeader guarda o status antes de repassar a resposta.
func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Write conta os bytes enviados; sem WriteHeader previo, o status e 200.
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

// RequestID e a borda da correlacao: reaproveita o X-Request-ID recebido
// (se tiver formato seguro) ou gera um novo, e continua o trace W3C recebido
// em "traceparent" (ou inicia um). Os dois ids vao para o contexto, para os
// logs e para TODA chamada HTTP de saida (correlation.Inject).
func RequestID(next http.Handler) http.Handler {
	return correlation.Middleware(next)
}

// StructuredLogger coloca um logger ja enriquecido no contexto e emite uma
// linha JSON por requisicao concluida.
func StructuredLogger(base *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Marca o inicio para medir a duracao.
			start := time.Now()

			tc := correlation.TraceFrom(r.Context())
			reqLog := base.With(
				slog.String("request_id", observability.RequestIDFrom(r.Context())),
				slog.String("trace_id", tc.TraceID),
				slog.String("span_id", tc.SpanID),
				slog.String("parent_span_id", tc.ParentSpanID),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
			)
			ctx := observability.WithLogger(r.Context(), reqLog)

			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r.WithContext(ctx))

			if rec.status == 0 {
				rec.status = http.StatusOK
			}

			// Campos da linha de log de acesso.
			attrs := []any{
				slog.String("route", routePattern(r)),
				slog.Int("status", rec.status),
				slog.Int("bytes", rec.bytes),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
				slog.String("remote_addr", r.RemoteAddr),
				slog.String("user_agent", r.UserAgent()),
			}

			// O nivel do log depende do status: 5xx erro, 4xx aviso, resto info.
			switch {
			case rec.status >= 500:
				reqLog.Error("requisicao concluida", attrs...)
			case rec.status >= 400:
				reqLog.Warn("requisicao concluida", attrs...)
			default:
				reqLog.Info("requisicao concluida", attrs...)
			}
		})
	}
}

// Recoverer evita que um panic derrube o processo inteiro e devolve 500 no
// formato de erro padrao da API.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log := observability.LoggerFrom(r.Context())
				log.Error("panic recuperado", slog.Any("panic", rec))
				writeError(w, r, http.StatusInternalServerError, "internal_error", "erro interno inesperado", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// routePattern devolve o padrao da rota casada pelo chi
// (ex: "/api/v1/events/{id}"). Usado em log e metrica no lugar do path cru,
// para nao criar uma serie de metrica por id.
func routePattern(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil {
		if p := rc.RoutePattern(); p != "" {
			return p
		}
	}
	return "unmatched"
}
