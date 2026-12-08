.PHONY: env up down logs rebuild tidy run test smoke demo clean

SERVICES := events auth tickets
MODULES  := pkg $(addprefix services/,$(SERVICES))

# Cria o .env a partir do modelo (nao sobrescreve um .env existente).
env:
	@test -f .env && echo ".env ja existe" || (cp .env.example .env && echo ".env criado a partir do .env.example")

up: env
	docker compose up --build -d
	@echo "events  http://localhost:8080   (Swagger em /docs)"
	@echo "auth    http://localhost:8081"
	@echo "tickets http://localhost:8082"
	@echo "front   http://localhost:3000"

down:
	docker compose down

clean:
	docker compose down -v

# Logs dos 3 servicos juntos (cada linha e JSON com request_id e trace_id).
logs:
	docker compose logs -f events-service tickets-service auth-service

rebuild:
	docker compose up --build -d --force-recreate events-service tickets-service auth-service

# Roda o events-service fora do Docker, apontando para o Postgres em 5433.
# Precisa de um .env com EVENTS_DB_PASSWORD e JWT_SIGNING_KEY.
run:
	set -a && . ./.env && set +a && cd services/events && \
	DATABASE_URL="postgres://events:$$EVENTS_DB_PASSWORD@localhost:5433/eventsdb?sslmode=disable" \
	LOG_LEVEL=debug go run ./cmd/api

tidy:
	@for m in $(MODULES); do echo "== $$m"; (cd $$m && go mod tidy) || exit 1; done

# Testes de unidade de todos os modulos (nao precisam de banco nem de rede).
test:
	@for m in $(MODULES); do echo "== $$m"; (cd $$m && go test ./...) || exit 1; done

smoke:
	./scripts/smoke.sh

demo:
	./scripts/demo.sh
