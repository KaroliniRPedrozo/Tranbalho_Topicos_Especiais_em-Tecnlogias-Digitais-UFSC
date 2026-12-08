# Parte 2: rubrica × código

Este documento mostra, para cada item da rubrica, o que foi feito, onde está no
código e como demonstrar. Os comandos assumem `make up` rodando e o `.env`
criado (`make env`). As opções citadas são do menu `make demo`.

## Visão geral do fluxo novo

1. O cliente faz `POST /api/v1/tickets` no **tickets-service**.
2. O tickets pede um token ao **auth-service** (`client_credentials`, identidade
   `tickets-service`, escopo `events:read`). O token fica em cache até perto de
   vencer.
3. O tickets chama `GET /internal/v1/events/{id}` no **events-service** com
   `Authorization: Bearer <jwt>`, `X-Request-ID` e `traceparent`. A chamada
   passa por timeout, retry com backoff e circuit breaker. Se o events estiver
   fora, o fallback é uma **reserva pendente**: a venda não é confirmada sem
   o events no ar (veja 7.2).
4. O tickets confere as regras (publicado, data futura, capacidade) e grava no
   **tickets-db** dentro de uma transação com lock por evento.
5. Um processo em segundo plano (`Reconcile`, a cada 10s) resolve as reservas
   pendentes consultando o events **ao vivo**: evento à venda vira
   `confirmed`; cancelado, fora de venda ou inexistente vira `cancelled`.

---

## 7. Resiliência em chamadas externas

### 7.1 Toda chamada HTTP de saída tem `context` com timeout e `http.Client` com `Timeout`

Há três chamadas de saída no projeto, e todas seguem o mesmo padrão:

| Chamada               | Arquivo                                                   | Timeout                         |
| --------------------- | --------------------------------------------------------- | ------------------------------- |
| events → ViaCEP       | `services/events/internal/clients/viacep/client.go`       | `VIACEP_TIMEOUT` (3s no compose) |
| tickets → events      | `services/tickets/internal/clients/events/client.go`      | `EVENTS_TIMEOUT` (2s)           |
| tickets → auth        | `services/tickets/internal/clients/auth/token_source.go`  | `AUTH_TIMEOUT` (2s)             |

Em cada uma:

- `context.WithTimeout` é aplicado por tentativa, herdando o cancelamento da
  requisição original;
- `&http.Client{Timeout: timeout}` serve de segunda barreira;
- `defer resp.Body.Close()` sempre;
- o `StatusCode` é conferido antes de decodificar.

Os testes `TestClient_TemTimeoutNoHTTPClient`, um em cada serviço, garantem que
o client nunca fica sem timeout.

### 7.2 Circuit breaker com estados claros e fallback

- **Implementação:** `pkg/resilience/breaker.go`. O breaker tem os estados
  `Closed`, `Open` e `HalfOpen`, com `FailureThreshold` falhas seguidas para
  abrir. Depois de `OpenTimeout`, passa a meio-aberto e deixa 1 chamada de
  teste: se ela der certo, fecha; se falhar, reabre. Cada transição gera log e
  atualiza a métrica `circuit_breaker_state`.
- **Só falha de infraestrutura conta.** O `IsFailure` ignora erro de negócio
  (CEP inexistente, evento 404), porque nesses casos o serviço respondeu
  corretamente.
- **Fallback definido:**

  | Onde             | Breaker aberto (ou falha) **com** cache            | **Sem** cache                                  |
  | ---------------- | -------------------------------------------------- | ---------------------------------------------- |
  | ViaCEP (events)  | 200 com o último endereço, `"source":"cache"`      | 503 `circuit_open` + `Retry-After`             |
  | events (tickets) | **202 reserva `pending`** (lugares guardados, venda NÃO confirmada); a reconciliação confirma ou cancela quando o events volta | 503 `events_unavailable` + `Retry-After` |

  **Falha fechada na compra.** O dado em cache pode estar desatualizado (o
  evento pode ter sido cancelado no meio-tempo). Por isso, com o events fora,
  o tickets não confirma a venda. Ele guarda os lugares como `pending` e
  responde **202 Accepted** com `Location`. A rotina `Reconcile`
  (`tickets/internal/service/purchase.go`) só confirma depois de consultar o
  events **ao vivo**. Se o cache já diz que o evento não está à venda, a compra
  é recusada na hora (409). Testes: `TestPurchase_ComCacheViraReservaPendente`
  e `TestReconcile`.

