# Build context: raiz do repositorio (o servico usa o modulo compartilhado pkg/).
#   docker build -f services/tickets/Dockerfile .

# ---------- build ----------
FROM golang:1.23-alpine AS builder

ARG APP_VERSION=0.2.0
WORKDIR /src

# 1. Dependencias primeiro (camada em cache enquanto go.mod/go.sum nao mudam).
#    O pkg/ entra junto porque o go.mod do servico aponta para ../../pkg.
COPY pkg/go.mod pkg/go.sum ./pkg/
COPY services/tickets/go.mod services/tickets/go.sum ./services/tickets/
WORKDIR /src/services/tickets
RUN go mod download

# 2. Codigo.
WORKDIR /src
COPY pkg/ ./pkg/
COPY services/tickets/ ./services/tickets/
WORKDIR /src/services/tickets

# CGO desabilitado -> binario estatico; -trimpath/-s -w deixam menor.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${APP_VERSION}" \
    -o /out/app ./cmd/api

# ---------- runtime ----------
# Imagem final so com o binario: sem Go, sem codigo-fonte, sem toolchain.
# (alpine para ter o wget do busybox usado no healthcheck do compose.)
FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 appuser

COPY --from=builder /out/app /usr/local/bin/tickets-service

USER appuser
EXPOSE 8082

ENTRYPOINT ["/usr/local/bin/tickets-service"]
