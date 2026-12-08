# Rubrica completa (itens 1 a 10) × projeto

Checklist rápido para a apresentação. Detalhes e demonstração dos itens 7 a 10
em [`PARTE2.md`](PARTE2.md).

Serviços: **events** (`services/events`), **tickets** (`services/tickets`),
**auth** (`services/auth`). O código compartilhado fica em **pkg** (`pkg/`).

## 1. Arquitetura e organização do serviço

**1.1 Estrutura de pastas.** Os três serviços seguem o mesmo layout:

| Camada                    | events                         | tickets                          | auth                             |
| ------------------------- | ------------------------------ | -------------------------------- | -------------------------------- |
| Rotas / handlers          | `internal/transport/rest`      | `internal/transport/rest`        | `internal/transport/rest`        |
| Lógica de negócio         | `internal/service` + `internal/domain` | `internal/service` + `internal/domain` | `internal/token` + `internal/credentials` |
| Acesso a dados            | `internal/storage` + `migrations/` | `internal/storage` + `migrations/` | — (sem banco; ver 2.1)        |
| Clients externos          | `internal/clients/viacep`      | `internal/clients/{events,auth}` | —                                |
| Configuração              | `internal/config`              | `internal/config`                | `internal/config`                |
| Bootstrap                 | `cmd/api/main.go`              | `cmd/api/main.go`                | `cmd/api/main.go`                |

O handler só traduz HTTP para chamada de serviço. Exemplo: a regra de
publicar/cancelar está em `events/internal/service/event_service.go`, que
consulta `domain.Event.CanPublish`.

**1.2 Configuração por ambiente.** Cada serviço tem `internal/config/config.go`
com porta (`HTTP_PORT`), banco (`DATABASE_URL`) e URLs externas (`VIACEP_URL`,
`EVENTS_URL`, `AUTH_URL`). O que falta de obrigatório faz o serviço não subir.
Testes: `config_test.go` em cada serviço.

**1.3 `go.mod` limpo.** Cada serviço é um módulo:
`github.com/KaroliniRPedrozo/ticketing/services/<nome>`, mais
`.../ticketing/pkg`. As dependências diretas são só as usadas:

| Módulo   | Dependências diretas                            |
| -------- | ----------------------------------------------- |
| events   | `chi`, `pgx`, `testify` (testes), `pkg`         |
| tickets  | `chi`, `pgx`, `pkg`                             |
| auth     | `chi`, `pkg`                                    |
| pkg      | `golang-jwt/jwt/v5`                             |

`pkg` entra por `replace ../../pkg`, o padrão de monorepo. `make tidy` roda
`go mod tidy` em todos.

## 2. Persistência própria

**2.1 Banco próprio.** `events-db` e `tickets-db` são containers separados, cada
um com usuário e senha próprios. A tabela `tickets` não tem FK para `events`:
o tickets só conhece o evento pela API. O auth não tem banco porque é
stateless: o cadastro de clientes vem do ambiente e os tokens não são
guardados.

**2.2 Repository isolado.** O SQL está só em:

- `events/internal/storage/event_repository.go`
- `tickets/internal/storage/ticket_repository.go`

O service depende de uma interface (`EventStore` / `TicketStore`), e os testes
usam fakes no lugar dela.

**2.3 "Não encontrado" ≠ infra.** `pgx.ErrNoRows` vira `domain.ErrNotFound`,
que é respondido com 404. Erro de conexão é embrulhado com `%w`, vira 500 e o
detalhe vai só para o log. No `Delete`, `RowsAffected()==0` também vira 404.

## 3. Comunicação REST externa

**3.1 API externa.** As três chamadas de saída seguem o mesmo padrão:

| Chamada          | Arquivo                       |
| ---------------- | ----------------------------- |
| ViaCEP           | `viacep/client.go`            |
| events           | `tickets/.../events/client.go` |
| auth             | `tickets/.../auth/token_source.go` |

Em todas: `context.WithTimeout` por tentativa, `http.Client{Timeout}`,
`defer resp.Body.Close()` e `switch resp.StatusCode` **antes** de decodificar.

**3.2 Status HTTP.**

| Código | Uso                                                                  |
| ------ | -------------------------------------------------------------------- |
| 201    | criação, com `Location`                                              |
| 202    | reserva pendente (events fora): aceita, mas ainda não confirmada     |
| 204    | DELETE                                                               |
| 400    | JSON ou id mal formado                                               |
| 401/403| autenticação / autorização                                           |
| 404    | não existe                                                           |
| 409    | conflito de estado (transição inválida, esgotado)                    |
| 422    | validação                                                            |
| 429    | rate limit                                                           |
| 500    | inesperado                                                           |
| 502/503/504 | dependência fora / circuito aberto / timeout                    |

A tabela completa está no README.

**3.3 JSON bem definido.**

- Structs com tags `json` (`EventInput`, `Event`, `PurchaseInput`, `Ticket`,
  `tokenResponse`).
- `DisallowUnknownFields`, limite de tamanho do corpo e exigência de **um
  único** objeto JSON (conteúdo depois dele dá 400).
- Envelope de erro único `{error:{code,message,fields,request_id}}`. O auth usa
  o formato da RFC 6749.
- OpenAPI do events em `/docs`.

## 4. Tratamento de erros

**4.1 Negócio × infraestrutura.** São erros sentinela separados, traduzidos em
um único `fail()` por handler:

