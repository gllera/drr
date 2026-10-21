# Self-hosting drr behind a reverse proxy

The deployment shape for drr: one box, one process (`drr serve`) on a loopback port, and a reverse
proxy in front doing TLS and forward authentication. drr has no authentication of its own, so the
proxy is the single gate: every read of the store goes through drr's API behind it. Everything here
uses `example.com` placeholders and example paths; substitute your own. The design record is
[`DRR-DESIGN.md`](DRR-DESIGN.md) (§2.6 is the security baseline, §7 the first deployment beside srr).

## 1. Shape

- **`drr serve` is the whole runtime.** It answers the reader (`/`; feed management is the
  reader's own dialogs, there is no admin page), the read and admin APIs (`/api/*`), the
  self-hosted media (`/assets/*`) and, with `--interval`, runs the fetch loop. It listens on `127.0.0.1:8089` by default and requires a
  loopback `Host` on every request, so the proxy rewrites `Host` to `localhost:8089`.
- **drr sets its own security headers**: the reader CSP (`frame-ancestors 'none'` included) and
  the API's strict CSP, `nosniff`, `no-referrer`, `X-Frame-Options: DENY` on the reader and the API,
  `sandbox` and a fixed Content-Type table on `/assets/*`, and every Cache-Control. The proxy adds none of them and must not rewrite them.
- **One forward-auth gate on every path but three**: the login portal itself (`/auth`), the
  service-worker script (`/sw.<hash>.js`), which browsers fetch without cookies — a gated one never
  registers; it is public build output and carries no store data — and `/mcp`, past the gate only
  when drr runs with `--mcp-token-file`, because an MCP client cannot pass the login and drr checks
  the bearer token itself (D91).
- **The API answers `fetch()` only.** drr refuses any `/api/*` request a browser made for an
  `<img>`, a frame or a form (spec §2.6 item 1); the proxy repeats that check before the gate, so
  the rule does not rest on the binary alone.
- **MCP is over SSH (stdio) as before, or over HTTPS at `/mcp` with a bearer token** (D91).
  Without `--mcp-token-file` there is no `/mcp` and nothing new is exposed. The token runs
  shell commands through `drr_preview_feed`, so treat it as a root-grade secret of the `drr` user.

## 2. Install

```bash
sudo useradd --system --home-dir /srv/drr --shell /usr/sbin/nologin drr
sudo install -d -o root -g root -m 0755 /opt/drr/bin /etc/drr
sudo install -o root -g root -m 0755 dist/drr-linux-amd64 /opt/drr/bin/drr
sudo install -d -o drr -g drr -m 0750 /srv/drr
sudo install -o root -g drr -m 0640 drr.yaml /etc/drr/drr.yaml
```

`/etc/drr/drr.yaml` holds the configuration and the `secrets:` scopes (see
[`backend/README.md`](../backend/README.md)); keep it readable by the `drr` group only. drr has no
built-in fallback to `/etc/drr`: the unit names the file with `DRR_CONFIG`.

A unit to start from (`/etc/systemd/system/drr.service`):

```ini
[Unit]
Description=drr RSS reader
After=network-online.target
Wants=network-online.target

[Service]
User=drr
Group=drr
Environment=DRR_CONFIG=/etc/drr/drr.yaml
Environment=DRR_CACHE_DIR=/var/cache/drr
Environment=PATH=/opt/drr/bin:/usr/bin:/bin
ExecStart=/opt/drr/bin/drr -o /srv/drr serve --interval 30m
Restart=always
CacheDirectory=drr
ReadWritePaths=/srv/drr
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes

[Install]
WantedBy=multi-user.target
```

To serve MCP over HTTPS (section 6), make a token and have systemd hand it to the unit as a
credential, which only the service reads and which stays out of the environment its external
ingest and pipe commands inherit:

```bash
head -c 32 /dev/urandom | xxd -p -c 64 | sudo install -m 0600 /dev/stdin /etc/drr/mcp-token
```

```ini
LoadCredential=mcp-token:/etc/drr/mcp-token
Environment=DRR_SERVE_MCP_TOKEN_FILE=%d/mcp-token
```

drr refuses to start when the file is unreadable, shorter than 32 characters (after trimming),
holds whitespace inside, or can be read or written by others. Leave both lines out and `/mcp` does
not exist.

`MemoryDenyWriteExecute=yes` suits drr itself (pure Go, no cgo); relax it only if an external
ingest, pipe or asset command you configure needs to map executable memory. `drr serve` migrates an
older `drr.db` at startup and does nothing else before it listens, so a restart is short; there is
no recovery step after a crash (spec §3.3).

## 3. Caddy

```caddyfile
drr.example.com {
	route {
		# The forward-auth portal lives on this host under /auth, so its session
		# cookie can be scoped to drr.example.com alone (section 4). It must be
		# reachable without a session, so it comes before the gate.
		@portal path /auth /auth/*
		reverse_proxy @portal 127.0.0.1:9091

		# /api/* is called with fetch() (Sec-Fetch-Dest: empty) and nothing else,
		# bar the Export downloads of the reader's Maintenance dialog. Any other browser destination is
		# markup riding this origin, refused here as well as by drr itself. A
		# request with no Sec-Fetch-Dest at all (curl, an older browser) is left
		# to drr.
		@notfetch {
			path /api/*
			header Sec-Fetch-Dest *
			not header Sec-Fetch-Dest empty
			not {
				method GET HEAD
				path /api/export
				header Sec-Fetch-Dest document
			}
		}
		respond @notfetch 403
		# "empty" is fetch()'s destination, but <a ping> and <link rel=prefetch>
		# carry it too, in mode no-cors; fetch() runs in mode cors or same-origin.
		@notfetchmode {
			path /api/*
			header Sec-Fetch-Dest empty
			header Sec-Fetch-Mode *
			not header Sec-Fetch-Mode cors
			not header Sec-Fetch-Mode same-origin
		}
		respond @notfetchmode 403

		# Browsers fetch the service-worker script WITHOUT cookies, so gating it
		# would redirect the registration to the login page and the worker would
		# never install. It is public build output, so it alone skips the gate.
		#
		# /mcp skips the gate as well: an MCP client cannot pass the forward-auth
		# login, and drr checks the bearer token itself (401 without it). Drop the
		# "not path /mcp" line if drr runs without --mcp-token-file.
		@gated {
			not path_regexp swscript ^/sw\.[0-9a-f]{8,}\.js$
			not path /mcp
		}
		forward_auth @gated 127.0.0.1:9091 {
			uri /auth/api/authz/forward-auth
			copy_headers Remote-User Remote-Groups
		}

		reverse_proxy 127.0.0.1:8089 {
			header_up Host localhost:8089
		}
	}
}
```

Validate as the user Caddy runs as before a reload (`sudo -u caddy caddy validate --config
/etc/caddy/Caddyfile`).

## 4. Authelia

`forward_auth` above expects Authelia (or anything speaking the same protocol) on
`127.0.0.1:9091`. For a single operator this stays minimal:

- A **file-based user backend** with one account.
- An **access-control rule** for the drr hostname (`domain: drr.example.com`), `two_factor` or
  `one_factor` at your choice.
- **The portal on the drr host itself, under a path**: `server.address: tcp://:9091/auth`, the
  `@portal` route above, and a session cookie with `domain: drr.example.com` and
  `authelia_url: https://drr.example.com/auth`. A separate `auth.example.com` with the cookie on
  the parent domain would send that cookie to every sibling site, and this one unlocks an admin API
  that runs shell commands (recipes). A passkey is bound to the portal's hostname, so decide this
  before enrolling one.
- The **filesystem notifier** is enough for one user.

Authelia's own documentation is the configuration reference; this states only the shape drr needs.

## 5. Importing an srr store

`drr import srr` builds a new data dir from an srr store, read-only on the source, while srr keeps
running (spec §6). The importing user must be able to read the srr store; here a group that can
(`srrreaders`) is added to the `drr` user for the one command:

```bash
sudo install -d -o drr -g drr -m 0750 /srv/drr.new
sudo setpriv --reuid=drr --regid=drr --groups=srrreaders -- \
  /opt/drr/bin/drr import srr --from /srv/srr -o /srv/drr.new
sudo systemctl stop drr        # and any drr CLI or `drr mcp` session
sudo mv /srv/drr /srv/drr.old && sudo mv /srv/drr.new /srv/drr
sudo systemctl start drr
```

Delete `/srv/drr.old` once the new store has run for a while. A first install imports straight into
`/srv/drr`. The new data dir is `drr.db`, the articles' bodies included, and `assets/`. Every import
gets a new instance id, so open readers reload onto it. Copying the srr store's media costs as much
disk again as its `assets/` tree.

drr first ran beside srr on one box, with fewer resources than srr (`CPUWeight=50`,
`DRR_ASSET_WORKERS=1`, its own cache dir) and with srr's login-session ingest (a Telegram client)
kept out of drr, through an omitted secret scope and `DRR_FETCH_EXCLUDE_TAG`, until srr was retired.

## 6. CLI and MCP on the server

Run the CLI as the service user, against the same data dir; SQLite's lock lets it run beside the
service:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr feed ls
```

A `drr fetch` run this way, or a `drr_fetch` through the stdio `drr mcp` registered below, keeps
its own ingest cache unless it is given the service's (the unit sets `DRR_CACHE_DIR`). Keep it that
way: two processes sharing a cache dir do not see each other's fetch cycles, so one may remove a
downloaded file the other's feed has not stored yet, and that article keeps its `#` marker instead
of the file (D90).

Register the MCP tools over SSH. A non-interactive `ssh` command has no login PATH, so spell the
binary's full path and the data dir:

```bash
claude mcp add drr -- ssh drr.example.com sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr mcp
```

Or, with the token of section 2, over HTTPS (D91). Keep the token out of shell history and
argv: read it into a variable (type or paste it; nothing is echoed), register, unset:

```bash
read -rs DRR_MCP_TOKEN
claude mcp add --transport http drr https://drr.example.com/mcp --header "Authorization: Bearer $DRR_MCP_TOKEN"
unset DRR_MCP_TOKEN
```

The token now lives in the client's own MCP config file, so that file must stay private.

Over HTTP a client that gives up on `drr_fetch` does not stop the cycle: it runs to its end, and a
retry starts a second one beside it. Give the client a generous tool timeout for `drr_fetch`, prefer
`feed_ids` to a whole-store cycle, and never let it overlap the fetch loop on feeds whose external
command must not run twice at once (a single-session login): one serve process has no guard
against two fetch cycles at once.

Rotating the token is replacing `/etc/drr/mcp-token` and restarting `drr`: drr reads the file once
at startup and keeps only its hash, so the old token works until the restart.

## 7. Monitoring

- The front door: an unauthenticated `GET https://drr.example.com/` answers with the portal's
  redirect. Anything else means the proxy or the gate is down.
- The service, over loopback on the box: `curl -s -H 'Host: localhost:8089'
  http://127.0.0.1:8089/api/state` returns the state as JSON. Its `fetched_at` (unix seconds)
  older than three fetch intervals means the loop has stalled: it advances with each feed that
  commits new articles and at the end of every cycle, quiet ones included, so a stale value means
  no feed has committed new articles and no cycle has ended since.
- MCP, when `--mcp-token-file` is set: over loopback, with the header read from a private file, not
  argv (curl 7.55 or later):

  ```bash
  hdr=$(umask 077; mktemp)
  sudo sh -c 'printf "Authorization: Bearer %s\n" "$(cat /etc/drr/mcp-token)"' > "$hdr"
  curl -s -H 'Host: localhost:8089' -H @"$hdr" -H 'Content-Type: application/json' \
    -H 'Accept: application/json, text/event-stream' -d \
    '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"probe","version":"0"}}}' \
    http://127.0.0.1:8089/mcp
  rm -f "$hdr"
  ```

  It answers with `result.serverInfo.name` `"drr"`. An unauthenticated
  `POST https://drr.example.com/mcp` answering `401` is the healthy state; a redirect to the portal
  means the Caddyfile still gates `/mcp`.
- `drr store check` (as the service user) checks the store's consistency; it reads only, and exits
  4 on an inconsistency.
- A one-shot `drr fetch` exits 3 ("store busy") when a write met the store's lock past the busy
  timeout. Each feed commits in its own session, so that means at least one session of the cycle
  did not commit, and the `fetch complete` log line says how many feeds did (`committed=`,
  `errored=`): the others are stored.

## 8. Backups

`drr store backup` takes a backup while drr serves and fetches; nothing needs to stop. Run it as the
service user:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr store backup --assets /srv/drr-backup/2026-10-19
```

It writes `DIR/drr.db`, one consistent snapshot of the database (SQLite's `VACUUM INTO`): every
transaction committed before it began, none committed after, never part of one, while fetches keep
committing. The copy leaves the free pages out, and it is a new instance: it gets an `instance` of
its own before it is published (see the restore below; D99). It is written under a temporary
name in `DIR` (`.drr.db.partial-<random>`), fsynced, and only then hard-linked to `DIR/drr.db` (renamed to it on a
filesystem without hard links, such as FAT or some network shares), so a crash leaves at most that
temporary file (and its `-journal`), never a partial `drr.db`; delete such leftovers. With
`--assets` the command then hard-links every asset that snapshot references into `DIR/assets/`, or
copies it only when `DIR` is on another filesystem than the data dir (a different `st_dev`): a link
costs no space only on the data dir's own filesystem, and there it stays the snapshot's file,
because drr never changes an asset file in place. On the same filesystem a link that fails is an
error, exit 1, never a quiet copy (D98). `DIR` is created when
missing, and one that already holds a `drr.db` is refused. It prints one line,
`backup DIR: drr.db <N> bytes, assets <K> (<L> linked, <C> copied, <M> missing)`, or without `--assets`, which
writes `drr.db` alone, `backup DIR: drr.db <N> bytes, assets not linked (no --assets)`.

The two belong together: restore `drr.db` and `assets/` from the same `DIR`, never a database with
an asset tree from another moment. An asset swept between the snapshot and its link (or missing
from the store) is reported on stderr as `backup: asset <key> is referenced but missing`, and the
command still exits 0. That warning is the only report of an absent file: `store check` judges the
database alone and never stats an asset file, so keep the command's stderr. Hard links share the
files with the live data dir, so a backup on the same disk covers a damaged or lost `drr.db` and a
deleted asset, not a failing disk: copy the backups off the host for that (`rsync -aH` keeps the
files they share as one).

Measured on the development box, a copy of the production store (110,530 articles, `drr.db` 436 MiB
at schema 4) backed up in 0.8–1.1 s to a 398 MiB `drr.db`, and linking its 453 assets added
nothing measurable. A daily backup at 04:30 that keeps about a week, in `/etc/cron.d/drr-backup`
(create `/srv/drr-backup` first, owned by the service user, on the data dir's filesystem):

```
30 4 * * * drr /opt/drr/bin/drr -o /srv/drr store backup --assets /srv/drr-backup/$(date +\%F) && find /srv/drr-backup -mindepth 1 -maxdepth 1 -mtime +7 -exec rm -rf {} +
```

Where cron is not running (Ubuntu's cloud images ship it inactive), the same line is a systemd
timer: a `oneshot` `drr-backup.service` with `User=drr`, `WorkingDirectory=/srv/drr-backup`
(`find` must be able to return to where it started) and that command as its `ExecStart=/bin/sh -c
"…"` (`$$(date +%%F)` inside a unit), plus a `drr-backup.timer` with `OnCalendar=*-*-* 04:30:00 UTC`
and `Persistent=true`; `systemctl enable --now drr-backup.timer`. Under `ProtectSystem=strict` the
service needs both paths under ONE entry, `ReadWritePaths=/srv` for `/srv/drr` and
`/srv/drr-backup`: systemd bind-mounts each listed path separately, so with
`ReadWritePaths=/srv/drr /srv/drr-backup` link(2) between them fails with EXDEV and the backup
fails (it used to copy every asset silently). The snapshot is taken on a write connection to the
live database. Give the service `OnFailure=drr-backup-failed.service`, a oneshot that alerts you as
the digest's `drr-digest-failed.service` does (§10), so a failing backup is not silent.

A failure alert misses a run that never started (a stopped timer, a cron that is not running), so
also watch the newest backup's age: as the service user (or root), `find /srv/drr-backup -mindepth
2 -maxdepth 2 -name drr.db -mmin -1560 | grep -q .` exits 1 when no backup is younger than 26 hours.

To restore, first check the copy as the service user, `/opt/drr/bin/drr -o DIR store check`, and
restore only a copy that checks ok (the check writes no data, but it opens the copy in WAL mode, so
`DIR` must be writable; the backup's own stderr said which assets, if any, were missing). Then stop
drr, move the data dir aside, put the backup's `drr.db` and `assets/` in its place, owned by the
service user, and start drr.

A restored store is a new instance, so every reader treats it as a replacement, as after a
re-import: it drops its cached articles and lists and its queued, unsent marks, and starts over
from the restored state. That is the safe outcome. The restore hands out again the article ids the
store allocated after the backup, and under the old instance a reader would show the article it
had cached under a reused id (articles are cached for up to a year) and send its queued marks to
whichever article now has that id. For the same reason restore a given `DIR` once: to restore the
same backup again, back it up first (`drr -o DIR store backup --assets DIR2`, which gives `DIR2` an
instance of its own) and restore `DIR2`.

## 9. Toolchain and updates

drr's pipeline shells out to `webify` (media conversion), `uv` and the Python ingest scripts of the
public `srr-toolbox` repository. `scripts/drr-update` installs and refreshes all three under
`/opt/drr`, which is why the unit in section 2 puts `/opt/drr/bin` first on `PATH`.

```bash
sudo install -o root -g root -m 0755 scripts/drr-update /opt/drr/bin/drr-update
sudo /opt/drr/bin/drr-update   # uv, webify, toolbox, in that order
```

What lands where, all `root:root` and not writable by the `drr` user:

- `/opt/drr/bin/webify` and `/opt/drr/bin/uv`: the latest GitHub releases of `gllera/webify` and
  `astral-sh/uv`, each sanity-checked with `--version` and installed atomically.
- `/opt/drr/toolbox`: a clone of `gllera/srr-toolbox` with its `.venv` built by `uv sync --locked`
  on the system Python.
- `/opt/drr/bin/<script>`: one absolute symlink per executable in the toolbox's `bin/`. A script
  the toolbox drops loses its link on the next run; a name that is a real file there (the `drr`
  binary) is never replaced, and links that point elsewhere are left alone.

Re-run `sudo /opt/drr/bin/drr-update` (sudo's `secure_path` omits `/opt/drr/bin`) to update; a run with nothing new changes nothing. Name components to
update only those (`sudo /opt/drr/bin/drr-update webify`). The `drr` binary itself is not part of this: it is
still copied over with `scp` and `install` as in section 2, then the service is restarted.

**After an upgrade that changes the schema**, `drr serve` migrates `drr.db` when it starts, before
it listens, and every other command refuses the old schema until then, `drr store backup`
included: take the backup (section 8) with the binary that is running, before you install the new
one. Schema version 2 moves the article bodies out of `packs/` into `drr.db`. It is one-way for the
binary: the previous binary refuses a schema-2 file. So **back up `drr.db` and `packs/` first**.

Budget disk before you start. Measured on a 308 MB `packs/`, the WAL peaked at 403 MB and `drr.db`
grew by 388 MB, so keep roughly 2.6 times the size of `packs/` free, on top of `packs/` itself.

`drr serve` migrates before it listens, so the port stays closed until the COMMIT, and a reverse-proxy
health check or a watchdog sees the service down for the whole run. The measured 13 s for 110,000
articles is a 30-core x86 development box; a 4-core aarch64 host should expect several times that.

The recommended procedure is to stop the service, run the migration in a terminal, where progress
(a `migrating articles` line every 10,000 articles and one at the end) and errors are visible, and
then start the service:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr store migrate
```

If the migration refuses (a member that cannot be read), the store is unchanged, the error names the
article id, and the previous binary still works. Under `Restart=always` an unattended `drr serve`
would retry the same failure in a loop, which is why the terminal run is recommended.

The migration leaves next to no free space in `drr.db` (under 1 MB on the store above), so no
`VACUUM` is needed after it. It only reads `packs/` and logs that it is no longer used; remove it
once a backup exists.

Schema version 3 is only two indexes on `articles`, applied by `drr serve` at startup or by
`drr store migrate` in about a second at 110,000 articles with the file in cache, a few seconds
from a cold disk; it needs no backup procedure beyond the one above. Like migration 2 it is one-way
for the binary: the previous binary refuses a schema-3 file. To roll back, restore the backup: no
`drr` command resets a store to schema 2.

Schema version 4 moves each article's body out of its `articles` row into a `bodies` table of its
own, so a mark or a scan no longer reads a page per article. It is a table rebuild inside one
transaction, applied by `drr serve` at startup or by `drr store migrate`, with a `migrating bodies`
line every 10,000 articles and one at the end; the port stays closed until the COMMIT. It took
2.4–2.6 s at 110,000 articles with the file in cache on the development box above, so expect
several seconds on a 4-core aarch64 host. Budget disk for the WAL, which grows to about the size of
the bodies, close to the size of `drr.db` itself: on a 400 MiB `drr.db` it peaked at 392 MiB, and
the two files together at 828 MiB, so keep a little more than the size of `drr.db` (about 1.1×) free. `drr.db` ends
slightly larger (436 MiB there), by about one 10,000-article slice of free pages, which SQLite
reuses for later articles. Like migrations 2 and 3 it is one-way for the binary: the previous
binary refuses a schema-4 file, and the way back is the backup, so **back up `drr.db` first**. A
refused migration (disk full, a foreign-key violation found by the final check) rolls back whole:
the store stays at version 3 and the previous binary still works, but under `Restart=always` the
service would retry the whole rebuild every restart, which is why running `drr store migrate` in a
terminal first, as for schema 2, is the recommended way. A
`drr store vacuum` afterwards (below) is optional: on the development box it returned those pages to
the filesystem in 2.0–2.3 s (457,322,496 to 416,960,512 bytes, 436 to 398 MiB).

Schema version 5 (D92) moves each feed's boundary-GUID snapshot out of `feeds.bg` into the `seen`
table as a `window` bit. It is fast and not a rebuild: one transaction adds `seen.window`, writes each
feed's `bg` hashes as window rows and drops `feeds.bg`, so it needs no disk budget and runs in a
moment, applied by `drr serve` at startup or by `drr store migrate`. A `bg` that is not a whole
array of 4-byte hashes is logged as a warning naming the feed and skipped: that feed starts with no
window, so it may ingest its current response again once. Like migrations 2 to 4 it is
one-way for the binary: the previous binary refuses a schema-5 file, and the way back is the backup,
so take `drr store backup` (section 8) with the running binary before you deploy the new one.

D78 changes no schema version, but its first write stores `automerge=0` and `crisismerge=32` in the
search index's own FTS5 configuration inside `drr.db`, and from then on drr merges the index itself
after each fetch cycle, a feed deletion, a repair and an import. A binary older than D78 running on
that file keeps those values and never runs those merges, so deleted titles and small segments pile
up in the index and searches slow down over the following weeks. To roll back, restore a backup of
`drr.db` taken before the upgrade, or keep the D78 binary: the server has no `sqlite3` to put
FTS5's defaults back by hand.

Deleting a large feed frees pages inside `drr.db` that later fetches reuse; the file itself shrinks
only when `drr store vacuum` rebuilds it, which drr never runs on its own (D78). To give the space
back after a big deletion:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr store vacuum
```

It prints the file's size before and after (`drr.db: <before> → <after> bytes`). The shrink happens
in the WAL checkpoint after the rebuild, which waits up to the 15 s busy timeout for readers still on
an older snapshot; a reader that outlasts it leaves a warning and an unchanged size (`X → X bytes`),
and the file shrinks at a later checkpoint, or when you run the command again. It holds the
store's write lock for the whole run, a few seconds per 100,000 articles (2.0–2.3 s at 110,530 on
the development box), so a fetch or a mark that commits meanwhile waits for it, and fails as busy
past the 15 s busy timeout; readers keep reading. Run it with drr stopped or at a quiet moment, with
about twice the size of `drr.db` free: SQLite builds the new copy in a temporary file (in
`SQLITE_TMPDIR` or `TMPDIR`, else `/var/tmp`) and then writes it back through the WAL, and the two
peaked at 798 MiB beside the 436 MiB file above.

## 10. The daily digest

`drr-digest-gen`, from the toolbox, has `claude -p` write an editorial digest of the last day's
articles and publishes it as an RSS feed that drr can subscribe to like any other. It needs the
`claude` CLI logged in, so run it as a user that has that, not as `drr`. It reads the articles
through the drr CLI and writes the feed to a directory; `--drr-cmd` names the command it runs for
that and `--out-dir` the directory.

The `drr` user owns the data dir, so the digest user runs the CLI through `sudo`. A sudoers rule of
this shape (`/etc/sudoers.d/drr-digest`) allows the two read commands the generator needs and
nothing else (no admin or write subcommand):

```
digest ALL=(drr) NOPASSWD: NOLOG_OUTPUT: /opt/drr/bin/drr -o /srv/drr feed ls, /opt/drr/bin/drr -o /srv/drr art *
```

`NOLOG_OUTPUT` keeps article text out of the sudo log. Then pass the command to the generator
(`feed ls` and `art` need no `DRR_CONFIG`, so no `env` wrapper, which sudo would match instead of `drr`):

```bash
drr-digest-gen --drr-cmd "sudo -n -u drr /opt/drr/bin/drr -o /srv/drr" --out-dir /srv/digest
```

Serve `--out-dir` from the proxy as a public static directory (a `file_server` site in Caddy, for
instance `https://digest.example.com/`; the feed is not secret) and subscribe drr to the feed URL.

Run it daily with the usual systemd trio, as the digest user's units: `drr-digest.service` (a
oneshot running the command above), `drr-digest.timer` (`OnCalendar=*-*-* 07:00`,
`Persistent=true`) and `drr-digest-failed.service` (`OnFailure=` of the first, to alert you).
