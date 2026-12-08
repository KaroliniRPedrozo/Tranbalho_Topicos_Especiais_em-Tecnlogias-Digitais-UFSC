// Package credentials guarda os clientes (servicos) que podem pedir token,
// cada um com sua propria identidade, segredo e escopos permitidos.
package credentials

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// MinSecretLen evita segredos triviais.
const MinSecretLen = 16

// ErrInvalidClient: client_id inexistente ou segredo errado. As duas causas
// devolvem o MESMO erro, para nao revelar quais client_ids existem.
var ErrInvalidClient = errors.New("cliente invalido")

// Client e um servico chamador cadastrado.
type Client struct {
	ID     string
	Scopes []string // escopos que ele PODE pedir
	secret [32]byte // so o hash fica em memoria
}

// Allows diz se o cliente pode receber o escopo.
func (c Client) Allows(scope string) bool { return slices.Contains(c.Scopes, scope) }

// Registry e o cadastro em memoria, montado na partida a partir do ambiente.
type Registry struct {
	clients map[string]Client
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// SecretEnvName devolve a variavel com o segredo do cliente:
// "tickets-service" -> "CLIENT_SECRET_TICKETS_SERVICE".
func SecretEnvName(clientID string) string {
	return "CLIENT_SECRET_" + strings.ToUpper(strings.ReplaceAll(clientID, "-", "_"))
}

// Load le a especificacao "id=escopo1 escopo2;id2=escopo" e busca o segredo
// de cada cliente com lookup (normalmente os.LookupEnv). Falta de segredo e
// erro de partida: o servico nao sobe com cliente sem credencial.
func Load(spec string, lookup func(string) (string, bool)) (*Registry, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	r := &Registry{clients: map[string]Client{}}

	for _, entry := range strings.Split(spec, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		id, scopesRaw, ok := strings.Cut(entry, "=")
		id = strings.TrimSpace(id)
		if !ok || !idRe.MatchString(id) {
			return nil, fmt.Errorf("AUTH_CLIENTS: entrada invalida %q (use id=escopo1 escopo2)", entry)
		}
		scopes := strings.Fields(strings.ReplaceAll(scopesRaw, ",", " "))
		if len(scopes) == 0 {
			return nil, fmt.Errorf("AUTH_CLIENTS: cliente %q sem escopos", id)
		}
		if _, dup := r.clients[id]; dup {
			return nil, fmt.Errorf("AUTH_CLIENTS: cliente %q repetido", id)
		}

		secret, ok := lookup(SecretEnvName(id))
		if !ok || len(secret) < MinSecretLen {
			return nil, fmt.Errorf("segredo do cliente %q ausente ou curto: defina %s (minimo %d caracteres)",
				id, SecretEnvName(id), MinSecretLen)
		}

		r.clients[id] = Client{ID: id, Scopes: scopes, secret: sha256.Sum256([]byte(secret))}
	}

	if len(r.clients) == 0 {
		return nil, errors.New("AUTH_CLIENTS: nenhum cliente configurado")
	}
	return r, nil
}

// Authenticate confere client_id + segredo. A comparacao e em tempo
// constante (sobre o hash) para nao vazar informacao por tempo de resposta.
func (r *Registry) Authenticate(id, secret string) (Client, error) {
	c, ok := r.clients[id]
	given := sha256.Sum256([]byte(secret))
	if !ok {
		// Compara mesmo assim, para o tempo nao denunciar que o id nao existe.
		var dummy [32]byte
		subtle.ConstantTimeCompare(dummy[:], given[:])
		return Client{}, ErrInvalidClient
	}
	if subtle.ConstantTimeCompare(c.secret[:], given[:]) != 1 {
		return Client{}, ErrInvalidClient
	}
	return c, nil
}

// IDs devolve os clientes cadastrados (para log na partida, sem segredos).
func (r *Registry) IDs() []string {
	ids := make([]string, 0, len(r.clients))
	for id := range r.clients {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
