# The package mirror

A registry on the allowlist is a registry the org can write to, with anyone's account. In **mirror mode** an org takes its Go modules, npm packages and PyPI packages from a mirror berth runs instead, so those registries leave its allowlist. It is off unless you turn it on, per org.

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
| `/pypi/…` | `pypi.org`'s index, and the files on `files.pythonhosted.org` |

Only `GET` and `HEAD` are answered. It takes no upload, no login and no search, and sends on nothing of a request but the path it has checked. It follows a redirect only within those registries (and the bucket the Go proxy keeps modules in).

Go modules are checked against the checksum database, and PyPI files against the hash in their address, before anyone else gets them. The package clients check npm tarballs against the lockfile.

## Inside the org

The host writes the mirror's address to `/config/mirror`, and every shell, every `berth claude`, `run` and `exec`, and what the container starts get these, unless the org set them itself:

| Client | Variables |
|---|---|
| Go | `GOPROXY=http://mirror.berth.internal:8080/go`, with no `,direct`. `GOSUMDB` is unchanged: the database is asked through the mirror |
| npm | `npm_config_registry`, `npm_config_audit=false` |
| pnpm, yarn, corepack, bun | `PNPM_CONFIG_REGISTRY`, `YARN_NPM_REGISTRY_SERVER`, `YARN_UNSAFE_HTTP_WHITELIST`, `COREPACK_NPM_REGISTRY`, `BUN_CONFIG_REGISTRY` |
| pip | `PIP_INDEX_URL`, `PIP_TRUSTED_HOST` |
| uv | `UV_PROXY_INDEX` and its settings, with `UV_PREVIEW_FEATURES=proxy-index` |

A process started with `docker exec` by hand, or by a program with its own clean environment, can source `/usr/local/lib/claude-env/mirror-env.sh`.

## The allowlist

For an org in mirror mode, berth's own lists leave the mirrored registries out: `registry.npmjs.org` is no longer always allowed, and `@node`, `@python` and `@go` allow the mirror in their place (they keep `nodejs.org` and `go.dev`, where toolchains come from).

What `firewall.txt` names itself stays allowed: berth doesn't edit your lines. `berth fw mirror acme` lists the ones that still reach a mirrored registry, with the command that removes them.

A [narrow list](firewall.md#narrowing-for-a-while) is only what it names: add `mirror.berth.internal`, or a preset that has it, if the run installs packages.

## When the mirror is down

Installs fail, with an error that names `mirror.berth.internal`. Nothing falls back to the registry.

- An `up` or `restart` of a mirror-mode org starts the mirror first. If it can't, the command fails and the org isn't restarted.
- The container is `--restart always`, so it comes back with the engine. `docker logs berth-mirror` has every refusal and every download that failed.
- A newer berth replaces the mirror at the next mirror-mode `up` or `restart`, and puts it back on every org's network. No other org is restarted.
- `docker rm -f berth-mirror` removes it; the next `up` or `restart` makes it again. `docker volume rm berth-mirror-cache` then empties the cache.

## Lockfiles

Lockfiles stay as the public registries would write them for Go (`go.sum`), npm (`package-lock.json`), pnpm, yarn 2 and later, and uv (`uv.lock`). So they work outside the org.

## Limits

- **Go module hosts.** The Go proxy fetches any host a module path names, so the mirror takes a list: the large forges and the well-known module domains. Another one is refused with a message naming the setting; add it in `config.yaml` on the host, then restart a mirror-mode org:

  ```yaml
  mirror_go_hosts: [go.example.com]
  ```

- **A repo that sets `GOPROXY`** (in its `mise.toml`, for one) overrides the mirror, and then fails, since the registry isn't allowed. Private modules still need `GOPRIVATE` and a registered repo.
- **uv** needs 0.13.13 or later. An older one ignores the variables, and fails against `pypi.org`.
- **yarn 1** fetches what an existing `yarn.lock` names straight from `registry.yarnpkg.com`, whatever its registry setting, so those installs fail. New entries, in yarn 1 and bun, record the mirror's address.
- **A project's own default registry** for npm or pip is overridden by the variables. npm's scoped registries are not.
- **`npm audit`** is off: it sends data, which the mirror refuses.
- **Not mirrored yet:** crates, rubygems, and toolchain downloads by mise. Its `pipx:` backend asks `pypi.org` directly. Container images are not mirrored.
- **Apple's container** can't attach the mirror to an org's network, so mirror mode is refused there.
- **Tested on Docker.** Podman takes the same commands, but mirror mode isn't tested on it.
- **Handing an org back to ccenv** (`berth handback`) leaves the mirror on its network until you disconnect it; `handback` prints the command.
- The mirror is shared by the host's orgs: each gets public packages only, and can't put anything into another's. An org can tell from timing that another has downloaded a package.
