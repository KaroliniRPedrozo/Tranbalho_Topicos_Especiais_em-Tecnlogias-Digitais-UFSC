package resilience

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"
)

var errRemoto = errors.New("remoto falhou")

// relogio controlavel para testar o OpenTimeout sem dormir.
type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time                { return c.t }
func (c *fakeClock) Add(d time.Duration)           { c.t = c.t.Add(d) }
func ok(context.Context) error                     { return nil }
func fail(context.Context) error                   { return errRemoto }
func failWith(e error) func(context.Context) error { return func(context.Context) error { return e } }

func TestBreaker_CicloCompleto(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	var transicoes []string
	b := NewBreaker(BreakerConfig{
		Name: "x", FailureThreshold: 3, OpenTimeout: 10 * time.Second, Now: clock.Now,
		OnStateChange: func(_ string, from, to State) { transicoes = append(transicoes, from.String()+"->"+to.String()) },
	})
	ctx := context.Background()

	// Fechado: 2 falhas ainda nao abrem.
	_ = b.Execute(ctx, fail)
	_ = b.Execute(ctx, fail)
	if b.State() != Closed {
		t.Fatalf("esperava closed, veio %s", b.State())
	}
	// 3a falha seguida abre.
	_ = b.Execute(ctx, fail)
	if b.State() != Open {
		t.Fatalf("esperava open, veio %s", b.State())
	}

	// Aberto: nem chama a funcao.
	chamou := false
	err := b.Execute(ctx, func(context.Context) error { chamou = true; return nil })
	if !errors.Is(err, ErrOpen) || chamou {
		t.Fatalf("aberto deveria barrar a chamada: err=%v chamou=%v", err, chamou)
	}
	if b.RetryAfter() != 10*time.Second {
		t.Fatalf("retry-after errado: %s", b.RetryAfter())
	}

	// Passou o tempo: meio-aberto; falha no teste reabre.
	clock.Add(10 * time.Second)
	if b.State() != HalfOpen {
		t.Fatalf("esperava half-open, veio %s", b.State())
	}
	_ = b.Execute(ctx, fail)
	if b.State() != Open {
		t.Fatalf("falha no meio-aberto deveria reabrir, veio %s", b.State())
	}

	// De novo meio-aberto; sucesso fecha.
	clock.Add(10 * time.Second)
	if err := b.Execute(ctx, ok); err != nil {
		t.Fatal(err)
	}
	if b.State() != Closed {
		t.Fatalf("sucesso no meio-aberto deveria fechar, veio %s", b.State())
	}

	want := []string{"closed->open", "open->half-open", "half-open->open", "open->half-open", "half-open->closed"}
	if fmt.Sprint(transicoes) != fmt.Sprint(want) {
		t.Fatalf("transicoes = %v, esperado %v", transicoes, want)
	}
}

func TestBreaker_SucessoZeraContagem(t *testing.T) {
	b := NewBreaker(BreakerConfig{FailureThreshold: 2})
	ctx := context.Background()
	_ = b.Execute(ctx, fail)
	_ = b.Execute(ctx, ok)
	_ = b.Execute(ctx, fail)
	if b.State() != Closed {
		t.Fatal("falhas nao consecutivas nao deveriam abrir")
	}
}

func TestBreaker_ErroDeNegocioNaoAbre(t *testing.T) {
	errNegocio := errors.New("cep nao encontrado")
	b := NewBreaker(BreakerConfig{
		FailureThreshold: 1,
		IsFailure:        func(err error) bool { return err != nil && !errors.Is(err, errNegocio) },
	})
	for i := 0; i < 5; i++ {
		_ = b.Execute(context.Background(), failWith(errNegocio))
	}
	if b.State() != Closed {
		t.Fatal("erro de negocio nao deve abrir o circuito")
	}
}

