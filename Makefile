VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO = CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)"

build:
	$(GO) -o sparebox ./cmd/sparebox

install: build
	install -Dm755 sparebox $(HOME)/.local/bin/sparebox

dist:
	GOARCH=amd64 $(GO) -o dist/sparebox-linux-amd64 ./cmd/sparebox
	GOARCH=arm64 $(GO) -o dist/sparebox-linux-arm64 ./cmd/sparebox

test:
	go vet ./... && go test ./...

# Real boxes and a real SSH server, on this computer. Needs podman; docker is tested too if present.
e2e:
	go vet -tags e2e ./e2e && go test -tags e2e -count=1 -timeout 10m ./e2e

.PHONY: build install dist test e2e
