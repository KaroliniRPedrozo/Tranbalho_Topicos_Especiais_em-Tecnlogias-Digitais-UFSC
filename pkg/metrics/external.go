package metrics

// ExternalMetrics mede as chamadas de saida (outro servico ou API externa).
// target e o NOME do destino ("viacep", "events-service"), nunca a URL.
type ExternalMetrics struct {
	// external_requests_total{target,outcome}; outcome e um conjunto fechado:
	// success, business_error, infra_error, circuit_open, fallback_cache.
	Calls *Counter
	// external_request_duration_seconds{target}
	Duration *Histogram
	// external_retries_total{target}
	Retries *Counter
	// circuit_breaker_state{target}: 0=fechado, 1=meio-aberto, 2=aberto.
	BreakerState *Gauge
}

func NewExternalMetrics(reg *Registry) *ExternalMetrics {
	return &ExternalMetrics{
		Calls: reg.Counter("external_requests_total",
			"Chamadas a servicos externos por resultado.", "target", "outcome"),
		Duration: reg.Histogram("external_request_duration_seconds",
			"Latencia das chamadas externas (incluindo retries) em segundos.", DefaultBuckets, "target"),
		Retries: reg.Counter("external_retries_total",
			"Novas tentativas feitas em chamadas externas.", "target"),
		BreakerState: reg.Gauge("circuit_breaker_state",
			"Estado do circuit breaker: 0=fechado, 1=meio-aberto, 2=aberto.", "target"),
	}
}
