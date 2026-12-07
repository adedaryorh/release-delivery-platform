.DEFAULT_GOAL := help

PROJECT_DIR := $(abspath $(dir $(lastword $(MAKEFILE_LIST))))
COMPOSE ?= docker compose
COMPOSE_RUN = cd "$(PROJECT_DIR)" && $(COMPOSE)
SERVICE ?=
TAIL ?= 100

.PHONY: help env config up down status logs health grafana-password test test-api test-ai test-frontend

help:
	@printf '%s\n' \
		'make env              Generate .env if it is missing' \
		'make config           Validate Compose and .env quietly' \
		'make up               Build and start the full stack' \
		'make status           Show running services' \
		'make health           Check API liveness and readiness' \
		'make logs             Follow logs (optional SERVICE=api, TAIL=100)' \
		'make grafana-password Show the initial Grafana password privately' \
		'make test             Run Go tests and build the frontend' \
		'make down             Stop the stack and preserve data volumes'

env:
	@cd "$(PROJECT_DIR)" && if [ -f .env ]; then printf '%s\n' 'Using existing .env'; else python3 scripts/init-env.py; fi

config: env
	@$(COMPOSE_RUN) config --quiet

up: config
	$(COMPOSE_RUN) up -d --build

down:
	$(COMPOSE_RUN) down

status:
	$(COMPOSE_RUN) ps

logs:
	$(COMPOSE_RUN) logs --follow --tail="$(TAIL)" $(SERVICE)

health:
	$(COMPOSE_RUN) exec -T api curl --fail --silent --show-error http://localhost:8080/health
	$(COMPOSE_RUN) exec -T api curl --fail --silent --show-error http://localhost:8080/ready

grafana-password:
	@$(COMPOSE_RUN) exec -T grafana cat /run/uptech-grafana/admin-password
	@printf '\n'

test: test-api test-ai test-frontend

test-api:
	cd "$(PROJECT_DIR)/api" && go test -buildvcs=false -race -count=1 ./... && go vet -buildvcs=false ./...

test-ai:
	cd "$(PROJECT_DIR)/ai-service" && go test -buildvcs=false -race -count=1 ./... && go vet -buildvcs=false ./...

test-frontend:
	cd "$(PROJECT_DIR)/frontend" && npm ci --ignore-scripts && npm run build
