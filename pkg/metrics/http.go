package metrics

import (
	"net/http"
	"strconv"
	"time"
)

// HTTPMetrics agrupa as metricas basicas de um servidor HTTP.
type HTTPMetrics struct {
	Requests *Counter
	Duration *Histogram
}

// NewHTTPMetrics registra:
//   - http_requests_total{method,route,status}
//   - http_request_duration_seconds{method,route}
func NewHTTPMetrics(reg *Registry) *HTTPMetrics {
	return &HTTPMetrics{
		Requests: reg.Counter("http_requests_total",
			"Total de requisicoes HTTP recebidas.", "method", "route", "status"),
		Duration: reg.Histogram("http_request_duration_seconds",
			"Latencia das requisicoes HTTP em segundos.", DefaultBuckets, "method", "route"),
	}
}

// Middleware mede cada requisicao. route deve devolver o PADRAO da rota
// (ex: "/api/v1/events/{id}"), nunca o path cru, senao cada id vira uma
// serie nova. E chamado DEPOIS do handler, quando o roteador ja casou a rota.
func (m *HTTPMetrics) Middleware(route func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(rec, r)

			rt := route(r)
			if rt == "" {
				rt = "unmatched"
			}
			method := normalizeMethod(r.Method)
			m.Requests.Inc(method, rt, strconv.Itoa(rec.statusCode()))
			m.Duration.Observe(time.Since(start).Seconds(), method, rt)
		})
	}
}

// normalizeMethod limita o label a metodos conhecidos (um cliente poderia
// mandar metodos inventados para criar series).
func normalizeMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodHead, http.MethodOptions:
		return m
	}
	return "OTHER"
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) statusCode() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}
