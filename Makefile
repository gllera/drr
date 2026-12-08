.PHONY: gate drr-update-test drr-deploy-test verify verify-fe verify-be typecheck-fe check-coverage-test fuzz-be lint-fe format-check-fe format-fe test-fe build-fe smoke-fe embed-fe dev-fe vet-be lint-be format-check-be format-be build-be test-be test-race-be test-browser test-e2e generate generate-check release release-bins clean design-fixture design design-shots

SHELL := /bin/bash -e

PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

# build-be and release-bins stamp main.version. CI passes VERSION= (the tag);
# locally it defaults to a git description of the release tags (v[0-9]*) only,
# so an untagged build reports its bare short sha (plus -dirty) and a stray
# milestone tag never names a build (D198). scripts/drr-deploy
# compares against the same description: keep the two patterns identical.
# --dirty does not see an untracked file, which the build compiles in all the
# same, so one under backend/ or frontend/ (not an ignored one) adds -dirty as
# well: the binary then says so wherever it runs, and drr-deploy, which refuses
# such a checkout before it compares, also refuses a build made while one was
# there and deleted since (D228).
VERSION ?= $(shell v=$$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null) || v=development; \
  case $$v in (development | *-dirty) ;; \
  (*) git status --porcelain --untracked-files=normal -- backend frontend 2>/dev/null | grep -q '^??' && v=$$v-dirty ;; esac; \
  echo "$$v")

# gate is the local merge gate (D120): the integrator runs it before every
# merge to main. ONE make runs its four lanes in parallel, verify-fe,
# verify-be, test-browser and test-race-be (the race lane, D112), so what
# they share (build-fe, embed-fe, build-be) is built once, and each target's
# output is printed in one block when it ends. Then perf runs alone (D61),
# never beside the lanes, and only when the landing touches the backend
# (D121): when `git diff --name-only $(git merge-base HEAD main)..HEAD`
# names a path under backend/ or scripts/, the Makefile or a root go.* file.
# perf measures an untagged test binary, the stub shell, so no other change
# can move one of its rows. The range holds commits only, and it is empty on
# main itself: run the gate on the committed branch, before it merges.
# PERF=1 forces perf, PERF=0 skips it; `make -n gate` prints the plan, with
# perf's commands only when it would run.
gate:
	$(MAKE) -j --output-sync=target --no-print-directory verify-fe verify-be test-browser test-race-be
	@case '$(PERF)' in \
	  1) echo 'gate: perf (PERF=1)'; $(MAKE) perf ;; \
	  0) echo 'gate: perf skipped (PERF=0)' ;; \
	  '') if ! base=$$(git merge-base HEAD main); then \
	        echo 'gate: perf, as HEAD has no merge-base with main'; $(MAKE) perf; \
	      elif touched=$$(git diff --name-only "$$base"..HEAD | grep -E '^(backend/|scripts/|Makefile$$|go\.)'); then \
	        echo "gate: perf, as $${base:0:8}..HEAD touches:"; echo "$$touched" | head -5 | sed 's/^/  /'; $(MAKE) perf; \
	      else \
	        echo "gate: perf skipped: $${base:0:8}..HEAD touches nothing under backend/ or scripts/, the Makefile or go.*"; \
	      fi ;; \
	  *) echo "gate: PERF is 1 (run perf), 0 (skip it) or unset (decide by the diff), not '$(PERF)'" >&2; exit 2 ;; \
	esac

# verify is the two pipelines. The static e2e layers (jsdom contract, stress)
# went with srr's static engine. The browser layer (test-browser) runs beside
# verify in the merge gate (RDR-26; `make gate`), not inside it: it needs Chromium.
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
# data-contract declarations, and frontend/src/js/config-schema.gen.ts from
# the configuration document's types (drr gen-ts). generate rewrites both;
# generate-check (in verify-be) fails when either is stale. Both run an UNTAGGED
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
# (frontend/e2e/drr-serve.ts, D38). It runs in the local merge gate
# (RDR-26) and in CI's browser job. DRR_BROWSER_WORKERS sets how many files
# run at once (frontend/vitest.browser.config.mts; 4 when unset, CI's size).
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
#
# Parcel listens on DEV_HOST, loopback by default (D192): the proxy
# forwards with the loopback Host drr requires, so a dev server on every
# interface, Parcel's own default, would hand the store's read and admin API
# to the whole network with no login. Pass DEV_HOST=<address> to reach it
# from another machine, on a network you trust.
DEV_DRR_BIN ?= dist/drr
DRR_SERVE_ADDR ?= 127.0.0.1:8089
DEV_HOST ?= 127.0.0.1