func TestBreaker_MeioAbertoLimitaChamadasDeTeste(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	b := NewBreaker(BreakerConfig{FailureThreshold: 1, OpenTimeout: time.Second, Now: clock.Now})
	_ = b.Execute(context.Background(), fail)
	clock.Add(time.Second)

	liberar := make(chan struct{})
	dentro := make(chan struct{})
	go func() {
		_ = b.Execute(context.Background(), func(context.Context) error { close(dentro); <-liberar; return nil })
	}()
	<-dentro
	// Com 1 chamada de teste em andamento, a segunda e barrada.
	if err := b.Execute(context.Background(), ok); !errors.Is(err, ErrOpen) {
		t.Fatalf("segunda chamada no meio-aberto deveria ser barrada, err=%v", err)
	}
	close(liberar)
}

func noSleep(ctx context.Context, d time.Duration) error { return nil }

func TestRetry_TentaDeNovoSoEmErroTransiente(t *testing.T) {
	ctx := context.Background()

	t.Run("transiente: tenta ate dar certo", func(t *testing.T) {
		n := 0
		var esperas []time.Duration
		err := Retry(ctx, RetryPolicy{MaxAttempts: 3, sleep: noSleep,
			OnRetry: func(_ int, _ error, w time.Duration) { esperas = append(esperas, w) }},
			func(context.Context) error {
				n++
				if n < 3 {
					return MarkTransient(errRemoto)
				}
				return nil
			})
		if err != nil || n != 3 || len(esperas) != 2 {
			t.Fatalf("err=%v tentativas=%d esperas=%v", err, n, esperas)
		}
	})

	t.Run("erro de negocio: uma tentativa so", func(t *testing.T) {
		n := 0
		errNegocio := errors.New("400 cep invalido")
		err := Retry(ctx, RetryPolicy{MaxAttempts: 5, sleep: noSleep}, func(context.Context) error { n++; return errNegocio })
		if !errors.Is(err, errNegocio) || n != 1 {
			t.Fatalf("nao deveria re-tentar erro de negocio: n=%d", n)
		}
	})

	t.Run("desiste ao esgotar tentativas", func(t *testing.T) {
		n := 0
		err := Retry(ctx, RetryPolicy{MaxAttempts: 3, sleep: noSleep}, func(context.Context) error { n++; return context.DeadlineExceeded })
		if !errors.Is(err, context.DeadlineExceeded) || n != 3 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})

	t.Run("contexto cancelado interrompe", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		n := 0
		err := Retry(cctx, RetryPolicy{MaxAttempts: 5, sleep: noSleep}, func(context.Context) error {
			n++
			cancel()
			return MarkTransient(errRemoto)
		})
		if err == nil || n != 1 {
			t.Fatalf("deveria parar no cancelamento: n=%d", n)
		}
	})
}

func TestIsTransient(t *testing.T) {
	casos := map[string]struct {
		err  error
		want bool
	}{
		"nil":              {nil, false},
		"timeout":          {fmt.Errorf("x: %w", context.DeadlineExceeded), true},
		"conexao recusada": {&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, true},
		"marcado":          {MarkTransient(errors.New("503")), true},
		"negocio":          {errors.New("cep invalido"), false},
		"cancelado":        {context.Canceled, false},
	}
	for nome, c := range casos {
		if got := IsTransient(c.err); got != c.want {
			t.Errorf("%s: IsTransient=%v, esperado %v", nome, got, c.want)
		}
	}
}

func TestBackoff_CresceELimita(t *testing.T) {
	base, max := 100*time.Millisecond, time.Second
	for i := 0; i < 50; i++ {
		d1 := Backoff(1, base, max) // entre 50 e 100ms
		d3 := Backoff(3, base, max) // entre 200 e 400ms
		d9 := Backoff(9, base, max) // limitado: entre 500ms e 1s
		if d1 < 50*time.Millisecond || d1 > 100*time.Millisecond ||
			d3 < 200*time.Millisecond || d3 > 400*time.Millisecond ||
			d9 < 500*time.Millisecond || d9 > time.Second {
			t.Fatalf("backoff fora da faixa: %s %s %s", d1, d3, d9)
		}
	}
}
