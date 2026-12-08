# Ticketing — Sistema de Eventos e Ingressos

Projeto de microsserviços em Go.

- **Apresentação I:** `events-service` com REST, persistência própria em
  PostgreSQL, consulta ao ViaCEP, containerização e logs estruturados.
- **Apresentação II:** resiliência nas chamadas externas (timeout, retry com
  backoff, circuit breaker com fallback, rate limit), observabilidade entre
  serviços (request id + `traceparent` propagados, métricas Prometheus),
  autenticação serviço-a-serviço com JWT e escopos (`auth-service`), um segundo
  serviço de negócio (`tickets-service`) e segredos fora do código.

Checklist da rubrica inteira (itens 1 a 10): [`docs/RUBRICA.md`](docs/RUBRICA.md).
Detalhes e demonstração da parte 2: [`docs/PARTE2.md`](docs/PARTE2.md).

## Arquitetura

```text
                 navegador (front :3000)            curl / demo.sh
                          │ REST/JSON                     │
          ┌───────────────┴───────────────┐               │
          ▼                               ▼               ▼
 ┌─────────────────┐  GET /internal/v1/events/{id}  ┌────────────────┐
 │ tickets-service │ ─────────────────────────────▶ │ events-service │ ──▶ ViaCEP (API externa)
 │     :8082       │  Bearer JWT (events:read)      │     :8080      │     timeout + retry +
 └───┬─────────┬───┘  X-Request-ID + traceparent    └───────┬────────┘     circuit breaker + cache
     │         │      retry + breaker + reserva pending     │
     │         │ POST /oauth/token (client_credentials)     │
     │         ▼                                            │
     │  ┌──────────────┐                                    │
     │  │ auth-service │  emite JWT HS256 com sub + scope   │
     │  │    :8081     │                                    │
     │  └──────────────┘                                    │
     ▼                                                      ▼
 ┌────────────┐                                      ┌───────────┐
 │ tickets-db │                                      │ events-db │
 └────────────┘                                      └───────────┘
```

Cada serviço tem **banco próprio** e nenhum lê a tabela do outro. O
`tickets-service` só conhece o evento pela chamada HTTP autenticada ao
`events-service`. A comunicação interna ficou em REST + JWT (em vez do gRPC
planejado na parte 1). O contrato `.proto` continua em `proto/` como evolução
futura.

## Stack

| Camada          | Escolha                                                         |
| --------------- | --------------------------------------------------------------- |
| Linguagem       | Go 1.23                                                         |
| Roteamento HTTP | `net/http` + `chi/v5`                                           |
| Banco           | PostgreSQL 16 + `pgx/v5` (pool), um banco por serviço           |
| Migrations      | SQL embutido no binário (`embed.FS`)                            |
| JWT             | `golang-jwt/jwt/v5` (HS256 imposto pelo verificador)            |
| Logs            | `log/slog` em JSON, com `request_id` e `trace_id`               |
| Métricas        | formato Prometheus em `/metrics` (`pkg/metrics`, sem dependência) |
| Containers      | Docker multi-stage + Docker Compose com healthchecks            |

## Como rodar

Pré-requisitos: Docker e Docker Compose. (`jq` e `make` ajudam, mas são opcionais.)

```bash
cp .env.example .env        # segredos locais (o .env NÃO vai para o git)
docker compose up --build
```

Ou com `make`:

```bash
make up       # cria o .env se faltar e sobe tudo
make logs     # logs dos 3 serviços (JSON)
make demo     # menu interativo da demonstração (partes 1 e 2)
make test     # testes de unidade de todos os módulos
make clean    # derruba tudo e apaga os volumes
```

| Serviço         | URL                     |
| --------------- | ----------------------- |
| front           | http://localhost:3000   |
| events-service  | http://localhost:8080 (Swagger em `/docs`) |
| auth-service    | http://localhost:8081   |
| tickets-service | http://localhost:8082   |
| events-db       | localhost:5433          |
| tickets-db      | localhost:5434          |

Se faltar alguma variável no `.env`, o `docker compose` para logo na partida e
diz qual variável falta (sintaxe `${VAR:?mensagem}`).

### Testes

```bash
make test   # pkg/, events, auth e tickets — sem banco e sem rede
```

## Endpoints

### events-service (:8080)

| Método | Rota                          | Descrição                                       |
| ------ | ----------------------------- | ----------------------------------------------- |
| GET    | `/healthz`, `/readyz`         | Liveness / readiness (ping no banco)            |
| GET    | `/metrics`                    | Métricas Prometheus                             |
| POST   | `/api/v1/events`              | Cria evento (nasce como `draft`)                |
| GET    | `/api/v1/events`              | Lista com filtros `city`, `status` e paginação  |
| GET    | `/api/v1/events/{id}`         | Busca por id                                    |
| PUT    | `/api/v1/events/{id}`         | Atualiza dados do evento                        |
| POST   | `/api/v1/events/{id}/publish` | `draft` → `published`                           |
| POST   | `/api/v1/events/{id}/cancel`  | → `cancelled`                                   |
| DELETE | `/api/v1/events/{id}`         | Remove o evento                                 |
| GET    | `/api/v1/addresses/{cep}`     | ViaCEP com retry/breaker/cache; **rate limit**  |
| GET    | `/internal/v1/events/{id}`    | **Interna**: exige JWT com escopo `events:read` |

