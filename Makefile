.PHONY: drr-update-test drr-deploy-test verify verify-fe verify-be typecheck-fe check-coverage-test fuzz-be lint-fe format-check-fe format-fe test-fe build-fe smoke-fe embed-fe dev-fe vet-be lint-be format-check-be format-be build-be test-be test-race-be test-browser test-e2e generate generate-check release release-bins clean design-fixture design design-shots

SHELL := /bin/bash -e

PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

# release-bins stamps main.version. CI passes VERSION= (the tag); locally it
# defaults to a git description so an ad-hoc build is still traceable to a commit.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo development)

# verify is the two pipelines. The static e2e layers (jsdom contract, stress)
# went with srr's static engine. The browser layer (test-browser) runs beside
# verify in the local merge gate (RDR-26), not inside it: it needs Chromium.
verify: verify-fe verify-be
# smoke-fe runs the built bundle through a fast, Chrome-free boot check — it
# fails if Parcel dropped a build-time define, the regression that shipped a
# bundle which threw on boot while every other gate stayed green.
verify-fe: typecheck-fe lint-fe format-check-fe test-fe build-fe smoke-fe
# verify-be mirrors verify-fe's gates: vet + gofmt check + lint + build +
# test + contract freshness + the cross-compile of every release platform
# (release-bins: spec §8, a platform break fails the gate rather than the
# deploy).
verify-be: vet-be format-check-be lint-be build-be test-be generate-check check-coverage-test drr-update-test drr-deploy-test check-docs release-bins

# frontend/src/js/format.gen.ts is generated from the backend's Go
# data-contract declarations (drr gen-ts). generate rewrites it;
# generate-check (in verify-be) fails when it is stale. Both run an UNTAGGED
# `go run` (the stub shell), never the build-be binary: build-be embeds the
# reader and so needs Node, and the generator must not (D18).
# DRR_CONFIG_INLINE={} pins an empty config: the generator must not depend on —
# or fail on — the host's ~/.config/drr/drr.yaml (e.g. a pre-scope secrets:
# section).
generate:
	cd backend && DRR_CONFIG_INLINE='{}' go run . gen-ts

generate-check:
	cd backend && DRR_CONFIG_INLINE='{}' go run . gen-ts --check

# End-to-end: the browser layer drives the reader embedded in the real drr
# binary ($DRR_BIN, built by build-be) in headless Chrome. Each test file runs
# its own `drr serve` over its own data dir behind a fault-injecting proxy
# (frontend/e2e/drr-serve.ts, D38). In the local merge gate from step 5e.1 on
# (RDR-26), and in CI's browser job.
test-browser: build-be frontend/node_modules/.package-lock.json
	cd frontend && DRR_BIN=../dist/drr npm run $@

test-e2e: test-browser

# The design harness. design-fixture builds the curated fixture — a drr data
# dir plus design.json, its curated targets (frontend/e2e/fixtures/design-store,
# git-ignored) — through the real drr binary (build-be) and its own serve; the
# generator is gated on DRR_DESIGN_GEN. design runs dev-fe over a COPY of the
# fixture in dist/, so what you open and mark there never drifts the fixture
# that design-shots captures. Both build the fixture only when it is missing
# (run `make design-fixture` to force a rebuild).
DESIGN_FIXTURE := frontend/e2e/fixtures/design-store
DESIGN_COPY := dist/design-store
gen-design-fixture = cd frontend && DRR_BIN=../dist/drr DRR_DESIGN_GEN=1 npm run gen-design

design-fixture: build-be frontend/node_modules/.package-lock.json
	$(gen-design-fixture)

design: build-be frontend/node_modules/.package-lock.json | dist
	@test -f $(DESIGN_FIXTURE)/drr.db || ($(gen-design-fixture))
	rm -rf $(DESIGN_COPY) && cp -R $(DESIGN_FIXTURE) $(DESIGN_COPY)
	DRR_CONFIG_INLINE='{}' $(MAKE) dev-fe DRR_DATA=$(DESIGN_COPY) DRR_DESIGN_DIR=$(DESIGN_COPY)

