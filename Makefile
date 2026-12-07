SHELL := /bin/bash
.PHONY: fmt test build build-gateway build-agent build-cli cli-macos cli-binaries agent-binaries server web compose-config password-hash

fmt:
	gofmt -w $$(find server agent cli internal -name '*.go' 2>/dev/null)

test:
	go test ./...

build:
	go build -ldflags="-X main.version=$(shell cat VERSION)" ./server/cmd/noderivo-server

build-gateway:
	go build -ldflags="-X main.version=$(shell cat VERSION)" ./server/cmd/noderivo-gateway

build-agent:
	CGO_ENABLED=0 go build -ldflags="-X main.version=$(shell cat VERSION)" ./agent/cmd/noderivo-agent

build-cli:
	CGO_ENABLED=0 go build -ldflags="-X main.version=$$(tr -d ' \r\n' < VERSION)" ./cli/cmd/noderivo

cli-macos:
	./scripts/build-cli-macos.sh

cli-binaries:
	./scripts/build-cli-binaries.sh

agent-binaries:
	./scripts/build-agent-binaries.sh

server:
	go run ./server/cmd/noderivo-server

web:
	cd web && npm run dev

compose-config:
	docker compose --env-file .env -f deploy/compose.yaml config --quiet

password-hash:
	@read -s -p "Admin password: " password; echo; printf '%s\n' "$$password" | go run ./server/cmd/noderivo-hash
