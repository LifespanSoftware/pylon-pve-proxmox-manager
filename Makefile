VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all web build binaries release dist test demo dev clean

all: web build

web:
	cd web && npm ci && npm run build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pylon ./cmd/pylon

ARCHES := amd64 arm64

# Static Linux binaries for Proxmox VE hosts. Needs the UI built first (make web).
binaries:
	@for arch in $(ARCHES); do \
	  echo "building linux/$$arch $(VERSION)"; \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pylon-linux-$$arch ./cmd/pylon || exit 1; \
	done

release: web binaries

# Release tarballs (binary + installer + systemd unit + README) and SHA256SUMS in dist/
dist: binaries
	rm -rf dist && mkdir -p dist
	@for arch in $(ARCHES); do \
	  d=pylon-$(VERSION)-linux-$$arch; mkdir -p dist/$$d; \
	  cp bin/pylon-linux-$$arch deploy/install.sh deploy/pylon.service deploy/pylon-update.sh \
	     deploy/pylon-update.service deploy/pylon-update.timer README.md CHANGELOG.md dist/$$d/; \
	  tar -C dist -czf dist/$$d.tar.gz $$d && rm -rf dist/$$d; \
	done
	cp deploy/install.sh dist/install.sh
	cd dist && sha256sum *.tar.gz install.sh > SHA256SUMS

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
	rm -rf bin dist internal/server/dist/assets internal/server/dist/index.html internal/server/dist/favicon.svg
