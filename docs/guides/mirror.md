# The package mirror

A registry on the allowlist is a registry the org can write to, with anyone's account. In **mirror mode** an org takes its Go modules, npm packages, PyPI packages, crates, gems and toolchains from a mirror berth runs instead, so those registries and download hosts leave its allowlist. It is off unless you turn it on, per org.

```bash
berth fw mirror acme            # the mode, the mirror's state, and what firewall.txt still allows
berth fw mirror acme on         # saved; nothing restarts
berth restart acme              # applies it (stops the work running in the org)
berth fw mirror acme off        # the same, the other way
```

Turning it on takes effect at the org's next `up` or `restart`. The org needs an image that knows mirror mode, which is the one this berth ships.

## What it is

`berth-mirror` is one container per engine host, running `berth-egress`, a small program in its own image (released and signed like berth's own, [Releases](../releases.md)). It keeps what it downloaded in the `berth-mirror-cache` volume, up to 20 GB, and drops what was used longest ago.

berth attaches it to each mirror-mode org's network as `mirror.berth.internal`, port 8080, after the org's container starts, and detaches it before the network is removed. It publishes no port, it forwards no packets between networks, and it writes only its cache.

It reads, and nothing else:

| Path | From |
|---|---|
| `/go/…` | `proxy.golang.org`, and the checksum database `sum.golang.org` |
| `/npm/…` | `registry.npmjs.org`: package metadata and tarballs |
| `/pypi/…` | `pypi.org`'s index and project JSON, and the files on `files.pythonhosted.org` |
| `/crates/…` | `index.crates.io`, and the crate files on `static.crates.io` |
| `/rubygems/…` | `rubygems.org`: the index, gemspecs, gems, and a gem's list of versions |
| `/nodejs/…`, `/nodejs-unofficial/…` | `nodejs.org/dist` and `unofficial-builds.nodejs.org` (the musl builds) |
| `/godl/…` | `dl.google.com/go` |
| `/rust/…` | `static.rust-lang.org`: toolchains and rustup |
| `/ruby/…` | `cache.ruby-lang.org/pub/ruby`: Ruby's source releases |
| `/github/…` | the release files of `astral-sh/python-build-standalone`, `astral-sh/uv`, `jdx/ruby` and `oven-sh/bun` on GitHub, and of no other repo |
| `/mise-versions/…` | `mise-versions.jdx.dev`: mise's version and release lists |
| `/sigstore-tuf/…` | `tuf-repo-cdn.sigstore.dev`: the signed keys mise checks attestations with |

Only `GET` and `HEAD` are answered. It takes no upload, no login and no search, and sends on nothing of a request but the path it has checked, and the page number of a release list. It follows a redirect only within those places (and the bucket the Go proxy keeps modules in, and the hosts GitHub serves release files from).

Go modules are checked against the checksum database, and PyPI files against the hash in their address, before anyone else gets them. Everything else is checked by the client that asked, as it is without the mirror: npm and cargo against the lockfile and index, mise and rustup against their checksums, signatures and attestations. No org can write to the cache.

## Inside the org

The host writes the mirror's address to `/config/mirror`, and every shell, every `berth claude`, `run` and `exec`, and what the container starts get these, unless the org set them itself:

| Client | Variables |
|---|---|
| Go | `GOPROXY=http://mirror.berth.internal:8080/go`, with no `,direct`. `GOSUMDB` is unchanged: the database is asked through the mirror |
| npm | `npm_config_registry`, `npm_config_audit=false` |
| pnpm | `PNPM_CONFIG_REGISTRY` |
| Yarn 2 and later | `YARN_NPM_REGISTRY_SERVER`, `YARN_UNSAFE_HTTP_WHITELIST` |
| corepack | `COREPACK_NPM_REGISTRY` |
| Bun | `BUN_CONFIG_REGISTRY` |
| pip | `PIP_INDEX_URL`, `PIP_TRUSTED_HOST` |
| uv | `UV_PROXY_INDEX` and its settings, with `UV_PREVIEW_FEATURES=proxy-index` |
| Bundler | `BUNDLE_MIRROR__RUBYGEMS__ORG`, `BUNDLE_MIRROR__INDEX__RUBYGEMS__ORG` |
| gem | `GEMRC=/etc/claude-env/gemrc`, a file that names the mirror as the source |
| mise | `MISE_URL_REPLACEMENTS` |
| rustup | `RUSTUP_DIST_SERVER`, `RUSTUP_UPDATE_ROOT` |
| node-gyp | `NODEJS_ORG_MIRROR` |

cargo can only be told in a file: the container gets `/.cargo/config.toml`, which replaces the crates.io source with the mirror's. It is above every working directory, so a project's own `.cargo/config.toml` wins.

A process started with `docker exec` by hand, or by a program with its own clean environment, can source `/usr/local/lib/claude-env/mirror-env.sh`.

## The allowlist

For an org in mirror mode, berth's own lists leave the mirrored places out:

- `registry.npmjs.org` is no longer always allowed.
- `@node`, `@python`, `@ruby` and `@rust` allow the mirror alone, and `@go` the mirror and `go.dev`.
- `@mise` no longer allows `mise-versions.jdx.dev`, `tuf-repo-cdn.sigstore.dev`, `nodejs.org`, `dl.google.com`, `static.rust-lang.org` or `sh.rustup.rs`. It keeps the rest: GitHub, for one, and what a build from source downloads for itself.

The mirror's own name is always allowed, so `mise install` needs no preset.

What `firewall.txt` names itself stays allowed: berth doesn't edit your lines. `berth fw mirror acme` lists the ones that still reach a mirrored registry, with the command that removes them.

A [narrow list](firewall.md#narrowing-for-a-while) is only what it names: add `mirror.berth.internal`, or a preset that has it, if the run installs packages. So is a [held narrowing](firewall.md#held-narrowings).

## When the mirror is down

Installs fail, with an error that names `mirror.berth.internal`. Nothing falls back to the registry.

- An `up` or `restart` of a mirror-mode org starts the mirror first. If it can't, the command fails and the org isn't restarted.
- The container is `--restart always`, so it comes back with the engine. `docker logs berth-mirror` has every refusal and every download that failed.
- A newer berth replaces the mirror at the next mirror-mode `up` or `restart`, and puts it back on every org's network. No other org is restarted: each points its clients at what a newer mirror serves, and trims its allowlist, when it is next restarted itself.
- `docker rm -f berth-mirror` removes it; the next `up` or `restart` makes it again. `docker volume rm berth-mirror-cache` then empties the cache.

## Lockfiles

Lockfiles stay as the public registries would write them, so they work outside the org: `go.sum`, `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `bun.lock`, `uv.lock`, `Cargo.lock`, `Gemfile.lock`, `mise.lock`, and the `packageManager` corepack writes into `package.json`.

## Yarn 1

Yarn 1 isn't served: it records the address of each tarball in `yarn.lock` and fetches exactly that, so through the mirror a `yarn.lock` could neither be installed from nor stay as it was. The mirror answers its lookups with `registry.yarnpkg.com`'s addresses, so what it writes is what it would write without the mirror, and its downloads fail until the org allows that host:

```bash
berth fw allow acme registry.yarnpkg.com
```

The registry can then be written to by someone with their own account, as outside mirror mode, and `npm` shares its addresses. Moving the project to Yarn 4 or pnpm avoids it.

## Limits

- **Go module hosts.** The Go proxy fetches any host a module path names, so the mirror takes a fixed list: the large forges and the well-known module domains. A module from another host is refused with a message naming that host.
- **A repo that sets `GOPROXY`** (in its `mise.toml`, for one) overrides the mirror, and then fails, since the registry isn't allowed. Private modules still need `GOPRIVATE` and a registered repo.
- **uv** needs 0.13.13 or later. An older one ignores the variables, and fails against `pypi.org`.
- **A project's own default registry** for npm, Yarn, Bun or pip is overridden by the variables. Scoped registries are not.
- **mise's own `url_replacements`**, in a mise config file, are replaced by `MISE_URL_REPLACEMENTS`. To keep them, set that variable for the org with both.
- **Only mise, rustup and node-gyp are pointed at the download hosts.** Anything else that fetches from one of them (a mise plugin's own script, `curl`) needs the host allowed: `berth fw allow acme dl.google.com`.
- **Builds from source** (`ruby.compile`, `python.compile`) download through `ruby-build` and `python-build`, which don't use the mirror: `@mise` still allows their hosts.
- **`npm audit`** is off: it sends data, which the mirror refuses.
- **Private registries** aren't mirrored: allow their hosts.
- **Container images** are not mirrored.
- **Apple's container** can't attach the mirror to an org's network, so mirror mode is refused there.
- **Tested on Docker.** Podman takes the same commands, but mirror mode isn't tested on it.
- **Handing an org back to ccenv** (`berth handback`) leaves the mirror on its network until you disconnect it; `handback` prints the command.
- The mirror is shared by the host's orgs: each gets public packages only, and can't put anything into another's. An org can tell from timing that another has downloaded a package.
