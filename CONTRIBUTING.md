# Contributing

Thanks for helping. This page covers setup, the checks your change must pass, how commits are written, and how Stellar Wave issues work.

## Setup

You need Go 1.27.4. `go.mod` pins it with `toolchain go1.27.4`, so an older supported Go can download it automatically. Nothing else is needed for normal work: no CGO, no Rust, no database server.

[Architecture diagrams](https://github.com/Soroban-CII/soroindex/blob/main/docs/architecture.md)
show the RPC-to-index data flow, batch transaction boundary and CAP-85
executable-reference fan-out.

```sh
git clone https://github.com/Soroban-CII/soroindex
cd soroindex
make test
```

If `go` fails to download modules with "unknown revision" errors, your `GOPROXY` is probably `direct`. Some dependencies resolve only through the module proxy:

```sh
GOPROXY=https://proxy.golang.org,direct make test
```

## Make targets

| Target | What it runs | CI job |
| --- | --- | --- |
| `make test` | `go test ./...` | `test` (with `-race`) |
| `make coverage` | Runs tests with `-race -coverprofile` and verifies per-package thresholds | `test` |
| `make lint` | `golangci-lint run ./...` (govet, staticcheck, errcheck, gosec, revive) | `lint` |
| `make rules-check` | Validates `rules/sep-*.json` against `rules/schema.json` | `lint` |
| `make tidy-check` | Fails if `go.mod`/`go.sum` are not tidy | `lint` |
| `make gofmt` | Fails if go source files are not gofmt'd | — |
| `make check` | Runs `tidy-check`, `gofmt`, `vet`, `lint` and `test` in order | — |
| `make fuzz-smoke` | Each fuzz target for 30 s | `fuzz-smoke` |
| `make fuzz-nightly` | Each fuzz target for 10 minutes | `fuzz` (nightly workflow) |
| `make fuzz FUZZTIME=10m` | Each fuzz target for 10 minutes | — |
| `make build` | Static binary, `CGO_ENABLED=0` | `build` (linux/darwin × amd64/arm64) |
| `make fixtures` | Rebuilds `testdata/wasm` from Rust sources (needs Rust and stellar-cli) | — |
| `make docs` | `mkdocs build --strict` | `docs` workflow |
| `make docs-serve` | Live-preview at http://127.0.0.1:8000 (installs `docs/requirements.txt` via pip) | — |
| `make bench` | p50/p95 for every API query and the materialized alternative, 1M-claim fixture | — |
| `make bench-10m` | The same at 10M claims and 1M contracts (about 4 GB of disk, about an hour; see `docs/query-benchmark.md`) | — |
| `make bench-budget` | `pkg/sepmeta` benchmarks over every fixture; fails if allocs/op or B/op exceeds `pkg/sepmeta/testdata/alloc-budgets.txt` | `bench-budget` (not required) |
| `make bench-budget-update` | Rewrites the budgets from a fresh run; say why in the commit body | — |

The required checks are `lint`, `test`, `fuzz-smoke` and `build`. Security, scorecard, fuzz, and docs workflows provide additional review evidence.

## Code coverage and thresholds

Coverage is collected in CI during the `test` job and verified by `scripts/check-coverage` against committed minimum statement coverage thresholds in `scripts/coverage-thresholds.json`.

- Every package with tests has a committed minimum threshold starting at current measured values.
- If a pull request causes any package's coverage to fall below its threshold, the check fails.
- Run `make coverage` locally to verify coverage across all packages before opening a pull request. No third-party service or authentication token is required.

Two workflows run the testnet follow check, which needs the network and so
carries the `integration` build tag: `integration` follows for 30 minutes
nightly, and `soak` runs the same test for 24 hours in five chained segments,
weekly and on dispatch. Both are read-only against testnet. Only the soak
enforces the lag and memory thresholds (`SEP47IDX_SOAK_ENFORCE`); the nightly
run reports them and keeps its original pass/fail conditions. MAINTAINING.md
explains the thresholds, the artifacts and what the segmentation cannot
prove.

## Rules for code

- Treat Wasm and XDR from the network as hostile. Check every length against the bytes remaining and a limit before allocating.
- The limits themselves are operator configuration (`internal/config.Limits`, `sepmeta.Limits`, `ingest.XDRBudget`), validated once at startup against hard caps. Do not re-introduce a hard-coded limit at a call site: take it from the `Limits` or `XDRBudget` the caller was given, and keep a zero value meaning "the shipped default".
- No panics outside `main` setup and tests. Malformed input becomes a recorded error.
- Every I/O function takes a `context.Context` first, and every RPC call has a timeout.
- SQL is parameterized. Database writes are idempotent.
- Every exported identifier has a doc comment that says why.
- Tests are table-driven, with `t.Run` names that state the expected behavior. Tests do not touch the network unless they carry the `integration` build tag.
- New dependencies need a stated reason in the commit and a maintainer's agreement. The allowed set today is `github.com/stellar/go-stellar-sdk` (the `xdr` and `strkey` packages) and `modernc.org/sqlite`.
- Where a requirement is ambiguous, choose the reading that claims less trust about a contract.

## Commits

- One commit per logical change: one function with its tests, one migration, one endpoint, one doc page.
- [Conventional commits](https://www.conventionalcommits.org/), lowercase, imperative: `type(scope): description`.
  - Types: `feat fix test docs chore ci refactor perf build`.
  - Scopes: `sepmeta rpc ingest claims match store sync api cli verify phase0 docs repo`.
- Stage files by name; do not commit with `git add .`.
- A fix to something already merged is its own commit. Its body says what was wrong and how you showed it: a test that fails before the fix and passes after.
- Never commit secrets, `.env` files or databases (`.gitignore` covers them).

## Stellar Wave issues

Issues open for [Stellar Wave](https://www.drips.network/wave/stellar) contributors carry the label **`Stellar Wave`**, plus:

- a complexity, which sets the Wave points: `complexity:trivial` (100 points), `complexity:medium` (150) or `complexity:high` (200). Trivial issues also carry `good first issue`;
- an area: `area:parser`, `area:rules`, `area:sync`, `area:store`, `area:api`, `area:cli`, `area:reports`, `area:docs`, `area:tooling`, `area:security`.

Each issue body ends with its complexity and points, for example **Complexity: High (200 points)**.

To take one, comment on the issue and wait for a maintainer to assign it to you; one assignee per issue. Each issue lists acceptance criteria as checkboxes; a pull request should tick all of them, link the issue, and pass CI. Maintainers review Wave pull requests within 48 hours.

## Fuzz crash triage

If CI reports a fuzz crash, or you find one locally, follow these steps.

### 1. Reproduce the crash

Each fuzz target keeps its corpus and any failing inputs under `testdata/fuzz/<FuzzTargetName>/`. A failing input file is a plain text file beginning with `go test fuzz v1`.

```sh
# Run the exact failing input (replace FuzzDecodeMeta and the filename):
go test -run=FuzzDecodeMeta/abc123 ./pkg/sepmeta/
```

If `go test -run` does not reproduce it, run the full fuzz target against the seed corpus:

```sh
go test -fuzz=FuzzDecodeMeta -fuzztime=30s ./pkg/sepmeta/
```

### 2. Minimize the input

A smaller input is easier to understand and faster to replay. The `-fuzzminimize` flag does this automatically when Go finds a crash:

```sh
go test -fuzz=FuzzDecodeMeta -fuzztime=30s -fuzzminimize ./pkg/sepmeta/
```

You can also minimize manually: open the failing file in `testdata/fuzz/<Target>/`, shorten the byte sequence, and re-run until the crash is gone — the last version that crashes is your minimized input.

### 3. Understand and fix the bug

Read the panic or error output. Common causes:

- An unchecked length reading LEB128 or a fixed-size field (§5.1 in CLAUDE.md).
- A `nil` dereference after a partial decode.
- An index out of range when walking XDR entries.

Write the fix in the smallest change that removes the crash. Keep the code path general: fix the class of bug, not just the one input.

### 4. Commit the regression case with the fix

Commit both in the **same commit** so that `git bisect` finds the fix and the regression test together:

```sh
# After minimizing, the input is already in testdata/fuzz/<Target>/ — verify it:
go test -run=FuzzDecodeMeta/abc123 ./pkg/sepmeta/
# Should now pass after your fix.

git add pkg/sepmeta/        # the fix
git add testdata/fuzz/      # the regression input
git commit -m "fix(sepmeta): prevent out-of-bounds read on truncated LEB128

Fuzz corpus file testdata/fuzz/FuzzDecodeMeta/abc123 triggered a
bounds panic when a LEB128 u32 field extended past the end of the
input slice. Added a remaining-bytes check before each LEB128 read.

Closes #<issue>"
```

The commit subject uses `fix(<scope>):` and the body names the corpus file, the root cause, and the check that now prevents it.

### 5. Verify CI passes

Push the branch. The `fuzz-smoke` CI job runs every fuzz target for 30 seconds, including all files now in `testdata/fuzz/`. If the regression file was committed correctly it will be picked up as a seed and must not crash.

## Rule-file pull requests

A new or changed `rules/sep-NNNN.json`:

- [ ] Fetched the SEP's current text and named the commit you read in the PR description.
- [ ] Every required function and type matches the text; nothing optional is marked required.
- [ ] `source` names the SEP file, its version, its updated date, and the date you diffed it.
- [ ] `ruleset_version` changed if any rule changed.
- [ ] `make rules-check` passes.
- [ ] A test in `internal/match` covers at least one matching and one mismatching spec.

## Versions

Baseline checked on 7 October 2026. Go was refreshed on 26 October 2026 to
1.27.3 after the release scan found GO-2026-6809 in 1.27.2, and on 16 November 2026
to 1.27.4 after the security workflow found GO-2026-6859 (net/http MaxBytesReader
header race) in 1.27.3. The Docker image index digest was verified each time. The language floor is unchanged.
A bump is its own commit, with a test run.

| Component | Version | Pinned in |
| --- | --- | --- |
| Go toolchain (build) | go1.27.4 (GO-2026-6859 fixed; bumped 16 November 2026) | `go.mod` `toolchain`, `ci.yml`, `Dockerfile` |
| Go language floor | 1.26 (the highest `go` directive in the dependency tree: modernc.org/sqlite v1.60.1) | `go.mod` `go` |
| github.com/stellar/go-stellar-sdk | v0.8.0 (Protocol 30 XDR; bumped 8 November 2026 after testnet moved to Protocol 30) | `go.mod` |
| modernc.org/sqlite | v1.60.1 | `go.mod` |
| github.com/klauspost/compress (transitive) | v1.20.3 | `go.mod`; moved off 1.18 on 8 November 2026 for GO-2026-6865 (no patched 1.18 release) |
| govulncheck | v1.8.0 | `.github/workflows/security.yml`; checked on 9 October 2026 |
| golangci-lint | v2.14.0 | `.github/workflows/ci.yml` |
| check-jsonschema | 0.38.2 | `ci.yml`, `Makefile` |
| MkDocs / Material | 1.6.1 / 9.7.7 | `docs/requirements.txt` |
| Rust (fixtures only) | 1.98.1 | `testdata/contracts/rust-toolchain.toml` |
| soroban-sdk, soroban-token-sdk (fixtures only) | 28.0.0 | `testdata/contracts/Cargo.toml` |
| stellar-cli (fixtures only) | 28.0.0 | `scripts/build-fixtures.sh` |

## Wave backlog and operator tools

`scripts/wave-issues.json` is the reviewed remaining-work list: every Wave issue with
its complexity, area, acceptance criteria and GitHub issue number, plus the points
budget it must add up to. The application summary is generated from that source.

`./scripts/create-issues.sh` is a dry run by default: it validates the file (pointers
exist, titles are unique, points equal the budget) and prints totals, with no GitHub
calls. `--emit FILE` writes the rendered issue bodies. A maintainer publishes with
`--create` (missing issues) or `--sync-existing` (re-style linked issues) after
reviewing the dry run. Do not add work already implemented or proposed changes that
bypass the fixed API/schema review.

Preview settings with `DRY_RUN=1 ./scripts/repo-settings.sh`. Only the operator
runs the actual settings script. Both scripts default to `Soroban-CII/soroindex`;
`REPO=owner/name` overrides the target explicitly.

Build local release archives with `./scripts/build-release.sh v0.1.0` after
activating Go 1.27.4. This requires Bash, Python 3, Git and Go; it does not publish.
The archives include checksums, provenance and dependency license notices.
`scripts/publish-release.sh` previews the publication sequence. Only the operator
runs it with `--publish`, after merging and reviewing a clean `main`, configuring
registry access and inspecting the release body. It never overwrites an existing
tag pointing at a different commit. A tag, image, GitHub release and docs site
must be checked while logged out before the Wave application is submitted.
