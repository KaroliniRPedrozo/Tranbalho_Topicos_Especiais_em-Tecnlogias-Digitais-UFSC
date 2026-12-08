package viacep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/KaroliniRPedrozo/ticketing/pkg/correlation"
	"github.com/KaroliniRPedrozo/ticketing/pkg/resilience"
)

// Erros do client. ErrInvalidCEP e ErrCEPNotFound sao erros de negocio (culpa
// do chamador); ErrUnavailable e erro de infraestrutura (servico externo fora
// do ar, timeout, resposta inesperada).
var (
	ErrInvalidCEP  = errors.New("cep invalido: informe 8 digitos")
	ErrCEPNotFound = errors.New("cep nao encontrado")
	ErrUnavailable = errors.New("servico de cep indisponivel")
)

// Address e o endereco devolvido pela consulta de CEP.
type Address struct {
	CEP          string `json:"cep"`
	Street       string `json:"street"`
	Neighborhood string `json:"neighborhood"`
	City         string `json:"city"`
	State        string `json:"state"`
	// Source diz de onde veio o dado: "viacep" (consulta ao vivo) ou "cache"
	// (fallback quando o ViaCEP esta fora / circuito aberto). Preenchido pelo
	// ResilientClient.
	Source string `json:"source,omitempty"`
}

// Client consulta o ViaCEP. O baseURL vem de configuracao para permitir
// apontar para um servidor de teste.
type Client struct {
	baseURL string
	timeout time.Duration
	http    *http.Client
}

func New(baseURL string, timeout time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		timeout: timeout,
		// Timeout no proprio http.Client e uma segunda barreira: mesmo que
		// alguem chame sem contexto com prazo, nenhuma chamada fica pendurada.
		http: &http.Client{Timeout: timeout},
	}
}

var nonDigits = regexp.MustCompile(`\D`)

// NormalizeCEP remove mascara ("88900-000" -> "88900000") e valida o tamanho.
func NormalizeCEP(raw string) (string, error) {
	cep := nonDigits.ReplaceAllString(raw, "")
	if len(cep) != 8 {
		return "", ErrInvalidCEP
	}
	return cep, nil
}

type response struct {
	CEP        string `json:"cep"`
	Logradouro string `json:"logradouro"`
	Bairro     string `json:"bairro"`
	Localidade string `json:"localidade"`
	UF         string `json:"uf"`
	Erro       any    `json:"erro"` // true (bool) ou "true" (string) quando nao existe
}

// Lookup consulta o CEP. O timeout vale para a chamada inteira (conexao,
// resposta e leitura do corpo) e herda o cancelamento do contexto recebido.
func (c *Client) Lookup(ctx context.Context, rawCEP string) (Address, error) {
	// 1. Validacao local: tira a mascara e confere os 8 digitos. Se for
	// invalido, nem chama a API externa (erro de negocio).
	cep, err := NormalizeCEP(rawCEP)
	if err != nil {
		return Address{}, err
	}

	// 2. Timeout: limita o tempo total da chamada. O cancel() libera os
	// recursos do contexto quando a funcao termina.
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	// 3. Monta a requisicao GET ja ligada ao contexto (com o timeout).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/ws/"+cep+"/json/", nil)
	if err != nil {
		return Address{}, fmt.Errorf("%w: montando requisicao: %v", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	// Propaga X-Request-ID e traceparent tambem na chamada externa.
	correlation.Inject(ctx, req)

	// 4. Envia a requisicao. Falha de rede ou timeout e erro de
	// infraestrutura (ErrUnavailable).
	resp, err := c.http.Do(req)
	if err != nil {
		// %w duplo: preserva ErrUnavailable e a causa (ex: DeadlineExceeded).
		return Address{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	// 5. Fecha o corpo da resposta ao sair, para nao vazar conexao.
	defer resp.Body.Close()

	// 6. Confere o status HTTP antes de assumir sucesso.
	switch {
	case resp.StatusCode == http.StatusBadRequest:
		// O ViaCEP responde 400 para formato de CEP que ele rejeita.
		return Address{}, ErrInvalidCEP
	case resp.StatusCode == http.StatusNotFound:
		return Address{}, ErrCEPNotFound
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		// Falha do lado deles e possivelmente passageira: vale retry.
		return Address{}, resilience.MarkTransient(fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode))
	case resp.StatusCode != http.StatusOK:
		return Address{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}

	// 7. Le o JSON da resposta. Se vier ilegivel, e erro de infraestrutura.
	var body response
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Address{}, fmt.Errorf("%w: resposta ilegivel: %v", ErrUnavailable, err)
	}
	// 8. O ViaCEP responde 200 com {"erro": true} quando o CEP nao existe.
	if body.Erro != nil && body.Erro != false && body.Erro != "false" {
		return Address{}, ErrCEPNotFound
	}

	// 9. Traduz os campos do ViaCEP (portugues) para o nosso formato (ingles).
	return Address{
		CEP:          body.CEP,
		Street:       body.Logradouro,
		Neighborhood: body.Bairro,
		City:         body.Localidade,
		State:        body.UF,
	}, nil
}