- **Testes:** `TestBreaker_CicloCompleto` (todas as transições),
  `TestResilient_CircuitoAbreEFallbackDeCache` e
  `TestGetEvent_CircuitBreakerEFallback`.
- **Demo:** opção 15 do menu. Ela derruba o events-service, faz a compra e
  mostra o 202 com `status: pending`. Com um evento desconhecido, a resposta é 502 e,
  com o circuito já aberto, 503 + `Retry-After`. No fim, o menu religa o
  events-service, espera o circuito fechar e mostra a reserva já `confirmed`.

### 7.3 Retry com backoff, só em erro re-tentável

- **Implementação:** `pkg/resilience/retry.go`. O backoff é exponencial
  (`base·2^(n-1)`, com limite) e tem *equal jitter*, para os clientes não
  re-tentarem todos no mesmo instante. A espera respeita o `ctx`, então
  cancelamento interrompe o retry.
- **O que é re-tentado** (`IsTransient`): timeout, conexão recusada ou
  resetada, e erros marcados com `MarkTransient`, que os clients usam para
  respostas 429/5xx.
- **O que NUNCA é re-tentado:** 400, 404, validação, 401/403 de credencial
  recusada. Um 401 do events tem tratamento à parte: o tickets descarta o token
  em cache e faz **uma** nova chamada com token novo.
- **Testes:** `TestRetry_TentaDeNovoSoEmErroTransiente`,
  `TestResilient_SemRetryEmErroDeNegocio`,
  `TestGetEvent_RetrySoEmTransiente` (o 404 faz uma chamada só e o timeout faz
  3) e `TestToken_CredencialRecusadaNaoRepete`.

### 7.4 Rate limiting nos endpoints sensíveis

Implementação em `pkg/ratelimit`: token bucket por IP. A chave vem do
`RemoteAddr`, sem confiar em `X-Forwarded-For`, que é forjável. Quando o limite
estoura, a resposta é **429 + `Retry-After`**.

| Endpoint                        | Por que é sensível                    | Limite (compose)  |
| ------------------------------- | ------------------------------------- | ----------------- |
| `GET /api/v1/addresses/{cep}`   | cada chamada bate numa API externa    | 1/s, rajada 5     |
| `POST /oauth/token`             | força bruta de segredo                | 1/s, rajada 5     |
| `POST /api/v1/tickets`          | robô comprando tudo                   | 2/s, rajada 5     |

Demo: opção 14 do menu, que faz 8 consultas seguidas (as 5 primeiras dão 200 e
as seguintes 429).

---

## 8. Observabilidade

### 8.1 Logging estruturado com contexto

Os logs usam `log/slog` em JSON, sem `fmt.Println`. Cada linha leva:

- `level`, `service`, `env`, `request_id`, `trace_id`, `span_id` e
  `parent_span_id`;
- `route`, `status` e `duration_ms`;
- campos de negócio (`event_id`, `ticket_id`, `client_id`) e, nos retries, a
  `tentativa` e a `espera`.

O nível segue o status: 5xx sai como `ERROR` e 4xx como `WARN`. O segredo do
cliente nunca é logado.

### 8.2 Request ID gerado na borda e propagado

O `pkg/correlation` implementa duas peças:

- `Middleware`: aceita o `X-Request-ID` do cliente se ele passar na validação
  (`[A-Za-z0-9._-]{1,64}`, contra log injection); senão, gera um novo;
