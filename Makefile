BINARY := github-mcp
INSTALL_DIR := $(HOME)/.local/bin
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test install clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/github-mcp

test:
	go test -race -v ./...

install: build
	install -Dm755 bin/$(BINARY) $(INSTALL_DIR)/$(BINARY)

clean:
	rm -rf bin