# Capture every design-harness state to PNGs (light + dark) for headless / CI
# grounding. Needs the drr binary and the puppeteer Chromium (as test-browser
# does); serves its own copy of the fixture.
design-shots: build-be frontend/node_modules/.package-lock.json
	@test -f $(DESIGN_FIXTURE)/drr.db || ($(gen-design-fixture))
	cd frontend && DRR_BIN=../dist/drr npm run shoot-design

frontend/node_modules/.package-lock.json: frontend/package-lock.json
	cd frontend && npm ci

typecheck-fe lint-fe format-check-fe format-fe test-fe smoke-fe: frontend/node_modules/.package-lock.json
	cd frontend && npm run $(@:-fe=)

# dev-fe: Parcel's dev server (:1234) for index.html and design.html. Its
# .proxyrc.js forwards /api/ and /assets/ to a drr serve at
# DRR_SERVE_ADDR and answers /design.json from DRR_DESIGN_DIR. With
# DRR_DATA=<data dir>, that serve runs beside Parcel (DEV_DRR_BIN, a path from
# the repo root: build-be's dist/drr by default — not DRR_BIN, which the
# browser and design harnesses resolve from frontend/; concurrently stops
# both together — and strips a quote that starts or ends a command, hence the
# leading `exec`); without it, start your own `drr serve` at DRR_SERVE_ADDR.
DEV_DRR_BIN ?= dist/drr
DRR_SERVE_ADDR ?= 127.0.0.1:8089

dev-fe: frontend/node_modules/.package-lock.json
	@if [ -z "$(DRR_DATA)" ]; then \
	  cd frontend && DRR_SERVE_ADDR='$(DRR_SERVE_ADDR)' DRR_DESIGN_DIR='$(abspath $(DRR_DESIGN_DIR))' npm run serve; \
	else \
	  test -x '$(DEV_DRR_BIN)' || { echo "dev-fe: no $(DEV_DRR_BIN) to serve $(DRR_DATA) with: run make build-be, or pass DEV_DRR_BIN="; exit 2; }; \
	  cd frontend && DRR_SERVE_ADDR='$(DRR_SERVE_ADDR)' DRR_DESIGN_DIR='$(abspath $(DRR_DESIGN_DIR))' \
	    npx concurrently -k -n parcel,drr 'npm run serve' \
	    "exec '$(abspath $(DEV_DRR_BIN))' -o '$(abspath $(DRR_DATA))' serve -a $(DRR_SERVE_ADDR)"; \
	fi

# The npm `build` script wipes ../dist/drrf before running Parcel — Parcel never
# cleans, so every content-hash change used to leave its predecessor behind and
# the dir grew without bound (129 frontend.*.js at the 2026-07-20 audit). That
# matters because the whole dir SHIPS: embed-fe copies it into the binary, so
# the pile would be embedded too. The wipe lives in package.json (scoped to
# dist/drrf, NEVER dist/ — dist/ also holds the linked dist/drr and the
# cross-compiled dist/drr-* binaries) and runs once before the one Parcel
# build (the reader; its management dialogs are part of the same bundle).
build-fe: frontend/node_modules/.package-lock.json
	cd frontend && npm run build

# The embedded reader (spec §2.2): mirror dist/drrf, minus source maps, into the
# git-ignored backend/webui/dist that `-tags webui` builds compile in. Untagged
# builds (vet/test/race/lint/gen-ts) use the committed stub and need no Node.
WEBUI_DIST := backend/webui/dist

embed-fe: build-fe
	rm -rf $(WEBUI_DIST)
	mkdir -p $(WEBUI_DIST)
	cd dist/drrf && find . -type f ! -name '*.map' -exec cp --parents {} ../../$(WEBUI_DIST)/ \;

