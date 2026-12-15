GO      ?= go
BIN     := bin/litegate
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
LDFLAGS := -X github.com/husanpao/llmgate/internal/buildinfo.Commit=$(COMMIT)
BASE    ?= http://127.0.0.1:4000
GOLDEN  ?= erlang-1.7.4

.PHONY: all build run test vet fmt fmt-check tidy bench profile web web-install \
        golden-record shadow-diff load docker-build clean

all: fmt-check vet test build

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/litegate

run: build
	./$(BIN)

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w ./cmd ./internal

fmt-check:
	@out=$$(gofmt -l ./cmd ./internal); \
	if [ -n "$$out" ]; then echo "gofmt required for:"; echo "$$out"; exit 1; fi

tidy:
	$(GO) mod tidy

# Benchmarks double as the regression gate for hot paths (config reads,
# routing, JSON responses, SQLite access).
bench:
	$(GO) test -run '^$$' -bench . -benchmem ./internal/...

# Requires a running instance started with -pprof 127.0.0.1:6060.
profile:
	$(GO) tool pprof -http=:8081 "http://127.0.0.1:6060/debug/pprof/profile?seconds=30"

web: web-install
	cd web && npm run build

web-install:
	cd web && npm ci

golden-record:
	python3 scripts/golden_record.py --base $(BASE) --out testdata/golden/$(GOLDEN)

shadow-diff:
	python3 scripts/shadow_diff.py --base $(BASE) --golden testdata/golden/$(GOLDEN)

load:
	./scripts/load.sh $(BASE)

docker-build:
	docker build -f deploy/Dockerfile -t llmgate:dev .

clean:
	rm -rf bin
