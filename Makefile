VERSION ?= 1.4.4
GO ?= go
LDFLAGS := -s -w -X github.com/ziyuan77-gev/server_info/internal/protocol.Version=$(VERSION)

.PHONY: all build test vet fmt run-server run-agent clean dist

all: build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/serverinfo-server ./cmd/server
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/serverinfo-agent ./cmd/agent

test:
	$(GO) test ./... -count=1

vet:
	$(GO) vet ./...
	gofmt -l .

fmt:
	gofmt -w .

dist:
	bash scripts/build.sh $(VERSION)

run-server: build
	./bin/serverinfo-server run -listen :8080 -data ./data -dist ./dist -admin-token dev-admin -v

run-agent: build
	./bin/serverinfo-agent -server http://127.0.0.1:8080 -token "$(TOKEN)" -once -v

clean:
	rm -rf bin dist data