# The boot smoke reads the build output, so it must run after build-fe (the
# order-only prereq holds even under parallel make).
smoke-fe: build-fe

# The backend suites' TMPDIR (D116). Every test store lives under
# t.TempDir() at production durability (synchronous=FULL), so on a disk /tmp the
# suite waits on fsyncs, and on whatever else is writing to that disk. test-be,
# cover-be and test-race-be run it on tmpfs instead: a FIXED per-user dir,
# created when missing and never removed, because TMPDIR is part of go test's
# cache key (a fresh mktemp dir would rerun every package on every run). Without
# /dev/shm (macOS) the default TMPDIR stays; `TEST_TMPDIR=` turns it off, as a
# noexec /dev/shm needs: go test runs its binaries, and the suite its scripts,
# from TMPDIR. Never for perf or perf-search, which measure a store on the disk
# it lives on.
TEST_TMPDIR ?= $(if $(wildcard /dev/shm),/dev/shm/drr-test-$(shell id -u))
TEST_ENV = $(if $(TEST_TMPDIR),mkdir -p $(TEST_TMPDIR) && TMPDIR=$(TEST_TMPDIR))

vet-be:
	cd backend && go vet ./...

test-be:
	cd backend && $(TEST_ENV) go test ./...

# The concurrency gate, kept OUT of verify (it is ~2-5x slower): the fetch loop,
# asset pool and serve handlers are all concurrent, while the suite swaps
# package-level globals wholesale — so -race catches the data races and -shuffle
# catches tests that only pass in declaration order. CI runs it as its own job.
# internal/perfdb is left out (D112, amending D71): its prepareAll pool is
# test-only code (D70), and its tests alone took 272 s under -race. The
# sequential engine walks skip themselves under -race (engine/race_test.go).
test-race-be:
	cd backend && $(TEST_ENV) go test -race -shuffle=on $$(go list ./... | grep -v /internal/perfdb)

# The fuzz gate, also kept OUT of verify: a SMOKE pass over every target (the
# feed parser, the sanitizer, #minify's idempotence and the parse guard's
# tree bound, D110), long enough
# to catch a target that no longer compiles or that the checked-in seed corpus
# already breaks, short enough to run on demand. Real fuzzing is the nightly CI
# job, which runs the same targets with a much larger FUZZTIME and reports any
# crasher it writes to testdata/. Override the budget per target with
# `make fuzz-be FUZZTIME=5m`.
FUZZTIME ?= 20s
FUZZ_TARGETS = ./ingest:FuzzParseFeed ./mod:FuzzSanitize ./mod:FuzzMinifyIdempotent ./mod:FuzzPipelineBoundsTheTree

