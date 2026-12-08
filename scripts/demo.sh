#!/usr/bin/env bash
# Menu interativo para demonstrar a API durante a apresentacao.
# Cada opcao mostra a requisicao, o status HTTP e a resposta.
# Uso: ./scripts/demo.sh   (ou: make demo)
set -u

BASE="${BASE:-http://localhost:8080}"
API="$BASE/api/v1"
AUTH="${AUTH:-http://localhost:8081}"
TICKETS="${TICKETS:-http://localhost:8082}"
LAST_ID=""

# Segredos dos clientes vem do .env (o mesmo que o docker compose usa).
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
if [ -f "$ROOT/.env" ]; then
  set -a; . "$ROOT/.env"; set +a
fi

BOLD=$'\033[1m'; BLUE=$'\033[1;34m'; GREEN=$'\033[1;32m'
YELLOW=$'\033[1;33m'; RED=$'\033[1;31m'; DIM=$'\033[2m'; RESET=$'\033[0m'

# Formata JSON se o jq existir; senao imprime cru.
pretty() {
  if command -v jq >/dev/null 2>&1; then jq . 2>/dev/null || cat; else cat; fi
}

# call METODO URL [JSON] [HEADER]: mostra requisicao, status colorido e corpo.
call() {
  local method="$1" url="$2" body="${3:-}" hdr="${4:-}" out status
  printf "\n%s→ %s %s%s\n" "$BLUE" "$method" "$url" "$RESET"
  [ -n "$hdr" ] && printf "%s%s%s\n" "$DIM" "${hdr:0:60}..." "$RESET"
  [ -n "$body" ] && printf "%s%s%s\n" "$DIM" "$body" "$RESET"

  local args=(-sS -X "$method" -w $'\n%{http_code}' "$url")
  [ -n "$body" ] && args+=(-H 'Content-Type: application/json' -d "$body")
  [ -n "$hdr" ] && args+=(-H "$hdr")

  if ! out=$(curl "${args[@]}" 2>&1); then
    printf "%sNao foi possivel conectar. O servico esta no ar? (make up)%s\n" "$RED" "$RESET"
    return 1
  fi
  status="${out##*$'\n'}"
  RESPONSE="${out%$'\n'*}"

  local color="$GREEN"
  case "$status" in 4*) color="$YELLOW" ;; 5*) color="$RED" ;; esac
  printf "%sStatus: %s%s\n" "$color" "$status" "$RESET"
  [ -n "$RESPONSE" ] && printf "%s\n" "$RESPONSE" | pretty
  return 0
}

# Extrai o id da ultima resposta (sem depender do jq).
remember_id() {
  local id
  id=$(printf "%s" "$RESPONSE" | grep -o '"id":"[^"]*"' | head -n1 | cut -d'"' -f4)
  [ -n "$id" ] && LAST_ID="$id"
}

# ask "pergunta" "padrao" -> ecoa a resposta (ou o padrao se vazio)
ask() {
  local reply
  read -r -p "$1 [$2]: " reply
  printf "%s" "${reply:-$2}"
}

# Pede um id, sugerindo o ultimo criado.
ask_id() {
  local def="${LAST_ID:-00000000-0000-0000-0000-000000000000}"
  ask "ID do evento" "$def"
}

future_date() {
  date -d "+90 days" +"%d/%m/%Y" 2>/dev/null || echo "15/03/2027"
}

health() {
  call GET "$BASE/healthz"
  call GET "$BASE/readyz"
}

list_events() {
  local city status opt query=""
  city=$(ask "Cidade" "todas")
  [ "$city" = "todas" ] && city=""

  printf "Status: 1) todos  2) rascunho  3) publicado  4) cancelado\n"
  opt=$(ask "Escolha" "1")
  case "$opt" in
    2) status="draft" ;;
    3) status="published" ;;
    4) status="cancelled" ;;
    *) status="" ;;
  esac

  [ -n "$city" ] && query="city=$city"
  [ -n "$status" ] && query="${query:+$query&}status=$status"
  call GET "$API/events${query:+?$query}"
}

