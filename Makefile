VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all web build test demo dev clean

all: web build

web:
	cd web && npm ci && npm run build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pylon ./cmd/pylon

# Static binary for Proxmox VE hosts (Debian, amd64)
release: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pylon-linux-amd64 ./cmd/pylon
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pylon-linux-arm64 ./cmd/pylon

test:
	go vet ./...
	go test ./...
	cd web && npx tsc -b

# Simulated cluster + in-memory S3 on http://localhost:8080 (root / demo)
demo: all
	./bin/pylon --demo

# Live-reloading UI against the demo backend: run `make demo` in another terminal
dev:
	cd web && npm run dev

clean:
	rm -rf bin internal/server/dist/assets internal/server/dist/index.html internal/server/dist/favicon.svg
