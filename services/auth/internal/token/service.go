// Package token tem a regra de negocio do auth-service: autenticar o
// cliente, decidir os escopos e emitir o JWT.
package token

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/services/auth/internal/credentials"
)

// ErrInvalidScope: pediu escopo que o cliente nao tem permissao de receber.
var ErrInvalidScope = errors.New("escopo nao permitido para este cliente")

// Authenticator e o cadastro de clientes (credentials.Registry).
type Authenticator interface {
	Authenticate(id, secret string) (credentials.Client, error)
}

// Signer assina o token (authjwt.Issuer).
type Signer interface {
	Issue(clientID string, scopes []string) (string, time.Time, error)
}

// Token e o resultado devolvido ao cliente.
type Token struct {
	AccessToken string
	ExpiresAt   time.Time
	Scopes      []string
}

type Service struct {
	auth   Authenticator
	signer Signer
	now    func() time.Time
}

func NewService(a Authenticator, s Signer) *Service {
	return &Service{auth: a, signer: s, now: time.Now}
}

// ClientCredentials implementa o grant client_credentials (RFC 6749 4.4).
// requestedScope vazio = todos os escopos do cliente; senao, precisa ser um
// subconjunto do que ele pode receber (principio do menor privilegio).
func (s *Service) ClientCredentials(clientID, secret, requestedScope string) (Token, error) {
	client, err := s.auth.Authenticate(clientID, secret)
	if err != nil {
		return Token{}, err
	}

	scopes := client.Scopes
	if req := strings.Fields(requestedScope); len(req) > 0 {
		for _, sc := range req {
			if !client.Allows(sc) {
				return Token{}, fmt.Errorf("%w: %s", ErrInvalidScope, sc)
			}
		}
		scopes = req
	}

	tok, exp, err := s.signer.Issue(client.ID, scopes)
	if err != nil {
		return Token{}, fmt.Errorf("emitindo token: %w", err)
	}
	return Token{AccessToken: tok, ExpiresAt: exp, Scopes: scopes}, nil
}

// ExpiresIn devolve os segundos ate o vencimento (campo expires_in).
func (s *Service) ExpiresIn(t Token) int {
	secs := int(t.ExpiresAt.Sub(s.now()).Seconds())
	if secs < 0 {
		return 0
	}
	return secs
}
