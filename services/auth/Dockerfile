# Build context: raiz do repositorio (o servico usa o modulo compartilhado pkg/).
#   docker build -f services/auth/Dockerfile .

# ---------- build ----------
FROM golang:1.23-alpine AS builder

ARG APP_VERSION=0.2.0
WORKDIR /src

# 1. Dependencias primeiro (camada em cache enquanto go.mod/go.sum nao mudam).
#    O pkg/ entra junto porque o go.mod do servico aponta para ../../pkg.
COPY pkg/go.mod pkg/go.sum ./pkg/
COPY services/auth/go.mod services/auth/go.sum ./services/auth/
WORKDIR /src/services/auth
RUN go mod download

# 2. Codigo.
WORKDIR /src
COPY pkg/ ./pkg/
COPY services/auth/ ./services/auth/
WORKDIR /src/services/auth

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

COPY --from=builder /out/app /usr/local/bin/auth-service

USER appuser
EXPOSE 8081

ENTRYPOINT ["/usr/local/bin/auth-service"]