create_event() {
  local name venue city starts cap price
  printf "%sNovo evento (Enter aceita o valor entre colchetes)%s\n" "$BOLD" "$RESET"
  name=$(ask "Nome" "Show de Encerramento")
  venue=$(ask "Local" "Centro de Eventos")
  city=$(ask "Cidade" "Ararangua")
  starts=$(ask "Data (dd/mm/aaaa)" "$(future_date)")
  # A API espera RFC3339; convertemos dd/mm/aaaa para esse formato.
  if [[ "$starts" =~ ^([0-9]{2})/([0-9]{2})/([0-9]{4})$ ]]; then
    starts="${BASH_REMATCH[3]}-${BASH_REMATCH[2]}-${BASH_REMATCH[1]}T20:00:00Z"
  else
    printf "%sData fora do formato dd/mm/aaaa; enviando como digitada.%s\n" "$YELLOW" "$RESET"
  fi
  cap=$(ask "Capacidade" "1200")
  price=$(ask "Preco em reais (ex: 85 ou 85,50)" "85")
  # A API guarda o preco em centavos (inteiro), entao convertemos aqui.
  price=$(printf "%s" "${price//,/.}" | awk '{ printf "%d", $1 * 100 + 0.5 }')

  call POST "$API/events" "{\"name\":\"$name\",\"description\":\"Criado pela demo\",\"venue\":\"$venue\",\"city\":\"$city\",\"starts_at\":\"$starts\",\"capacity\":$cap,\"price_cents\":$price}" || return
  remember_id
  [ -n "$LAST_ID" ] && printf "\n%sID guardado para as proximas opcoes: %s%s\n" "$GREEN" "$LAST_ID" "$RESET"
}

get_event()     { call GET    "$API/events/$(ask_id)"; }
publish_event() { call POST   "$API/events/$(ask_id)/publish"; }
cancel_event()  { call POST   "$API/events/$(ask_id)/cancel"; }
delete_event()  { call DELETE "$API/events/$(ask_id)"; }

lookup_cep() {
  call GET "$API/addresses/$(ask "CEP" "01001000")"
}

show_errors() {
  printf "\n%s== Erros de negocio ==%s\n" "$BOLD" "$RESET"
  printf "%sCEP invalido (esperado 400)%s" "$DIM" "$RESET";      call GET "$API/addresses/123"
  printf "%sCEP inexistente (esperado 404)%s" "$DIM" "$RESET";   call GET "$API/addresses/88900000"
  printf "%sEvento inexistente (esperado 404)%s" "$DIM" "$RESET"; call GET "$API/events/00000000-0000-0000-0000-000000000000"
  printf "%sID mal formado (esperado 400)%s" "$DIM" "$RESET";    call GET "$API/events/abc"
  printf "%sPayload vazio (esperado 422)%s" "$DIM" "$RESET";     call POST "$API/events" '{"name":"","capacity":0}'
}

# ---------------------------------------------------------------- Parte 2

# get_token CLIENTE SEGREDO -> imprime o access_token (vazio se falhar)
get_token() {
  curl -sS -u "$1:$2" -d grant_type=client_credentials "$AUTH/oauth/token" \
    | grep -o '"access_token":"[^"]*"' | cut -d'"' -f4
}

# token_call CLIENTE SEGREDO: mostra o pedido de token (form + HTTP Basic),
# como o tickets-service faz por dentro.
token_call() {
  local out status color="$GREEN"
  printf "\n%s→ POST %s/oauth/token  (Basic %s:****, grant_type=client_credentials)%s\n" "$BLUE" "$AUTH" "$1" "$RESET"
  if ! out=$(curl -sS -u "$1:$2" -d grant_type=client_credentials -w $'\n%{http_code}' "$AUTH/oauth/token" 2>&1); then
    printf "%sNao foi possivel conectar ao auth-service.%s\n" "$RED" "$RESET"; return 1
  fi
  status="${out##*$'\n'}"; RESPONSE="${out%$'\n'*}"
  case "$status" in 4*) color="$YELLOW" ;; 5*) color="$RED" ;; esac
  printf "%sStatus: %s%s\n" "$color" "$status" "$RESET"
  printf "%s\n" "$RESPONSE" | pretty
}

need_secrets() {
  if [ -z "${TICKETS_CLIENT_SECRET:-}" ] || [ -z "${REPORTS_CLIENT_SECRET:-}" ]; then
    printf "%sSegredos nao encontrados. Crie o .env (make env) e suba de novo.%s\n" "$RED" "$RESET"
    return 1
  fi
}