dev-fe: frontend/node_modules/.package-lock.json
	@if [ -z "$(DRR_DATA)" ]; then \
	  cd frontend && DRR_SERVE_ADDR='$(DRR_SERVE_ADDR)' DRR_DESIGN_DIR='$(abspath $(DRR_DESIGN_DIR))' npm run serve -- --host '$(DEV_HOST)'; \
	else \
	  test -x '$(DEV_DRR_BIN)' || { echo "dev-fe: no $(DEV_DRR_BIN) to serve $(DRR_DATA) with: run make build-be, or pass DEV_DRR_BIN="; exit 2; }; \
	  cd frontend && DRR_SERVE_ADDR='$(DRR_SERVE_ADDR)' DRR_DESIGN_DIR='$(abspath $(DRR_DESIGN_DIR))' \
	    npx concurrently -k -n parcel,drr 'npm run serve -- --host $(DEV_HOST)' \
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
# VERSION reaches Parcel as the reader's version label (transformer-define.js),
# so the reader names the same build as the binary it is embedded in; a build
# without it says "dev".
build-fe: frontend/node_modules/.package-lock.json
	cd frontend && VERSION='$(VERSION)' npm run build

# The embedded reader (spec §2.2): mirror dist/drrf, minus source maps, into the
# git-ignored backend/webui/dist that `-tags webui` builds compile in. Untagged
# builds (vet/test/race/lint/gen-ts) use the committed stub and need no Node.
#
# The mirror is updated IN PLACE, and the directory itself is never removed or
# replaced (D120): in a parallel make (`make gate`, `make -j verify`) the
# untagged Go steps walk backend/ meanwhile (go vet/test/list ./..., gofmt -l),
# and a directory that vanishes under a walk fails the step ("pattern ./...:
# open webui/dist: no such file or directory"). A rename onto it fails it as
# well: the walk is reading the inode the rename unlinks. So the build is
# copied over, then what it no longer has (an old content hash, a source map)
# is deleted, and any directory left empty. Files coming and going are
# harmless to a walk; the tagged builds that read them run after embed-fe.
# The copy is `-exec … {} +`, whose failing cp fails find and so the recipe:
# `-exec … \;` ignores it, and the cleanup would then delete the bundles the
# old index.html still names, embedding a broken reader.
WEBUI_DIST := backend/webui/dist

embed-fe: build-fe
	mkdir -p $(WEBUI_DIST)
	cd dist/drrf && find . -type f ! -name '*.map' -exec cp --parents -t ../../$(WEBUI_DIST)/ {} +
	cd $(WEBUI_DIST) && find . -type f | while read -r f; do \
	  [ -f '$(CURDIR)/dist/drrf/'"$$f" ] && [ "$${f%.map}" = "$$f" ] || rm -f "$$f"; done
	find $(WEBUI_DIST) -mindepth 1 -type d -empty -delete

# The boot smoke reads the build output, so it must run after build-fe (the
# order-only prereq holds even under parallel make).
smoke-fe: build-fe

# The backend suites' TMPDIR (D116). Every test store lives under
# t.TempDir() at production durability (synchronous=FULL), so on a disk /tmp the
# suite waits on fsyncs, and on whatever else is writing to that disk. test-be
# and test-race-be run it on tmpfs instead: a FIXED per-user dir,
# created when missing and never removed, because TMPDIR is part of go test's
# cache key (a fresh mktemp dir would rerun every package on every run). Without
# /dev/shm (macOS) the default TMPDIR stays; `TEST_TMPDIR=` turns it off, as a
# noexec /dev/shm needs: go test runs its binaries, and the suite its scripts,
# from TMPDIR. Never for perf, which measures a store on the disk
# it lives on.
TEST_TMPDIR ?= $(if $(wildcard /dev/shm),/dev/shm/drr-test-$(shell id -u))
TEST_ENV = $(if $(TEST_TMPDIR),mkdir -p $(TEST_TMPDIR) && TMPDIR=$(TEST_TMPDIR))

vet-be:
	cd backend && go vet ./...

# test-be is also the coverage RATCHET (D119, amending TST8): the suite runs
# with a set-mode profile and scripts/check-coverage.sh asserts every area in
# scripts/coverage-floors.tsv is at or above its committed floor, printing the
# actual-vs-floor delta. Instrumenting costs about 7 %, and the profile is
# cacheable. Ratcheting a floor up is a one-line diff in the .tsv.
COVER_PROFILE ?= dist/coverage-be.out
COVER_FLOORS ?= scripts/coverage-floors.tsv

