APP      ?= clashrev
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO       ?= go
GOFLAGS  ?= -mod=vendor
LDFLAGS  := -s -w -X main.version=$(VERSION)
BIN      := bin/$(APP)

.PHONY: all build test vet fmt run clean docker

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
	gofmt -w $$(find . -name '*.go' -not -path './vendor/*' -not -path './.cache/*' -not -path './.refs/*' -not -path './.tmp/*')

run:
	$(GO) run $(GOFLAGS) ./cmd/clashrev

docker:
	docker build -t $(APP):$(VERSION) .

clean:
	rm -rf bin coverage.out