| Tipo    | Erros                                                                 | Resposta      |
| ------- | --------------------------------------------------------------------- | ------------- |
| negócio | CEP inválido/inexistente, evento não encontrado, transição inválida, esgotado | 4xx    |
| infra   | `ErrUnavailable`, timeout, circuito aberto                            | 502/504/503   |

Teste de referência: `TestPurchase_MapeamentoDeErros` (tickets).

## 5. Qualidade do código Go

**5.1 Erro idiomático.** Não há `fmt.Println`. Não há erro descartado com `_`
no código de produção. O rollback da transação confere o erro e ignora só o
`ErrTxClosed` esperado.

**5.2 Interfaces no consumidor.**

- service: `EventStore`, `TicketStore`, `EventsClient`
- rest: `AddressLookup`, `Pinger`, `Purchaser`
- tickets: `TokenProvider`
- auth: `Authenticator`, `Signer`

Todas pequenas, declaradas onde são usadas, e é isso que permite testar com
fakes.

**5.3 Nomes consistentes.** Identificadores em inglês e comentários e mensagens
em português, o mesmo padrão nos três serviços e no `pkg`.

## 6. Testes

**6.1 Testes de unidade.** `make test` roda 190+ testes, sem banco nem rede:

| Módulo   | O que cobre                                                         |
| -------- | ------------------------------------------------------------------- |
| domain   | validação, regras de status                                         |
| service  | publicar/cancelar (events) e compra (tickets) com fakes             |
| handlers | todos os status HTTP via `httptest`                                 |
| clients  | servidor HTTP falso: sucesso, 4xx sem retry, 5xx/timeout com retry, breaker, fallback |
| pkg      | breaker, retry, rate limit, métricas, JWT, traceparent              |

## 7 a 10. Resiliência, observabilidade, auth, containers

| Item | Onde |
| ---- | ---- |
| 7.1 timeout em toda saída | 3 clients + `TestClient_TemTimeoutNoHTTPClient` |
| 7.2 circuit breaker + fallback | `pkg/resilience/breaker.go`; ViaCEP: endereço do cache; compra: reserva `pending` (202), confirmada pela reconciliação (falha fechada) |
| 7.3 retry com backoff só em transiente | `pkg/resilience/retry.go` (`IsTransient`) |
| 7.4 rate limit | `pkg/ratelimit`: `/addresses`, `/oauth/token`, `POST /tickets` |
| 8.1 log estruturado | `log/slog` JSON com nível, `request_id`, `trace_id` |
| 8.2 correlation id propagado | `pkg/correlation` (`Middleware` + `Inject`) |
| 8.3 métricas sem cardinalidade alta | `pkg/metrics`: rota como padrão, teto de séries |
| 8.4 `traceparent` atravessa HTTP | `correlation.Inject` em toda saída; `parent_span_id` nos logs |
| 9.1 identidade por chamador + token | `auth-service`, `client_credentials`, JWT de 5 min |
| 9.2 401 ≠ 403 | `pkg/authjwt/middleware.go` |
| 9.3 `golang-jwt/jwt/v5`, algoritmo imposto | `WithValidMethods(HS256)`; teste com `alg:none` |
| 9.4 escopo no token | claim `scope`; rota exige `events:read` |
| 9.5 segredos no ambiente + `.env.example` | `.env.example`; serviços não sobem sem chave |
| 10.1 multi-stage enxuto | `services/*/Dockerfile` |
| 10.2 healthcheck + `service_healthy` | `docker-compose.yml` |
| 10.3 nada de segredo commitado | `.gitignore` (`.env`), compose com `${VAR:?}` |
| 10.4 sobe antes da dependência | `storage.Connect` com backoff + `restart: unless-stopped` |

## Rodando os testes no Windows sem Go instalado (ou com bloqueio do Windows)

O `go test` compila um `.exe` temporário por pacote. Em máquinas com o
"Controle de Aplicativo" do Windows ativo, alguns desses `.exe` são bloqueados.
Isso é do ambiente, não do código. Para rodar todos os testes dentro de um
container Linux, use no PowerShell, na raiz do projeto:

```powershell
docker run --rm -v "${PWD}:/src" -w /src golang:1.23-alpine sh -c 'for m in pkg services/events services/auth services/tickets; do echo "== $m"; (cd $m && go test ./...) || exit 1; done'
```

## Limitações conhecidas (e como responder)

| Ponto | Situação | Próximo passo |
| ----- | -------- | ------------- |
| auth sem banco (2.1) | O serviço é stateless: clientes vêm do ambiente e o token não é guardado. Não há dado de negócio para persistir. | Com cadastro dinâmico de clientes, ele ganharia um `auth-db`. |
| HS256 com chave compartilhada (9.3) | Emissor e verificador usam a mesma chave (só via `.env`). O algoritmo é imposto pelo verificador. | RS256/EdDSA: o auth guarda a chave privada e publica a pública (JWKS). |
| HTTP entre serviços no compose (9) | O token protege a identidade, mas o tráfego na rede interna do Docker não é cifrado. | TLS/mTLS entre serviços (ou service mesh) em produção. |
| Reserva pendente (7.2) | Com o events fora, a compra não é confirmada: fica `pending` até a reconciliação consultar o events ao vivo. | Notificar o comprador quando a reserva for confirmada ou cancelada. |
| Sem coletor de tracing (8.4) | O `traceparent` atravessa as chamadas e aparece nos logs, sem painel. | Exportar spans com OpenTelemetry para Jaeger/Tempo. |
