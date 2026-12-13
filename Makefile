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
fmt: ## Format the code
	go fmt ./...

format-check: ## Fail if any file needs formatting
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

vet: fmt ## Look for mistakes in the code (formats first)
	go vet ./...

check: format-check vet test-race ## Run every check before a commit: format, mistakes and tests

##@ Build & Run
build: ## Build the static binary into bin/
	@echo "📦 Building"
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o $(BIN) .

release: ## Build static binaries for linux amd64 and arm64 with checksums into dist/
	@echo "📦 Building release binaries"
	rm -rf dist && mkdir dist
	for arch in amd64 arm64; do CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags "-s -w" -o dist/solax-relay-linux-$$arch . || exit 1; done
	cd dist && sha256sum solax-relay-linux-* > SHA256SUMS
	@cat dist/SHA256SUMS

run: ## Run the relay from source (set DB_PATH, WEB and FLAGS if needed)
	@echo "👟 Running relay..."
	go run . -db $(DB_PATH) -web $(WEB) $(FLAGS)

start: ## Start the built binary
	@echo "👟 Starting the relay..."
	$(BIN) -db $(DB_PATH) -web $(WEB) $(FLAGS)

##@ Tests
test: ## Run all tests
	go test -count=1 ./...

test-race: ## Run all tests and look for data races
	go test -race -count=1 ./...

##@ Deploy
deploy: ## Update the systemd service on a host: make deploy HOST=root@relay
	@test -n "$(HOST)" || { echo "❌ usage: make deploy HOST=<ssh-host>"; exit 1; }
	scripts/deploy.sh $(HOST)

##@ Docker
image: ## Build the Docker image only
	docker build -t $(IMAGE) .

up: ## Start the relay in Docker in the background (needs a web-auth file)
	@test -f web-auth || { echo "❌ create web-auth first: echo admin:\$$(openssl rand -hex 16) > web-auth"; exit 1; }
	docker compose up -d --build

down: ## Stop the relay in Docker
	docker compose down

logs: ## Show the relay logs as they arrive
	docker compose logs -f

##@ Cleanup
clean: ## Remove build artifacts
	rm -rf bin dist