test-be: | dist
	cd backend && $(TEST_ENV) go test -covermode=set -coverprofile=../$(COVER_PROFILE) ./...
	scripts/check-coverage.sh $(COVER_PROFILE) $(COVER_FLOORS)

# The concurrency gate, kept OUT of verify (it is ~2-5x slower): the fetch loop,
# asset pool and serve handlers are all concurrent, while the suite swaps
# package-level globals wholesale — so -race catches the data races and -shuffle
# catches tests that only pass in declaration order. It is a lane of `make gate`
# (D120, in place of a nightly run), and CI runs it as its own job.
# internal/perfdb is left out (D112, amending D71): its prepareAll pool is
# test-only code (D70), and its tests alone took 272 s under -race. The
# sequential engine walks skip themselves under -race (engine/race_test.go).
# -timeout 30m: on CI's 2-CPU private runner the drr package alone took 538 s
# under -race on 2026-11-06 and passed go test's default 10m a few days later.
test-race-be:
	cd backend && $(TEST_ENV) go test -race -shuffle=on -timeout 30m $$(go list ./... | grep -v /internal/perfdb)

# The fuzz gate, also kept OUT of verify: a SMOKE pass over every target (the
# feed parser, the sanitizer, #minify's idempotence, the parse guard's
# tree bound, D110, the coverage score, D176, and the split of a step's
# parameters), long enough
# to catch a target that no longer compiles or that the checked-in seed corpus
# already breaks, short enough to run on demand. Real fuzzing is the nightly CI
# job, which runs the same targets with a much larger FUZZTIME and reports any
# crasher it writes to testdata/. Override the budget per target with
# `make fuzz-be FUZZTIME=5m`.
FUZZTIME ?= 20s
FUZZ_TARGETS = ./ingest:FuzzParseFeed ./mod:FuzzSanitize ./mod:FuzzMinifySettles ./mod:FuzzPipelineBoundsTheTree ./mod:FuzzSplitParamFields ./doctor:FuzzCoverageOf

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
	@command -v golangci-lint >/dev/null || { \
	  echo "golangci-lint is not installed; install release $(GOLANGCI_VERSION) (.golangci-version) from https://golangci-lint.run/welcome/install/" >&2; exit 1; }
	@golangci-lint --version | grep -q "version $(GOLANGCI_VERSION:v%=%) " || \
	  echo "warning: golangci-lint is not $(GOLANGCI_VERSION) (.golangci-version); CI lints with that release"
	cd backend && golangci-lint run ./...

.PHONY: bench-be perf

# The measurement targets, kept OUT of verify.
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

# The perf stores (backend/internal/perfdb: D62's cache under PERF_CACHE, one
# copy for every worktree, keyed by schema, generator and Fold) are built or
# reused by `make perf` below; a build drops the entries unused for 14 days.
PERF_CACHE ?= $(HOME)/.cache/drr-perf
PERF_CPUS  ?= 0-3
PERF_PROCS ?= 4

