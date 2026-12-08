package resilience

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"syscall"
	"time"
)

// transientError marca um erro como "vale a pena tentar de novo" (ex: o
// servico remoto respondeu 503). Os clients usam MarkTransient para isso.
type transientError struct{ err error }

func (e transientError) Error() string { return e.err.Error() }
func (e transientError) Unwrap() error { return e.err }

// MarkTransient embrulha um erro que pode ser re-tentado.
func MarkTransient(err error) error {
	if err == nil {
		return nil
	}
	return transientError{err: err}
}

// IsTransient decide se um erro merece retry. So entram falhas de
// infraestrutura passageiras:
//   - timeout da tentativa (context.DeadlineExceeded ou net.Error Timeout);
//   - conexao recusada/resetada (servico reiniciando);
//   - erros marcados com MarkTransient (ex: HTTP 502/503/504/429).
//
// Erro de negocio (400, 404, validacao) NUNCA e transiente: repetir a mesma
// requisicao vai dar o mesmo resultado.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	var te transientError
	if errors.As(err, &te) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return false
}

// IsConnRefused e mais restrito que IsTransient: a requisicao nem chegou ao
// servidor. E o unico caso seguro para re-tentar uma operacao NAO idempotente.
func IsConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

// RetryPolicy configura Retry. Zeros recebem padroes.
type RetryPolicy struct {
	// MaxAttempts conta a primeira tentativa (padrao 3 = 1 + 2 retries).
	MaxAttempts int
	// BaseDelay e a espera antes do 1o retry; dobra a cada tentativa
	// (padrao 100ms).
	BaseDelay time.Duration
	// MaxDelay limita a espera (padrao 2s).
	MaxDelay time.Duration
	// Retryable decide se o erro merece nova tentativa (padrao IsTransient).
	Retryable func(error) bool
	// OnRetry e chamado antes de cada espera (log/metrica).
	OnRetry func(attempt int, err error, wait time.Duration)
	// sleep permite testar sem esperar de verdade.
	sleep func(ctx context.Context, d time.Duration) error
}

// Retry executa fn ate dar certo, o erro nao ser re-tentavel, acabarem as
// tentativas ou o contexto ser cancelado. Entre tentativas espera um backoff
// exponencial com jitter ("equal jitter": metade fixa + metade aleatoria),
// para varios clientes nao re-tentarem todos no mesmo instante.
func Retry(ctx context.Context, p RetryPolicy, fn func(ctx context.Context) error) error {
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = 3
	}
	if p.BaseDelay <= 0 {
		p.BaseDelay = 100 * time.Millisecond
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = 2 * time.Second
	}
	if p.Retryable == nil {
		p.Retryable = IsTransient
	}
	if p.sleep == nil {
		p.sleep = sleepCtx
	}

	var err error
	for attempt := 1; attempt <= p.MaxAttempts; attempt++ {
		err = fn(ctx)
		if err == nil {
			return nil
		}
		// Contexto do chamador acabou: nao adianta insistir.
		if ctx.Err() != nil {
			return err
		}
		if attempt == p.MaxAttempts || !p.Retryable(err) {
			return err
		}

		wait := Backoff(attempt, p.BaseDelay, p.MaxDelay)
		if p.OnRetry != nil {
			p.OnRetry(attempt, err, wait)
		}
		if sErr := p.sleep(ctx, wait); sErr != nil {
			return err
		}
	}
	return err
}

// Backoff calcula a espera depois da tentativa n (1, 2, 3...):
// base * 2^(n-1), limitado a max, com metade aleatoria.
func Backoff(attempt int, base, max time.Duration) time.Duration {
	d := base << (attempt - 1)
	if d <= 0 || d > max { // d <= 0 cobre overflow do shift
		d = max
	}
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
