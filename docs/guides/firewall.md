# The firewall

Each org's egress is **default-deny**. GitHub, npm and the model provider (Anthropic, [unless you pick another](#the-model-provider)) are always allowed; anything else must be in the org's
allowlist, `config/firewall.txt`. Changes apply to the running container at once, with no restart.

```bash
berth fw show acme                          # the allowlist, and the live status (on, and how many networks)
berth fw allow acme @python pypi.org        # presets, domains, IPs, CIDRs, or URLs (the host is taken)
berth fw allow acme https://sentry.example.com/api
berth fw deny acme pypi.org                 # take an entry out
berth fw test acme pypi.org example.com     # can the org reach them now?
berth fw presets acme                       # the presets and what each allows
berth fw off acme                           # full access, until: berth fw on acme
berth fw edit acme                          # edit firewall.txt in $EDITOR, then apply
berth fw reload acme                        # re-apply (a host's addresses changed)
berth fw narrow acme @provider pypi.org     # for a while, only the model provider and this
berth fw unnarrow acme                      # back to the allowlist
berth fw mirror acme on                     # packages from berth's mirror, from the next restart
```

## Presets

`@mise @python @node @go @rust @ruby @docker @gitlab @bitbucket @aws @gcp @azure @debian`

New orgs start with `@mise @python @go @rust @ruby`, which cover toolchain downloads and the usual package registries.

In [mirror mode](mirror.md) an org takes packages (Go modules, npm, PyPI, crates, gems) and the toolchains mise installs from berth's mirror: npm's registry is no longer always allowed, `@node`, `@python`, `@ruby` and `@rust` allow the mirror in place of their hosts, and `@go` and `@mise` drop the ones the mirror serves.

## When something is blocked

Claude is told about the firewall. When it hits a blocked host, it tells you the `berth fw allow <org> …` command to
run. If a site still fails after you allow it:

- **Dependencies:** it may depend on other hosts (a CDN, an auth domain). `berth fw test acme <host>` shows what
  answers.
- **Changed addresses:** its addresses may have changed since the last resolve. `berth fw reload acme` re-resolves now
  (it happens every 5 minutes anyway).
- **Guessing the host:** `berth fw off acme`, try it, then `berth fw on acme`. That tells you whether the firewall is
  the problem, then close it again.

## Domains and wildcards

A domain allows that name **and every name under it**: `example.com` also allows `api.example.com`. `*.example.com`
means the same thing. The firewall matches whole labels only, so a `*` anywhere else is refused:

```console
$ berth fw allow acme 'web-git-*.example.app'
berth: 'web-git-*.example.app': a wildcard only works as a leading '*.' (the firewall can't match part of a label). List each host, or allow the whole domain, like '*.example.com'
```

For hosts like preview deployments, either list each one, or allow the domain above them, knowing that it allows
every name under it (`*.vercel.app` is every Vercel app).

`berth fw allow` also refuses anything else the firewall can't use: an IPv6 address, a host with a port, a name with
other characters. Nothing is written when an entry is refused.

## The file

One entry per line: `mode on|off`, a domain, an IPv4 address or range, an `@preset`, or a `provider` line. Lines
starting with `#` are comments. `/config` is mounted read-only, so nothing inside the container can change it.

An entry the firewall can't use (written by `berth fw edit acme`, or by an older berth) is **skipped**, and the
rest of the list applies. berth says so each time the list is applied, and ends with exit code 3:

```console
$ berth fw reload acme
firewall: skipping 'web-git-*.example.app': a wildcard only works as a leading '*.' (list each host, or allow the whole domain, like '*.example.com')
firewall: ON (187 allowlisted networks)
firewall: WARNING skipped (see above): web-git-*.example.app. Remove each with: berth fw deny acme '<entry>'
```

`berth fw show acme` then shows `live: on 187 (1 skipped)`. At a container start, the same lines are in `berth logs acme`.

## DNS

Names resolve through a resolver inside the container (dnsmasq), and only it may ask the one Docker gave the container.
It forwards a name only when the allowlist has it, or a domain above it, and adds each answer to the allowlist as it
goes. Every other name is **refused** inside the container, so a lookup of an unlisted name can't carry data out; DNS
to any other resolver is refused too. A program sees a refused name as one that doesn't resolve
(`Could not resolve host`, `Temporary failure in name resolution`).

- **The name has to be listed**, even when its address is already allowed. If you allow an address or a range
  (`10.20.0.0/16`), also allow the names you use in it (`db.corp.internal`). The same goes for a name that only shares
  GitHub's addresses: GitHub's own (`github.com`, `githubusercontent.com` and what is under them) are allowed, but
  `ghcr.io` (in `@docker`) or a `github.io` site has to be listed.
- **Refused lookups** are logged in the container, readable by root only:
  `docker exec claude-acme /bin/cat /var/log/berth/dns-refused.log` on the host. Name the program by its full path
  whenever you run one as root in an org's container: the image's `PATH` starts with folders the session writes to.
- **A listed domain covers every name under it**, so those lookups reach that domain's nameservers, and can carry
  data to them.
- With `berth fw off acme`, every name resolves.

