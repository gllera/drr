# drr frontend

The reader of drr, with its Settings page: a single-page app with zero runtime dependencies (TypeScript,
Parcel, plain CSS). It is built into `dist/drrf/` and embedded in the `drr` binary, which serves
it, the read API and the self-hosted media from one origin. The reader reads only through the API
(`GET /api/state`, `/api/list`, `/api/article/{id}`; marks and saves through `POST /api/read`,
`/api/read/lane` and `/api/saved`).

## Install

```bash
npm ci
```

`make` runs it whenever `package-lock.json` is newer than `node_modules`. It needs Node 26 or later
(the repository root's `.nvmrc`), and it downloads the Chrome that Puppeteer drives in `make test-browser` and
`make design-shots` (several hundred MB, into `~/.cache/puppeteer`). To build the reader without
it, set `PUPPETEER_SKIP_DOWNLOAD=1` for that first `make`.

npm 11.20 and later run a dependency's install script only when `allowScripts` in `package.json`
approves it. Puppeteer's, the Chrome download, is approved. The four native modules' scripts
(`@parcel/watcher`, `@swc/core`, `lmdb`, `msgpackr-extract`) are denied: each is a fallback that
builds or fetches a binary its prebuilt platform package already installs. A new dependency with an
install script shows in `npm install-scripts ls` until it is approved or denied.

## Development

From the repository root:

```bash
make dev-fe DRR_DATA=/tmp/drr-dev   # Parcel on 127.0.0.1:1234, plus a drr serve over that data dir on 127.0.0.1:8089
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

The dev server listens on loopback only. Its proxy is what makes drr accept the request, so
whoever can reach the dev server reaches the store's read and admin API with no login. To open it
from another machine, pass `DEV_HOST=<address>` (`make dev-fe DEV_HOST=0.0.0.0 …`), and only on a
network you trust.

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
`VERSION` (`make build-fe`'s `git describe`, the tag in a release build, else `dev`) labels the build in Settings › Store & data › About.

## Features

- **Read state on the server**: per-article read flags and ★ Saved, shared by every device; marks
  made offline queue in the outbox and replay on reconnect.
- **Lanes**: all, a feed, a tag, a watch rule, ★ Saved, and title search (a word of 3+ letters,
  newest first). The lane sheet lists them, and a sideways drag of the lane's capsule steps to the
  next one.
- **Categories**: with category mode on (the lane sheet's tags|tree switch, per device), the sheet lists
  the topic tree instead of tags and feeds, plus "No category".
- **Relevance threshold**: once a relevance profile is set, a per-device threshold (the lane sheet's
  threshold button, or `t`, which steps it, and `1`–`4`, which set it, most relevant first) keeps
  the lanes, their counts and mark all read to the articles scored at or above `maybe`, `read` or
  `must`. ★ Saved ignores it.
- **Summaries and digests**: an article with an AI summary opens on it, and the Summary toggle at
  the end of the byline under the headline (or `r`) shows the full text. A digest edition's
  stories open in place, and one action marks the articles it covered read.
- **Settings**: one full-page view (the `···` menu's Settings…) holding every setting but the lane
  sheet's list filters (Show read, the relevance threshold, the tags|tree switch): Feeds (the feed
  editor, with a preview and the feed's health), Categories, Recipes, Store & data and
  Configuration for the server, then Reading and Shortcuts for this device. Each place has an
  address (`#settings/<section>`), so Back, a bookmark and a reload work. There is no separate
  admin page.
- **Light offline** (a service worker): the app shell, the responses already viewed, and the
  ★ Saved articles with their media.
- **Reader**: list and reader surfaces, a split view at ≥1000 px, a swipe pager, an image
  lightbox, an audio/video player, dark mode, an optional image proxy (a URL prefix set in Settings › Reading, such as
  `https://img.example.com/?url=`, to which the reader appends each external image's encoded URL).
- **No runtime dependencies**: the built bundle carries no npm code.

## URL hash

```
#<article id>!token1+token2
```

The position is an article id; without one (`#!tokens`) the hash names a list. The tokens name the
lane: a feed id, a tag, `w:<rule>` for a watch rule, `c:<id>` for a category (`c:none` for "No
category"), `~saved` for ★ Saved, `q:<query>` for a search. ★ Saved and a search each take at most
one more token, the feed or tag they are scoped to. Each token is `encodeURIComponent`-wrapped.

The Settings page has its own addresses, never a reader position: `#settings`, `#settings/<section>`
(`reading`, `shortcuts`, `feeds`, `categories`, `recipes`, `store`, `config`) and
`#settings/<section>/<sub>` (a feed's id, say). They are never stored as the reader's position.

## Stack

TypeScript (strict), Parcel 2, plain CSS (native nesting, `srr-` class prefix and the device's `srr-*` storage keys, kept from srr),
Vitest + jsdom, Puppeteer for the browser suite, ESLint + Prettier.