fuzz-be:
	@cd backend && for t in $(FUZZ_TARGETS); do \
	  pkg=$${t%%:*}; fn=$${t##*:}; \
	  echo "==> $$fn ($$pkg, $(FUZZTIME))"; \
	  go test $$pkg -run '^$$' -fuzz "^$$fn$$" -fuzztime=$(FUZZTIME) || exit 1; \
	done

# Go format gate + linter, mirroring lint-fe/format-fe/format-check-fe. Both
# gate verify-be (format-check-be + lint-be; config in backend/.golangci.yml).
# gofmt from the toolchain go.mod selects, not the first on PATH: GOTOOLCHAIN
# switches go but not gofmt, and an older gofmt cannot parse newer syntax (Go
# 1.27's generic methods fail it on a clean tree).
GOFMT = $(shell cd backend && go env GOROOT)/bin/gofmt

format-be:
	cd backend && $(GOFMT) -w .

format-check-be:
	@cd backend && out=$$($(GOFMT) -l .); if [ -n "$$out" ]; then \
	  echo "gofmt needed (run 'make format-be'):"; echo "$$out"; exit 1; fi

# The golangci-lint release is pinned in .golangci-version, which CI's
# setup-toolchain action installs from too (D112).
GOLANGCI_VERSION = $(shell tr -d '[:space:]' < .golangci-version)

lint-be:
	@golangci-lint --version | grep -q "version $(GOLANGCI_VERSION:v%=%) " || \
	  echo "warning: golangci-lint is not $(GOLANGCI_VERSION) (.golangci-version); CI lints with that release"
	cd backend && golangci-lint run ./...

.PHONY: bench-be cover-be perf-search perf

# The measurement targets, both kept OUT of verify.
#
# bench-be: every backend benchmark — the title fold (backend/engine) and the
# content pipeline's DOM pass (backend/bench_dom_test.go). Not in verify because
# a benchmark has no pass/fail: it produces numbers a human (or benchstat)
# compares against another run. Tunables: `make bench-be BENCHTIME=10x` (or 5s)
# for a tighter measurement, `make bench-be BENCH=Fold` to run one subset. The
# default 1s is Go's own, which self-adapts per benchmark.
BENCHTIME ?= 1s
BENCH ?= .

bench-be:
	cd backend && go test ./... -run '^$$' -bench '$(BENCH)' -benchtime=$(BENCHTIME) -benchmem

# cover-be: the coverage RATCHET (TST8). `go test` with a profile, then
# scripts/check-coverage.sh asserts every area in scripts/coverage-floors.tsv is
# at or above its committed floor and prints the actual-vs-floor delta. Not in
# verify because it re-runs the whole backend suite instrumented (roughly double
# test-be's wall time) to gate a P3 ratchet — the point is that the number
# cannot silently rot, not that every commit pays for it. Ratcheting a floor up
# is a one-line diff in the .tsv.
#
# The profile is filtered before the check: backend/internal/srrimport is srr's
# decoders frozen at the drr-fork-point tag (spec §6), excluded from every
# floor, and the floors file's `total` row (`.`) cannot express "everything
# except" in an ERE. The filtered copy sits beside the profile.
COVER_PROFILE ?= dist/coverage-be.out
COVER_FLOORS ?= scripts/coverage-floors.tsv

cover-be: | dist
	cd backend && $(TEST_ENV) go test -coverprofile=../$(COVER_PROFILE) -covermode=set ./...
	grep -v '^drr/internal/srrimport/' $(COVER_PROFILE) > $(COVER_PROFILE).filtered
	scripts/check-coverage.sh $(COVER_PROFILE).filtered $(COVER_FLOORS)

# perf-search: the early search probe (design §7.4), kept OUT of verify like
# bench-be. It builds — or reuses — the shared 1M-article perf stores
# (backend/internal/perfdb: D62's cache under PERF_CACHE, one copy for every
# worktree, keyed by schema, generator and Fold), unpinned on all cores; then,
# pinned to PERF_CPUS with GOMAXPROCS = their count, it calibrates every CPU
# (a spread over 15 % refuses to measure: "environment unfit", D61 c), times
# Tx.Search under both rankings plus the deep-anchor pages, and proves the
# 2 s deadline interrupts a ranking mid-step. The flock serializes the build
# and the measurement, so two worktrees queue instead of sharing four CPUs.
# D65 is pending: a search row over 150 ms prints WARN and passes; every
# other row gates. A search row over or within 20 % of 150 ms, under either
# ranking, is flagged, and the probe ends with that list as D65's evidence.
# Step 3b's `make perf` reuses the cache.
PERF_CACHE ?= $(HOME)/.cache/drr-perf
PERF_CPUS  ?= 0-3
PERF_PROCS ?= 4

perf-search: | dist
	@command -v taskset >/dev/null && command -v flock >/dev/null || { echo "make perf-search needs taskset and flock (Linux; the gate runs on gateway)"; exit 2; }
	mkdir -p $(PERF_CACHE)
	cd backend && go test -c -o ../dist/drr-perfdb.test ./internal/perfdb
	flock $(PERF_CACHE)/.lock sh -c '\
	  DRR_PERF=1 DRR_PERF_CACHE=$(PERF_CACHE) dist/drr-perfdb.test -test.run "^TestPerfStoreBuild$$" -test.v -test.timeout 120m && \
	  DRR_PERF=1 DRR_PERF_CACHE=$(PERF_CACHE) DRR_PERF_CPUS=$(PERF_CPUS) GOMAXPROCS=$(PERF_PROCS) \
	    taskset -c $(PERF_CPUS) dist/drr-perfdb.test -test.run "^TestPerfSearch(Probe|Interrupt)$$" -test.v -test.timeout 60m'

# perf: the read API's performance gate (spec §8, design §7, D61), kept OUT
# of verify (it builds or reuses two 1M-article stores and measures for
# minutes) and part of the local merge gate from step 3 on:
#   make verify && make release-bins && make perf && make test-browser
# TestPerfBuild builds whatever the shared cache (PERF_CACHE, the same entries
# perf-search uses) lacks, unpinned on all cores. TestPerf then runs pinned
# to PERF_CPUS with GOMAXPROCS = their count (which also sizes the read pool):
# a per-CPU calibration first (a spread over 15 % refuses to measure:
# "environment unfit"), then spec §8's mixes as client round trips through
# the real handlers on a clone of each store. The four spec budgets gate per
# shape and so do the four write ceilings (D61 a, b); the search rows WARN
# while the production ranking (D65) is pending; the interrupt rows are
# correctness. The table prints first, then every breach FAILs the target and
# goes to the operator (D61 e): no implementer loosens a budget or a shape.
# The report is also written to dist/perf-last.json. The flock serializes the
# build and the measurement, so two worktrees' gates queue instead of sharing
# four CPUs. `make perf DRR_PERF_STORE=<data dir>` measures a clone of an
# existing store instead (step 4's first import), gating nothing; the shapes
# that store lacks (a tag, a rule, a live article) are reported as skipped.
#
# dmz, operator-run only and once before deploying (design §7.5, D61 f): the
# dmz table decides spec §4.3's search remedy. dmz serves production and has
# no Go toolchain, so an agent never runs this:
#   cd backend && GOOS=linux GOARCH=arm64 go test -c -o ../dist/drr-perf-arm64.test .
#   ssh dmz 'mkdir -p /var/tmp/drr-perf' && scp ../dist/drr-perf-arm64.test dmz:/var/tmp/drr-perf/
#   ssh dmz 'cd /var/tmp/drr-perf && flock .lock env DRR_PERF=1 DRR_PERF_CACHE=/var/tmp/drr-perf \
#     ./drr-perf-arm64.test -test.run "^TestPerfBuild$" -test.timeout 180m'
#   ssh dmz 'cd /var/tmp/drr-perf && flock .lock env DRR_PERF=1 DRR_PERF_CACHE=/var/tmp/drr-perf \
#     DRR_PERF_CPUS=0-3 DRR_PERF_REPORT=perf-last.json GOMAXPROCS=4 taskset -c 0-3 \
#     ./drr-perf-arm64.test -test.run "^TestPerf$" -test.timeout 60m'
#   scp dmz:/var/tmp/drr-perf/perf-last.json ../dist/perf-dmz.json && ssh dmz 'rm -rf /var/tmp/drr-perf'
# (Run it at a quiet hour: dmz's four cores also serve production.)
perf: | dist
	@command -v taskset >/dev/null && command -v flock >/dev/null || { echo "make perf needs taskset and flock (Linux; the gate runs on gateway)"; exit 2; }
	mkdir -p $(PERF_CACHE)
	cd backend && go test -c -o ../dist/drr-perf.test .
	cd backend && flock $(PERF_CACHE)/.lock sh -c '\
	  DRR_PERF=1 DRR_PERF_CACHE=$(PERF_CACHE) ../dist/drr-perf.test -test.run "^TestPerfBuild$$" -test.timeout 120m && \
	  DRR_PERF=1 DRR_PERF_CACHE=$(PERF_CACHE) DRR_PERF_CPUS=$(PERF_CPUS) DRR_PERF_REPORT=../dist/perf-last.json \
	    GOMAXPROCS=$(PERF_PROCS) taskset -c $(PERF_CPUS) ../dist/drr-perf.test -test.run "^TestPerf$$" -test.timeout 60m'

# check-coverage-test: the ratchet's own test. It runs in verify (not just
# beside cover-be) because it is pure bash+awk and takes milliseconds, and
# because the thing it protects is a GATE: check-coverage.sh's four
# anti-vacuity guards — no-match area FAILS, empty profile EXITS 2, blocks
# deduped by span, malformed floors row EXITS 2 — all lived in one awk program
# that nothing exercised, so deleting any of them left `make cover-be`
# reporting green over nothing. (The fourth was added after the first three:
# they were all on the PROFILE side, while the FLOORS parser could retire an
# area's gate just as silently by skipping a row it could not split.)
check-coverage-test:
	scripts/check-coverage.test.sh

# drr-update-test: scripts/drr-update's own test, on a throwaway bare repo and
# prefix, no network. Pure bash + git + uv, a few seconds.
drr-update-test:
	@bash scripts/drr-update.test.sh

# drr-deploy-test: the binary deploy's own test (scripts/drr-deploy and
# drr-update's drr component, D123). ssh, scp, sudo, systemctl and curl are
# PATH shims over a throwaway directory, never a real host. Pure bash + git,
# a few seconds.
drr-deploy-test:
	@bash scripts/drr-deploy.test.sh

.PHONY: check-docs

# check-docs: the docs gate (spec §8's docs reset). No tracked file names a
# document step 6 deleted; the reset markdown cites only paths that exist and
# names srr's static engine only as srr's (scripts/check-docs.sh says what is
# still pending). Its test runs first, like check-coverage-test's, because a
# gate that cannot fail is worse than none. Pure bash + git, a few seconds,
# so it runs inside verify-be.
check-docs:
	scripts/check-docs.test.sh
	scripts/check-docs.sh

dist:
	@mkdir -p $@

# build-be links the real binary: the reader is embedded (-tags webui), and the
# tagged test asserts the embed is the built bundle, not the stub.
build-be: embed-fe | dist
	cd backend && go build -tags webui -o ../dist/drr .
	cd backend && go test -tags webui -count=1 -run '^TestEmbeddedShell$$' ./webui

# release is the local, gated entry point. verify-be already cross-compiles
# every platform (release-bins is one of its prerequisites), so the gate IS
# the release build. release-bins stays callable on its own: it builds the
# frontend itself, through embed-fe, since every binary embeds the reader, and
# release.yml runs it directly, since its `verify` job has already passed
# verify-be on the same commit.
release: verify-be

release-bins: embed-fe | dist
	@echo "release version: $(VERSION)"
	@cd backend; for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -tags webui -trimpath \
	    -ldflags "-s -w -X main.version=$(VERSION)" -o ../dist/drr-$$os-$$arch .; \
	done

clean:
	rm -rf frontend/.parcel-cache dist $(WEBUI_DIST)

.PHONY: srr-fixtures

# srr-fixtures regenerates the srr stores drr's importer is tested against
# (backend/internal/srrimport/testdata/srr; step-4 design §7). Kept OUT of
# verify: it builds srr at the drr-fork-point tag in a temporary git worktree,
# which needs the tag's module graph (a warm module cache, or the network).
# The stores are committed; after regenerating, review the diff and re-record
# the importer's golden dump.
SRR_FIXTURES ?= backend/internal/srrimport/testdata/srr

srr-fixtures:
	bash scripts/srr-fixtures/generate.sh $(SRR_FIXTURES)
