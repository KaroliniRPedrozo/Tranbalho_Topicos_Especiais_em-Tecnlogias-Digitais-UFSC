// Package auth obtem e guarda em cache o token JWT do tickets-service,
// pedido ao auth-service com o grant client_credentials.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
)

// ErrUnavailable: auth-service fora do ar ou resposta inesperada (infra).
var ErrUnavailable = errors.New("auth-service indisponivel")

// ErrRejected: o auth-service recusou as credenciais (config errada). Nao
// adianta tentar de novo.
var ErrRejected = errors.New("auth-service recusou as credenciais do cliente")

// refreshBefore renova o token um pouco antes de vencer, para nunca mandar
// um token que expira no meio do caminho.
const refreshBefore = 30 * time.Second

type TokenSource struct {
	tokenURL     string
	clientID     string
	clientSecret string
	timeout      time.Duration
	http         *http.Client
	retry        resilience.RetryPolicy
	now          func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func NewTokenSource(authURL, clientID, clientSecret string, timeout time.Duration) *TokenSource {
	return &TokenSource{
		tokenURL:     strings.TrimRight(authURL, "/") + "/oauth/token",
		clientID:     clientID,
		clientSecret: clientSecret,
		timeout:      timeout,
		http:         &http.Client{Timeout: timeout},
		retry:        resilience.RetryPolicy{MaxAttempts: 3, BaseDelay: 200 * time.Millisecond},
		now:          time.Now,
	}
}

// Token devolve um token valido, do cache ou pedindo um novo.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.token != "" && s.now().Add(refreshBefore).Before(s.expires) {
		return s.token, nil
	}

	var tok string
	var exp time.Time
	err := resilience.Retry(ctx, s.retry, func(ctx context.Context) error {
		var err error
		tok, exp, err = s.fetch(ctx)
		return err
	})
	if err != nil {
		return "", err
	}
	s.token, s.expires = tok, exp
	return tok, nil
}

// Invalidate descarta o token em cache (ex: o events-service respondeu 401).
func (s *TokenSource) Invalidate() {
	s.mu.Lock()
	s.token = ""
	s.mu.Unlock()
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

func (s *TokenSource) fetch(ctx context.Context) (string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	form := url.Values{"grant_type": {"client_credentials"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: montando requisicao: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(s.clientID, s.clientSecret)
	correlation.Inject(ctx, req)

	resp, err := s.http.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusBadRequest:
		return "", time.Time{}, fmt.Errorf("%w: status %d", ErrRejected, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return "", time.Time{}, resilience.MarkTransient(fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode))
	default:
		return "", time.Time{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}

	var body tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", time.Time{}, fmt.Errorf("%w: resposta ilegivel: %v", ErrUnavailable, err)
	}
	if body.AccessToken == "" || body.ExpiresIn <= 0 {
		return "", time.Time{}, fmt.Errorf("%w: resposta sem token", ErrUnavailable)
	}
	return body.AccessToken, s.now().Add(time.Duration(body.ExpiresIn) * time.Second), nil
}
