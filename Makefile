# Makefile for sep47idx. Every target here is run by CI or documented in
# CONTRIBUTING.md; keep the two in sync.

GO        ?= go
BINARY    := sep47idx
PKG       := ./cmd/sep47idx
FUZZTIME  ?= 30s
FUZZPKGS  ?= ./pkg/sepmeta ./internal/ingest ./internal/api ./internal/config
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X main.version=$(VERSION)

export CGO_ENABLED := 0

.PHONY: all test lint coverage fuzz fuzz-smoke fuzz-nightly build fixtures docs docs-serve man cli-docs error-catalog data-dictionary api-reference tidy-check rules-check check gofmt bench bench-10m loadtest bench-budget bench-budget-update vuln clean
.PHONY: all test lint coverage fuzz fuzz-smoke fuzz-nightly build fixtures docs error-catalog data-dictionary api-reference tidy-check rules-check check gofmt bench bench-10m loadtest bench-budget bench-budget-update kill-resume clean

all: lint test build

## test: run unit tests with the race-free, network-free default set
test:
	$(GO) test ./...

## kill-resume: SIGKILL sync at 50+ random points and compare each resumed database (nightly)
kill-resume:
	$(GO) test -v -count=1 -tags killresume -run '^TestSyncSurvivesSIGKILL$$' -timeout 25m ./cmd/sep47idx

## lint: golangci-lint (version pinned in .github/workflows/ci.yml)
lint:
	golangci-lint run ./...

## fuzz: run every Fuzz* target in FUZZPKGS for FUZZTIME each
fuzz:
	@for pkg in $(FUZZPKGS); do \
		targets=$$($(GO) test -list '^Fuzz' $$pkg | grep '^Fuzz' || true); \
		if [ -z "$$targets" ]; then echo "no fuzz targets in $$pkg"; continue; fi; \
		for t in $$targets; do \
			echo "== $$pkg $$t ($(FUZZTIME))"; \
			$(GO) test -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) $$pkg || exit 1; \
		done; \
	done

## fuzz-smoke: the CI variant of fuzz (30s per target)
fuzz-smoke:
	$(MAKE) fuzz FUZZTIME=30s

## fuzz-nightly: extended fuzzing for scheduled CI and deep testing
fuzz-nightly:
	$(MAKE) fuzz FUZZTIME=10m

## coverage: run tests with race detector and verify per-package coverage thresholds
coverage:
	CGO_ENABLED=1 $(GO) test -race -count=1 -coverprofile=coverage.out ./cmd/... ./internal/... ./pkg/...
	$(GO) run ./scripts/check-coverage -profile coverage.out -thresholds scripts/coverage-thresholds.json

## bench: p50/p95 for every API query and the materialized alternative on
## the deterministic 1M-claim fixture (docs/query-benchmark.md)
## bench-10m: the same at 10M claims and 1M contracts (about 4 GB of disk;
## set SEP47IDX_BENCH_DB=/path/fixture.db to keep and reuse the fixture)
BENCHTIME ?= 10x
BENCH     := -run '^$$' -bench '^Benchmark(APIQueries|MaterializedDesign)$$' -benchtime=$(BENCHTIME) -count=1 -timeout 3h -v
bench:
	$(GO) test ./internal/store $(BENCH)

bench-10m:
	SEP47IDX_BENCH_HASHES=1000000 SEP47IDX_BENCH_CONTRACTS=1000000 $(GO) test ./internal/store $(BENCH)

## loadtest: replay a request mix against `sep47idx serve` on the 1M-claim
## fixture and print p50/p95/p99 per route (docs/query-benchmark.md); set
## LOADTEST_ARGS="-duration 60s -concurrency 16" and LOADTEST_HARDWARE to record a run
loadtest:
	bash scripts/loadtest/run.sh

## bench-budget: run the pkg/sepmeta allocation benchmarks over every golden
## fixture and fail if any allocs/op or B/op exceeds its committed budget
## bench-budget-update: rewrite the budgets from a fresh run (say why in the commit)
ALLOC_BUDGETS := pkg/sepmeta/testdata/alloc-budgets.txt
SEPMETA_BENCH_OUT ?= sepmeta-bench.txt
SEPMETA_BENCH := -run '^$$' -bench '^Benchmark(ReadCustomSections|ReadCustomSectionsAt|DecodeMeta|DecodeSpec|ParseSEP47|Functions)$$' -benchmem -benchtime=1000x -count=1
bench-budget:
	$(GO) test ./pkg/sepmeta $(SEPMETA_BENCH) > $(SEPMETA_BENCH_OUT)
	$(GO) run ./scripts/benchbudget -budgets $(ALLOC_BUDGETS) < $(SEPMETA_BENCH_OUT)