# perf: the read API's performance gate (spec §8, design §7, D61), kept OUT
# of verify (it builds or reuses two 1M-article stores and measures for
# minutes) and part of the local merge gate from step 3 on: `make gate` runs it
# alone after its parallel lanes, for a landing that touches the backend
# (D121). TestPerfBuild builds whatever the shared cache (PERF_CACHE) lacks,
# unpinned on all cores. TestPerf then runs pinned to PERF_CPUS with
# GOMAXPROCS = their count (which also sizes the read pool):
# a per-CPU calibration first (a spread over 15 % refuses to measure:
# "environment unfit"), then spec §8's mixes as client round trips through
# the real handlers on a clone of each store. The four spec budgets gate per
# shape and so do the four write ceilings (D61 a, b); the search rows WARN,
# informational by the maintainer's decision (D77 (4)) until the store passes
# ~500k articles; the interrupt rows are correctness. The table prints first, then every breach FAILs the target and
# goes to the maintainer (D61 e): no implementer loosens a budget or a shape.
# The report is also written to dist/perf-last.json. The flock serializes the
# build and the measurement, so two worktrees' gates queue instead of sharing
# four CPUs. `make perf DRR_PERF_STORE=<data dir>` measures a clone of an
# existing store instead (step 4's first import), gating nothing; the shapes
# that store lacks (a tag, a rule, a live article) are reported as skipped.
#
# On the production host, maintainer-run only and once before deploying (design
# §7.5, D61 f): its table decides spec §4.3's search remedy. A host that serves
# production and has no Go toolchain gets the test binary, cross-compiled
# (PROD is its ssh name, linux/arm64 here):
#   cd backend && GOOS=linux GOARCH=arm64 go test -c -o ../dist/drr-perf-arm64.test .
#   ssh $PROD 'mkdir -p /var/tmp/drr-perf' && scp ../dist/drr-perf-arm64.test $PROD:/var/tmp/drr-perf/
#   ssh $PROD 'cd /var/tmp/drr-perf && flock .lock env DRR_PERF=1 DRR_PERF_CACHE=/var/tmp/drr-perf \
#     ./drr-perf-arm64.test -test.run "^TestPerfBuild$" -test.timeout 180m'
#   ssh $PROD 'cd /var/tmp/drr-perf && flock .lock env DRR_PERF=1 DRR_PERF_CACHE=/var/tmp/drr-perf \
#     DRR_PERF_CPUS=0-3 DRR_PERF_REPORT=perf-last.json GOMAXPROCS=4 taskset -c 0-3 \
#     ./drr-perf-arm64.test -test.run "^TestPerf$" -test.timeout 60m'
#   scp $PROD:/var/tmp/drr-perf/perf-last.json ../dist/perf-prod.json && ssh $PROD 'rm -rf /var/tmp/drr-perf'
# (Run it at a quiet hour: those cores also serve production.)
perf: | dist
	@command -v taskset >/dev/null && command -v flock >/dev/null || { echo "make perf needs taskset and flock (Linux)"; exit 2; }
	mkdir -p $(PERF_CACHE)
	cd backend && go test -c -o ../dist/drr-perf.test .
	cd backend && flock $(PERF_CACHE)/.lock sh -c '\
	  DRR_PERF=1 DRR_PERF_CACHE=$(PERF_CACHE) ../dist/drr-perf.test -test.run "^TestPerfBuild$$" -test.timeout 120m && \
	  DRR_PERF=1 DRR_PERF_CACHE=$(PERF_CACHE) DRR_PERF_CPUS=$(PERF_CPUS) DRR_PERF_REPORT=../dist/perf-last.json \
	    GOMAXPROCS=$(PERF_PROCS) taskset -c $(PERF_CPUS) ../dist/drr-perf.test -test.run "^TestPerf$$" -test.timeout 60m'

# check-coverage-test: the ratchet's own test. It runs in verify (not just
# beside test-be's ratchet) because it is pure bash+awk and takes milliseconds, and
# because the thing it protects is a GATE: check-coverage.sh's four
# anti-vacuity guards — no-match area FAILS, empty profile EXITS 2, blocks
# deduped by span, malformed floors row EXITS 2 — all lived in one awk program
# that nothing exercised, so deleting any of them left `make test-be`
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

# check-docs: the docs gate (spec §8): the markdown cites only
# paths that exist (scripts/check-docs.sh says what counts as one). Its test
# runs first, like check-coverage-test's, because a gate that cannot fail is
# worse than none. Pure bash + git, a few seconds, so it runs inside
# verify-be.
check-docs:
	scripts/check-docs.test.sh
	scripts/check-docs.sh

dist:
	@mkdir -p $@

# build-be links the real binary: the reader is embedded (-tags webui), and the
# tagged test asserts the embed is the built bundle, not the stub.
build-be: embed-fe | dist
	cd backend && go build -tags webui -ldflags "-X main.version=$(VERSION)" -o ../dist/drr .
	cd backend && go test -tags webui -count=1 -run '^TestEmbeddedShell$$' ./webui

# release is the local, gated entry point. verify-be already cross-compiles
# every platform (release-bins is one of its prerequisites), so the gate IS
# the release build. release-bins stays callable on its own: it builds the
# frontend itself, through embed-fe, since every binary embeds the reader, and
# release.yml runs it directly, since its `verify` job has already passed
# verify-be on the same commit. It ends by writing the notices a binary is
# distributed with (scripts/third-party-notices.sh: the licence text of
# everything linked in), named dist/drr-* so release.yml uploads it too; a
# linked module with no licence text fails the target, and so the gate.
release: verify-be

release-bins: embed-fe | dist
	@echo "release version: $(VERSION)"
	@cd backend; for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -tags webui -trimpath \
	    -ldflags "-s -w -X main.version=$(VERSION)" -o ../dist/drr-$$os-$$arch .; \
	done
	@PLATFORMS='$(PLATFORMS)' scripts/third-party-notices.sh dist/drr-THIRD-PARTY-NOTICES.txt

clean:
	rm -rf frontend/.parcel-cache dist $(WEBUI_DIST)
