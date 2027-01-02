BIN := $(CURDIR)/bin

# Project tools (golangci-lint, goreleaser) run through tools/go.mod so a
# contributor and a CI runner use byte-for-byte the same version. Never
# invoke them through an ambient PATH.
#
# `$(TOOL) <name>` builds the tool for the host and prints its path. The
# build runs on the Go tools/go.mod declares, which may be newer than the
# one go.mod does: with -modfile, the go command does not switch to it by
# itself. The tool then runs on the caller's Go.
TOOLS_GO := $(shell awk '$$1 == "go" {print $$2}' tools/go.mod)
TOOL     := GOTOOLCHAIN=go$(TOOLS_GO)+auto go tool -n -modfile=tools/go.mod

# Minimum total statement coverage enforced by `make test-cover`. The
# legacy direct-opcode compiler that used to sit behind the SSA pipeline
# as a per-function fallback has been deleted; every emitted body now
# goes through SSA, so the threshold tracks the real per-statement
# coverage of the live codegen.
COVERAGE_THRESHOLD ?= 83

.PHONY: build test test-race test-cover test-spec test-spec-big-endian benchmark lint vet release release/check install/wat2wasm clean

# build compiles the wasm2go CLI into ./bin.
build: | $(BIN)
	go build -o $(BIN)/wasm2go ./cmd/wasm2go

$(BIN):
	@mkdir -p $(BIN)

# test runs the full suite.
test:
	go test ./...

# test-race runs, with the race detector, the tests of what runs in several
# goroutines: the runtime of the generated packages, and translations made
# at the same time. -short leaves out the tests that build generated Go:
# their programs run outside the test's process, and those that need the
# race detector are built with it in every run.
test-race:
	go test -count=1 -race -short ./internal/codegen/...
	go test -count=1 -race -run '^TestConcurrentTranslations$$' ./transpile/

# test-cover runs the suite with coverage and fails if total statement
# coverage drops below COVERAGE_THRESHOLD.
#
# `-coverpkg=./...` measures cross-package coverage: a statement in
# package A is counted as covered when any test (in A or anywhere
# else) executes it. The default per-package mode would only credit
# tests inside the package itself, which under-reports packages like
# internal/lower that are exercised primarily through integration tests
# in internal/codegen.
#
# `-count=1` forces fresh execution: a CACHED package result merges
# incomplete coverage data into the -coverpkg profile, silently
# deflating the total by 10+ points — which made this gate a lottery
# depending on what the CI runner's restored build cache contained.
test-cover:
	go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
	go test -count=1 -tags simdmatrix -coverpkg=./... -coverprofile=coverage.simdmatrix.out ./internal/codegen/helpers/
	@tail -n +2 coverage.simdmatrix.out >> coverage.out
	@go tool cover -func=coverage.out | tail -1
	@total=$$(go tool cover -func=coverage.out | awk '/^total:/ {print $$3}' | tr -d '%'); \
	awk -v t="$$total" -v th="$(COVERAGE_THRESHOLD)" 'BEGIN { \
		if (t + 0 < th + 0) { printf "coverage %s%% is below the %s%% threshold\n", t, th; exit 1 } \
		printf "coverage %s%% meets the %s%% threshold\n", t, th }'

# test-spec runs the WebAssembly specification test suite, which the tests
# download into bin/spec-suite if it is not there.
test-spec:
	WASM2GO_SPEC_SUITE=$(BIN)/spec-suite go test -count=1 ./internal/spectest

# test-spec-big-endian runs the commands of the suite on a big-endian CPU: the
# tests translate here and build their programs for s390x, which the kernel
# starts in an emulator (the package qemu-user-binfmt of Debian and Ubuntu).
# Without one they fail.
test-spec-big-endian:
	WASM2GO_SPEC_SUITE=$(BIN)/spec-suite go test -count=1 -exec 'env GOOS=linux GOARCH=s390x' \
		-run '^(TestCommands|TestMemoryIsLittleEndian|TestAtomicsAreLittleEndian|TestGcasmAtomicRmw)$$' ./internal/spectest ./transpile