### tickets-service (:8082)

| Método | Rota                    | Descrição                                            |
| ------ | ----------------------- | ---------------------------------------------------- |
| POST   | `/api/v1/tickets`       | Compra: 201 confirmada, ou 202 reserva `pending` se o events estiver fora; **rate limit** |
| GET    | `/api/v1/tickets/{id}`  | Consulta ingresso (200/404)                          |
| GET    | `/healthz`, `/readyz`, `/metrics` | Saúde e métricas                           |

```bash
curl -X POST localhost:8082/api/v1/tickets -H 'Content-Type: application/json' \
  -d '{"event_id":"<id de evento publicado>","quantity":2,"buyer_email":"ana@ufsc.br"}'
```

### auth-service (:8081)

| Método | Rota           | Descrição                                                  |
| ------ | -------------- | ---------------------------------------------------------- |
| POST   | `/oauth/token` | `grant_type=client_credentials` (RFC 6749); **rate limit** |
| GET    | `/healthz`, `/metrics` | Saúde e métricas                                   |

```bash
set -a; . ./.env; set +a
curl -s -u tickets-service:$TICKETS_CLIENT_SECRET -d grant_type=client_credentials localhost:8081/oauth/token
```

## Erros: negócio × infraestrutura

Todas as falhas usam o mesmo envelope, com o `request_id` para cruzar com os logs:

```json
{ "error": { "code": "sold_out", "message": "ingressos esgotados para a quantidade pedida", "request_id": "9f2c1b4e7a3d8051" } }
```

| Status | Tipo    | Quando                                                                 |
| ------ | ------- | ---------------------------------------------------------------------- |
| 202    | degradado | reserva aceita mas ainda não confirmada (events fora); confirmada ou cancelada depois |
| 400    | negócio | id mal formado, query inválida, JSON quebrado, CEP com formato inválido |
| 401    | auth    | token ausente, inválido, expirado, `alg` diferente de HS256            |
| 403    | auth    | token válido, mas sem o escopo exigido                                 |
| 404    | negócio | evento/ingresso/CEP inexistente                                        |
| 409    | negócio | transição de status inválida, evento fora de venda, esgotado           |
| 422    | negócio | payload bem formado mas inválido; evento citado na compra não existe   |
| 429    | abuso   | rate limit (com `Retry-After`)                                         |
| 500    | infra   | erro inesperado (detalhe só no log)                                    |
| 502    | infra   | dependência fora do ar / resposta inválida                             |
| 503    | infra   | circuit breaker aberto e sem cache para fallback (com `Retry-After`)   |
| 504    | infra   | dependência passou do timeout                                          |

## Observabilidade

- **Logs** JSON (`log/slog`) com nível, `service`, `request_id`, `trace_id`,
  `span_id`, `parent_span_id`, rota, status e duração. 5xx sai como `ERROR`,
  4xx como `WARN`.
- **Correlação**: o `X-Request-ID` é gerado na borda (ou aceito do cliente, se
  tiver formato seguro). O `traceparent` W3C é criado ou continuado. Os dois
  são repassados em **toda** chamada HTTP de saída (`correlation.Inject`).
  Por isso a mesma compra aparece com o mesmo `request_id` e `trace_id` no
  tickets, no auth e no events.
- **Métricas** em `/metrics`:
  - `http_requests_total{method,route,status}` e `http_request_duration_seconds`;
  - `external_requests_total{target,outcome}`, `external_retries_total` e
    `circuit_breaker_state`;
  - `auth_tokens_issued_total`.

  O label `route` usa o **padrão** da rota (`/api/v1/events/{id}`), nunca o
  id. Cada métrica também tem um teto de séries (`overflow`).

```bash
docker compose logs --no-log-prefix tickets-service events-service auth-service \
  | grep '"request_id":"demo-compra-001"' | jq -c '{service,msg,route,status,trace_id}'
```

## Estrutura

```text
ticketing/
├── .env.example                  # modelo dos segredos (o .env real não é versionado)
├── docker-compose.yml            # 3 serviços + 2 bancos + front, com healthchecks
├── Makefile
├── docs/RUBRICA.md               # itens 1-10 da rubrica -> onde está no código
├── docs/PARTE2.md                # itens 7-10 em detalhe + roteiro de demo
├── pkg/                          # módulo compartilhado (sem regra de negócio)
│   ├── authjwt/                  # emissão/validação de JWT + middleware 401/403
│   ├── correlation/              # X-Request-ID + W3C traceparent
│   ├── logging/                  # slog JSON + log de acesso correlacionado
│   ├── metrics/                  # contador/histograma/gauge Prometheus
│   ├── ratelimit/                # token bucket por IP
│   └── resilience/               # circuit breaker + retry com backoff
├── services/
│   ├── events/                   # parte 1 + client ViaCEP resiliente + rota interna JWT
│   │   └── internal/{config,domain,service,storage,clients/viacep,transport/rest}
│   ├── auth/                     # client_credentials -> JWT com escopos
│   │   └── internal/{config,credentials,token,transport/rest}
│   └── tickets/                  # compra de ingressos, banco próprio
│       └── internal/{config,domain,service,storage,clients/{auth,events},transport/rest}
├── frontend/                     # nginx + páginas (compra via tickets-service)
└── scripts/{demo.sh,smoke.sh}
```
