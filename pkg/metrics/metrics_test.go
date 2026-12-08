package metrics

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func scrape(t *testing.T, reg *Registry) string {
	t.Helper()
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	b, _ := io.ReadAll(rec.Body)
	return string(b)
}

func TestExposicao(t *testing.T) {
	reg := NewRegistry()
	c := reg.Counter("reqs_total", "Total.", "route")
	g := reg.Gauge("cb_state", "Estado.", "target")
	h := reg.Histogram("lat_seconds", "Lat.", []float64{0.1, 1}, "route")

	c.Inc("/a")
	c.Add(2, "/a")
	g.Set(2, "viacep")
	h.Observe(0.05, "/a")
	h.Observe(0.5, "/a")
	h.Observe(3, "/a")

	out := scrape(t, reg)
	for _, want := range []string{
		"# TYPE reqs_total counter",
		`reqs_total{route="/a"} 3`,
		`cb_state{target="viacep"} 2`,
		`lat_seconds_bucket{route="/a",le="0.1"} 1`,
		`lat_seconds_bucket{route="/a",le="1"} 2`,
		`lat_seconds_bucket{route="/a",le="+Inf"} 3`,
		`lat_seconds_count{route="/a"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("faltou %q em:\n%s", want, out)
		}
	}
}

func TestTetoDeCardinalidade(t *testing.T) {
	reg := NewRegistry()
	c := reg.Counter("x_total", "x", "id")
	for i := 0; i < MaxSeries+50; i++ {
		c.Inc(fmt.Sprint(i)) // simulando o erro de usar id como label
	}
	out := scrape(t, reg)
	linhas := strings.Count(out, "x_total{")
	if linhas > MaxSeries+1 {
		t.Fatalf("passou do teto: %d series", linhas)
	}
	if !strings.Contains(out, `x_total{id="overflow"} 50`) {
		t.Fatalf("excedente deveria cair em overflow:\n%s", out[len(out)-200:])
	}
}

func TestHTTPMiddleware_UsaPadraoDaRota(t *testing.T) {
	reg := NewRegistry()
	m := NewHTTPMetrics(reg)
	h := m.Middleware(func(*http.Request) string { return "/api/v1/events/{id}" })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))

	for _, id := range []string{"a", "b", "c"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/events/"+id, nil))
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("INVENTADO", "/x", nil))

	out := scrape(t, reg)
	if !strings.Contains(out, `http_requests_total{method="GET",route="/api/v1/events/{id}",status="404"} 3`) {
		t.Fatalf("ids diferentes deveriam cair na mesma serie:\n%s", out)
	}
	if !strings.Contains(out, `method="OTHER"`) {
		t.Fatal("metodo desconhecido deveria virar OTHER")
	}
}
