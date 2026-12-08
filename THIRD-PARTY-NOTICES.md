# Third-party notices

drr is under the MIT licence ([`LICENSE`](LICENSE)). It also carries, or is built from, software
under other licences.

## In the source tree

- **Feather icons** (MIT, © 2013-2023 Cole Bemis): the four glyphs of the reader's icon
  sprite in `frontend/src/index.html` and the chevron of their selects in
  `frontend/src/manage.css`. The licence text is
  [`licenses/feather-icons.txt`](licenses/feather-icons.txt).
- **libyaml / yaml.v3 scanner** (MIT, © 2006-2011 Kirill Simonov): the scalar reader in
  `frontend/src/js/manage/config-scalar.ts` is ported from yaml.v3's scanner, itself a port of
  libyaml. The licence text is [`licenses/libyaml.txt`](licenses/libyaml.txt).

The reader has no other runtime dependency: its bundle carries no npm code.

## In the binaries

A `drr` binary links the Go runtime and standard library and the Go modules named in
`backend/go.mod`, each under its own licence (mostly MIT, BSD and Apache-2.0).
`make release-bins` writes their texts, with Feather's and libyaml's, to
`dist/drr-THIRD-PARTY-NOTICES.txt` (`scripts/third-party-notices.sh`), and a release publishes that
file beside the binaries: distribute it with any binary you pass on.

The texts are read from each module as its version ships them. One module version ships none,
because its licence file was added upstream after the tag: `github.com/alecthomas/kong-yaml`
v0.2.0, whose text (MIT, from the upstream repository) is kept under `licenses/modules/`. A new
dependency without a licence text fails that build.
