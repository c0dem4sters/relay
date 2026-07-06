# Relay — developer tasks. Run `make help` for a summary.
.DEFAULT_GOAL := help

.PHONY: help build run-api run-worker test vet lint tidy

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
