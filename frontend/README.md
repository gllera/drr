# drr frontend

The reader of drr, its feed-management dialogs included: a single-page app with zero runtime dependencies (TypeScript,
Parcel, plain CSS). Both are built into `dist/drrf/` and embedded in the `drr` binary, which serves
them, the read API and the self-hosted media from one origin. The reader reads only through the API
(`GET /api/state`, `/api/list`, `/api/article/{id}`; marks and saves through `POST /api/read`,
`/api/read/lane` and `/api/saved`).

## Install

```bash
npm ci
```

`make` runs it whenever `package-lock.json` is newer than `node_modules`.

## Development

From the repository root:

```bash
make dev-fe DRR_DATA=/tmp/drr-dev   # Parcel on :1234, plus a drr serve over that data dir on 127.0.0.1:8089
make dev-fe                         # Parcel only, proxying to a drr serve you run yourself (DRR_SERVE_ADDR)
make test-fe                        # unit tests (vitest + jsdom)
make typecheck-fe                   # tsc over the shipped app
make lint-fe                        # ESLint
make format-fe                      # Prettier write (format-check-fe checks)
make verify-fe                      # typecheck, lint, format check, tests, build, boot smoke
make test-browser                   # the browser suite against a real drr serve
```

`make dev-fe DRR_DATA=…` needs `dist/drr` (`make build-be`). Add feeds and fetch with the same
binary against the same data dir (`dist/drr -o /tmp/drr-dev feed add …`, `… fetch`): SQLite lets the
CLI write beside the running server. `.proxyrc.js` forwards `/api/` and `/assets/` to it with the
loopback `Host` drr requires.

The design harness shows every curated UI state on one page:

```bash
make design-fixture   # build the fixture data dir (e2e/fixtures/design-store/)
make design           # serve /design.html over a copy of it
make design-shots     # screenshot every state, light and dark
```

## Build

```bash
make build-fe         # dist/drrf/
make build-be         # dist/drr, with dist/drrf/ embedded
```

The reader resolves everything against its own origin, so the built bundle needs no configuration.
`VERSION` (the release tag in CI, else `dev`) labels the build in the settings menu's footer.

## Features

- **Read state on the server**: per-article read flags and ★ Saved, shared by every device; marks
  made offline queue in the outbox and replay on reconnect.
- **Lanes**: all, a feed, a tag, a watch rule, ★ Saved, and title search (a word of 3+ letters,
  ranked on the server).
- **Light offline** (a service worker): the app shell, the responses already viewed, and the
  ★ Saved articles with their media.
- **Reader**: list and reader surfaces, a split view at ≥1000 px, a swipe pager, an image
  lightbox, an audio/video player, dark mode, an optional image proxy.
- **No runtime dependencies**: the built bundle carries no npm code.

## URL hash

```
#<article id>!token1+token2
```

The position is an article id; the tokens name the lane: a feed id, a tag, `w:<rule>` for a watch
rule, `~saved` for ★ Saved, `q:<query>` for a search. Each token is `encodeURIComponent`-wrapped.

## Stack

TypeScript (strict), Parcel 2, plain CSS (native nesting, `srr-` class prefix, kept from srr),
Vitest + jsdom, Puppeteer for the browser suite, ESLint + Prettier.
