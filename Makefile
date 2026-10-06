.PHONY: verify verify-fe verify-be typecheck-fe check-coverage-test fuzz-be lint-fe format-check-fe format-fe test-fe build-fe smoke-fe embed-fe dev-fe vet-be lint-be format-check-be format-be build-be test-be test-race-be test-contract test-browser test-stress test-e2e generate generate-check release release-bins clean design-fixture design design-shots

SHELL := /bin/bash -e

PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

# release-bins stamps main.version. CI passes VERSION= (the tag); locally it
# defaults to a git description so an ad-hoc build is still traceable to a commit.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo development)

# verify includes the fast jsdom e2e contract layer; the heavier headless-browser
# layer (test-browser) is opt-in via test-e2e.
verify: verify-fe verify-be test-contract
# smoke-fe runs the built bundle through a fast, Chrome-free boot check — it
# fails if Parcel dropped a build-time define, the regression that shipped a
# bundle which threw on boot while every other gate stayed green.
verify-fe: typecheck-fe lint-fe format-check-fe test-fe build-fe smoke-fe
# verify-be mirrors verify-fe's gates: vet + gofmt check + lint + build +
# test + contract freshness + the cross-compile of every release platform
# (release-bins: spec §8, a platform break fails the gate rather than the
# deploy).
verify-be: vet-be format-check-be lint-be build-be test-be generate-check check-coverage-test release-bins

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

# End-to-end (writer<->reader contract). All layers run the real drr binary
# ($DRR_BIN, built by build-be) and read its packs with the real frontend code.
# test-stress is the opt-in stress/performance layer (NOT in verify): it
# generates or reuses a large (>50k-article) synthetic store via the gated Go
# generator (genbig_test.go) and measures navigation/filtering/query cost at
# scale. Tunable:
#   SRR_STRESS_N=<articles>      store size to generate (default 60000)
#   SRR_STRESS_STORE=<dir>       use an existing store instead of generating
test-contract test-browser test-stress: build-be frontend/node_modules/.package-lock.json
	cd frontend && DRR_BIN=../dist/drr npm run $@

test-e2e: test-contract test-browser

# Build the curated design-harness fixture store (real drr), then run the dev
# servers against it so /design.html shows every curated state. design-fixture
# needs the drr binary (build-be) and gates the generator on DRR_DESIGN_GEN.
design-fixture: build-be frontend/node_modules/.package-lock.json
	cd frontend && DRR_BIN=../dist/drr DRR_DESIGN_GEN=1 npm run gen-design

design: frontend/node_modules/.package-lock.json
	cd frontend && DRR_STORE=e2e/fixtures/design-store npm run dev

# Capture every design-harness state to PNGs (light + dark) for headless / CI
# grounding. Needs the puppeteer Chromium (same as test-browser). Reuses the
# fixture store if it's already present; builds it only when missing (run
# `make design-fixture` to force a rebuild).
design-shots: frontend/node_modules/.package-lock.json
	@test -f frontend/e2e/fixtures/design-store/db.gz || $(MAKE) design-fixture
	cd frontend && npm run shoot-design

frontend/node_modules/.package-lock.json: frontend/package-lock.json
	cd frontend && npm ci

typecheck-fe lint-fe format-check-fe format-fe test-fe smoke-fe dev-fe: frontend/node_modules/.package-lock.json
	cd frontend && npm run $(@:-fe=)

# The npm `build` script wipes ../dist/drrf before running Parcel — Parcel never
# cleans, so every content-hash change used to leave its predecessor behind and
# the dir grew without bound (129 frontend.*.js at the 2026-07-20 audit). That
# matters because the whole dir SHIPS: embed-fe copies it into the binary, so
# the pile would be embedded too. The wipe lives in package.json (scoped to
# dist/drrf, NEVER dist/ — dist/ also holds the linked dist/drr and the
# cross-compiled dist/drr-* binaries) and runs once before both Parcel builds
# (the reader, then the admin page — two builds so a multi-entry build doesn't
# hoist shared chunks into the reader bundle).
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

vet-be test-be:
	cd backend && go $(@:-be=) ./...

# The concurrency gate, kept OUT of verify (it is ~2-5x slower): the fetch loop,
# asset pool and serve handlers are all concurrent, while the suite swaps
# package-level globals wholesale — so -race catches the data races and -shuffle
# catches tests that only pass in declaration order. CI runs it as its own job.
test-race-be:
	cd backend && go test -race -shuffle=on ./...

