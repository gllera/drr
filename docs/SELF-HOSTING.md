# Self-hosting drr behind a reverse proxy

The deployment shape for drr: one box, one process (`drr serve`) on a loopback port, and a reverse
proxy in front doing TLS and forward authentication. drr has no authentication of its own, so the
proxy is the single gate: every read of the store goes through drr's API behind it. Everything here
uses `example.com` placeholders and example paths; substitute your own. The design record is
[`DRR-DESIGN.md`](DRR-DESIGN.md) (§2.6 is the security baseline, §6 its history, the first deployment
beside srr included). A `D<n>` cites the maintainer's private decision log and needs no lookup: the
sentence around it states the rule. "Spec §n" is a section of [`DRR-DESIGN.md`](DRR-DESIGN.md).

Part 1 takes a server from nothing to a running drr behind its gate: follow it in order. Part 2 is
optional, one feature per section.

- [Part 1: Required setup](#part-1-required-setup): [1. Shape](#1-shape) ·
  [2. Install and start](#2-install-and-start) · [3. Caddy](#3-caddy) · [4. Authelia](#4-authelia) ·
  [5. CLI and MCP on the server](#5-cli-and-mcp-on-the-server) · [6. Monitoring](#6-monitoring) ·
  [7. Backups](#7-backups) · [8. Upgrades](#8-upgrades)
- [Part 2: Optional features](#part-2-optional-features):
  [9. Categories and relevance](#9-categories-and-relevance) · [10. AI transforms](#10-ai-transforms) ·
  [11. Article summaries](#11-article-summaries) · [12. The daily digest](#12-the-daily-digest) ·
  [13. #strip and the flight recorder](#13-strip-and-the-flight-recorder) ·
  [14. External tools](#14-external-tools)
- [Appendix: History](#appendix-history): the first deployment, and changes a new install never
  meets

## Part 1: Required setup

### 1. Shape

- **`drr serve` is the whole runtime.** It answers the reader (`/`; feed management is the
  reader's Settings page, there is no admin page), the read and admin APIs (`/api/*`), the
  self-hosted media (`/assets/*`) and, with `--interval`, runs the fetch loop. It listens on
  `127.0.0.1:8089` by default and requires a loopback `Host` on every request, so the proxy
  rewrites `Host` to `localhost:8089`.
- **drr sets its own security headers**: the reader CSP (`frame-ancestors 'none'` included) and
  the API's strict CSP, `nosniff`, `no-referrer`, `X-Frame-Options: DENY` on the reader and the API,
  `sandbox` and a fixed Content-Type table on `/assets/*`, and every Cache-Control. The proxy
  adds none of them and must not rewrite them.
- **One forward-auth gate on every path but three**: the login portal itself (`/auth`, in
  section 4's host-only shape; the parent-domain shape puts it on a host of its own), the
  service-worker script (`/sw.<hash>.js`), which browsers fetch without cookies — a gated one never
  registers; it is public build output and carries no store data — and `/mcp`, past the gate only
  when drr runs with `--mcp-token-file`, because an MCP client cannot pass the login and drr checks
  the bearer token itself (D91).
- **The API answers `fetch()` only.** drr refuses any `/api/*` request a browser made for an
  `<img>`, a frame or a form (spec §2.6 item 1); the proxy repeats that check before the gate, so
  the rule does not rest on the binary alone.
- **MCP is over SSH (stdio), or over HTTPS at `/mcp` with a bearer token** (D91).
  Without `--mcp-token-file` there is no `/mcp` and nothing new is exposed. The token writes the
  store and runs the commands the store already holds, with only the secret scopes the store
  already pairs them with, on the hosts its feeds already fetch with them (below), so treat it as a
  secret of the `drr` user.
- **Only the CLI adds a shell command** (D114). A pipe step or an ingest that does not start
  with `#` runs as `/bin/sh -c` as the `drr` user, which reads `drr.yaml` and its secrets. Over
  HTTP, through the reader's Settings page, the admin API or `/mcp`, a write or a probe
  (preview, resolve) may use such a command only when the store already holds that exact string on
  a feed or a recipe; a new one is refused with a 400 naming the CLI command that stores it
  (`drr recipe set`, `drr feed add`/`upd`; `drr preview` runs one locally and stores nothing). The
  CLI and stdio `drr mcp`, local processes with the operator's trust, may add one.
- **Secret scopes follow the command** (D200), **and stay on their hosts** (D202). A
  command runs with every secret scope its feed or recipe is granted, and over HTTP a write or a
  probe may use only a command-and-scope pairing the store already holds (some recipe's grant, or a
  stored feed's), and only on a host a stored feed already fetches with that same command and scope
  (the URL's scheme and hostname, whatever their case, the port or a trailing dot; a URL with no
  host, or with a space or a control character, only as itself).
  A new grant, or a feed, preview or resolve on a new host, is refused with a 400 naming the CLI
  command that does it: the first feed on a new host goes through the CLI. Each command, scope and
  host is checked on its own, not the set of scopes a run hands the command: a command stored with
  scope A on one recipe and with scope B on another can run over HTTP with both, on a host feeds
  fetch it with each. A command that sends a secret should still hard-code the host it sends it to
  rather than take it from its input (the feed URL or an item's link): the check reads the URL as
  drr parses it, and a `#feed` feed's fetch may repoint it, with no write, to the URL its own page
  advertises, so a pipe step can reach that host.
- **Asset markers belong to their producers** (D201). A `#<path>` value names a cache file that
  drr uploads and then removes. An external ingest's `#`-values, and the new ones an external pipe
  step adds, are that command's claims on such files, and drr adopts them. A command that copies
  HTML it did not write, or composes a `#` value from feed text, must strip or rewrite such values.
- **The SSRF guard covers drr's own requests, not a command's.** When drr fetches a feed, a page
  for `#readability` or media for `#selfhost`, it refuses to connect to a private, loopback or
  link-local address (`--allow-private-fetch`, or `DRR_ALLOW_PRIVATE_FETCH`, turns that off for
  feeds on your own network). An external ingest or pipe step makes its own requests, outside the
  guard: a command that fetches the URLs it is given must refuse private addresses itself, or a
  feed URL, or a preview of the stored command over HTTP, can reach the box's loopback services.

### 2. Install and start

Build the binary first, on any box with the toolchain ([`backend/README.md`](../backend/README.md)):
`make release-bins` writes `dist/drr-linux-amd64` and `dist/drr-linux-arm64`. Then, on the server
(with the `arm64` binary on an ARM box):

```bash
sudo useradd --system --home-dir /srv/drr --shell /usr/sbin/nologin drr
sudo install -d -o root -g root -m 0755 /opt/drr/bin /etc/drr
sudo install -o root -g root -m 0755 dist/drr-linux-amd64 /opt/drr/bin/drr
sudo install -d -o drr -g drr -m 0750 /srv/drr
: | sudo install -o root -g drr -m 0640 /dev/stdin /etc/drr/drr.yaml   # an empty config is valid
```

`/etc/drr/drr.yaml` holds the configuration and the `secrets:` scopes (see
[`backend/README.md`](../backend/README.md)); keep it readable by the `drr` group only. An empty
file is a valid one: every setting has a default, and the sections below add the keys they need.
drr has no built-in fallback to `/etc/drr`: the unit names the file with `DRR_CONFIG`.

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

`MemoryDenyWriteExecute=yes` suits drr itself (pure Go, no cgo); relax it only if an external
ingest, pipe or asset command you configure needs to map executable memory. A `MemoryMax=` above
the service's own peak (`systemctl status drr` reports it) keeps one runaway from taking memory
the box's other services need; drr refuses the feed content it knows can amplify the HTML
parser's tree, so the cap is a backstop, not a limit drr works under. `drr serve` migrates an
older `drr.db` at startup and does nothing else before it listens, so a restart is short; there is
no recovery step after a crash (spec §3.3).

Start it, and check that it answers on its loopback port:

```bash
sudo systemctl daemon-reload && sudo systemctl enable --now drr
curl -s -H 'Host: localhost:8089' http://127.0.0.1:8089/api/state | head -c 200   # answers JSON
```

`journalctl -u drr` shows its startup lines. The fetch loop runs a first cycle at once and then
every `--interval`; an empty store has nothing to fetch yet.

Until the proxy (sections 3 and 4) is in front, the reader answers only on the box itself. To try
it from your own machine, forward the port over SSH (`ssh -L 8089:127.0.0.1:8089 drr.example.com`)
and open `http://localhost:8089/`. Add feeds from the reader's Settings › Feeds (Add feed…), or as the service user
(section 5), by URL or from an OPML file the `drr` user can read (`-n` lists what it would import):

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr feed add -t 'Example' -u https://example.com/feed.xml
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr feed import /tmp/feeds.opml -a
```

Both resolve each URL as they subscribe (a site's home page gives its feed) and store no article:
the loop fetches a new feed at its next cycle, or Fetch now in the feed's editor (Settings ›
Feeds, then the feed) does at once. To move an existing setup instead, `drr store import` takes the configuration document that
`drr store export` wrote, as JSON or, with `-f yaml`, as YAML (feeds, recipes, watch rules,
transforms, the category tree). Once sections 3 and 4 are in place, the reader is at
`https://drr.example.com/`.

### 3. Caddy

The site block, in `/etc/caddy/Caddyfile` or a file it imports. Caddy gets the certificate for
`drr.example.com` itself once the name resolves to the box:

```caddyfile
drr.example.com {
	route {
		# The forward-auth portal lives on this host under /auth, so its session
		# cookie can be scoped to drr.example.com alone (section 4). It must be
		# reachable without a session, so it comes before the gate.
		@portal path /auth /auth/*
		reverse_proxy @portal 127.0.0.1:9091

		# /api/* is called with fetch() (Sec-Fetch-Dest: empty) and nothing else,
		# bar the Export downloads of Settings › Store & data. Any other browser destination is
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
/etc/caddy/Caddyfile`). The gate fails closed: until Authelia answers (section 4), every gated
request gets a `502` from Caddy, never drr's answer.

### 4. Authelia

`forward_auth` above expects Authelia (or anything speaking the same protocol) on
`127.0.0.1:9091`. For a single operator this stays minimal:

- A **file-based user backend** with one account.
- An **access-control rule** for the drr hostname (`domain: drr.example.com`), `two_factor` or
  `one_factor` at your choice.
- **The session cookie**, in one of two shapes:
  - **Host-only (recommended):** the portal on the drr host itself, under a path:
    `server.address: tcp://127.0.0.1:9091/auth`, the `@portal` route above, and a session cookie
    with `domain: drr.example.com` and `authelia_url: https://drr.example.com/auth`. Only this host
    ever receives the cookie. A passkey is bound to the portal's hostname, so decide this before
    enrolling one.
  - **Parent domain (for one login across several sites, D124):** a portal at the root of its
    own host (`auth.example.com`, a site block that proxies to `127.0.0.1:9091` with no gate, in
    place of the `@portal` route), so `server.address: tcp://127.0.0.1:9091` with no `/auth` path,
    one cookie with `domain: example.com` and `authelia_url: https://auth.example.com`, and section
    3's `forward_auth` with `uri /api/authz/forward-auth` in place of
    `/auth/api/authz/forward-auth`. One login then covers every gated site. The blast radius is
    every sibling host of the parent domain: each one receives the cookie, tunnel-proxied hosts
    and any unmaintained public binary included, and a
    compromise or a log path on any of them can carry a session. The cookie is `HttpOnly` and
    `Secure`, so exposure needs such a sibling first, but what it unlocks is the admin API,
    which rewrites the store and runs the commands the store already holds (it cannot add a
    shell command, give one a new secret scope or take one to a new host, D114, D200,
    D202, section 1, which lowers the
    stakes). Choose it only when every sibling
    is yours and kept patched; section 6 has the check.
- The **filesystem notifier** is enough for one user.

**The host-only shape in full.** Checked with Authelia 4.39.28: it passes
`authelia validate-config`, and behind the Caddyfile above it sends every gated request to the
portal until a login, lets the portal and the service-worker script through, and scopes the cookie
to `drr.example.com`.

```yaml
# /etc/authelia/configuration.yml
server:
  address: 'tcp://127.0.0.1:9091/auth'

authentication_backend:
  password_reset:
    disable: true
  file:
    path: '/etc/authelia/users.yml'

access_control:
  default_policy: 'deny'
  rules:
    - domain: 'drr.example.com'
      policy: 'two_factor'

session:
  cookies:
    - domain: 'drr.example.com'
      authelia_url: 'https://drr.example.com/auth'

storage:
  local:
    path: '/var/lib/authelia/db.sqlite3'

notifier:
  filesystem:
    filename: '/var/lib/authelia/notification.txt'
```

- `default_policy: 'deny'` refuses every host the rules do not name.
- `password_reset.disable` turns off the reset-by-mail flow, which would need a third secret and a
  mail server. With one account, change its password in the users file and restart Authelia.
- `/var/lib/authelia` must exist, writable by the user Authelia runs as.
- In a container, listen on `tcp://:9091/auth` instead and publish the port on loopback only
  (`-p 127.0.0.1:9091:9091`).

The users file holds the one account (mode 0600, owned by Authelia's user). Its password is the
Argon2 hash `authelia crypto hash generate argon2` prints once it has prompted for the password (in
a container, `docker run --rm -it authelia/authelia:4.39 authelia crypto hash generate argon2`):

```yaml
# /etc/authelia/users.yml
users:
  alice:
    displayname: 'Alice'
    password: '$argon2id$v=19$m=65536,t=3,p=4$…'   # the whole Digest it printed
    email: 'alice@example.com'
```

Two secrets, the session secret and the storage encryption key, live in files only Authelia reads
(add `-o <user>` to the `install` lines when Authelia does not run as root), named to it through
its environment:

```bash
sudo install -d -m 0700 /etc/authelia/secrets
for f in session storage; do head -c 32 /dev/urandom | xxd -p -c 64 | sudo install -m 0600 /dev/stdin /etc/authelia/secrets/$f; done
```

```ini
# /etc/systemd/system/authelia.service.d/secrets.conf (in a container: the same two as -e options)
[Service]
Environment=AUTHELIA_SESSION_SECRET_FILE=/etc/authelia/secrets/session
Environment=AUTHELIA_STORAGE_ENCRYPTION_KEY_FILE=/etc/authelia/secrets/storage
```

With those two variables set, `authelia validate-config --config /etc/authelia/configuration.yml`
says "Configuration parsed and loaded successfully without errors". Run
`sudo systemctl daemon-reload` so systemd reads the drop-in, start Authelia, and
`curl -s http://127.0.0.1:9091/auth/api/health` answers `{"status":"OK"}`.

With `two_factor`, the first login asks you to register a second factor (a one-time password app,
or a security key or passkey); registering one asks for a one-time code, which the filesystem
notifier writes to `/var/lib/authelia/notification.txt` instead of mailing it. Tick **Remember
me** at the login to keep the session for a month; without it the session lasts at most an hour
(Authelia's `session` defaults). The parent-domain shape changes the three values the list above
names (`server.address` without `/auth`, the cookie's `domain` and its `authelia_url`), and passes
the same check. Authelia's own documentation is the reference for everything else.

### 5. CLI and MCP on the server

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

A non-interactive `ssh` cannot answer a password prompt either, so the ssh user needs passwordless
sudo for exactly that command. For a user `alice`, in `/etc/sudoers.d/drr-mcp` (edit it with
`sudo visudo -f /etc/sudoers.d/drr-mcp`; `\=` is how sudoers writes `=` inside an argument):

```
alice ALL=(drr) NOPASSWD: /usr/bin/env DRR_CONFIG\=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr mcp
```

To serve MCP over HTTPS instead (D91), make a token and have systemd hand it to the unit as a
credential, which only the service reads and which stays out of the environment its external
ingest and pipe commands inherit:

```bash
head -c 32 /dev/urandom | xxd -p -c 64 | sudo install -m 0600 /dev/stdin /etc/drr/mcp-token
```

The two lines go in the unit's `[Service]` section, or in a drop-in of their own, which needs the
`[Service]` header too: systemd ignores a line outside a section ("Assignment outside of section")
and starts drr without it. Run `sudo systemctl daemon-reload` and restart drr after either.

```ini
# /etc/systemd/system/drr.service.d/mcp.conf
[Service]
LoadCredential=mcp-token:/etc/drr/mcp-token
Environment=DRR_SERVE_MCP_TOKEN_FILE=%d/mcp-token
```

drr refuses to start when the file is unreadable, shorter than 32 characters (after trimming),
holds whitespace inside, or can be read or written by others. Leave both lines out and `/mcp` does
not exist.

Then register it on your own machine. Keep the token out of shell history and argv: read it into a
variable (type or paste it; nothing is echoed), register, unset:

```bash
read -rs DRR_MCP_TOKEN
claude mcp add --transport http drr https://drr.example.com/mcp --header "Authorization: Bearer $DRR_MCP_TOKEN"
unset DRR_MCP_TOKEN
```

The token now lives in the client's own MCP config file, so that file must stay private.

Rotating the token is replacing `/etc/drr/mcp-token` and restarting `drr`: drr reads the file once
at startup and keeps only its hash, so the old token works until the restart.

A client that gives up on `drr_fetch` does not stop the cycle: it runs to its end. A serve process
runs one fetch cycle at a time, so a retry, like any `drr_fetch` or the reader's Fetch now made
while the loop's cycle runs, waits for the running cycle to end; a `drr_fetch` that waited says so
in its result. Give the client a generous tool timeout for `drr_fetch` and prefer `feed_ids` to a
whole-store cycle. A `drr fetch` or the stdio `drr mcp` is another process, which the service's
cycles do not wait for: keep it off feeds whose external command must not run twice at once (a
single-session login).

#### Editing the whole configuration

`drr store edit` opens everything `drr.db` keeps as configuration (the default duplicate window, recipes, watch
rules, transforms, the category tree and its sources, the relevance profile and the feeds) as one
YAML document in `$VISUAL` or `$EDITOR`, else `vi`. sudo resets the environment, so name the editor
in the command:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml EDITOR=vi /opt/drr/bin/drr -o /srv/drr store edit
```

Save and close the editor, and drr lists every change before it writes anything: `+` an addition,
`~` a change with each field before and after (a line diff for a transform, the profile or a
description), `-` a deletion. **Removing an entry deletes it**, and a feed goes with its articles,
★ Saved ones too. The list gives each deletion's cost (a feed's articles and saved articles, a
branch's sub-branches and filed articles) and names a change's side effects: a re-sort of the last
7 days of articles through the Claude API, which is paid (a branch added or removed; a branch's
name, description, `closed` or tier changed; a change to the set of tags and feeds a branch or the
tree claims; the profile changed), a watch rule that matches only from then on, a URL change that
keeps the feed's seen history. A change under which a shell command would get a secret scope on a
host where it does not get that scope yet names each such run: `gives "<command>" secret scope
"<scope>" on <scheme>://<host>`. What the store already gives counts only where it stays: a scope
on a host counts for a feed that still gives it there after the edit, and nothing counts from the
feeds and recipes the same edit removes. A recipe's own run fetches nothing, so a scope given to a
command that no feed runs yet is named with no host. A change the sorter does not see is listed
without the note: a claimed feed's URL written anew in its sources, or a sub-branch's path
rewritten for its parent's rename. Answer `y` to apply exactly that list, `e` to edit again or `q`
to quit.

Feeds and branches carry an `id`: keep it, and a URL change or a rename keeps the feed and its
articles, or the branch and its filed ones. An entry without an id is new. Transforms, recipes and
watch rules are keyed by name, so renaming one removes it and adds another. Comments are not kept:
the document is rebuilt from the store each time it is opened. Saving it unchanged, or with only
its line endings or a byte-order mark changed, is no change and writes nothing.

A description or the profile too long for one line is written as a folded block (`>-`), wrapped at
single spaces within 100 columns. YAML reads its lines back joined by one space, so the value is
the one stored, and moving a break to another single space, at the same indent, changes nothing.
A break at a double space, a line indented further or a blank line inside the block changes the
value. Every other text (a pipe step, a pattern, a URL) keeps its one line.

Sources name feeds by URL, while the document names a feed by its `id`. So when you change the URL
of a feed that a branch's `feeds` or the tree's `category_sources` claim, write the new URL there
too, and when you remove such a feed, remove its URL from them; otherwise drr refuses the document
and its error says which feed and what to write. A branch's `path` names its whole line, and a
branch cannot move to another parent: renaming a branch means rewriting the path of every branch
under it as well (`AI` renamed `ML` makes `AI/Agents` `ML/Agents`), and the error on a path left
behind gives the path to write.

An error (a YAML mistake, a bad URL, a recipe a feed still names) shows every error found, and
editing again puts them above your text as comments, `# error (line N): …`, each naming its line.
A change made elsewhere while the editor is open (in the reader, over MCP, by the fetch loop) is
kept, not undone: the merge works field by field. A conflict is a field changed on both sides to
different values, an entry removed on one side and changed on the other, or an entry both sides
added differently. In `store edit` it is also a change made elsewhere to what a shell command runs
with (a feed's `url`, `ingest`, `pipe`, `recipe` or `secrets`, a recipe's `ingest`, `pipe` or
`secrets`, or a whole entry the store added) when, merged with your edit, it would run a shell
command, or give one a secret scope or a host, that the store does not already hold
(D224). Its line names what it would run, and for an entry only the store added it says
so. Such a conflict is listed with the others. Conflicts come before the end state is checked, so
its errors show once they are resolved: only text drr cannot read (a YAML mistake, say) or an id
listed twice is reported before them. A conflict is marked `!` in the list, and `y` is not offered
while one stands. Editing again opens the store's current document with your changes, a
`# conflict:` comment above each conflicting field giving the store's value and, for a command's
run, what it would run. If the store changes between the list and your `y` so that the list would
differ, drr shows the new list and asks again.

The apply deletes the removed feeds and branches first, each in short sessions of its own, then
writes everything else at once. A deletion that finished stands even when the apply stops after
it: when the store changed meanwhile, drr lists the deletions made and shows the list of what is
left to confirm; when a write fails (the store busy with another drr process, say), it lists what
was applied before the error and what was not, and the reader names the deletions above the list.
A branch whose deletion was cut partway no longer shows in the document though some articles are
still filed in it: drr says so and names the command that finishes it, `drr category rm <id>`. A
★ Save made on an article of a feed while that feed's deletion runs is deleted with it, as with
`drr feed rm --force`: the saved count the list showed is checked when the deletion starts.

Quitting, or an editor that exits with an error (vim's `:cq`), writes nothing and keeps your text,
printing its path (for example `/tmp/drr-config-123.yaml`) with its base beside it as
`/tmp/drr-config-123.yaml.base`. `drr store edit --resume /tmp/drr-config-123.yaml` reopens it later
and merges it with the store as it is then. The base is beside the file from the moment the editor
opens, and the path is printed before the first question, so an edit stopped with Ctrl-C at a
question resumes the same way. `store edit` needs a terminal: with stdin from a pipe it refuses
(exit 4).

The reader edits the same document. Its **Settings…** menu item opens the full-page Settings view, and
Settings › Configuration (`#settings/config`) opens the document there in one text box, with its line
numbers beside it. The box folds the document as a code editor folds YAML: an arrow beside a line that
opens a block (a section, an entry, a long text) hides or shows the lines under it. The document opens
with every entry folded, a feed or branch on one line followed by `⋯` and its title or path; **Expand
all** and **Collapse all** open or fold every block. Folding only hides lines: a selection over a folded
line takes its block with it (copy, cut, paste, delete), Backspace or Delete beside a fold opens it
rather than deleting across it, undo and redo reach across folds, and Review sends the whole document.
The browser's find (Ctrl+F) sees only the lines on show.

**Review changes** lists every change in the same words, deletions with their cost and the paid re-sorts
as notes, and **Apply** applies exactly that list. Errors show above the text, each with its line as a
link that unfolds down to that line and selects it (once you have edited the text, it puts the cursor at
the line's start instead). A conflict hides Apply, and **Back to editing** opens the merged document with
its `# conflict:` comments, every fold hiding one opened. If the store changes before Apply so that the
list would differ, the page shows the new list for you to confirm again.

The editor helps as you type, and every help is optional: ignore them all and the text edits as
before. The text is drawn in color by kind (keys, values, numbers, steps, comments). About a second
after you stop typing it is checked as Review checks it, writing nothing: a status line left of
**Review changes** says `No errors` with the number of changes, or `2 errors`, a button that lists
them above the text with their line links, and each error's line is marked. Typing a key, a value
after `key: ` or a step's `#` opens a list of what fits there: the keys the entry does not have yet,
a field's choices, the recipes, transforms, tags and feeds the document holds, the built-in steps.
Where a new name is as right as an existing one (a feed's `tag`), the list typing opens highlights
nothing until ↑ or ↓ picks an entry, so Enter still ends the line with the name you typed. Resting the
pointer on a key or a step shows a card saying what it does.

Click a field's name to open it, the way a file manager opens a folder: a section (`feeds`, one feed's
`pipe`) then shows alone, with its path above the text (`Configuration › feeds › 12 Hacker News`), and
a text value opens in the box's place as plain text, with no quotes or escapes. For a list entry, click
its `-`. A number, a yes/no or a fixed choice is selected instead, so typing replaces it. A step of the
path goes back there. An opened value is written back when you leave it, quoted as it needs, as one
undo step: Ctrl+Z afterwards takes it back. A value that cannot be written where it stands as typed
stays open and says so. A transform's spec opens as YAML with its colors and cards, and its own fields
open the same way. Review changes writes an open value first.

When the section on show is a list or a map, **＋ New entry** adds an entry at its end with its
required fields empty and opens it, a map entry's placeholder name selected for you to type over;
an entry that is a single value (a pipe step, a watch rule) is not opened, and the cursor is left
on it. Ctrl+Z takes the entry back and shows the section again.

The keys, where a Mac differs in the second column:

| Key | On a Mac | What it does |
|---|---|---|
| Ctrl+Shift+[ | Cmd+Alt+[ | Folds the block at the cursor. |
| Ctrl+Shift+] | Cmd+Alt+] | Unfolds the block at the cursor. |
| Ctrl+Z | Cmd+Z | Undoes, across folds. |
| Ctrl+Shift+Z | Cmd+Shift+Z | Redoes, across folds. |
| Ctrl+Space | Ctrl+Space | Opens the suggestion list anywhere. |
| ↑ and ↓ | ↑ and ↓ | Move in the suggestion list. |
| Enter or Tab | Enter or Tab | Takes the highlighted entry of the suggestion list. |
| Escape | Escape | Closes the suggestion list. |
| Escape | Escape | Hides the card. |
| Escape | Escape | Goes back up a level of an opened section. |
| Ctrl+Shift+Space | Ctrl+Shift+Space | Shows the card for the key or step under the cursor. |
| Alt+click | Option+click | Places the cursor on a name to rename it; a drag still selects. |
| F2 | F2 | Opens what is on the cursor's line. |
| Enter | Enter | Keeps the line's indentation and continues a list. |
| Tab and Shift+Tab | Tab and Shift+Tab | Indent and outdent the selected lines. |
| Ctrl+M | Ctrl+Shift+M | Switches Tab to moving the focus, and back. |
| Ctrl+/ | Cmd+/ | Comments the lines out or back in. |
| Alt+Up and Alt+Down | Option+Up and Option+Down | Move an entry past its neighbour. |

Enter, Tab, Ctrl+M, Ctrl+/ and Alt+Up and Down work in the text and in a transform's spec alike.

Leaving Settings › Configuration (another section, Back, closing Settings) with edited text asks before discarding it, and the browser asks before leaving
the page (a reload, a closed tab) while the text is edited or an Apply runs; an Apply that has
started runs to its end on the server either way. Over HTTP the edit cannot add a
shell command, give one a new secret scope or take one to a new host (D114, D200, D202): such a
document is refused before anything is written, and its error names the CLI command to use. Review,
Apply and the live check read at most 1 MiB of the document, and of the base it was opened on, and
refuse a larger one with an error naming the limit (D223); `drr store edit` has no such cap.
The reader keeps no text once you leave the section, so there is no `--resume`.

`drr store export -f yaml` writes the same document without ids, and `drr store import` reads
either format. It reads YAML as `store edit` does, so a misspelt key is refused with its line
rather than dropped. Import only adds and updates (feeds matched by URL, branches by path) and
never deletes.

### 6. Monitoring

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
- The session cookie's scope: read `session.cookies[].domain` in Authelia's configuration, or
  the session cookie's `Set-Cookie` on the response to a login (the browser's developer tools
  show it; Authelia sets the cookie when it saves a session, so a plain `curl -sI` of the portal
  usually shows none). The drr host (`drr.example.com`, or no `Domain=` at all) is the host-only
  shape; a parent domain (`example.com`) is the shared one (section 4), which is a choice to
  re-confirm, not a default.
- Failing feeds: every feed carries a failure streak, and the reader tints a failing feed
  critical, but nothing pushes. The `notify:` key of `drr.yaml` (`--notify`, `DRR_NOTIFY`) is a
  shell command run when a feed crosses `notify-after` consecutive failures (`DRR_NOTIFY_AFTER`,
  default 5) and again when it recovers. The crossing is exact (streak equal to the threshold),
  so there is one alert per outage and nothing to persist: a feed already past the threshold when
  the hook is configured does not fire, and one that keeps failing across a restart does not
  repeat. The context arrives only in the environment, never spliced into the command:
  `SRR_NOTIFY_EVENT` (`fail` or `recover`), `SRR_NOTIFY_FEED` (title), `SRR_NOTIFY_FEED_ID`,
  `SRR_NOTIFY_URL`, `SRR_NOTIFY_ERROR` and `SRR_NOTIFY_STREAK`; the feed title and error are
  remote content, so quote them. These names, like `SRR_ASSET_DIR` for external pipe steps, keep
  srr's `SRR_` spelling so srr's toolbox steps and hooks run unchanged; configuration inputs are
  `DRR_*`. The hook gets every secret scope and runs after the feed's commit,
  a feed's alerts in the order its commits landed and different feeds' side by side (D104). It
  has no time limit unless `--cmd-timeout` sets one, and the next fetch cycle waits for it, so a
  hook that hangs stalls fetching. A failing hook only logs a warning. For example, a Telegram
  alert:

  ```yaml
  notify: /opt/drr/bin/drr-notify
  notify-after: 5
  ```

  ```bash
  #!/bin/sh
  # /opt/drr/bin/drr-notify: BOT_TOKEN and CHAT_ID come from a secrets scope or the unit's environment
  curl -fsS --max-time 20 "https://api.telegram.org/bot${BOT_TOKEN}/sendMessage" \
    --data-urlencode "chat_id=${CHAT_ID}" \
    --data-urlencode "text=drr ${SRR_NOTIFY_EVENT}: ${SRR_NOTIFY_FEED} (#${SRR_NOTIFY_FEED_ID}) after ${SRR_NOTIFY_STREAK} failures: ${SRR_NOTIFY_ERROR}" >/dev/null
  ```

  Feeds already failing when the hook is first wired never cross, so review those by hand
  (`drr feed ls`).
- `drr store check` (as the service user) checks the store's consistency; it reads only, and exits
  4 on an inconsistency.
- A one-shot `drr fetch` exits 3 ("store busy") when a write met the store's lock past the busy
  timeout. Each feed commits in its own session, so that means at least one session of the cycle
  did not commit, and the `fetch complete` log line says how many feeds did (`committed=`,
  `errored=`): the others are stored.

### 7. Backups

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

Measured on a 110,530-article store (`drr.db` 436 MiB at schema 4), a backup took 0.8–1.1 s to a
398 MiB `drr.db`, and linking its 453 assets added nothing measurable. A daily backup at 04:30
that keeps about a week, in `/etc/cron.d/drr-backup` (create `/srv/drr-backup` first, owned by the
service user, on the data dir's filesystem):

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
fails. The snapshot is taken on a write connection to the
live database. Give the service `OnFailure=drr-backup-failed.service`, a oneshot that alerts you as
the `notify` hook does for a failing feed (section 6), so a failing backup is not silent.

A failure alert misses a run that never started (a stopped timer, a cron that is not running), so
also watch the newest backup's age: as the service user (or root), `find /srv/drr-backup -mindepth
2 -maxdepth 2 -name drr.db -mmin -1560 | grep -q .` exits 1 when no backup is younger than 26 hours.

To restore, first check the copy as the service user, `/opt/drr/bin/drr -o DIR store check`, and
restore only a copy that checks ok (the check writes no data, but it opens the copy in WAL mode, so
`DIR` must be writable; the backup's own stderr said which assets, if any, were missing). Then stop
drr, move the data dir aside, put the backup's `drr.db` and `assets/` in its place, owned by the
service user, and start drr.

A restored `store backup` copy is a new instance, so every reader treats it as a replacement, as
it treats any new instance: it drops its cached articles and lists and its queued, unsent marks,
and starts over from the restored state. That is the safe outcome. The restore hands out again the
article ids the store allocated after the backup, and under the old instance a reader would show
the article it had cached under a reused id (articles are cached for up to a year), send its
queued marks to whichever article now has that id, and ignore the restored unread counts and
★ Saved set until the store's read-state generation (`rgen`) passed the one it last saw. The reader
has no other defence against a store that went back in time under the same instance. For the same
reason restore a given `DIR` once: to restore the same backup again, back it up first
(`drr -o DIR store backup --assets DIR2`, which gives `DIR2` an instance of its own) and restore
`DIR2`.

So restore only a `store backup` copy. A copy made any other way (a filesystem or ZFS snapshot of
the data dir, an `rsync` or `cp` of it) keeps the instance of the store it was taken from. Before
restoring one, copy it somewhere writable if it is not (a ZFS snapshot is read-only), check it as
above, give it an instance of its own with `drr -o COPY store backup --assets DIR2`, and restore
`DIR2`.

### 8. Upgrades

**Deploying a new `drr`.** On the build box, in the checkout of the commit to deploy, after
`make release-bins`, name the host as an ssh destination whose user may sudo:

```bash
scripts/drr-deploy drr.example.com
```

It refuses unless the checkout has no uncommitted change to a tracked file and no untracked file
under `backend/` or `frontend/` (an ignored file does not count), and the
`dist/drr-linux-<arch>` for the host's architecture, copied to a private directory there, prints in
`drr version` exactly the `git describe --tags --match 'v[0-9]*' --always --dirty` that
`release-bins` stamps (from a checkout with no `v*` release tag behind it, that is the bare commit
sha): a build from before the last commit is never installed (D123). `--dirty` does not see an
untracked file, which a build compiles in all the same, so `release-bins` adds `-dirty` for one
under `backend/` or `frontend/` too, and a build made while one was there is refused after it is
gone. When the installed binary already has the build's sha256, only the health check below runs.
Otherwise the two binaries' `Schema:` lines decide:

- **The same schema**: it runs the checkout's `drr-update drr --from FILE` on the host (below).
- **A higher one**, or a running binary too old to print one: the procedure of the schema
  paragraphs below, in order. `drr store backup --assets` with the running binary into
  `/srv/drr-backup/<UTC time>-pre-<version>` (section 7: the service user owns that directory),
  stop the service, install the build (the old binary kept as `/opt/drr/bin/drr.prev`),
  `drr store migrate` over `ssh -t`, so its progress and errors are on your terminal, and start the
  service. Each migration step commits on its own, so a failed `store migrate` may have moved the
  store part of the way; the previous binary, which opens only its own schema, is then asked
  read-only whether it still opens the store. When it does, it goes back and the service starts on
  it. When it does not, or the host stops answering, the new binary stays installed, since it is
  the one that finishes the migration, and the service stays stopped, so that `Restart=always` does
  not retry a failing migration in a loop: fix what the migration's output names, run
  `drr store migrate` again (below) and start the service, or go back with the backup and
  `drr.prev` (section 7). The message names the backup either way.
- **A lower one** is refused: the only way down is a backup.

Either way it ends by running the staged `drr-update health <version>` on the host, which polls
the service over its loopback until `/api/overview` reports the new version and `/api/state`
answers, then checks the installed binary's sha256. A dropped ssh connection during the poll is
retried until the timeout. `scripts/drr-deploy --help` lists the variables that override this
guide's paths, unit and port. Then section 13's release check replays the recorded fetches
through the new binary and lists what it changes.

On the host, with `scripts/drr-update` installed as section 14 shows,
`sudo /opt/drr/bin/drr-update drr --from FILE` installs a build with the running
binary's schema and refuses any other. It keeps the replaced binary as `/opt/drr/bin/drr.prev`
and each build as `/opt/drr/versions/<version>`, restarts the service and polls it as above for up
to a minute (`DRR_HEALTH_TIMEOUT`). When the new build answers, it prunes the kept builds to the
newest three; when it does not, it puts `drr.prev` back, restarts it and exits 1, keeping every
build it found. `drr-update health VERSION` is that poll alone (no root, no install) and is what
`scripts/drr-deploy` runs for its own health check. Going back a build by hand is the same command
with a file from `/opt/drr/versions/`.

**After an upgrade that changes the schema**, `drr serve` migrates `drr.db` when it starts, before
it listens, and every other command refuses the old schema until then, `drr store backup`
included: take the backup (section 7) with the binary that is running, before you install the new
one. A migration is one-way for the binary: the previous binary refuses the migrated file, and the
way back is the backup. To watch a migration's progress and errors, and to keep `Restart=always`
from retrying a refused one in a loop, stop the service, run it in a terminal, then start the
service, which is the procedure `scripts/drr-deploy` runs:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr store migrate
```

The oldest schema this drr opens is version 5. Every command refuses a `drr.db` below it, a backup
taken before the upgrade to schema 5 for one, with an error naming the tag
`drr-schema-chain-final`: run `drr store migrate` on that file with a drr built from the tag (its
`docs/SELF-HOSTING.md` has each step's time and disk budget), and this drr opens the result.

`drr version` prints the schema the binary reads and writes (`Schema:`). The schemas after 5 add:
6 `feeds.cm`, a feed's `check_minutes` (D135); 7 the category tree, its hits and the sort ledger
(D136); 8 the sources a branch claims (D137); 9 the AI transforms (D140); 10 `categories.closed`,
a closed branch (D141); 11 `feeds.sm`, whether a feed's new articles are summarized (D156); 12 the
summary queue and the batch ledger (D158); 13 the deal keys of a transform's `dedup` (D184); 14
the relevance tiers of articles and branches, with their unread counters (D189); 15 each lane
hit's copy of its article's tier, so a lane under a threshold reads only the scored members
(D203).

A data dir migrated from schema 1 may still hold `packs/`, which nothing reads any more: remove it
once a backup exists.

`drr serve` startup and `drr store migrate` also keep the search index's FTS5 configuration inside
`drr.db` at `automerge=0` and `crisismerge=32`, which a fresh store has from the start, and drr
merges the index itself after each fetch cycle, a feed deletion and a repair (D78).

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
store's write lock for the whole run, a few seconds per 100,000 articles (2.0–2.3 s at 110,530
articles), so a fetch or a mark that commits meanwhile waits for it, and fails as busy
past the 15 s busy timeout; readers keep reading. Run it with drr stopped or at a quiet moment, with
about twice the size of `drr.db` free: SQLite builds the new copy in a temporary file (in
`SQLITE_TMPDIR` or `TMPDIR`, else `/var/tmp`) and then writes it back through the WAL, and the two
peaked at 798 MiB beside a 436 MiB `drr.db` (section 7's measured store).

## Part 2: Optional features

Each section adds one feature to the running instance of Part 1; none depends on another unless it
says so. Sections 9 to 12 call the Claude API with a key you provide, and spend nothing without one.

### 9. Categories and relevance

drr can sort articles into a topic tree you define (categories) and score how much each one
matters to you (relevance tiers, under "Relevance" below), both in the same Claude API calls.

To have drr sort articles into the topic tree (categories), give it a Claude API key the way
section 5 gives it the MCP token: a file only the service reads, handed over as a credential.
Without the key file nothing is sorted and nothing is sent anywhere (D136). Categorizing is also
opt-in (D138): even with the key, nothing is sorted until you add a tag or feed to the tree's or a
branch's sources (below):

```bash
sudo install -m 0600 -o root -g root /dev/null /etc/drr/categorize-key
sudoedit /etc/drr/categorize-key   # one line: the API key
```

```ini
# /etc/systemd/system/drr.service.d/categorize.conf
[Service]
LoadCredential=categorize-key:/etc/drr/categorize-key
Environment=DRR_CATEGORIZE_KEY_FILE=%d/categorize-key
```

When the key reached drr, its startup line says so (`sorting categories with claude-haiku-5-5`)
and the state's `csort` is true. The key is read from this file only, never from `ANTHROPIC_*`
variables or an ant profile. drr refuses a key file that others can read or write, and trims
surrounding whitespace. The other
settings are top-level `drr.yaml` keys (or `DRR_CATEGORIZE_*` variables or `--categorize-*`
flags), configuration only: none of them is in the store or settable over `/api/*` or `/mcp`.

| Key | Default | Meaning |
|---|---|---|
| `categorize-key-file` | unset | The key file above; unset, categories are not sorted |
| `categorize-model` | `claude-haiku-5-5` | The model that sorts |
| `categorize-effort` | `medium` | `low`, `medium` or `high`; `medium` found clearly more of the topic articles than `low`, for about 20 % more (D142) |
| `categorize-calls` | `10` | Most API calls one sorting round makes, at least 3 (a probe and a split's two calls) |
| `categorize-timeout` | `2m` | One call's timeout, the SDK's retries included |

How it behaves: `drr serve` sorts the unsorted articles of the last 7 days that a source claims in the background, at
startup and after every fetch cycle, newest first, in calls of up to 100 articles. A round never
holds a fetch slot and never calls the API inside a write transaction. A 401, 402, 403 or 404
answer stops sorting as a configuration error (shown in Settings › Categories and `drr_overview`),
and so does a failure no retry mends: a certificate that names another host or chains to no trusted
authority, or a URL drr cannot send to (an expired certificate and an unknown host name count as an outage, since a wrong clock or a
network not yet up heals on its own). A temporary API error (a rate limit, a server error or overload, a timeout, a refused
or dropped connection, once the SDK's retries are spent) ends the round like an outage and never
counts against an article: the next round tries the same articles again. Any other failure (a
refusal, an answer cut short or not in the schema, a 400) is narrowed down to the article behind
it, which is marked unsortable after three failures of its own; an outage marks no article as
unsortable. Article text is untrusted input to the model: the call carries no tools and the prompt
says the articles are data, but the articles of one call share it, so a hostile article can
mis-sort its batch-mates as well as itself, though only into branches the tree has. Editing the
tree makes the recent articles candidates again, so a large edit costs one pass over the window.
The cost is a few cheap Haiku calls per cycle at steady state, since the system prompt and the tree
are a cached prefix; a first run over a large backlog is the one expense, bounded by
`categorize-calls` per round. To fill the history beyond the window once, run it from the CLI. It
runs in its own process, as the `drr` user, and needs the key file too, which the credential above
does not give it: make the file readable by the `drr` group and name it in `drr.yaml`, which the
CLI reads (or pass `--categorize-key-file /etc/drr/categorize-key` on the command):

```bash
sudo chown root:drr /etc/drr/categorize-key && sudo chmod 0640 /etc/drr/categorize-key
```

```yaml
# /etc/drr/drr.yaml
categorize-key-file: /etc/drr/categorize-key
```

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr category sort --since 30d
```

That sends only the articles not sorted under the current tree. `--again` re-sorts every article in
the range whatever its state, sorted, unsortable or pending, each sent once (again only when a
failing batch is split or an answer leaves it out) and answered under the current tree: the way to
give unsortable articles another try without editing the tree. Every article gets its three tries
afresh in the run, so one the model leaves out is sent again until it is sorted or unsortable once
more. `--until` closes the range (default now) and `--calls` sets the calls per round.

**Sources** (D137, D138). Categorizing is opt-in: an article is sorted only when a source claims
it, and with no source anywhere nothing is sorted (a line under Settings › Categories' Whole tree
row says so, and its status line reads "off · no sources"). First-time setup is therefore: set the
key, build the tree, then add the tags or feeds to sort. Either the tree itself claims them
(`drr category sources --tags a,b --feeds 3,7`, the Sources button on Settings › Categories'
Whole tree row, `drr_set_tree_sources`), and their articles are sorted over the whole tree, an
empty answer being "No category"; or a branch does (`drr category add|set --tags a,b --feeds 3,7`,
the Sources button on the branch's row, `drr_set_category`). `--tags=` or `--feeds=` clears one
list, and an absent flag leaves it.

An article's scope is the holder claiming its feed, else the holder claiming its feed's tag (an
exact match, as the reader's tag lane matches), else none; a feed claim beats a tag claim across
holders. An article with no scope is never sent to the API, holds no category and counts in no
category; in category mode it shows nowhere, so read those feeds in tag mode. A branch-scoped
article is sorted only within that branch: when the branch has no sub-branches, the article is
placed there by drr with no API call; otherwise it goes in a call that offers only the branch's
subtree, and an empty answer places it on the branch itself, never on "No category". A
branch-scoped article never becomes unsortable: at its third miss it is placed on its scope. Each
tag or feed is claimed by at most one holder (a second claim is refused, naming the holder), the
tree holds at most 256 sources and a branch 32, and a feed source must exist. Deleting a feed
releases its source.

**Closed branches** (D141). A branch is open by default: an article the tree claims, or one of an
ancestor's sources, may be filed in it. Closing it (`drr category set <id> --closed=true`, the
"Only articles from these sources" checkbox in the branch's Sources popup, `drr_set_category` with
`closed`) keeps every other article out: the branch and its subtree are offered only to calls for
the articles of its own sources and of the branches inside it, never to a call over the whole
tree, nor one for another branch's sources, nor one for an ancestor's. Use it for a branch whose
description the model tends to stretch (a deals branch that picks up tech news, say), so the error
goes away by rule rather than by effort.

A scope whose sub-branches are all closed has nothing left to choose, so its articles are placed on
it by drr with no API call; when every top-level branch is closed, the tree's own articles are
placed on "No category" the same way. A closed branch with no source in its subtree simply
receives nothing. Opening or closing a branch is a tree edit, as a sources change is: the claimed
articles of the last 7 days are sorted again, so those of other sources leave a newly closed
branch; older ones keep their categories until they are sorted again
(`drr category sort --again --since …`). `--closed=false` opens it again, and an absent flag leaves
it. The tree itself is never closed.

**Relevance** (D189). The sorter can also judge how much each article matters to you. Write a
**profile**, a paragraph or two (at most 2,000 characters) on the topics you follow and the
situation that makes a story matter to you in practice, and set it in Settings › Categories'
Profile box, with `drr category profile set 'text'` (or `set --file PATH`; `drr category profile`
prints it and `--clear` removes it) or with `drr_set_relevance_profile`. From then on the same call
that files an article also gives it a tier (an article placed without a call, in a leaf branch or
under closed sub-branches, gets no model tier): `must` (squarely your topic and it affects you), `read`
(one of the two), `maybe` (loosely related) or `skip` (neither). It rides the same
`--categorize-key-file` and the same 7-day window as the sorting, and an empty profile turns the
model's scoring off: no call asks for a tier, and the reader hides its controls.

A branch may carry a **fixed tier** (the branch editor's Relevance tier select, `drr category add|set
--tier`, `drr_set_category` with `tier`) that every article filed in it takes instead of the
model's, and its sub-branches inherit it; an article filed in several branches takes the highest fixed tier among them, and a branch
with no tier of its own and no ancestor's leaves the model's judgment only when none of the
others has one. Fixed tiers need no profile: they are written whenever an article is filed in
such a branch, while the model's tiers need one. The reader, though, acts on tiers only while a
profile is set: without one it shows every article and hides its tier controls.

In the reader, the sheet that the lane name at the bottom opens shows a button right of the Show
read eye (and `t` steps it too) that sets a **per-device threshold**, strictest first: all, must, read and above, maybe and above, then
all again. The keys `1` to `4` set it directly, most relevant first: `1` must, `2` read and above,
`3` maybe and above, `4` all. Lanes list only the articles at or above it, newest first as before, the counts follow it, and Mark all read
marks only the articles shown, so the hidden ones come back when you lower it. Unscored articles
are hidden under any threshold, and the saved lane ignores it; the daily digest's edition is stored
as `must` so it always shows. A profile set while `drr serve` runs without `--categorize-key-file`
turns the reader's controls on but scores nothing, so a threshold above all shows empty lanes (the
digest's editions aside) until the key is configured.

An article is scored only when a source claims its feed or tag, as for sorting, and only when a call
sorts it (one placed without a call has no model tier), so claim a feed that stays unscored. Setting or changing the profile, or changing a branch's tier, re-scores the last
7 days, which costs about as much as a tree edit (the sorting section above); clearing the profile
costs nothing and leaves the scored tiers as they are (the model's scoring just stops for new articles); older articles are scored with
`drr category sort --again --since …`. The sorter's system block is cached for an hour, so a round
every 10 minutes pays for the profile once. The Sorting status line at the top of Settings › Categories shows the 7-day
split ("must 12 % · read 31 % · maybe 39 % · skip 18 % · 7 unscored"), `drr_overview` the same, and
`drr category ls` the same as a `relevance:` line on stderr after its list (stdout stays the list
alone), so you can tune the profile without reading a lane.

Removing a claim (editing a sources list so it drops one, or deleting a branch that held sources)
releases the articles no source claims any more: each sorting round first deletes their categories
in batches of about 5,000 hits, newest first, until none is left, at no API cost. No release runs
while a configuration error has stopped the sorter. Changing any holder's sources is a tree edit:
it makes the recent articles candidates again, so adding a source re-sorts every claimed article of
the last 7 days, not only the new source's; keep the list stable, or expect one pass over the
window per edit. Changing a feed's tag is not a tree edit. A tag change that leaves the feed
claimed nowhere releases its articles on the next round; one that brings a feed into a claim sorts
its not yet sorted articles on the next round, and those already sorted under the current tree
only after the next tree edit or `drr category sort --again`.

The tree and its sources travel in `drr store export` and `store import` (the tree's own are the top-level `category_sources`; feed sources
are feed URLs there; in an import document an absent `tags` or `feeds` leaves the branch's list alone and `"tags": []` clears it, and an export omits empty lists; a closed branch exports `"closed": true`, an open one nothing, and in an import an absent `closed` leaves the branch as it is while `false` opens it); the article-to-branch sorting is derived state and is not exported.

### 10. AI transforms

An AI transform rewrites an article at fetch time: an operator-written prompt, a declaration of the
answer's fields and an HTML template (D140). A pipe step `#ai name=<transform>` sends the
article to the Claude API, checks the answer against the declared fields, and renders the
template over it; the output becomes the article's body. Failure is always "unchanged": whatever
goes wrong (an API error, a timeout, a refusal, a cut-short or invalid answer, an id the article
does not have, a `verbatim` value that is not in the article, a template error, an article over
`ai-max-input`, the daily cap) the article is stored exactly as it came, with one WARN naming the
feed, the article's link, the transform and the reason (`api`, `timeout`, `refusal`, `max-tokens`,
`bad-answer`, `unknown-id`, `verbatim`, `template`, `empty`, `too-large`, `daily-cap`, `config`,
`no-transform`). Nothing is retried: an article fetched during an outage stays as fetched. The
link, date and language are never changed, and the title only by a transform's `title` template
(D151).

**Writing a transform.** A transform is a YAML file with three required keys, `prompt`, `fields`
and `template`, an optional `title` and an optional `dedup` (below), and a name (`a-z`, `0-9`, `_`, `-`, up to 64, starting with a
letter or digit):

```yaml
prompt: |            # the instructions, up to 16 KiB; drr puts its own preamble before it
  Say whether the post presents a concrete offer. If not, answer keep=true.
  Otherwise list every offer …
fields:              # the answer's shape, up to 32 fields; drr adds `keep: bool` itself
  offers:
    list:            # a list of objects of scalar fields; lists do not nest
      product: text
      image: image?
      price: verbatim
      link: link?
template: |          # Go html/template, up to 16 KiB; its data is the answer
  {{range .offers}}<section data-drr="card"><p data-drr="product">{{.product}}</p> …</section>{{end}}
title: |             # optional; Go text/template, up to 4 KiB, over the same answer
  {{if eq (len .offers) 1}}{{(index .offers 0).product}}{{end}}
```

The `title` template, when there is one, renders the article's new title as plain text (the reader
shows a title as text, so nothing is escaped): its whitespace is folded to one line, and an output
that is empty or over 200 characters leaves the article's own title. It runs only when the card is
made, so a kept or failed article keeps its title, and an error in it is the `template` failure.
The example titles a post with one offer by its product and leaves a post with several as the
site titled it. Dedup reads the feed's own title, before any step runs; search, watch rules and
the category sorter see the new one.

A field type is `text`, `verbatim` (text that must occur in the article, checked after Unicode
NFC with all whitespace, no-break spaces included, ignored and every dash or minus sign read as a
hyphen, so `-47%` matches `−47%` and `72,99€` matches `72,99 €`), `link` or `image`
(the model answers with an id the article was given, never a URL: drr sends each link as its text plus an id
(`l1`) and each image as its alt text plus an id (`i1`), and puts the real URL back), or `bool`; a trailing `?` makes a
field nullable. A `use: digest` transform (section 12) also has `ref`, an article of the digest's window. The template runs with `missingkey=error`, escapes what the model wrote, and has
one helper beyond the standard ones, `pct`: two price strings in, `-38%` out, empty when either
does not parse. Its output goes through `#sanitize` (put `#ai` before `#default`). The reader
styles a fixed set of hooks inside an article body, `data-drr` on `section`, `img`, `p`, `span`,
`s`, `hr` and `a`: `card`, `photo`, `product`, `prices`, `price`, `old`, `discount`, `note`, `where`,
`buy`, `sep` (the sanitizer drops any other value). A summary's cards (D156, section 11)
add `summary`, `lead`, `points`, `figures`, `steps`, `step`, `code` and `links`, on
`ul`, `ol`, `li`, `table`, `tr`, `th`, `td`, `pre`, `code` and `div` too. A transform that does not parse, whose schema
cannot be built, or whose template or title template fails a dry run over sample answers (every optional field set, every one
null, and one list item with its optional fields null) is refused, so one is never stored in a state the step cannot use. A model
answer that renders to nothing (`keep: false` with an empty list) leaves the article as it was
(`empty`). Put all static markup inside the `range`: a wrapper outside it renders a non-empty,
textless body when the answer has no offers, which the `empty` guard cannot catch.

**One deal, one unread card.** Deal sites repost one another's deals, so the same product at the
same price often reaches the reader from two or three feeds within a day or two. A rewrite
transform may name, under `dedup`, the answer fields that identify a deal (D184):

```yaml
fields:
  offers:
    list:
      key: text?        # brand and model or reference, lowercase
      product: text
      price: text?
      # …
dedup: [offers.key, offers.price]
```

The YAML comment is for you, not the model: the model sees a field's name and type only, so say
what `key` holds in `prompt:` (for example "key: the product's brand and model or reference,
lowercase, no colour or size unless part of the model; null when the offer is not one product").

Each card then gets a key: the transform's name and those fields' values, each folded as search
folds a title (lowercase, accents removed, everything but letters and digits dropped) and a value
shaped like a price (digits with `.` or `,`, and at most one currency sign or word such as `€`,
`$` or `EUR`) read as its cents first, so `44,99 €`, `44.99€` and `44,99` are one price, and so
are `1.299 €` and `1299,00 €` (a separator followed by exactly three digits groups thousands, one
followed by one or two is the decimal point). The price key ignores the currency, so two otherwise
identical deals in different currencies would match. When a feed stores a card
whose key a card of **another** feed got in the last 7 days, the new article is stored read, with
one INFO line naming the feed, the article and the earlier one: every copy is kept, the first stays
unread, and a lane shows each deal once. A feed's own repost within those 7 days (a deal back in
stock) stays unread, even when another feed has the deal too, and so does the second of two posts
of one deal that a feed brings in one fetch. A path is a
top-level field or `<list>.<field>`, every path through the same list, and only a rewrite
transform takes `dedup`; `drr transform set` and `drr_set_transform` refuse anything else. A card
whose list holds other than exactly one item (a post with several offers), a kept article and a
named value that is null or empty get no key. Nothing changes for a transform without `dedup`.

```bash
drr transform set deals -f deals.yaml   # add or replace (-f - reads stdin)
drr transform ls                        # the names
drr transform show deals                # the spec as stored
drr transform rm deals                  # refused while a feed's or a recipe's pipe names it
```

Over MCP there are `drr_list_transforms`, `drr_set_transform` and `drr_remove_transform`;
transforms also travel in `drr store export` / `import` (the top-level `transforms`, name to spec text). A pipe that
names an unknown transform is refused when it is written, over the CLI, `/api` and MCP alike.
In the reader, transforms are edited in Settings › Configuration (section 5), with the rest of the
configuration.

**Two more uses.** A transform's `use` is `rewrite` (the default, above), `summary` (section 11,
article summaries) or `digest` (section 12, the daily digest, D159): a digest transform is read
over a window of articles rather than one, declares `ref` fields, and is run by a `#digest` feed,
never by an `#ai` step.

**The key and the settings.** Like categories (section 9), the key is a file read from disk and
never from `ANTHROPIC_*` variables or an ant profile; drr refuses one that is unreadable, empty,
holds whitespace inside, or can be read or written by others, and the command fails at startup.
It may be the same file as the categories key. Unlike the sorter's background rounds, which only
`drr serve` runs, every process that runs a pipe needs it (`drr serve`, `drr fetch`, stdio
`drr mcp`, `drr preview`), and in this guide's setup the CLI runs as `drr` too, so make the file
readable by the `drr` group and name it in `drr.yaml`, where `drr serve` and every
`sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml …` command read it. After section 9 the file
already exists and these lines keep it; without section 9 they create it, and the editor gets its
one line, the API key:

```bash
sudo touch /etc/drr/categorize-key   # section 9's key file, or a new empty one
sudo chown root:drr /etc/drr/categorize-key && sudo chmod 0640 /etc/drr/categorize-key
sudoedit /etc/drr/categorize-key     # a new file: one line, the API key
```

```yaml
# /etc/drr/drr.yaml
ai-key-file: /etc/drr/categorize-key
```

The settings are top-level `drr.yaml` keys (or `DRR_AI_*` variables or `--ai-*` flags),
configuration only: none of them is in the store or settable over `/api/*` or `/mcp`.

| Key | Default | Meaning |
|---|---|---|
| `ai-key-file` | unset | The key file above; unset, see "Without a key" |
| `ai-model` | `claude-haiku-5-5` | The model that rewrites |
| `ai-effort` | `low` | `low`, `medium` or `high` |
| `ai-thinking` | `off` | `off` or `adaptive`; thinking is billed as output tokens |
| `ai-timeout` | `1m` | One call's timeout, the SDK's retries included |
| `ai-daily-tokens` | `4000000` | Most tokens (input and output) a process spends per UTC day; `0` is no cap |
| `ai-max-input` | `40000` | Largest article, in bytes of the compact text, that is sent; a larger one is kept |

**Without a key.** A fetching process that has no `ai-key-file` skips every feed whose effective
pipe (its own, or its recipe's) has an `#ai` step: it does not request the feed and no fetch
state moves (no attempt, no failure, no validators, no seen rows), so the next process with the
key fetches it as if nothing had happened. It says once which feeds it skipped (again when the
set changes); a fetch that names such a feed, or the reader's admin fetch, reports it as skipped
rather than fetched. Adding `#ai` to a pipe is therefore safe before the key is in place, and a keyless
`drr fetch` run by hand will not store those feeds' articles uncarded. `drr preview` stores
nothing: without a key it runs the pipe with `#ai` keeping every article and says so on its
page.

**A configuration error.** A `config` failure (the API refusing the key, the account's billing or
`ai-model`, or a transport failure no retry mends) stops the engine until the process restarts,
with one WARN. The articles already under way in that cycle are stored unchanged; from the next
cycle on the `#ai` feeds are skipped exactly as without a key (not fetched, nothing lost), and
`/api/overview`'s `ai.config_error` names the cause. Fix the configuration and restart drr.

**Previewing.** Try a transform on a feed's current posts before any feed uses it; the calls are
real and count against the process's cap:

```bash
sudo -u drr env DRR_CONFIG=/etc/drr/drr.yaml /opt/drr/bin/drr -o /srv/drr preview https://example.com/feed.xml \
  -p '#readability selector=article' -p '#ai name=deals' -p '#default'
```

`drr preview` serves its page on `localhost:8080` (`--addr` moves it); on a headless server, reach
it through `ssh -L 8080:localhost:8080 drr.example.com` and open `http://localhost:8080/`.

**Cost and the cap.** One call per article, one article after another within a feed, so each call
adds its few seconds to its feed's fetch. At Haiku 5.5's list price a few hundred thousand input
tokens a day cost cents. The daily cap and the usage counters live in memory, per process:
nothing is written to the store, a restart starts the day's count again, and each CLI process
has its own cap. Each call holds its estimate (a token per three bytes of the prompt and
the article, plus 2,000) against the cap from the moment it is admitted until its answer's
usage replaces it, so calls running together are admitted against each other and cannot all pass
the cap at once; a call that fails gives its hold back. The summary and digest caps work the same
way. Past the cap, articles are stored unchanged until the next UTC day, with one
WARN. `drr serve` reports the usage per transform, since it started and for today (calls, tokens
including the cache's, rewritten, kept, failed by reason), in `/api/overview` and `drr_overview`
under `ai` (the model is left out over MCP); a CLI process logs its totals as it ends.

### 11. Article summaries

A feed can have each new article summarized at fetch time (D156; schema 12: `feeds.sm`, the summary queue and the batch ledger):
a summary card the reader shows first, with the article one tap away. It is made by an AI
transform named `summary`, stored like `deals`, through the same Claude API engine and key as
`#ai` (`ai-key-file`), under its own settings and its own daily cap. Nothing is summarized until
the transform exists and a feed is ticked.

**Turning it on.** The feed editor (Settings › Feeds, then the feed) has a **Summarize new articles** checkbox under Advanced › Processing; the CLI has
`drr feed add --summarize` and `drr feed upd --summarize` / `--no-summarize`; MCP
`drr_add_feed` and `drr_update_feed` take `summarize`; `drr store export` and `import` carry it
and `drr feed ls` shows it. Only articles fetched from then on are summarized: there is no backfill.

**What happens.** In the feed's fetch, after the pipe and the seen-pool dedup (a duplicate costs no
call), each new article goes to the model, up to `summary-calls` at once per feed, and the
summary is stored with the article's body (the member's `"s"`, sanitized by the `#sanitize`
policy; the `articles` row is unchanged). The feed's fetch slots (its worker's, and its host's or
its ingest command's) are given back before the calls, so the cycle's other feeds never wait on
the model; but drr runs one cycle at a time (D104), so a reader's Fetch now (shown as waiting), an
MCP `drr_fetch` or the next tick waits for a running cycle's ticked feeds, about one
`summary-timeout` at most under an API that hangs. At most `summary-max-calls` summary calls are
in flight across the process. A feed's summaries stop at one `summary-timeout` after its first
call or after three API or timeout failures in a row. Across the process, three API or timeout
failures in a row, whatever feeds they came from, pause every summary call for ten minutes (an
answer from the API resets the count), so an API that hangs ties up the process's summary calls
only briefly. **Best effort,
unlike `#ai`:** with no key, no stored `summary` transform, an API error, a timeout, a refusal, a
failed check, the model declining (`keep`, which it sets to true only when the article should have no summary), an article under `summary-min-chars` or over
`summary-max-input`, the daily cap, or a stop or pause above, the article is stored without a
summary, nothing is retried, and the feed is fetched normally by any process. A summary already paid
for is kept in memory for two hours (at most 2,000 of them), so when a fetch's result is discarded
(another fetch of the feed committed first) the next fetch reuses its summaries without a call,
for the articles whose title and content, and while the `summary` transform, are unchanged. A
standing reason is WARNed once, and again only when it changes, a pause once with the time calls
resume, and one `feed summaries` INFO line per feed per cycle counts the outcomes (`cached` the
summaries reused, `skipped_by` why articles got no call: `time`, or `breaker` for either breaker).
Search is unchanged: the index keeps only the title, summaries are never indexed.

**The summary transform.** `use: summary` makes a transform a summarizer: its render is stored
beside the article instead of replacing it, it has no `title`, and the preamble asks for a
summary (`keep` means no summary). A `code` field takes a code block, which must appear in the
article with its spacing and line breaks exact (only the line breaks around it are ignored, and a
no-break space counts as a space); the compact text sent to the model keeps the layout of `<pre>`
blocks, with a link inside one written as its text and no image. A value that fails its
check (a `verbatim` or `code` value that is not in the article, an id the article does not have)
is dropped, not the whole summary: an optional field becomes null, a list item with a failing
required field, or a blank required `text`, goes; only an empty `lead` means no summary. Wrap each list in `{{with .x}}` so a
list whose items were all dropped renders nothing.

```yaml
use: summary
prompt: |
  Summarize the article so that someone who reads only the summary knows what it says and
  what it means for them. The reader sees the title just above the summary.
  lead: one sentence of at most 30 words that answers what the title raises: the main
  finding, answer or conclusion, with its key number when there is one. State it directly;
  attribute it ("the author argues") only in an opinion piece. Never restate the title and
  never describe the article ("this article explains", "el artículo analiza").
  points: at most 5, fewer for a short article, the most important first: the evidence and
  key numbers, names, versions and prices behind the lead, and what the reader should do or
  watch for. One sentence of at most 25 words each, each stating something the lead and the
  other points do not. Leave out background, anecdotes and examples unless they are the point.
  When more matters than 5 points hold, drop the least important rather than lengthen the
  lead or a point.
  Hard limits, counted word by word: the lead at most 30 words, each point at most 25; never
  attach extra details with semicolons, dashes or parentheses.
  image: the article's main picture, when it has one.
  Keep the article's certainty: what it gives as possible, expected, claimed by someone or
  the author's view stays so ("may", "reportedly", "según"); never state it as fact.
  Write in the article's own language. (For one fixed language, change this line to "Write in
  Spanish.")
fields:
  lead: text
  points:
    list:
      point: text
  image: image?
template: |
  <div data-drr="summary">
  {{with .image}}<img src="{{.}}" alt="">{{end}}
  <p data-drr="lead">{{.lead}}</p>
  {{with .points}}<ul data-drr="points">{{range .}}<li>{{.point}}</li>{{end}}</ul>{{end}}
  </div>
```

Store it with `drr transform set summary -f summary.yaml`. The example keeps a summary to a lead, points and the main picture; a transform may add a label-and-value list (`verbatim` values), how-to steps with `code` and `links`, which the hooks below style. The field types are those of section 10 plus `code`, which only a `use: summary` transform may declare, a list holds objects of scalar fields (so
`points` is a list of `{point: text}`), and the same dry run refuses a template that cannot render. The summary's `data-drr` hooks are `summary`, `lead`,
`points`, `figures`, `steps`, `step`, `code` and `links`, on `div`, `p`, `ul`, `ol`, `li`,
`table`, `tr`, `th`, `td`, `pre` and `code`; the sanitizer drops any other value. A transform
that a feed's or recipe's `#ai` step names cannot be switched to `use: summary`.

**The settings** are top-level `drr.yaml` keys (or `DRR_SUMMARY_*` variables or `--summary-*`
flags), configuration only like `ai-*`, and use the same `ai-key-file`:

| Key | Default | Meaning |
|---|---|---|
| `summary-model` | `claude-haiku-5-5` | The model that writes summaries |
| `summary-effort` | `low` | `low`, `medium` or `high` |
| `summary-thinking` | `off` | `off` or `adaptive` |
| `summary-timeout` | `1m` | One call's timeout, the SDK's retries included |
| `summary-daily-tokens` | `3000000` | Most tokens summaries spend per UTC day, every process's live calls, previews and batches together; `0` is no cap. It is counted in tokens, not dollars: the day's count is kept in the store and survives a restart, and the estimates of open batches count against it until their results arrive, as a live call's does while it runs. Those reservations are seen by `drr serve` only: a live `drr fetch`, `drr mcp` or preview in another process counts the stored day but not the open batches. The same number is about twice the dollars in live mode as in batch mode, and more on a day of long answers (output tokens cost most). Separate from `ai-daily-tokens`, so summaries cannot starve deal cards |
| `summary-max-input` | `40000` | Largest article, in bytes of text, that is summarized |
| `summary-calls` | `4` | Calls in flight at once for one feed |
| `summary-max-calls` | `8` | Calls in flight at once across the process, every feed's and preview's together |
| `summary-min-chars` | `800` | Articles with less plain text are not summarized (`0`: all are) |
| `summary-batch` | `false` | Batch mode (below): summaries go through the Message Batches API at half the price |
| `summary-batch-every` | `1h` | How often `drr serve` sends the queued summaries as a batch (at least `1m`) |

`claude-opus-5-5`, `claude-sonnet-5-5`, `claude-fable-5`, `claude-fable-5-1`, `claude-mythos-5`
and `claude-mythos-5-1` reject disabled thinking: naming one (or a dated id of one) in `summary-model` (or `ai-model`) with thinking
`off` starts that engine stopped. drr still starts; it logs an ERROR, `/api/overview`'s
`ai.summary.config_error` (or `ai.config_error`) names the setting, and the summaries (or the
`#ai` feeds) are off until you set `adaptive` or choose another model and restart drr.

**Batch mode** (`summary-batch: true`, D158) trades delay for half the price. A fetch
makes no summary call: each new article of a ticked feed (past the pipe, the dedup and
`summary-min-chars`) is stored without a summary and queued, in the same commit as the article. `drr serve`
sends the queue as a batch every `summary-batch-every` (a create that fails also waits one
interval before the next try) and, when the batch ends, adds each summary
to its article; that is usually within a couple of hours, and once sent a batch takes at most 24
hours (a re-sent row waits longer). A batch is cut to the day's remaining room under
`summary-daily-tokens` and to 10,000 requests and 200 MiB, so a large queue goes over several
intervals; when the cap leaves no room nothing is sent and the rows wait for the next day, which
is why the queue can grow, until their 3 days are up. Previews stay live. Any
process that fetches queues (the serve loop, `drr fetch`, MCP `drr_fetch`), also with no key or no
`summary` transform, and only `drr serve` sends and receives, so a queue waits for a serve that can.
A row is sent at most twice, whatever sent it back: a request that errored or expired, a batch that
ended as a whole, a changed `summary` transform (then the batch's articles are queued again and
sent with the new one, and its answers' tokens still count against the day), or a send that failed
or that drr could not record (then cancelled): the API may have made that batch all the same, so its
estimate counts as spent. A batch the API no
longer knows (a 404) also sends its rows back once, its estimate counted as spent. A batch not
received 3 days after its send is cancelled and its rows dropped, its estimate counted as spent.
Answers the checks reject, refusals and the model's `keep` are final at
once. Unsent rows are dropped after 3 days, and so are the rows whose article or whose feed's tick
is gone; there is no backfill. Switching back to live mode still receives and writes the batches already
sent. A queued article is served `no-cache`, so the reader gets its summary
on its next load and keeps the article for good once the summary is written or the row is gone. In
`/api/overview` and `drr_overview`, `ai.summary.batch` shows `mode` (`live` or `batch`), `queued`
(rows not yet sent), `in_batches`, `open_batches` and `last`, the last batch this serve received
(`at`, `batch`, `summarized`, `kept`, `failed` by reason, `requeued`, `dropped`, `tokens`); `ai.summary.reserved` is
the tokens open batches hold against the cap. With batch mode on and no key, `ai.summary` is
`{"enabled":false,"batch":{…}}`, so a queue nothing sends is visible.

**Previewing.** `drr preview <url> --summarize` and MCP `drr_preview_feed` with `summarize: true`
add the summary to each previewed article, with real, capped calls; when none could be written
(no key, no `summary` transform, a configuration error that stopped the engine, before the
preview or at its first call, the pause, with the time calls resume, or the daily cap) the page
and `summary_off` say why. A preview summarizes only
when asked, whatever the feed's setting; the reader's feed-editor preview never does. Try the
transform on a sample of real articles, tutorials and a teaser-only feed included, before ticking feeds.

**Seeing it.** An article with a summary opens in the reader on its summary, with a
**Summary** toggle first among the article's actions on the line above the headline (filled while the summary
shows); a tap or `r` shows the original and back, and every article opens on
Summary. The original's audio and video stay live while it is hidden, as
they are without a summary; the summary's own audio and video are always inert placeholders,
shown or hidden (its pictures are real). MCP `drr_get_article` returns the summary beside the
content, and `drr_list_articles` excerpts come from it when there is one. `/api/overview` and `drr_overview`
report the engine under `ai.summary` (calls, tokens, summarized, kept, failed by reason, the
cap, and in batch mode the queue, above), absent without a key unless `summary-batch` is on. Measured on 2026-10-25 (10 real articles, Haiku 5.5, effort low),
a summary took 2.7–4.5 s and cost about 0.06 cents.

### 12. The daily digest

drr writes the daily digest itself (D159). A **digest feed** is a feed whose ingest is
`#digest`: once a day, at a time you choose, `drr serve` sends the Claude API one Message Batches
request over a window of other feeds' articles and stores the answer as one article, the
**edition**, in that feed. The edition is an ordinary article: it is read, saved, searched and
kept like any other, and its story links open the cited articles in the reader. Below its body
the reader offers "Mark the N articles of this digest read", which marks every article the edition
was written from read in one action, cited or not, with an Undo (D167). It needs the same
`ai-key-file` as the other AI features (section 10).

**Setup.** Store a digest transform (below), then add the feed. Its URL is not a web address but
the digest's own parameters:

```bash
drr transform set digest -f digest.yaml
drr feed add -t 'Daily digest' -g digest -u 'digest:english?lang=Spanish&at=06:00' -i '#digest'
```

The tag `digest` gives the digest feeds a lane of their own; a feed tagged `digest`, and any
feed whose ingest is `#digest`, is never part of a window. A `digest:` URL needs the `#digest`
ingest and a `use: digest` transform (the one its `transform` parameter names), and drr refuses
either without the other, over the CLI, `/api` and MCP alike. A digest feed cannot summarize
(`--summarize`): the summarizer would pay to summarize its editions.

**The URL.**

```
digest:[<tag or feed id>[,<tag or feed id>…]]?lang=<Language>[&at=HH:MM][&transform=<name>]
```

| Part | Default | Meaning |
|---|---|---|
| `<tag or feed id>[,…]` | every feed | What the window reads: the feeds that carry one of the tags, and the feeds listed by id (`drr feed ls`), together and in any order. An item made only of digits is a feed id (no tag is all digits), any other a tag: `digest:spanish,english,12,40?lang=Spanish` reads two tags and feeds 12 and 40, `digest:12?lang=Spanish` feed 12 alone, and `digest:?lang=Spanish` every feed. An id that no longer names a feed is skipped |
| `lang` | required | The language the edition is written in, as a name the model understands (`Spanish`) |
| `at` | `07:00` | The time the edition is due, always in UTC: `06:00` is 07:00 in Central Europe in winter and 08:00 in summer. There is no zone parameter, and a URL with `tz` is refused |
| `transform` | `digest` | The name of the stored `use: digest` transform |

The URL is unique per feed, so two editions (say, Spanish and English) are two feeds with two
URLs, and they may share one transform. Changing a feed's URL keeps its seen rows.

**The digest transform.** A `use: digest` transform is written like any other (section 10),
with one more field type: `ref` (or `ref?`, optional), an article of the window.
The model never writes a URL. Drr numbers the window's articles `[1]`, `[2]` … and the model
answers a `ref` with an article's number; drr checks it and the template then gets an object
`{title, feed, link, href}` for it, where `href` is `./#<article id>`, the reader's own route to
that article. A ref that is 0, above the window's size, negative or not a number rejects the whole
answer. The template's data also has `.date` (the edition's date, `YYYY-MM-DD`) and `.count` (the
articles in the window), and so does the optional `title` template's; without one the edition
is titled `Digest — <date>`. Neither may be a field's name. This is the first digest transform:

```yaml
use: digest
prompt: |
  Write the day's digest from the articles listed: the day's most relevant stories, not an
  inventory.
  top_label: the word "Top" in the output language. top: two or three sentences naming the day's
  few genuinely important stories.
  stories: at most 15, the most significant first and grouped by topic: give every story of one
  topic the same section, keep them together, and put the most significant topic first.
  claim: a headline-style claim of what actually happened, never the article's clickbait title.
  text: one or two sentences of substance (the concrete facts, numbers, names, and why it
  matters); two for a big story, one for a minor one. ref: the best article about it.
  Fold duplicate and near-duplicate coverage of one story into one story citing the best article.
  also_label: the word "Also" in the output language. also: at most 10 one-line minor mentions
  worth a glance, each with its ref.
  Prioritize significance over recency; skip promotional and deal spam unless genuinely notable.
  Leave out everything that does not merit even an also line.
fields:
  top_label: text
  top: text
  stories:
    list:
      section: text
      claim: text
      text: text
      ref: ref
  also_label: text
  also:
    list:
      line: text
      ref: ref
template: |
  <p><strong>{{.top_label}}:</strong> {{.top}}</p>
  {{$section := ""}}{{range .stories}}{{if ne .section $section}}{{$section = .section}}<h3>{{.section}}</h3>{{end}}
  <p><strong><a href="{{.ref.href}}">{{.claim}}</a></strong> — {{.text}} <small>({{.ref.feed}})</small></p>
  {{end}}{{with .also}}<hr><p><small>{{$.also_label}}:</small></p>
  <ul>{{range .}}<li><small><a href="{{.ref.href}}">{{.line}}</a> ({{.ref.feed}})</small></li>{{end}}</ul>{{end}}
title: "Daily Digest — {{.date}} ({{.count}} articles)"
```

The prompt sets the style and the length; edit it freely, and `drr transform set` it again. The
sanitizer keeps `./#<id>` links in an edition (a relative URL), and the reader opens such a link
in place. A story whose article has since expired lands on the lane's placeholder, as any link to
an expired article does; the edition still shows the story, which is rendered from what the
window held when it was sent.

**The settings** are top-level `drr.yaml` keys (or `DRR_DIGEST_*` variables or `--digest-*`
flags), configuration only like `ai-*` and `summary-*`, and use the same `ai-key-file`:

| Key | Default | Meaning |
|---|---|---|
| `digest-model` | `claude-opus-5-5` | The model that writes the digest |
| `digest-effort` | `medium` | `low`, `medium` or `high` |
| `digest-thinking` | `adaptive` | `off` or `adaptive`; `claude-opus-5-5` and the other models that reject disabled thinking start the engine stopped with `off`, as for `summary-model` |
| `digest-timeout` | `5m` | One live call's timeout, the SDK's retries included; previews only, since a served digest is a batch |
| `digest-daily-tokens` | `1000000` | Most tokens (input and output) the digests spend per UTC day, previews and batches of every process together; `0` is no cap. The day's count is kept in the store, and the estimates of open digest batches count against it until their results arrive, as a preview's does while it runs. Separate from `ai-daily-tokens` and `summary-daily-tokens` |
| `digest-max-input` | `1000000` | Largest window, in bytes of the text sent to the model; a larger one is an error |

**The lifecycle.** A digest feed is fetched by `drr serve` on its usual interval, and only by
`drr serve`'s process: the serve loop, and the reader's admin fetch and MCP `drr_fetch` over
`/mcp`, which run inside it. A separate process (`drr fetch`, stdio `drr mcp`) leaves the digest
feeds out of its cycles and says so once: it sends nothing and moves none of their state, so a
failing digest keeps its error and its streak. A `drr_fetch` that runs there names them in
`skipped_digest` (with a `skipped_digest_why` that says editions are made by `drr serve`), apart
from the `#ai` feeds in `skipped`. At each cycle:

- **Due.** The edition's day D is the UTC date of the latest `at` instant (UTC) at or before now.
  D is published once the feed's checkpoint (`digest-<feed id>`) has an `at` at or after D's
  due instant. So, once the feed has a checkpoint, the first cycle after `at` sends the batch.
- **The first fetch.** A new digest feed (or one just converted) has no checkpoint: its first fetch
  in `drr serve` sends nothing and writes one, at D's due instant with the newest article fetched
  by then, so D counts as published. Its first edition is the next due instant after its first
  fetch: with `at=07:00`, a feed added at 01:00 publishes at 07:00 that day, one added at 08:00 at
  07:00 the next. Preview it to see an edition at once.
- **The window.** The articles of the feeds tagged with one of the URL's tags or listed by id in
  it (of every feed when it names none) that arrived since the checkpoint (the last window's end), none older than 72 hours; the first edition's window
  starts after the due instant the first fetch wrote. It is listed oldest first and numbered from 1. Each article
  is sent as its feed's title, its title and its summary cut to 400 characters, or, with no
  summary, its text cut to 600. A window of more than 5,000 articles, or whose text is over
  `digest-max-input`, is an error; a window with no article is an error too, never an empty
  edition (it means the fetch loop is broken).
- **Tiers.** When relevance is on ("Relevance" in section 9), each window line carries its article's tier in brackets after the header (` [must]`, none when unscored), which the prompt may weigh, for instance to lead with `must` and `read` stories; the window itself is not narrowed. The stored edition is tier `must` by rule, with no call, so it shows under every threshold. To use the tiers, add a sentence to the prompt in your `digest.yaml` and `drr transform set digest -f digest.yaml` (or `drr_set_transform`).
- **The header** (D164). Above the articles, drr sends:
  - the language, the edition's date and the number of articles;
  - the period the window covers: from the checkpoint's `at` (the previous due instant, at most
    72 hours back) to the send. It starts earlier when the window lists an article that arrived
    before that `at`, as after a checkpoint set by hand, so the period always holds every listed
    article;
  - the feed's previous edition: its newest article, if it arrived within the last 72 hours, as
    plain text cut to 12,000 characters on a word boundary, so a whole edition fits
    (D166). Links keep only their text and images are left out, since URLs would only
    spend the budget; a narration step's `<audio>` element and `data-tts` marks leave nothing.
    It counts toward `digest-max-input` and adds about 2,000 input tokens a day. A first edition
    has none.

  The rules drr puts before every digest transform's prompt tell the model to name the period by
  its real length (a day is the day, never the week), and to leave out an article that reports
  the same event as one of the previous edition's stories, unless it adds a real new development,
  which it then tells, saying what changed. A different event on the same subject is new and is
  told as usual. Without the period, an edition once called a one-day window "the week"; without
  the previous edition, one story led three editions in a row, from three sites.
- **The batch.** One Message Batches request, at half the price of a live call, kept in the
  store's batch ledger so a restart of `drr serve` resumes it and never sends a second. The
  edition is stored when the batch ends: usually within an hour, at worst a day. A batch that
  ended while `drr serve` was away still publishes, as its own day's edition. An open batch
  reserves its estimate against `digest-daily-tokens`. A batch whose feed was removed, or is no
  longer a digest feed, is closed by the next digest fetch once it ends (its usage counted, no
  edition), or cancelled 25 hours after its send (its reservation counted); a ledger row that
  cannot be read is cancelled and closed at once. None of these is an attempt.
- **The edition.** One article in the digest feed, published at D's due instant, with no link of
  its own. The checkpoint then moves to the end of the window, so the next window starts where
  this one stopped. Two digest feeds due in the same minute each get their own batch, window and
  edition.
- **Attempts.** At most 2 paid attempts per feed per edition day. An attempt is a send that
  fails (its estimate counts as spent, since the batch may have been created), a batch that
  errors, expires, is cancelled or is gone, an answer that fails its checks (a bad ref included)
  or a batch that has not ended 25 hours after its send, which is cancelled, given up and sent
  again. A batch closed unread because the transform changed is not an attempt, and the digest
  is sent again with the new one; so is one closed unread because the transform was removed,
  and the feed fails until a digest transform is stored again. When the attempts are used up,
  every cycle until the next due instant returns an error and spends nothing.
- **Failures** are the feed's ordinary fetch errors: they count in its failure streak, show in the
  reader as a failing feed, and fire the `notify` hook (section 6) when the streak reaches
  `notify-after`. Past the daily cap the digest waits for the next UTC day, as an error in the
  meantime.

**Previewing.** `drr preview 'digest:english?lang=Spanish' -i '#digest'` (the transform must be
stored), MCP `drr_preview_feed` and the reader's Preview button (a digest feed's, or a recipe's
editor in Settings › Recipes with a `digest:` URL) run the digest as one live call over the last 24 hours of the
tagged feeds, whatever the checkpoint says, and show the edition without storing it. Its header
names those 24 hours, and the previous edition is the newest one of the feed whose URL it is
(none for a URL no feed holds).

`drr preview --day YYYY-MM-DD` replays a past day's edition instead (D165), to try a
prompt on a day you already read: the edition is due on that day at the URL's `at` (UTC), its
window is the articles fetched in the 24 hours up to that instant, under the window's usual
rules, its header names those 24 hours, and its previous edition is the feed's newest one
fetched by then (within 72 hours before it). It is dated that day:

```bash
drr preview 'digest:english?lang=Spanish&at=06:00' -i '#digest' --day 2026-10-25
```

`--day` takes only a UTC date, only with the `#digest` ingest and only for an edition already
due; anything else is refused before any call. The window is what the store holds now: an
article that expired since is not in it. MCP `drr_preview_feed` and the reader's Preview button
have no such option. Each preview
spends: the call is real, at the full price, and counts against `digest-daily-tokens`, even when
the caller gives up, or `digest-timeout` cuts it, before it answers (its estimate counts then; the
reader's Preview waits up to 10 minutes). Try a new prompt this way before storing it for the feed. It works in any process
with a key, `drr serve`'s included, and writes nothing: no batch, no attempt, no checkpoint.

**The checkpoint `digest-<feed id>`** is the digest feed's own: its `at` says which editions are
published, its `id` where the next window starts. The feed's first fetch writes it and each edition
moves it. Setting it by hand (MCP `drr_set_checkpoint`, `id` being the `last_id` that
`drr_get_checkpoint` returns) marks published the edition due at or before that moment and starts
the next window after `id`. A batch already sent still publishes, and its edition then moves the
checkpoint to its own window's end, over the value you set. Leave it alone unless you are moving a
feed's editions over from another digest (the appendix has the one such cutover).

### 13. #strip and the flight recorder

Two tools for feeds whose articles are stored wrong (carrying the same boilerplate in every
article, say) and for testing a fix before it is stored: the **`#strip`** pipe step and the
**flight recorder** with its replay. Neither calls the network or spends money, except a live
preview or `--ai live`.

**`#strip`** removes boilerplate from an article's content:

```
#strip select="div.share, a[href^='https://ads.example.com/']"
#strip block="/^the post .* first appeared on .*$/i"
#strip select="div.faq" max=35
```

- `select=` removes every element that a CSS selector group matches, with the same engine as
  `#readability selector=`. It cuts what it matches wherever it sits, inline text included, so
  `span.credit` can remove a phrase from the middle of a sentence; and `:contains()` matches
  substrings (`p:contains('Follow us')` matches any paragraph holding those words). Prefer
  `block=` for a whole line of boilerplate and `select=` for a class or a link target.
- `block=` removes a block whose **whole** text matches one RE2 regex, written `/…/` with an
  optional `i` flag and double-quoted when it holds a space. The match is against the whole
  block, never a substring, so it cannot cut into a sentence (`Follow us|Follow us on X` removes
  "Follow us on X" as well as "Follow us"). It skips blocks that hold media. Loose text sitting
  between blocks (text nodes and inline elements with no wrapping block) is removed as one run,
  under the same rule and guard.
- `max=<N>` is the feed's own allowance for the guard below: an integer percent from 1 to 100
  (default 25; no `%` sign) that replaces the 25 % of the cap. Use it for a feed whose boilerplate
  is a known, larger share of its articles (a long FAQ block, a description made mostly of link
  dumps), after reading what `drr preview` removes. A value outside 1-100, or a non-integer, is
  refused when the feed or recipe is saved, and `max=` alone, with no `select=` or `block=`, is
  refused as a step that removes nothing.
- A step takes at most one `select=` (one selector group) and one `block=` (one regex; join
  alternatives with `|`). A pipe holds at most one `#strip`, counting the feed's own pipe and its
  recipe's together, and this is refused when the feed or recipe is saved, not only at fetch.
- Ancestors a removal empties are pruned unless they hold media; table cells, rows and list items
  are never pruned, so a table keeps its shape. An `<hr>` left first or last goes, also when it
  sits inside the single element that wraps the article. A rule that matches nothing does
  nothing. It runs in time linear in the article, so a hostile page cannot stall a fetch.
- **Placement.** It runs on the markup the site sent, so it goes after `#readability` (which
  replaces the content) and before `#sanitize` (which removes the classes selectors need), in
  practice before `#default`: `["#readability", "#strip block=\"…\"", "#default"]` on a feed
  whose recipe is `default`. `#default` expands to the feed's own recipe, so on a feed whose
  recipe already runs `#readability` (a `readability` recipe) that pipe runs it twice, and the
  second fetch replaces the stripped content. There, set the feed's recipe to `default` along
  with that pipe, or write the pipe out without `#default`. It runs at fetch time, so the
  summaries, the search index and the digest see the clean text.
- **`#readability` reads only a web page.** A link whose answer is a video, PDF, image or other
  non-page is not read (at most 512 bytes of it are), and a challenge page (a bot check such as
  "Just a moment...") is never taken for the article: either way the feed's text is kept, with an
  excerpt note ("not a web page", "challenge page"), as for any other failed fetch. An answer with
  no type, `text/plain` or `application/octet-stream` is sniffed, so a page served untyped is
  still read.
- **`#readability selector=` keeps the elements it matches** (D182). Each match is
  stored whole, with its own tag and attributes, in document order: `div.entry > p, div.entry >
  figure` keeps every `<p>` and `<figure>`, a selected `<a>` keeps its `href`, a `blockquote`
  its class, and a selector that names a container (`div.entry`, `article`) stores the container
  too. A match inside an earlier match is not repeated. Matches that hold neither text nor media
  (a container the page has not filled yet) count as a page with no article found (see the next
  point).
- **A page that fails for a while is tried again.** In `drr serve`'s scheduled fetches, when
  `#readability` cannot read an item's page for a reason that may pass (a network error, a
  timeout, HTTP 429 or 5xx, an empty answer or a page with no article found), the item is held
  back instead of stored with the feed's text: nothing of it is stored or remembered, so the next
  fetch takes it in again and reads the page then, if the item is still in the feed. One that has
  left the feed by then is not stored at all: that is the cost of a hold. An item is held at most
  3 times, all within 6 hours of its first hold; after that the next fetch stores the feed's text
  with its excerpt note, as before, as does the first fetch 6 hours or more after the first hold
  on a feed checked less often. The count lives in the process's memory, so a restart starts it
  again. A 403, 404 or 410, a non-page, a challenge page and a selector that matches nothing are
  the page's own answer and keep the feed's text at once, and `drr fetch`, `drr_fetch`, the
  reader's fetch button and previews never hold an item. An item dated before the newest post
  drr already stored (a post the site back-dated) is not held either. On a feed with its dedup
  pool off (`dedup_days -1`) an undated item may be held, but a dated one only when it is the
  newest item, dated after every other new item and after the newest post stored before. A hold
  keeps the feed's previous validators, so an external ingest that keeps a cursor in its `etag` is
  asked again from that cursor (a partial answer or a feed URL just found by discovery starts over
  instead). The flight recorder lists a held item as `held`, with its note; a `#digest` feed's
  edition has no page to fetch and is never held.
- **`#readability source=content`** reads the page from the item's content instead of fetching
  its link. For a site that refuses drr's client, an external step that can read the page (one
  that goes through a proxy, say) puts the whole page in the content, and this step extracts the
  article from it with the same `selector=` or heuristic, resolving its references against the
  item's link: `["fetch-through-proxy", "#readability source=content selector=article.post", "#default"]`
  (the first step being your own command).
  Nothing is fetched, so `timeout=`, `maxbody=` and `ua=` are refused beside it. A fallback keeps
  the content as the step before left it, with its excerpt note: after a step that returned the
  whole page, a selector that matches nothing stores the whole page, sanitized. `#strip` after it
  removes what the selector keeps but should not.
- **The guard** applies only when the strip would remove words. It keeps the article whole, adds a
  `strip-held` note and logs a WARN when the removal exceeds the larger of 25 % of the article's
  words (`max=` percent) and 40 words, or would leave fewer than 20 words and no media (an article
  that keeps an image, video or audio element may be short: a footer under a captioned video goes),
  and also when it would leave neither text nor media (an `img` selector on an image-only post). A removal of zero words from an article
  that keeps its text or media still proceeds, so the guard does not catch a selector that removes
  some story images: read the previewed articles. When a site changes its boilerplate the rule stops
  matching and the old block returns; read the feed's articles after a site redesign.

**The flight recorder.** `drr serve` records what each fetch of its scheduled cycles took in from outside, so a fetch can
be examined and replayed after the fact: that is what `drr trace` reads and `drr_replay` runs, and
the way to test a pipe or recipe change on recorded pages. It is on by default and needs no setting.

- **What is recorded.** The HTTP exchanges of the fetch (the feed and the pages `#readability`
  fetches: URL, status, type (at most 200 bytes of it), redirect, error and the body, up to 32 MiB), the AI answers of
  `#ai` steps, the output of shell steps and of an external ingest, the outcome of each
  `#selfhost` URL, and per item its entry as built, its processing notes, the step that dropped
  it (`held` for an item held back for the next fetch) and a hash of its result. What `#strip` removed is not recorded: a replay runs the step
  again and lists it. **Never recorded:** media bytes, request headers, environments,
  a command's stderr, the API key or any secret; a feed URL's password, and one in a redirect's `Location`, is redacted.
- **Who records.** Only the scheduled cycles of `drr serve`, and only after the feed's commit,
  never waiting for the recorder: a full queue drops the capture and counts it, and so does a
  queue holding 256 MiB of bodies. A panic while a capture is written drops that capture and
  counts it; the next one is written. The CLI, MCP
  (stdio or HTTP), the reader's fetch button, previews and the `#digest` feeds
  record nothing.
- **Where it lives.** `traces.db` beside `drr.db`, in the data dir. It is disposable, but serve
  holds it open: to start over, stop serve, delete `traces.db` with its `traces.db-wal` and
  `traces.db-shm`, then start serve, which begins a new one. A file deleted while serve runs is
  written to until serve restarts, and its recordings are lost then. A file that is foreign, newer, not a database or
  corrupt is renamed `traces.db.broken-<unix>` and replaced, with a WARN. The writer also checks
  the file when serve starts (a quick check, since an open reads only its first pages) and again
  whenever a write finds it damaged while serve runs: it sets the file aside the same way and
  carries on with a fresh one, one WARN each time, and a reader (`drr trace ls`) that still holds
  the old file gets an error or its old rows, never a crash. Only the newest
  `traces.db.broken-*` set is kept; older ones are deleted at start and after each set-aside.
  Any other failure to open it (permissions, I/O) leaves serve running without the recorder, and
  a write that fails for another reason than damage (a full disk, a read-only file system) WARNs
  at the first failure, then at most once an hour with the count of failures since; a write that
  succeeds starts that over. It is not part of
  `drr.db`'s backup, check or vacuum.
- **Retention.** An item is kept 7 days, unless it is one of three kinds kept 30: a *sample*
  (each item is sampled with probability min(1, d / n), where d is the days that feed's
  recordings cover, its oldest fetch in the file to now, clamped to 1 to 7, and n its items in
  the last 7 days, this batch included: about 7 a week per feed, and a fresh file does not sample
  a whole first batch), a *note* (an item whose fetch had a fallback note, at most 3 per feed
  per UTC day) and a *keep* (`drr trace keep` or `drr_keep_traces`: the next N items of a feed).
  A keep outranks a note, a note a sample. Pruning runs daily.
- **Reference pages.** For a sampled item of a Summarize feed without a `#readability` that
  fetches its page (one with `source=content` fetches none) that was stored (not one dropped by `#filter` or otherwise left out), the writer also fetches the item's page once, in the background, with `#readability`'s client and limits,
  and keeps it next to the item when it is a page as `#readability` reads one (an HTML type, or
  no type, `text/plain` or `application/octet-stream` and a body that sniffs as HTML; of anything
  else only the status and type). It feeds the coverage report, which is made from the
  page and the stored article, and it answers a replay's fetch of that link.
- **Reading and replaying.** `drr trace ls` lists items, `show` one item's coverage and inputs
  (`--step N` its content after step N, with a diff), `replay` runs recordings through a
  candidate recipe, pipe or ingest, `keep` keeps a feed's next items, `export` writes a recording
  as JSON and `stats` prints the file's size, counts and the drops per day. MCP has the
  same: `drr_list_traces`, `drr_get_trace`, `drr_replay` (over HTTP it may only name a shell
  command the store already holds, like a preview) and `drr_keep_traces`, which is refused over
  HTTP. A replay makes no request and runs no command: an input the recording lacks ends that
  item as `not recorded: request <url>` (or the shell step, AI answer or ingest command); only
  `--ai live` reaches the API.
- **Replaying a candidate.** A replay's candidate maps field for field to the `drr_update_feed`
  that applies it, over the feed as it is now: a **pipe** alone is `{pipe}` (the feed keeps its
  recipe, and `#default` expands against it); a **recipe** alone is `{recipe}` (the feed keeps its
  own pipe over the new recipe, so on a feed whose own pipe leaves `#default` out it changes
  nothing); **both** are `{recipe, pipe}` (the pipe over that recipe, as given). A preview takes a
  URL, not a feed, so pass what the update keeps: the feed's recipe with a pipe, and the feed's own
  pipe, when it has one, with a recipe (both from `drr_overview`). A replay with a candidate
  resolves like that update, against the feed's current config (with none it replays the recorded
  pipe): a recording made before the feed's recipe or ingest changed is replayed through the
  current effective ingest and pipe, and when that ingest differs from the recorded one every item
  ends `not recorded: ingest …`, never answered with the old input. An empty field clears as the
  update does: `recipe: ""` is the default recipe, `pipe: []` clears the own pipe and `ingest: ""`
  the own ingest (on the CLI, an empty `-r`, `-p ""` or `-i ""`). A recording of a feed that no
  longer exists replays its recorded ingest unless the candidate names an ingest or a recipe. A
  candidate the update would refuse (a second `#strip` in the pipe) is refused up front with the
  update's message.

  Of a `#readability` step's parameters (`timeout`, `maxbody`, `ua`, `selector` and `source`),
  `ua` and `timeout` change its request, and a step with `source=content` makes none, so only
  the steps that fetch are paired: a step whose `ua` or `timeout` differ from the recorded run's
  step at the same position lists each page it reads as not recorded ("the page under other
  request settings: <url>") and claims no `same`; nor does an item whose AI answers came from the
  live engine. A larger `maxbody` is handled by its cut: a page whose fetch stopped at its
  `maxbody` (a `truncated` note) is recorded only that far, so a candidate that raises `maxbody`
  lists "the page past N bytes" as unrecorded; try that change with a live preview. `selector`
  only picks from the page. A sampled item's reference page answers a candidate's page fetch, so
  a `#readability` candidate replays against the page as it was; that page answers the item's
  link, not its redirect's last hop. A replay answered from a reference page does not compare a
  candidate `#readability`'s `ua` or `timeout` with the reference fetch's defaults. Per article,
  at most 20 unrecorded inputs are listed (`unrecorded_more` counts the rest); a replay lists at
  most 50 failed recordings (`failed_more`); and `stripped` shows the text of what `#strip`
  removed (at most 8 fragments, each cut to 300 characters).

- **Release check.** After installing a new binary, run `drr trace replay --all --since 7d`: it
  replays every recording through the new binary's own pipe and lists the items whose result
  changed. On the same binary it must list none; across a release, each one is a behaviour
  change to read before it reaches the feeds.

### 14. External tools

This section is optional: drr alone reads feeds, and its default recipe (`#sanitize`, `#minify`)
runs no other program. It is for a setup whose recipes shell out to two companion projects, which
drr does not need:

- [`webify`](https://github.com/gllera/webify) converts media, one static binary: video to
  H.264/AAC MP4, audio to AAC M4A and images to AVIF. drr runs it on each self-hosted asset as
  `--asset-process`.
- [`srr-toolbox`](https://github.com/gllera/srr-toolbox) holds Python ingest scripts for sources
  that are not feeds (a Telegram channel, a YouTube channel, an X account, a site's sitemap) and a
  few pipe steps, run with `uv`. Its `srr-` prefix is historical: it was the toolbox of srr, drr's
  predecessor, whose external command protocol drr kept.

Those scripts make their own requests, outside drr's SSRF guard (section 1). Scripts that copy
third-party HTML (a fetched page, an API's HTML body) pass its `#`-values through, and drr adopts
them until the script strips them (section 1).
`scripts/drr-update` installs and refreshes all three (`webify`, `uv` and the toolbox) under
`/opt/drr`, which is why the unit in section 2 puts `/opt/drr/bin` first on `PATH`.

```bash
sudo install -o root -g root -m 0755 scripts/drr-update /opt/drr/bin/drr-update
sudo /opt/drr/bin/drr-update   # uv, webify, toolbox, in that order
```

What lands where, all `root:root` and not writable by the `drr` user:

- `/opt/drr/bin/webify` and `/opt/drr/bin/uv`: the latest GitHub releases of `gllera/webify` and
  `astral-sh/uv`, checked (below) and installed atomically.
- `/opt/drr/toolbox`: a clone of `gllera/srr-toolbox` with its `.venv` built by `uv sync --locked`
  on the system Python.
- `/opt/drr/bin/<script>`: one absolute symlink per executable in the toolbox's `bin/`. A script
  the toolbox drops loses its link on the next run; a name that is a real file there (the `drr`
  binary) is never replaced, and links that point elsewhere are left alone.

**What `drr-update` verifies** (D197). It checks a release download before anything runs, and
replaces nothing on any failure:

- uv's published checksum (`<asset>.sha256`) is required: a missing file, or a mismatch, refuses
  the install.
- webify's is checked when its release publishes one. Today it publishes none, so the script
  installs it and prints `UNVERIFIED`; it verifies the day a checksum appears.
- The new binary must answer `--version` as the service user (`DRR_SERVICE_USER`, default `drr`),
  never as root, before it is installed.

The checksum comes from the same host as the download, so it catches a corrupt or swapped file,
not a compromised release.

The toolbox follows the default branch of `gllera/srr-toolbox`, fast-forwarded on each run. To
pin it, set `DRR_TOOLBOX_REF` to a tag or commit of the toolbox
(`sudo env DRR_TOOLBOX_REF=<tag> /opt/drr/bin/drr-update toolbox`): it is checked out detached, and
a ref the clone does not have fails the run. Unset, the next run follows the default branch again.

Re-run `sudo /opt/drr/bin/drr-update` (sudo's `secure_path` omits `/opt/drr/bin`) to update; a
run with nothing new changes nothing. Name components to update only those
(`sudo /opt/drr/bin/drr-update webify`). The `drr` binary is not among them: a
first install is section 2, and an upgrade is `scripts/drr-deploy`, section 8.

## Appendix: History

Notes on the one deployment drr was first built for, and on changes a new install never meets.
None of it is a step to follow.

**The srr import.** The first data dir was built from an srr store by `drr import srr` (spec §6),
and drr ran beside srr on one box, with fewer resources than srr (`CPUWeight=50`,
`DRR_ASSET_WORKERS=1`, its own cache dir) and with srr's login-session ingest (a Telegram client)
kept out of drr, through an omitted secret scope and `DRR_FETCH_EXCLUDE_TAG`, until srr was
retired. The importer went with srr
(D118): a new install starts empty and adds its feeds, or restores a configuration with
`drr store import`.

**Backups across D98.** Section 7's single `ReadWritePaths=/srv` entry is there because the backup
hard-links from `/srv/drr` into `/srv/drr-backup`, and with two entries every link fails with
EXDEV. Before D98 such a backup copied every asset silently; since D98 the failed link fails the
backup.

**Category opt-in** (D138). A store from before categorizing became opt-in runs one release of the
articles no source claims (section 9) on its first sorting round.

**The old digest generator** (D159). The toolbox script `drr-digest-gen`, which used to write the
digest outside drr as an RSS feed, is retired: with it go its sudoers rule, its systemd units and
the public directory it wrote. A failing digest now fires the `notify` hook (section 12,
"Failures"), which replaces the `drr-digest-failed.service` unit of the old script. An edition
stored before D167 has no "Mark the N articles of this digest read" action.

**Converting a feed that read the old digest.** If a feed subscribed to the generator's RSS, point
it at the new source; it keeps its past editions:

```bash
drr feed upd <id> -u 'digest:…' -i '#digest' --dedup-days <store default>
```

`--dedup-days` takes the default duplicate window again (`0`) if the old feed had its duplicate
window switched off (`-1`) for the generator. Convert after the old generator's last edition: the
feed's first fetch then marks that day as published (section 12, "The first fetch"), and the first
edition drr writes comes at the next `at`, over what arrived after that day's due instant. Remove
the generator's units and public directory when that edition has arrived. The feed's checkpoint
`digest-<feed id>` (section 12) is the cutover tool: the first fetch sets it for a conversion made
after the old generator's last edition, and you set it to cut over at another moment, once that
edition is out.

**`#readability selector=` before D182.** Before D182 only the children of each match were kept,
so a `p` group came out as bare text and a container's wrapper was dropped. Across the release
that keeps `selector=`'s elements whole, the release check (section 13) lists these as changed,
which are its changes, not regressions: every article of a feed with a `selector=`, except on a
feed whose pipe also runs `#ai`, where most are counted not replayable
(`not recorded: ai <transform>`), since the transform now reads another input, whose answer the
recording does not hold; and an article whose WordPress trailer `#untrack` now removes (the
Spanish forms, and a trailer of any form inside a wrapper, so on a feed with a container
`selector=` or the heuristic `#readability`, D180) or that `#strip` now strips because the short
text it leaves keeps media (D181).

**The feed doctor.** The feed doctor that came with `#strip` and the flight recorder (content
checks over stored articles, the weekly `#checkup` feed, the reader's page-error line and an
ask-first procedure over MCP) is parked: the tag `feed-doctor-full` holds it whole.
