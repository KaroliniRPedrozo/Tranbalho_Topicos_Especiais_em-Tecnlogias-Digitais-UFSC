// Package authjwt emite e valida os tokens de acesso servico-a-servico.
//
// Decisoes de seguranca:
//   - assinatura e verificacao feitas pela biblioteca golang-jwt/jwt/v5, nada
//     reimplementado a mao;
//   - quem verifica IMPOE o algoritmo (WithValidMethods HS256). O campo "alg"
//     do token nunca e usado para escolher o algoritmo, entao "alg":"none" ou
//     troca de algoritmo sao rejeitados;
//   - iss, aud e exp sao obrigatorios e conferidos;
//   - o token carrega identidade (sub = client_id) e permissao (scope).
package authjwt

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// MinKeyBytes e o tamanho minimo da chave HMAC (256 bits para HS256).
const MinKeyBytes = 32

var (
	// ErrMissingToken: nao veio "Authorization: Bearer ...". Vira 401.
	ErrMissingToken = errors.New("token ausente")
	// ErrInvalidToken: assinatura, formato, emissor, audiencia ou algoritmo
	// invalidos. Vira 401.
	ErrInvalidToken = errors.New("token invalido")
	// ErrExpiredToken: token valido mas vencido. Vira 401.
	ErrExpiredToken = errors.New("token expirado")
	// ErrInsufficientScope: token valido, mas sem a permissao exigida. Vira 403.
	ErrInsufficientScope = errors.New("token sem permissao para esta operacao")
)

// Claims e o conteudo do token.
type Claims struct {
	// Scope segue a RFC 8693/9068: escopos separados por espaco,
	// ex: "events:read tickets:write".
	Scope string `json:"scope"`
	jwt.RegisteredClaims
}

// Scopes devolve a lista de escopos.
func (c Claims) Scopes() []string { return strings.Fields(c.Scope) }

// HasScope diz se o token tem o escopo pedido.
func (c Claims) HasScope(s string) bool { return slices.Contains(c.Scopes(), s) }

// ClientID e a identidade de quem chamou (claim sub).
func (c Claims) ClientID() string { return c.Subject }

// Config e compartilhada por emissor e verificador.
type Config struct {
	SigningKey []byte
	Issuer     string
	Audience   string
}

func (c Config) validate() error {
	if len(c.SigningKey) < MinKeyBytes {
		return fmt.Errorf("chave de assinatura precisa de pelo menos %d bytes", MinKeyBytes)
	}
	if c.Issuer == "" || c.Audience == "" {
		return errors.New("issuer e audience sao obrigatorios")
	}
	return nil
}

// Issuer assina tokens (usado so pelo auth-service).
type Issuer struct {
	cfg Config
	ttl time.Duration
	now func() time.Time
}

func NewIssuer(cfg Config, ttl time.Duration) (*Issuer, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		return nil, errors.New("ttl do token deve ser positivo")
	}
	return &Issuer{cfg: cfg, ttl: ttl, now: time.Now}, nil
}

// Issue gera um token para clientID com os escopos informados.
func (i *Issuer) Issue(clientID string, scopes []string) (token string, expiresAt time.Time, err error) {
	now := i.now()
	expiresAt = now.Add(i.ttl)
	claims := Claims{
		Scope: strings.Join(scopes, " "),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    i.cfg.Issuer,
			Subject:   clientID,
			Audience:  jwt.ClaimStrings{i.cfg.Audience},
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			ID:        newJTI(),
		},
	}
	token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.cfg.SigningKey)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("assinando token: %w", err)
	}
	return token, expiresAt, nil
}

// Verifier valida tokens (usado por quem recebe chamadas protegidas).
type Verifier struct {
	cfg    Config
	parser *jwt.Parser
}

func NewVerifier(cfg Config) (*Verifier, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &Verifier{
		cfg: cfg,
		parser: jwt.NewParser(
			// Algoritmo imposto pelo verificador: so HS256.
			jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
			jwt.WithIssuer(cfg.Issuer),
			jwt.WithAudience(cfg.Audience),
			jwt.WithExpirationRequired(),
			jwt.WithIssuedAt(),
			jwt.WithLeeway(30*time.Second), // tolera relogios levemente diferentes
		),
	}, nil
}

// Verify confere assinatura e claims. Devolve ErrExpiredToken ou
// ErrInvalidToken (embrulhando a causa) para o chamador decidir o 401.
func (v *Verifier) Verify(raw string) (Claims, error) {
	var claims Claims
	_, err := v.parser.ParseWithClaims(raw, &claims, func(t *jwt.Token) (any, error) {
		// Defesa extra: mesmo com WithValidMethods, confere o tipo.
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("algoritmo inesperado: %v", t.Header["alg"])
		}
		return v.cfg.SigningKey, nil
	})
	switch {
	case err == nil:
	case errors.Is(err, jwt.ErrTokenExpired):
		return Claims{}, fmt.Errorf("%w: %v", ErrExpiredToken, err)
	default:
		return Claims{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if claims.Subject == "" {
		return Claims{}, fmt.Errorf("%w: sem sub", ErrInvalidToken)
	}
	return claims, nil
}

func newJTI() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("jti-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
