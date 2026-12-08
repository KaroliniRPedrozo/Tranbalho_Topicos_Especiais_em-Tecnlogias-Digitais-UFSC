// Package metrics expoe metricas no formato texto do Prometheus
// (GET /metrics), sem dependencias externas.
//
// Cuidado com cardinalidade: cada combinacao de valores de label vira uma
// serie separada. Por isso:
//   - labels so recebem valores de conjunto pequeno e fechado (metodo HTTP,
//     PADRAO da rota como "/api/v1/events/{id}", status, nome do alvo);
//   - NUNCA id de evento/aluno, CEP, timestamp ou URL crua;
//   - cada metrica tem um teto de series (MaxSeries). Passou do teto, os
//     valores novos caem na serie "overflow" em vez de criar series novas.
package metrics

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// MaxSeries e o teto de series por metrica.
const MaxSeries = 200

const overflow = "overflow"

// DefaultBuckets cobre de 5ms a 10s, bom para latencia HTTP.
var DefaultBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type kind string

const (
	counterKind   kind = "counter"
	gaugeKind     kind = "gauge"
	histogramKind kind = "histogram"
)

type series struct {
	labels  []string
	value   float64  // counter/gauge
	buckets []uint64 // histogram (acumulado so na exposicao)
	sum     float64
	count   uint64
}

type metric struct {
	name    string
	help    string
	kind    kind
	labels  []string
	buckets []float64

	mu     sync.Mutex
	series map[string]*series
}

// Registry guarda as metricas de um servico.
type Registry struct {
	mu      sync.Mutex
	metrics []*metric
	names   map[string]bool
}

func NewRegistry() *Registry { return &Registry{names: map[string]bool{}} }

func (r *Registry) add(m *metric) *metric {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.names[m.name] {
		panic("metrica registrada duas vezes: " + m.name)
	}
	r.names[m.name] = true
	m.series = map[string]*series{}
	r.metrics = append(r.metrics, m)
	return m
}

// Counter: valor que so cresce (ex: total de requisicoes).
type Counter struct{ m *metric }

// Gauge: valor que sobe e desce (ex: estado do circuit breaker).
type Gauge struct{ m *metric }

// Histogram: distribuicao (ex: latencia), exposta em buckets.
type Histogram struct{ m *metric }

func (r *Registry) Counter(name, help string, labels ...string) *Counter {
	return &Counter{r.add(&metric{name: name, help: help, kind: counterKind, labels: labels})}
}

func (r *Registry) Gauge(name, help string, labels ...string) *Gauge {
	return &Gauge{r.add(&metric{name: name, help: help, kind: gaugeKind, labels: labels})}
}

func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) *Histogram {
	if len(buckets) == 0 {
		buckets = DefaultBuckets
	}
	b := append([]float64(nil), buckets...)
	sort.Float64s(b)
	return &Histogram{r.add(&metric{name: name, help: help, kind: histogramKind, labels: labels, buckets: b})}
}

func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }

func (c *Counter) Add(v float64, labelValues ...string) {
	if v < 0 {
		return // counter nunca diminui
	}
	c.m.with(labelValues, func(s *series) { s.value += v })
}

func (g *Gauge) Set(v float64, labelValues ...string) {
	g.m.with(labelValues, func(s *series) { s.value = v })
}

func (h *Histogram) Observe(v float64, labelValues ...string) {
	h.m.with(labelValues, func(s *series) {
		if s.buckets == nil {
			s.buckets = make([]uint64, len(h.m.buckets))
		}
		for i, ub := range h.m.buckets {
			if v <= ub {
				s.buckets[i]++
				break
			}
		}
		s.sum += v
		s.count++
	})
}

// with acha (ou cria) a serie e aplica fn sob o lock da metrica.
func (m *metric) with(values []string, fn func(*series)) {
	if len(values) != len(m.labels) {
		panic(fmt.Sprintf("metrica %s espera %d labels, recebeu %d", m.name, len(m.labels), len(values)))
	}
	key := strings.Join(values, "\xff")

	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.series[key]
	if !ok {
		if len(m.series) >= MaxSeries {
			// Protecao contra explosao de cardinalidade.
			values = make([]string, len(m.labels))
			for i := range values {
				values[i] = overflow
			}
			key = strings.Join(values, "\xff")
			s = m.series[key]
		}
		if s == nil {
			s = &series{labels: append([]string(nil), values...)}
			m.series[key] = s
		}
	}
	fn(s)
}

// Handler devolve o endpoint /metrics.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		r.mu.Lock()
		ms := append([]*metric(nil), r.metrics...)
		r.mu.Unlock()
		var sb strings.Builder
		for _, m := range ms {
			m.write(&sb)
		}
		if _, err := w.Write([]byte(sb.String())); err != nil {
			// Normalmente o coletor desconectou no meio; nada a refazer.
			slog.Default().Debug("falha ao escrever /metrics", slog.String("erro", err.Error()))
		}
	})
}

func (m *metric) write(sb *strings.Builder) {
	m.mu.Lock()
	defer m.mu.Unlock()

	fmt.Fprintf(sb, "# HELP %s %s\n# TYPE %s %s\n", m.name, m.help, m.name, m.kind)

	keys := make([]string, 0, len(m.series))
	for k := range m.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		s := m.series[k]
		if m.kind != histogramKind {
			fmt.Fprintf(sb, "%s%s %s\n", m.name, labelString(m.labels, s.labels, "", ""), fmtFloat(s.value))
			continue
		}
		var cum uint64
		for i, ub := range m.buckets {
			if s.buckets != nil {
				cum += s.buckets[i]
			}
			fmt.Fprintf(sb, "%s_bucket%s %d\n", m.name, labelString(m.labels, s.labels, "le", fmtFloat(ub)), cum)
		}
		fmt.Fprintf(sb, "%s_bucket%s %d\n", m.name, labelString(m.labels, s.labels, "le", "+Inf"), s.count)
		fmt.Fprintf(sb, "%s_sum%s %s\n", m.name, labelString(m.labels, s.labels, "", ""), fmtFloat(s.sum))
		fmt.Fprintf(sb, "%s_count%s %d\n", m.name, labelString(m.labels, s.labels, "", ""), s.count)
	}
}

func labelString(names, values []string, extraName, extraValue string) string {
	if len(names) == 0 && extraName == "" {
		return ""
	}
	parts := make([]string, 0, len(names)+1)
	for i, n := range names {
		parts = append(parts, n+`="`+escape(values[i])+`"`)
	}
	if extraName != "" {
		parts = append(parts, extraName+`="`+extraValue+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func escape(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

func fmtFloat(v float64) string {
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
