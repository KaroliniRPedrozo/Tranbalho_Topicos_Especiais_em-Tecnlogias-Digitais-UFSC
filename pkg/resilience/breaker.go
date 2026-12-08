// Package resilience tem os dois mecanismos usados em toda chamada HTTP de
// saida: circuit breaker e retry com backoff exponencial + jitter.
package resilience

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrOpen e devolvido sem nem tentar a chamada quando o circuito esta aberto.
// Quem chama deve aplicar o fallback (cache, resposta degradada, 503 com
// Retry-After) em vez de simplesmente propagar o erro.
var ErrOpen = errors.New("circuit breaker aberto")

// State e o estado do circuito.
type State int

const (
	// Closed: tudo normal, chamadas passam e falhas sao contadas.
	Closed State = iota
	// HalfOpen: passou o tempo de espera; deixa passar poucas chamadas de
	// teste. Sucesso fecha o circuito, falha abre de novo.
	HalfOpen
	// Open: muitas falhas seguidas; nenhuma chamada sai ate OpenTimeout passar.
	Open
)

func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case HalfOpen:
		return "half-open"
	case Open:
		return "open"
	}
	return "unknown"
}

// BreakerConfig configura um Breaker. Zeros recebem padroes razoaveis.
type BreakerConfig struct {
	Name string
	// FailureThreshold falhas SEGUIDAS abrem o circuito (padrao 5).
	FailureThreshold int
	// OpenTimeout e quanto tempo fica aberto antes de ir para meio-aberto
	// (padrao 30s).
	OpenTimeout time.Duration
	// HalfOpenMaxCalls e quantas chamadas de teste podem rodar ao mesmo tempo
	// no meio-aberto (padrao 1).
	HalfOpenMaxCalls int
	// IsFailure decide se o erro conta como falha do servico remoto. Erro de
	// negocio (ex: CEP inexistente, 404) NAO deve abrir o circuito: o servico
	// respondeu corretamente. Padrao: qualquer erro nao-nil conta.
	IsFailure func(error) bool
	// OnStateChange e chamado a cada transicao (log e metrica).
	OnStateChange func(name string, from, to State)
	// Now permite controlar o relogio nos testes.
	Now func() time.Time
}

// Breaker e um circuit breaker simples por contagem de falhas consecutivas.
type Breaker struct {
	cfg BreakerConfig

	mu       sync.Mutex
	state    State
	failures int
	openedAt time.Time
	inFlight int // chamadas de teste em andamento no meio-aberto
}

func NewBreaker(cfg BreakerConfig) *Breaker {
	if cfg.FailureThreshold <= 0 {
		cfg.FailureThreshold = 5
	}
	if cfg.OpenTimeout <= 0 {
		cfg.OpenTimeout = 30 * time.Second
	}
	if cfg.HalfOpenMaxCalls <= 0 {
		cfg.HalfOpenMaxCalls = 1
	}
	if cfg.IsFailure == nil {
		cfg.IsFailure = func(err error) bool { return err != nil }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Breaker{cfg: cfg, state: Closed}
}

// Name devolve o nome configurado (usado em log e metrica).
func (b *Breaker) Name() string { return b.cfg.Name }

// State devolve o estado atual, ja considerando a passagem do tempo
// (aberto -> meio-aberto).
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.advanceLocked()
	return b.state
}

// RetryAfter diz quanto falta para o circuito aberto aceitar uma chamada de
// teste. Util para o header Retry-After do fallback.
func (b *Breaker) RetryAfter() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != Open {
		return 0
	}
	d := b.cfg.OpenTimeout - b.cfg.Now().Sub(b.openedAt)
	if d < 0 {
		return 0
	}
	return d
}

// Execute roda fn se o circuito permitir. Com o circuito aberto devolve
// ErrOpen imediatamente, sem chamar o servico remoto.
func (b *Breaker) Execute(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := b.before(); err != nil {
		return err
	}
	err := fn(ctx)
	b.after(err)
	return err
}

func (b *Breaker) before() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.advanceLocked()

	switch b.state {
	case Open:
		return ErrOpen
	case HalfOpen:
		if b.inFlight >= b.cfg.HalfOpenMaxCalls {
			return ErrOpen
		}
		b.inFlight++
	}
	return nil
}

func (b *Breaker) after(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	failed := b.cfg.IsFailure(err)

	switch b.state {
	case HalfOpen:
		b.inFlight--
		if failed {
			b.toLocked(Open)
		} else {
			b.toLocked(Closed)
		}
	case Closed:
		if !failed {
			b.failures = 0
			return
		}
		b.failures++
		if b.failures >= b.cfg.FailureThreshold {
			b.toLocked(Open)
		}
	}
}

// advanceLocked move Open -> HalfOpen quando o tempo de espera acabou.
func (b *Breaker) advanceLocked() {
	if b.state == Open && b.cfg.Now().Sub(b.openedAt) >= b.cfg.OpenTimeout {
		b.toLocked(HalfOpen)
	}
}

func (b *Breaker) toLocked(to State) {
	from := b.state
	if from == to {
		return
	}
	b.state = to
	b.failures = 0
	b.inFlight = 0
	if to == Open {
		b.openedAt = b.cfg.Now()
	}
	if b.cfg.OnStateChange != nil {
		// Chamado com o lock: o callback so deve logar/atualizar metrica.
		b.cfg.OnStateChange(b.cfg.Name, from, to)
	}
}