- `Inject(ctx, req)`: copia o id para toda requisição de saída.

Teste fim a fim, feito durante o desenvolvimento, de uma compra com
`X-Request-ID: demo-compra-001`:

```text
auth-service    requisicao concluida /oauth/token              trace=e2c72c78… span=5b6984ae… parent=51a5e450…
events-service  requisicao concluida /internal/v1/events/{id}  trace=e2c72c78… span=e1566d5e… parent=51a5e450…
tickets-service requisicao concluida /api/v1/tickets            trace=e2c72c78… span=51a5e450… parent=
```

Para reproduzir: opção 12 (compra), depois opção 13 (logs da mesma requisição
nos 3 serviços).

### 8.3 Métricas sem estourar cardinalidade

O `pkg/metrics` expõe o formato Prometheus em `GET /metrics` de cada serviço.

- O label `route` vem do **padrão** do chi (`/api/v1/events/{id}`). O teste
  `TestMetricas_UsamPadraoDaRota` confere que o id não aparece.
- O label `method` é normalizado: método desconhecido vira `OTHER`.
- O label `outcome` das chamadas externas é um conjunto fechado (`success`,
  `business_error`, `infra_error`, `circuit_open`, `fallback_cache`).
- Cada métrica tem um teto de 200 séries. Passou disso, os valores caem na
  série `overflow` (`TestTetoDeCardinalidade`).
- Nada de id de evento ou aluno, CEP ou timestamp como label.

Demo: opção 16 do menu.

### 8.4 `traceparent` atravessa a chamada HTTP

O `traceparent` W3C (`00-<trace-id>-<span-id>-01`) é lido na entrada, que cria
um span filho, e é **enviado** nas chamadas de saída. Prova:

- o mesmo `trace_id` aparece nos logs dos 3 serviços (8.2 acima);
- o `parent_span_id` do events e do auth é o `span_id` do tickets;
- o teste `TestGetEvent_PropagaCorrelacaoEToken` verifica o header que chega
  no servidor de destino;
- o teste `TestCorrelacao_ContinuaTraceRecebido` verifica que o events
  continua o trace recebido.

Não há coletor (Jaeger/Tempo). A correlação é feita pelos logs.

---

## 9. Autenticação e autorização entre serviços

### 9.1 Identidade por chamador e token, nada de chave estática única

O `auth-service` implementa o grant OAuth2 **client_credentials**.

- Cada serviço chamador tem `client_id`, segredo e escopos próprios
  (`AUTH_CLIENTS` + `CLIENT_SECRET_<ID>`).
- O token é um JWT que **expira** (`TOKEN_TTL`, 5 min).
- O tickets renova o token sozinho 30s antes de vencer
  (`TestToken_RenovaAntesDeVencer`).
- O segredo de um cliente não autentica outro (`TestLoadEAuthenticate`).

### 9.2 401 ≠ 403

O middleware fica em `pkg/authjwt/middleware.go`:

| Situação                                            | Status | `code`               |
| --------------------------------------------------- | ------ | -------------------- |
| sem `Authorization: Bearer`                         | 401    | `missing_token`      |
| assinatura/emissor/audiência/algoritmo inválido     | 401    | `invalid_token`      |
| token expirado                                      | 401    | `token_expired`      |
| token válido, sem o escopo `events:read`            | 403    | `insufficient_scope` |

Todo 401 vem com `WWW-Authenticate`. Testes: `TestRequire_401x403` e
`TestRotaInterna_401x403x200`. Demo: opção 11 do menu (o `reports-service`
recebe token válido, mas só com `reports:read`, e leva 403).

### 9.3 Biblioteca madura e algoritmo imposto pelo verificador

O projeto usa `github.com/golang-jwt/jwt/v5`; nada de assinatura feita à mão.
Em `pkg/authjwt/authjwt.go`, o verificador usa:

- `jwt.WithValidMethods([]string{"HS256"})`: o algoritmo é decidido por quem
  **verifica**, nunca pelo campo `alg` do token;
- o keyfunc também confere `*jwt.SigningMethodHMAC`;
- `WithIssuer`, `WithAudience`, `WithExpirationRequired` e `WithIssuedAt`.

O teste `TestVerify_Rejeicoes` cobre token com `alg:none`, HS512 com a mesma
chave, outra chave, outra audiência e token expirado.

### 9.4 Token com permissão (escopo), não tudo-ou-nada

As claims são `sub` (quem chamou) e `scope` (o que pode, ex: `events:read`). A
rota exige o escopo específico com `Verifier.Require("events:read", ...)`. O
cliente pode pedir um **subconjunto** dos seus escopos (menor privilégio). Se
pedir um escopo que não tem, recebe 400 `invalid_scope`.

### 9.5 Segredos só no ambiente

- `JWT_SIGNING_KEY`, `CLIENT_SECRET_*`, `CLIENT_SECRET` e as senhas dos bancos
  vêm de variável de ambiente, carregadas do `.env`.
- O serviço **não sobe** sem a chave ou com chave curta (menos de 32
  caracteres). O teste é `TestLoad_ChaveJWTObrigatoriaEForte`.
- O `.env.example` documenta tudo que precisa ser preenchido e explica como
  gerar valores com `openssl rand -hex 32`.

---

## 10. Containerização e orquestração

### 10.1 Dockerfile multi-stage enxuto

`services/*/Dockerfile`:

- o estágio `golang:1.23-alpine` compila um binário estático
  (`CGO_ENABLED=0`, `-trimpath -s -w`);
- o estágio final `alpine:3.20` leva **só o binário**, sem toolchain, roda como
  usuário sem privilégio e mantém o `wget` do busybox para o healthcheck;
- o `.dockerignore` tira `.git`, `.env`, docs e testes do contexto de build.

### 10.2 Compose com healthcheck e `depends_on: service_healthy`

- Os bancos usam `pg_isready`.
- Os serviços usam `/readyz`, que exige banco ok, ou `/healthz`.
- O tickets só sobe depois de `tickets-db`, `auth-service` e `events-service`
  saudáveis.
- O front espera o events e o tickets.

### 10.3 Nenhum segredo commitado

- O `docker-compose.yml` usa `${VAR:?mensagem}`. As senhas fixas da parte 1
  (`POSTGRES_PASSWORD: events`) saíram do arquivo.
- O `.gitignore` ignora `.env` e `.env.*`, exceto `.env.example`.

### 10.4 Não morre irrecuperável se subir antes da dependência

- Na partida, `storage.Connect` tenta N vezes com **backoff exponencial**
  (1s, 2s, 4s… até 10s), logando cada tentativa. Se não conseguir, sai com
  erro claro (`sem conexao com o postgres apos N tentativas`), e o
  `restart: unless-stopped` sobe o container de novo. Nada fica travado em
  silêncio.
- Em runtime, o pool do pgx reconecta sozinho e o `/readyz` reflete o estado
  do banco.
- O tickets não depende do auth na partida. O token é pedido na primeira
  compra, com retry.

---

## Como rodar os testes

```bash
make test
```

| Módulo            | O que cobre                                                                 |
| ----------------- | --------------------------------------------------------------------------- |
| `pkg`             | breaker (ciclo completo), retry/backoff, rate limit, métricas e cardinalidade, JWT (`alg:none`, expirado, 401/403), traceparent |
| `services/events` | testes da parte 1 + client ViaCEP resiliente, rota interna 401/403/200, 503 do breaker, 429, `/metrics` |
| `services/auth`   | cadastro de clientes, regra de escopo, endpoint `/oauth/token` (200/400/401/429) |
| `services/tickets`| regras de compra (fake), client do events (propagação, retry, breaker, fallback, renovação de token), mapeamento de erros HTTP |
