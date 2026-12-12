BIN ?= solax-relay
HOST ?=
IMAGE ?= local-solax-relay
DB ?= solax-relay.db
WEB ?= 127.0.0.1:8080
FLAGS ?=

.DEFAULT_GOAL := help

.PHONY: help build run vet test check fmt deploy docker docker-run up down logs clean

help:
	@echo "build        build the static binary ./$(BIN)"
	@echo "run          build and run locally (DB=$(DB) WEB=$(WEB) FLAGS=...)"
	@echo "vet          go vet"
	@echo "test         go test -race"
	@echo "fmt          list files that need gofmt"
	@echo "check        fmt, vet and test"
	@echo "deploy       build, copy and restart on a host: make deploy HOST=root@relay"
	@echo "docker       build the image $(IMAGE)"
	@echo "up           docker compose up -d --build (needs ./web-auth)"
	@echo "down         docker compose down"
	@echo "logs         follow the compose logs"
	@echo "clean        remove the binary"

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o $(BIN) .

run: build
	./$(BIN) -db $(DB) -web $(WEB) $(FLAGS)

vet:
	go vet ./...

test:
	go test -race -count=1 ./...

fmt:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

check: fmt vet test

deploy:
	@test -n "$(HOST)" || { echo "usage: make deploy HOST=<ssh-host>"; exit 1; }
	scripts/deploy.sh $(HOST)

docker:
	docker build -t $(IMAGE) .

up:
	@test -f web-auth || { echo "create web-auth first: echo admin:\$$(openssl rand -hex 16) > web-auth"; exit 1; }
	docker compose up -d --build

down:
	docker compose down

logs:
	docker compose logs -f

clean:
	rm -f $(BIN)