internal_ok() {
  need_secrets || return
  printf "\n%s1) tickets-service pede token ao auth-service (client_credentials)%s" "$BOLD" "$RESET"
  token_call tickets-service "$TICKETS_CLIENT_SECRET" || return
  local tok; tok=$(get_token tickets-service "$TICKETS_CLIENT_SECRET")
  printf "\n%sPayload do JWT (identidade + escopo):%s\n" "$BOLD" "$RESET"
  local p; p=$(printf "%s" "$tok" | cut -d. -f2 | tr '_-' '/+')
  while [ $(( ${#p} % 4 )) -ne 0 ]; do p="$p="; done
  printf "%s" "$p" | base64 -d 2>/dev/null | pretty
  printf "\n%s2) Chama a rota interna do events-service com o token%s" "$BOLD" "$RESET"
  call GET "$BASE/internal/v1/events/$(ask_id)" "" "Authorization: Bearer $tok"
}

auth_errors() {
  need_secrets || return
  local id tok rep; id=$(ask_id)
  tok=$(get_token tickets-service "$TICKETS_CLIENT_SECRET")
  rep=$(get_token reports-service "$REPORTS_CLIENT_SECRET")
  printf "\n%sSem token (esperado 401)%s" "$DIM" "$RESET";                    call GET "$BASE/internal/v1/events/$id"
  printf "%sToken adulterado (esperado 401)%s" "$DIM" "$RESET";               call GET "$BASE/internal/v1/events/$id" "" "Authorization: Bearer ${tok}x"
  printf "%sreports-service: token valido SEM events:read (esperado 403)%s" "$DIM" "$RESET"
  call GET "$BASE/internal/v1/events/$id" "" "Authorization: Bearer $rep"
  printf "%sSegredo errado no auth-service (esperado 401)%s" "$DIM" "$RESET"
  token_call tickets-service errado
}

buy_ticket() {
  local id qty email
  printf "%sO evento precisa estar PUBLICADO (opcao 5).%s\n" "$DIM" "$RESET"
  id=$(ask_id); qty=$(ask "Quantidade" "2"); email=$(ask "Email" "aluno@ufsc.br")
  LAST_REQ="demo-compra-$(date +%H%M%S)"
  call POST "$TICKETS/api/v1/tickets" "{\"event_id\":\"$id\",\"quantity\":$qty,\"buyer_email\":\"$email\"}" "X-Request-ID: $LAST_REQ"
  printf "\n%sX-Request-ID usado: %s (opcao 13 mostra os logs)%s\n" "$GREEN" "$LAST_REQ" "$RESET"
}

trace_logs() {
  local req; req=$(ask "X-Request-ID" "${LAST_REQ:-demo-compra}")
  printf "\n%sLinhas de log com request_id=%s em todos os servicos:%s\n" "$BOLD" "$req" "$RESET"
  docker compose -f "$ROOT/docker-compose.yml" logs --no-log-prefix auth-service events-service tickets-service 2>/dev/null \
    | grep "\"request_id\":\"$req\"" \
    | if command -v jq >/dev/null 2>&1; then
        jq -c '{service, msg, route, status, trace_id, span_id, parent_span_id}'
      else cat; fi
  printf "%sMesmo trace_id nos 3 servicos; o parent_span_id do events e do auth e o span do tickets.%s\n" "$DIM" "$RESET"
}

rate_limit() {
  printf "\n%s8 consultas de CEP seguidas (limite: rajada de 5, 1/s por IP)%s\n" "$BOLD" "$RESET"
  local i code
  for i in 1 2 3 4 5 6 7 8; do
    code=$(curl -s -o /dev/null -w '%{http_code}' "$API/addresses/01001000")
    printf "  %d -> %s\n" "$i" "$code"
  done
  call GET "$API/addresses/01001000"
}

circuit_breaker() {
  local id pend; id=$(ask_id)
  printf "\n%s1) Compra com tudo no ar: 201 confirmada (guarda o evento no cache do tickets)%s" "$BOLD" "$RESET"
  call POST "$TICKETS/api/v1/tickets" "{\"event_id\":\"$id\",\"quantity\":1,\"buyer_email\":\"cb@ufsc.br\"}"
  printf "\n%s2) Derrubando o events-service...%s\n" "$BOLD" "$RESET"
  docker compose -f "$ROOT/docker-compose.yml" stop events-service >/dev/null 2>&1
  printf "%s3) Mesma compra: retry com backoff falha; FALLBACK = reserva PENDENTE (202).%s\n" "$BOLD" "$RESET"
  printf "%s   Sem o events no ar a venda NAO e confirmada (falha fechada).%s" "$DIM" "$RESET"
  call POST "$TICKETS/api/v1/tickets" "{\"event_id\":\"$id\",\"quantity\":1,\"buyer_email\":\"cb@ufsc.br\"}"
  pend=$(printf "%s" "$RESPONSE" | grep -o '"id":"[^"]*"' | head -n1 | cut -d'"' -f4)
  printf "%s4) Evento nunca visto: 502, depois circuito ABERTO -> 503 + Retry-After sem nem chamar o events%s" "$BOLD" "$RESET"
  local x="{\"event_id\":\"99999999-9999-9999-9999-999999999999\",\"quantity\":1,\"buyer_email\":\"cb@ufsc.br\"}"
  call POST "$TICKETS/api/v1/tickets" "$x"
  call POST "$TICKETS/api/v1/tickets" "$x"
  call POST "$TICKETS/api/v1/tickets" "$x"
  printf "\n%sEstado do circuito (0 fechado, 1 meio-aberto, 2 aberto):%s\n" "$BOLD" "$RESET"
  curl -s "$TICKETS/metrics" | grep '^circuit_breaker_state'
  printf "\n%s5) Religando o events-service e esperando o circuito fechar e a reconciliacao rodar (~25s)...%s\n" "$BOLD" "$RESET"
  docker compose -f "$ROOT/docker-compose.yml" start events-service >/dev/null 2>&1
  sleep 25
  if [ -n "$pend" ]; then
    printf "%s6) A reserva pendente foi confirmada pela reconciliacao (status=confirmed)%s" "$BOLD" "$RESET"
    call GET "$TICKETS/api/v1/tickets/$pend"
  fi
  curl -s "$TICKETS/metrics" | grep '^circuit_breaker_state'
}

show_metrics() {
  printf "\n%sevents-service%s\n" "$BOLD" "$RESET"
  curl -s "$BASE/metrics" | grep -E '^(http_requests_total|external_requests_total|circuit_breaker_state)' | head -20
  printf "\n%stickets-service%s\n" "$BOLD" "$RESET"
  curl -s "$TICKETS/metrics" | grep -E '^(http_requests_total|external_requests_total|external_retries_total|circuit_breaker_state)'
  printf "\n%sauth-service%s\n" "$BOLD" "$RESET"
  curl -s "$AUTH/metrics" | grep -E '^auth_'
  printf "\n%sLabels so com padrao de rota (/api/v1/events/{id}), nunca com ids.%s\n" "$DIM" "$RESET"
}

menu() {
  printf "\n%s=========== ticketing (events / tickets / auth) ===========%s\n" "$BOLD" "$RESET"
  printf "  API: %s   |   ultimo evento: %s\n" "$BASE" "${LAST_ID:-nenhum}"
  cat <<'EOF'
  1) Saude do servico (healthz / readyz)
  2) Listar eventos
  3) Criar evento
  4) Buscar evento por ID
  5) Publicar evento
  6) Cancelar evento
  7) Remover evento
  8) Consultar CEP (API externa ViaCEP)
  9) Mostrar erros de negocio (400 / 404 / 422)
  ---------------- Parte 2 ----------------
 10) Token do tickets-service + rota interna (200)
 11) Auth: 401 sem token / 401 adulterado / 403 sem escopo
 12) Comprar ingresso (tickets -> events com JWT)
 13) Logs da mesma requisicao nos 3 servicos (request_id/trace_id)
 14) Rate limit na consulta de CEP (429)
 15) Circuit breaker: derrubar o events-service e comprar
 16) Metricas (/metrics)
  0) Sair
EOF
}

while true; do
  menu
  read -r -p "Opcao: " opt
  case "$opt" in
    1) health ;;
    2) list_events ;;
    3) create_event ;;
    4) get_event ;;
    5) publish_event ;;
    6) cancel_event ;;
    7) delete_event ;;
    8) lookup_cep ;;
    9) show_errors ;;
    10) internal_ok ;;
    11) auth_errors ;;
    12) buy_ticket ;;
    13) trace_logs ;;
    14) rate_limit ;;
    15) circuit_breaker ;;
    16) show_metrics ;;
    0|q|Q) printf "Ate mais.\n"; exit 0 ;;
    *) printf "%sOpcao invalida.%s\n" "$YELLOW" "$RESET" ;;
  esac
  printf "\n"
  read -r -p "Enter para voltar ao menu..." _
done