Each time the list is applied, berth checks that a lookup still gets an answer: it asks a few times, the last
one over TCP, since one lost packet isn't an outage. If none is answered, it says so
(`firewall: WARNING DNS isn't answering …`), the status reads `on 187 (DNS not answering)`, and the command ends with
exit code 3. While DNS is down, the addresses already allowed stay allowed
([Troubleshooting](../troubleshooting.md#nothing-resolves)). If dnsmasq itself can't run, nothing resolves until it
does: berth doesn't go around it.

## The host and the org's network

The org's own bridge network is not open. The bridge gateway, which is the host, and any other container on that
network are blocked like any other address. Replies to what comes in (SSH, the browser terminal) still go out.

To reach a service on the host from an org, allow the address it listens on, and the name if you use one:

```bash
docker network inspect claude-acme_default --format '{{(index .IPAM.Config 0).Gateway}}'   # the gateway
berth fw allow acme 172.18.0.1
```

The address is the bridge's, and it can change when the network is made again (`berth down`, then `up`). On a
registered host the [host guard](../hosts.md#the-host-guard) still blocks the host, whatever the allowlist says.

## The model provider

Anthropic's endpoints are allowed unless the file has a `provider` line. With one, that provider's endpoints replace
Anthropic's; GitHub and npm stay. `berth org create --profile` writes the line ([Profiles](profiles.md)); you can also
add it with `berth fw edit acme`.

`sentry.io` and `statsig.com` are not always allowed, because they take writes from anyone, with no account; Claude
Code's error reporting is turned off in the image instead. GitHub and npm still take writes from anyone who has an
account of their own.

| Line | Allowed |
|---|---|
| `provider anthropic` (the default) | `api.anthropic.com`, `claude.ai`, `claude.com` and the other Claude Code endpoints |
| `provider bedrock <region>` | `bedrock-runtime.<region>.amazonaws.com`, `bedrock.<region>.amazonaws.com`, `sts.<region>.amazonaws.com`, `sts.amazonaws.com` |
| `provider vertex <region>` | `<region>-aiplatform.googleapis.com`, `aiplatform.googleapis.com`, `oauth2.googleapis.com`, `www.googleapis.com` |
| `provider openrouter` | `openrouter.ai` |

A line with an unknown provider, or without the region Bedrock and Vertex need, is reported by `berth fw reload acme`,
and Anthropic's endpoints stay.

## Narrowing for a while

`berth fw <org> narrow <entries>` puts a temporary list in place of the allowlist, for a run that must not reach everything the org usually can. It takes what `fw allow` takes: domains, IPv4 addresses and ranges, URLs (the host is taken) and `@presets`, and `@provider`, the model provider's hosts.

```console
$ berth fw narrow acme @provider proxy.golang.org
firewall: NARROWED (14 allowlisted networks): only @provider proxy.golang.org; firewall.txt is ignored until: berth fw unnarrow acme
$ berth fw show acme
…
live: on 14 narrowed
NARROWED: only these are allowed (@provider is anthropic), and the list above is ignored, until: berth fw unnarrow acme
  @provider
  proxy.golang.org
$ berth fw unnarrow acme
```

While an org is narrowed:

- **Only the list is allowed.** GitHub, npm and the model provider are **not** allowed unless an entry names them. Some presets do (`@mise` includes `github.com`). `@provider` is the model provider's hosts, all of them ([The model provider](#the-model-provider)): the provider `firewall.txt` named when the list was set, whatever it names later. A run whose model calls go elsewhere (a gateway outside the container) can leave it out. `@provider` is for `narrow` alone: in `firewall.txt` the provider is always allowed.
- **DNS follows.** Only those names are forwarded; every other lookup is refused.
- **Open connections are cut.** A connection the container already has to anywhere else stops working, and a new packet on it is answered with a reset. Connections into the container (SSH, the browser terminal) keep working.
- **It holds for the whole container,** people's sessions included.
- **Nothing inside `firewall.txt` widens it.** `fw allow`, `fw off` and `fw edit` still write the file, and it applies again once the list is cleared. `fw reload` and the 5-minute refresh keep the list.
- **It stays until `fw unnarrow`, or until the container is recreated** (`up`, `restart`, or `down` then `up`). It survives a restart of the container, and whoever set it going away. The list is root's, in the container, so nothing running as `node` can change it.
- **A list that can't be read allows nothing,** until `fw narrow` sets it again or `fw unnarrow` clears it.

`narrow` succeeds only when the container says the list is in force (`fw show` says `A NARROW OR UNNARROW DID NOT FINISH` when either was cut short: the rules in force may not match the list, and `fw reload` applies it), so a program that runs something behind it must not run it when `narrow` fails. It needs the org running. An org whose container was created by a berth from before `narrow` can't be narrowed until it is restarted, and `narrow` says so.

Through the [API](../api.md), both need the `admin` scope, and no MCP server offers them: the list is the caller's to choose, so it can add a host as well as take hosts away. A caller with the `restart` scope can recreate a container, which drops its list.

Like the allowlist, a narrow list allows addresses. A listed name on a shared address (a CDN) lets through whatever else answers there to a program that connects by address. With `@provider`, the provider's own hosts are reachable with any account's key.

## On a registered host

The [host guard](../hosts.md#the-host-guard) adds a host-level layer beneath the org's firewall. Org containers can't
reach the host's own services or cloud metadata (`169.254.169.254`), whatever the allowlist says.