# benchmark compares the speed of a translated module that computes with and
# without vectors with that of wazero and wasmtime. Each engine has processes of
# its own, which take turns: what else a process did before changes its times.
benchmark:
	rm -rf benchmark/kernels
	mkdir benchmark/kernels
	go run ./cmd/wasm2go -i benchmark/testdata/kernels.wasm -pkg kernels -o benchmark/kernels/kernels.go
	cd benchmark && go test -c -o $(BIN)/kernels.test . && $(BIN)/kernels.test
	(for round in 1 2 3 4 5 6; do for engine in wazero wasmtime wasm2go; do \
		$(BIN)/kernels.test -test.run '^$$' -test.bench "Kernels/engine=$$engine" -test.benchtime 100ms || exit 1; \
	done; done) > $(BIN)/kernels.txt || { cat $(BIN)/kernels.txt; exit 1; }
	cd benchmark && go tool benchstat -col /engine -row /kernel $(BIN)/kernels.txt

vet:
	go vet ./...

# lint runs golangci-lint, pinned via tools/go.mod, once for each GOOS in
# LINT_GOOS, so that a file built for one system only is checked on any
# host. The linter is built for the host and run with each GOOS, since
# `go tool` would build it for the GOOS in the environment.
LINT_GOOS ?= linux darwin
lint:
	@set -e; lint=$$($(TOOL) golangci-lint); \
	for goos in $(LINT_GOOS); do echo "golangci-lint GOOS=$$goos"; GOOS=$$goos $$lint run ./...; done

# release publishes a tagged release through GoReleaser.
release:
	set -e; goreleaser=$$($(TOOL) goreleaser); $$goreleaser release --clean

# release/check validates the GoReleaser configuration and runs a
# publish-free dry-run build. The release-test workflow runs this.
release/check:
	set -e; goreleaser=$$($(TOOL) goreleaser); \
	$$goreleaser check; \
	$$goreleaser release --snapshot --clean --skip=publish

# install/wat2wasm installs the wat2wasm CLI (from WebAssembly's wabt
# toolkit), which the test suite uses to compile testdata/*.wat into
# wasm on demand. Detects the host platform and dispatches to the
# matching package manager; no-op if wat2wasm is already on PATH.
install/wat2wasm:
	@if command -v wat2wasm >/dev/null 2>&1; then \
		echo "wat2wasm already installed: $$(wat2wasm --version 2>&1 | head -1)"; \
	elif [ "$$(uname -s)" = "Darwin" ]; then \
		brew install wabt; \
	elif [ "$$(uname -s)" = "Linux" ]; then \
		if command -v apt-get >/dev/null 2>&1; then \
			set -e; $(if_sudo) apt-get update; $(if_sudo) apt-get install -y wabt; \
		elif command -v dnf >/dev/null 2>&1; then \
			set -e; $(if_sudo) dnf install -y wabt; \
		elif command -v pacman >/dev/null 2>&1; then \
			set -e; $(if_sudo) pacman -S --noconfirm wabt; \
		elif command -v apk >/dev/null 2>&1; then \
			set -e; $(if_sudo) apk add --no-cache wabt; \
		else \
			echo "no supported Linux package manager (apt-get/dnf/pacman/apk) found; install wabt manually" >&2; exit 1; \
		fi; \
	else \
		echo "unsupported platform $$(uname -s); install wabt from https://github.com/WebAssembly/wabt" >&2; exit 1; \
	fi

# if_sudo expands to `sudo` when sudo is on PATH, otherwise nothing — so
# the install recipe works both as a regular user (sudo prefix) and as
# root inside a container (no prefix needed).
if_sudo = $$(command -v sudo >/dev/null 2>&1 && echo sudo || true)

clean:
	rm -rf $(BIN) coverage.out dist benchmark/kernels
