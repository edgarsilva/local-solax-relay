.DEFAULT_GOAL := help
SHELL := /bin/bash
MAKEFLAGS += --no-print-directory
BIN ?= bin/solax-relay
IMAGE ?= local-solax-relay
DB_PATH ?= solax-relay.db
WEB ?= 127.0.0.1:8080
FLAGS ?=
HOST ?=

.PHONY: deploy

##@ Meta
help: ## Show this help with available tasks
	@awk 'BEGIN {FS = ":.*## "}; \
	/^[a-zA-Z0-9_\/-]+:.*## / { printf "  \033[36m%-28s\033[0m %s\n", $$1, $$2 } \
	/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0,5) }' $(MAKEFILE_LIST)

##@ Code Quality
fmt: ## Run go fmt
	go fmt ./...

fmt/check: ## Fail if any file needs gofmt
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

vet: fmt ## Run go vet (after fmt)
	go vet ./...

check: fmt/check vet test/race ## Run the format check, go vet and the tests with the race detector

##@ Build & Run
build: ## Build the static binary into bin/
	@echo "📦 Building"
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o $(BIN) .

run: ## Run locally with go run (DB_PATH, WEB and FLAGS can be set)
	@echo "👟 Running relay..."
	go run . -db $(DB_PATH) -web $(WEB) $(FLAGS)

start: ## Start the built binary
	@echo "👟 Starting the relay..."
	$(BIN) -db $(DB_PATH) -web $(WEB) $(FLAGS)

##@ Tests
test: ## Run all tests
	go test -count=1 ./...

test/race: ## Run all tests with the race detector
	go test -race -count=1 ./...

##@ Deploy
deploy: ## Build, copy and restart on a host: make deploy HOST=root@relay
	@test -n "$(HOST)" || { echo "❌ usage: make deploy HOST=<ssh-host>"; exit 1; }
	scripts/deploy.sh $(HOST)

##@ Docker
docker/image: ## Build the image only (local-solax-relay)
	docker build -t $(IMAGE) .

docker/up: ## Build and start the relay in the background (needs ./web-auth)
	@test -f web-auth || { echo "❌ create web-auth first: echo admin:\$$(openssl rand -hex 16) > web-auth"; exit 1; }
	docker compose up -d --build

docker/down: ## docker compose down
	docker compose down

docker/logs: ## Follow the relay logs
	docker compose logs -f

##@ Cleanup
clean: ## Remove build artifacts
	rm -rf bin
