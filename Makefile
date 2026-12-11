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

# mihomo is an external process managed at runtime by ClashRev. Use the
# console button or POST /api/core/upgrade; no rebuild is required.
upgrade-mihomo:
	@echo "mihomo 是运行时管理的独立进程。"
	@echo "请在控制台点击“升级内核”，或调用 POST /api/core/upgrade。"
	@echo "二进制位置：CLASHREV_DATA_DIR/mihomo/bin/mihomo"

clean:
	rm -rf bin coverage.out
