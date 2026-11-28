GO ?= go
BIN := lockwhy
PKG := ./cmd/$(BIN)

# The five targets a release has to compile for. Windows is here mostly to
# keep the "refuse loudly on unsupported platforms" path honest: the package
# that reads the table is linux-only, so a build tag mistake shows up here.
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

.PHONY: all fmt fmt-check vet test race lint build build-check deps-check clean

all: fmt-check vet test

fmt:
	gofmt -s -w $$(find . -name '*.go' -not -path './.git/*')

fmt-check:
	@out=$$(gofmt -s -l $$(find . -name '*.go' -not -path './.git/*')); \
	if [ -n "$$out" ]; then echo "unformatted:"; echo "$$out"; exit 1; fi
	@echo "gofmt: clean"

vet:
	$(GO) vet ./...

test:
	$(GO) test -count=1 ./...

race:
	$(GO) test -count=1 -race ./...

lint:
	golangci-lint run ./...

# Zero third-party dependencies is a promise, not a preference: it is what
# makes `go install` work with nothing but a Go toolchain.
deps-check:
	@n=$$($(GO) list -m all | tail -n +2 | wc -l | tr -d ' '); \
	echo "deps=$$n"; test "$$n" = "0"

build:
	$(GO) build -trimpath -o bin/$(BIN) $(PKG)

build-check:
	@set -e; for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		printf 'build %-14s' "$$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 $(GO) build -trimpath -o /dev/null $(PKG); \
		echo "ok"; \
	done

clean:
	rm -rf bin
