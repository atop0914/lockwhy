GO ?= go
BIN := lockwhy
PKG := ./cmd/$(BIN)

# The five targets a release has to compile for. Windows is here mostly to
# keep the "refuse loudly on unsupported platforms" path honest: the package
# that reads the table is linux-only, so a build tag mistake shows up here.
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

# Fuzz targets, package:name. They are not in CI: a fuzz run is a search, and a
# search that finds nothing new is not a failure — but a search that never
# starts must not be mistaken for one that came back empty. Hence the execs
# check below.
FUZZTIME ?= 10s
FUZZ_TARGETS := ./internal/locks:FuzzParse ./internal/verdict:FuzzParseSpan \
	./internal/verdict:FuzzSubtract ./internal/verdict:FuzzMerge

.PHONY: all fmt fmt-check vet test race lint build build-check deps-check fuzz readme bench clean

all: fmt-check vet test

fmt:
	gofmt -s -w $$(find . -name '*.go' -not -path './.git/*')

# A tree gofmt cannot parse is not "formatted". gofmt reports a syntax error on
# stderr and exits non-zero, and a plain `out=$$(gofmt ...)` capture throws both
# away: the status is not checked and stderr is not the captured stream, so the
# target used to print "gofmt: clean" over a file it could not read. Today's gate
# run did exactly that. Both the status and the message are checked now.
fmt-check:
	@tmp=$$(mktemp); \
	if ! gofmt -s -l $$(find . -name '*.go' -not -path './.git/*') >$$tmp 2>&1; then \
		echo "gofmt could not read the tree:"; sed 's/^/  /' $$tmp; rm -f $$tmp; exit 1; \
	fi; \
	if [ -s $$tmp ]; then \
		echo "unformatted:"; sed 's/^/  /' $$tmp; rm -f $$tmp; exit 1; \
	fi; \
	rm -f $$tmp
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

# The README is a promise about this binary, so this target runs the commands it
# shows against real locks and gates on their exit codes. Not in CI: it needs a
# filesystem where the tool will give a verdict, and a shared runner is the
# wrong place to find out that it does not.
readme:
	sh scripts/readme-rehearsal.sh

# Numbers for docs/design.md section 14, not a gate: the machine decides the
# answer, so an assertion here would fail on somebody else's laptop. -benchmem
# because the interesting cost in a table walk is the allocation per record.
bench:
	$(GO) test -run '^$$' -bench . -benchmem ./internal/locks ./internal/verdict ./internal/batch

# Each target gets its own process: -fuzz runs one target at a time, and a
# crash in the first must not hide the fact that the next three never ran.
# The execs line is the gate: go prints it only after the search actually ran,
# and an empty or crashed run does not produce it.
fuzz:
	@set -e; for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		echo "--- fuzz $$name in $$pkg ($(FUZZTIME)) ---"; \
		out=$$($(GO) test -run '^$$' -fuzz "^$$name$$" -fuzztime $(FUZZTIME) $$pkg 2>&1) || { \
			echo "$$out"; echo "$$name: FAILED"; exit 1; }; \
		echo "$$out" | tail -n 3; \
		echo "$$out" | grep -q "execs:" || { echo "$$name: no execs reported, the search never ran"; exit 1; }; \
	done
	@echo "fuzz: all targets survived"