# The fuzz gate, also kept OUT of verify: a SMOKE pass over every target (the
# store's two byte-level parsers, the feed parser and the sanitizer), long enough
# to catch a target that no longer compiles or that the checked-in seed corpus
# already breaks, short enough to run on demand. Real fuzzing is the nightly CI
# job, which runs the same targets with a much larger FUZZTIME and reports any
# crasher it writes to testdata/. Override the budget per target with
# `make fuzz-be FUZZTIME=5m`.
FUZZTIME ?= 20s
FUZZ_TARGETS = .:FuzzParseIdxPack .:FuzzIdxWriteParse .:FuzzParseSeen ./ingest:FuzzParseFeed ./mod:FuzzSanitize

fuzz-be:
	@cd backend && for t in $(FUZZ_TARGETS); do \
	  pkg=$${t%%:*}; fn=$${t##*:}; \
	  echo "==> $$fn ($$pkg, $(FUZZTIME))"; \
	  go test $$pkg -run '^$$' -fuzz "^$$fn$$" -fuzztime=$(FUZZTIME) || exit 1; \
	done

# The chaos gate, kept OUT of verify for the same reason as fuzz-be and
# test-race-be: it is a SEARCH, not a check. Every curated e2e fixture in this
# repo is a store shape somebody thought of, and the bugs that shipped lived in
# the combinatorics between them (the pack<->delta seam x expiration x feed
# churn x GC window x compaction). This walks that space from a seed, drives the
# real production write path, and asserts inspect --validate, chron permanence
# against an independent oracle, every live chron's payload, and consolidation
# equivalence against the --max-deltas=0 kill switch. A seeded walk finds
# nothing on most runs and cannot gate a PR on wall-clock it may spend for no
# signal, so `verify` never runs it (SRR_CHAOS gates the driver itself) and
# .github/workflows/chaos.yml runs it nightly with a real budget.
#
# Every seed is PRINTED, so a nightly red replays locally with one command:
#   make chaos-be CHAOS_SEED=<the seed the failure printed>
# Tunables: CHAOS_SEEDS (how many random seeds), CHAOS_SEED (replay exactly
# one), CHAOS_ARTICLES (article budget per seed), CHAOS_OUT (keep each seed's
# store there instead of a temp dir — the CI artifact, and the fixture the
# jsdom pass frontend/e2e/contract/chaos.e2e.test.ts reads), CHAOS_TIMEOUT.
CHAOS_SEEDS ?= 4
CHAOS_ARTICLES ?= 600
CHAOS_TIMEOUT ?= 3600s

.PHONY: chaos-be
chaos-be:
	cd backend && SRR_CHAOS=1 \
	  SRR_CHAOS_SEEDS=$(CHAOS_SEEDS) SRR_CHAOS_ARTICLES=$(CHAOS_ARTICLES) \
	  SRR_CHAOS_SEED=$(CHAOS_SEED) SRR_CHAOS_OUT=$(CHAOS_OUT) \
	  go test -run '^TestChaosStore$$' -count=1 -timeout $(CHAOS_TIMEOUT) -v .

# Go format gate + linter, mirroring lint-fe/format-fe/format-check-fe. Both
# gate verify-be (format-check-be + lint-be; config in backend/.golangci.yml).
format-be:
	cd backend && gofmt -w .

format-check-be:
	@cd backend && out=$$(gofmt -l .); if [ -n "$$out" ]; then \
	  echo "gofmt needed (run 'make format-be'):"; echo "$$out"; exit 1; fi

lint-be:
	cd backend && golangci-lint run ./...

.PHONY: bench-be cover-be

# The measurement targets, both kept OUT of verify.
#
# bench-be: the store hot paths (backend/bench_test.go, TST5) — gzipBest per
# series, the delta-chain consolidation fold, the meta bloom build, the search
# fold. Not in verify because a benchmark has no pass/fail: it produces numbers
# a human (or benchstat) compares against another run, and the zopfli rows alone
# cost seconds per iteration. It is what GRO5 has to be decided on — read
# gzipBest's bytes-out/%-saved metrics against its ns/op, not the ns/op alone.
# Tunables: `make bench-be BENCHTIME=10x` (or 5s) for a tighter measurement,
# `make bench-be BENCH=GzipBest/data` to run one subset. The default 1s is Go's
# own, which self-adapts: the microbenchmarks get thousands of iterations while
# the multi-second zopfli rows get one.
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
COVER_PROFILE ?= dist/coverage-be.out
COVER_FLOORS ?= scripts/coverage-floors.tsv

cover-be: | dist
	cd backend && go test -coverprofile=../$(COVER_PROFILE) -covermode=set ./...
	scripts/check-coverage.sh $(COVER_PROFILE) $(COVER_FLOORS)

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
