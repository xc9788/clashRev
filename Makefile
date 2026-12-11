APP      ?= clashrev
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO       ?= go
GOFLAGS  ?= -mod=mod
LDFLAGS  := -s -w -X main.version=$(VERSION)
BIN      := bin/$(APP)

.PHONY: all build test vet fmt run clean docker upgrade-mihomo

all: test build

build:
	@mkdir -p bin
	CGO_ENABLED=0 $(GO) build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/clashrev
	@echo "built $(BIN) ($(VERSION))"

test:
	$(GO) test $(GOFLAGS) ./...

vet:
	$(GO) vet $(GOFLAGS) ./...

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*' -not -path './.cache/*' -not -path './.refs/*' -not -path './.tmp*')

# Load .env when present so a local `make run` matches docker compose.
# Exported variables are overwritten by the file; pass flags (e.g. a different
# -addr) through ARGS instead: make run ARGS='-addr 127.0.0.1:8787'
run:
	@set -a; if [ -f .env ]; then . ./.env; fi; set +a; \
	$(GO) run $(GOFLAGS) ./cmd/clashrev $(ARGS)

docker:
	docker build -t $(APP):$(VERSION) .

# The mihomo core is embedded at compile time. Upgrading is a source change
# followed by a rebuild/restart; there is no safe hot swap of the library.
upgrade-mihomo:
	$(GO) get github.com/metacubex/mihomo@latest
	$(GO) mod tidy
	@echo "mihomo: $$($(GO) list -m -f '{{.Version}}' github.com/metacubex/mihomo)"
	@echo "rebuild with: make build && restart ClashRev"

clean:
	rm -rf bin coverage.out
