# Relay — developer tasks. Run `make help` for a summary.
.DEFAULT_GOAL := help

.PHONY: help build run-api run-worker test vet lint tidy up down logs ps migrate smoke

# Local docker-compose stack lives under deploy/compose.
COMPOSE  := docker compose -f deploy/compose/docker-compose.yml
DEMO_KEY := relay_demo_key_local_only

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  %-12s %s\n", $$1, $$2}'

build: ## Compile all packages and binaries
	go build ./...

run-api: ## Run the api binary
	go run ./cmd/api

run-worker: ## Run the worker binary
	go run ./cmd/worker

test: ## Run the full test suite
	go test ./... -count=1

vet: ## Run go vet
	go vet ./...

lint: ## Run golangci-lint if available, else fall back to go vet
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run; \
	else \
		echo "golangci-lint not found; falling back to go vet"; \
		go vet ./...; \
	fi

tidy: ## Tidy go.mod / go.sum
	go mod tidy

# ---- Local docker-compose stack (deploy/compose) ---------------------------

up: ## Build & start the full local stack, wait until the api is healthy
	$(COMPOSE) up -d --build
	@echo "waiting for api on http://localhost:8080/healthz ..."
	@for i in $$(seq 1 60); do \
		if curl -fsS http://localhost:8080/healthz >/dev/null 2>&1; then \
			echo "api is up"; \
			echo "stack ready. demo API key: $(DEMO_KEY)"; \
			exit 0; \
		fi; \
		sleep 1; \
	done; \
	echo "api did not become healthy in time" >&2; \
	$(COMPOSE) ps; \
	exit 1

down: ## Stop the stack and delete its volumes
	$(COMPOSE) down -v --remove-orphans

logs: ## Follow logs from all stack services
	$(COMPOSE) logs -f

ps: ## Show stack service status
	$(COMPOSE) ps

migrate: ## Apply goose migrations via the one-shot migrate service
	$(COMPOSE) run --rm --build migrate

smoke: ## Run the end-to-end smoke test against the running stack
	bash ./deploy/compose/smoke.sh
