.DEFAULT_GOAL := help

# Local dev database (matches deploy/docker-compose.yml).
DATABASE_URL ?= postgres://postgres:postgres@127.0.0.1:5432/ledgergo?sslmode=disable
TEST_DATABASE_URL ?= postgres://postgres:postgres@127.0.0.1:5432/ledgergo_test?sslmode=disable
JWT_SECRET ?= dev-insecure-secret-change-me

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

.PHONY: build
build: ## Build the server binary into ./bin
	go build -o bin/ledgergo ./cmd/ledgergo
	go build -o bin/mint-token ./cmd/mint-token

.PHONY: run
run: ## Run the server locally (needs a reachable Postgres)
	LEDGERGO_DATABASE_URL="$(DATABASE_URL)" LEDGERGO_JWT_SECRET="$(JWT_SECRET)" go run ./cmd/ledgergo

.PHONY: test
test: ## Run unit tests with the race detector
	go test -race ./...

.PHONY: test-integration
test-integration: ## Run Postgres integration tests (needs a disposable DB)
	LEDGERGO_TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -race -v ./internal/platform/postgres/...

.PHONY: cover
cover: ## Produce a coverage report (coverage.out + coverage.html)
	go test -race -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html
	@echo "open coverage.html"

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: tidy
tidy: ## Tidy go.mod/go.sum
	go mod tidy

.PHONY: token
token: ## Mint a dev JWT (make token SUB=user-1)
	@go run ./cmd/mint-token -secret "$(JWT_SECRET)" -sub "$(or $(SUB),user-123)"

.PHONY: up
up: ## Start the full stack (Postgres + LedgerGo) via docker compose
	docker compose -f deploy/docker-compose.yml up --build

.PHONY: down
down: ## Stop the stack and remove volumes
	docker compose -f deploy/docker-compose.yml down -v

.PHONY: proto
proto: ## Regenerate gRPC stubs from proto/ (requires protoc + plugins)
	protoc --go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		proto/streampulse.proto