bench-budget-update:
	$(GO) test ./pkg/sepmeta $(SEPMETA_BENCH) > $(SEPMETA_BENCH_OUT)
	$(GO) run ./scripts/benchbudget -budgets $(ALLOC_BUDGETS) -write < $(SEPMETA_BENCH_OUT)

## build: static binary for the host platform
build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) $(PKG)

## fixtures: rebuild golden Wasm under testdata/wasm in the pinned image (needs Docker)
fixtures:
	./scripts/build-fixtures.sh

## docs: build the MkDocs site into ./site (needs docs/requirements.txt)
docs:
	mkdocs build --strict

## man: generate a section-1 page for every CLI command from its flag help
man:
	python3 scripts/generate_manpages.py

## cli-docs: regenerate the help listing and flag tables in docs/cli.md from
## the command table; TestCLIDocsMatchTheBinary fails when they are stale
cli-docs:
	$(GO) test ./cmd/sep47idx -run '^TestCLIDocsMatchTheBinary$$' -count=1 -update

## docs-serve: live-preview the docs site on http://127.0.0.1:8000 (needs docs/requirements.txt)
docs-serve:
	pip install -q -r docs/requirements.txt && mkdocs serve

## error-catalog: regenerate docs/errors.md from internal/clierr
error-catalog:
	./scripts/gen-error-catalog.sh

## data-dictionary: regenerate docs/data-dictionary.md from a freshly migrated
## database and migrations/dictionary.json
data-dictionary:
	./scripts/gen-data-dictionary.sh

## api-reference: regenerate the reference section of docs/api.md from
## docs/openapi.yaml; internal/apiref's TestReferenceIsCurrent fails when it is stale
api-reference:
	$(GO) run ./scripts/apiref

## rules-check: validate every rules/sep-*.json and rules/history/*.json against rules/schema.json
## Uses pipx when installed; otherwise a virtualenv in build/rules-venv (needs only python3).
CHECK_JSONSCHEMA_VERSION ?= 0.38.2
RULES_VENV := build/rules-venv
RULES_FILES := rules/sep-*.json rules/history/*.json
rules-check:
	@if command -v pipx >/dev/null 2>&1; then \
		pipx run --spec check-jsonschema==$(CHECK_JSONSCHEMA_VERSION) check-jsonschema --schemafile rules/schema.json $(RULES_FILES); \
	else \
		command -v python3 >/dev/null 2>&1 || { echo "rules-check: neither pipx nor python3 is installed; install python3 (3.9 or newer) and run make rules-check again" >&2; exit 1; }; \
		if [ ! -x $(RULES_VENV)/bin/check-jsonschema ] || [ "$$($(RULES_VENV)/bin/pip show check-jsonschema 2>/dev/null | sed -n 's/^Version: //p')" != "$(CHECK_JSONSCHEMA_VERSION)" ]; then \
			echo "rules-check: pipx not found, creating $(RULES_VENV) with check-jsonschema==$(CHECK_JSONSCHEMA_VERSION)"; \
			python3 -m venv $(RULES_VENV) || { echo "rules-check: python3 -m venv failed; on Debian or Ubuntu install the python3-venv package" >&2; exit 1; }; \
			$(RULES_VENV)/bin/pip install --quiet check-jsonschema==$(CHECK_JSONSCHEMA_VERSION) || { echo "rules-check: could not install check-jsonschema==$(CHECK_JSONSCHEMA_VERSION); check your network or pip index" >&2; exit 1; }; \
		fi; \
		$(RULES_VENV)/bin/check-jsonschema --schemafile rules/schema.json $(RULES_FILES); \
	fi

## gofmt: fail if go source files are not gofmt'd
gofmt:
	@test -z "$$(gofmt -l .)"

## check: run tidy-check, gofmt, vet, lint and test in the same order as CI
check: tidy-check gofmt vet lint test

## vet: run go vet
vet:
	$(GO) vet ./...

## tidy-check: fail if go.mod/go.sum are not tidy
tidy-check:
	$(GO) mod tidy -diff

## vuln: scan for known vulnerabilities using the same govulncheck version as security.yml
GOVULNCHECK_VERSION ?= v1.8.0
vuln:
	$(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	govulncheck ./...

clean:
	rm -f $(BINARY) $(SEPMETA_BENCH_OUT)
	rm -rf site dist
