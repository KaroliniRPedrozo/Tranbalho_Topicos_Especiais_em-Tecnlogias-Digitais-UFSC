// Package ratelimit implementa um token bucket por chave (normalmente o IP do
// cliente). Simples de proposito: serve para proteger endpoints sensiveis a
// abuso (emissao de token, compra, chamada a API externa) de um unico
// processo. Com varias replicas o limite teria de ir para um store
// compartilhado (ex: Redis).
package ratelimit

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// Limiter guarda um bucket por chave. Cada bucket enche Rate fichas por
// segundo ate Burst; cada requisicao gasta uma ficha.
type Limiter struct {
	rate  float64
	burst float64
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	// maxKeys evita que um atacante trocando de IP encha a memoria.
	maxKeys int
}

// New cria um limiter. rate em requisicoes/segundo, burst = rajada maxima.
func New(rate float64, burst int) *Limiter {
	if rate <= 0 {
		rate = 1
	}
	if burst <= 0 {
		burst = 1
	}
	return &Limiter{
		rate: rate, burst: float64(burst), now: time.Now,
		buckets: make(map[string]*bucket), maxKeys: 10000,
	}
}

// Allow consome uma ficha da chave. Se nao houver, devolve false e quanto
// tempo falta para a proxima ficha (para o header Retry-After).
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			l.evictLocked(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}

	// Recarrega proporcional ao tempo passado.
	elapsed := now.Sub(b.last).Seconds()
	b.tokens = math.Min(l.burst, b.tokens+elapsed*l.rate)
	b.last = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
	return false, wait
}

// evictLocked remove buckets cheios (cliente parado ha tempo suficiente).
func (l *Limiter) evictLocked(now time.Time) {
	full := time.Duration(l.burst / l.rate * float64(time.Second))
	for k, b := range l.buckets {
		if now.Sub(b.last) > full {
			delete(l.buckets, k)
		}
	}
	// Ainda cheio? Descarta tudo: melhor perder o estado do que a memoria.
	if len(l.buckets) >= l.maxKeys {
		l.buckets = make(map[string]*bucket)
	}
}

// ClientIP usa o IP da conexao. Nao confia em X-Forwarded-For porque o
// cliente pode forjar esse header para fugir do limite.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Middleware aplica o limite por chave. onLimited escreve a resposta 429 no
// formato de erro do servico; o header Retry-After ja vem preenchido.
func Middleware(l *Limiter, key func(*http.Request) string, onLimited func(w http.ResponseWriter, r *http.Request)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, wait := l.Allow(key(r))
			if !ok {
				secs := int(math.Ceil(wait.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				onLimited(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
