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
berth fw asks acme                          # what was refused or asked for, waiting for you
berth fw answer acme <id> once              # or: always, deny
berth fw edit acme                          # edit firewall.txt in $EDITOR, then apply
berth fw reload acme                        # re-apply (a host's addresses changed)
berth fw narrow acme @provider pypi.org     # for a while, only the model provider and this
berth fw unnarrow acme                      # back to the allowlist (lifts a held narrowing too)
berth fw mirror acme on                     # packages from berth's mirror, from the next restart
```

## Presets

`@mise @python @node @go @rust @ruby @docker @gitlab @bitbucket @aws @gcp @azure @debian`

New orgs start with `@mise @python @go @rust @ruby`, which cover toolchain downloads and the usual package registries.

In [mirror mode](mirror.md) an org takes packages (Go modules, npm, PyPI, crates, gems) and the toolchains mise installs from berth's mirror: npm's registry is no longer always allowed, `@node`, `@python`, `@ruby` and `@rust` allow the mirror in place of their hosts, and `@go` and `@mise` drop the ones the mirror serves.

## When something is blocked

The request fails at once, what was refused is recorded, and you are [asked](#asks). Claude is told: it says what it couldn't reach and carries on with what doesn't need it. If a site still fails after you allow it:

- **Dependencies:** it may depend on other hosts (a CDN, an auth domain). `berth fw test acme <host>` shows what
  answers.
- **Changed addresses:** its addresses may have changed since the last resolve. `berth fw reload acme` re-resolves now
  (it happens every 5 minutes anyway).
- **Guessing the host:** `berth fw off acme`, try it, then `berth fw on acme`. That tells you whether the firewall is
  the problem, then close it again.

## Asks

Blocking doesn't depend on anyone answering, and nothing times out into "allow". What the firewall refuses becomes an **ask**, and an ask waits until you answer it.

```console
$ berth fw asks acme
3f1c9a2b7d10  files.example.com  (refused 4x, last 2026-12-16T14:02:11Z)
8b02e6c4a915  203.0.113.7:5432  (refused 1x, last 2026-12-16T14:01:40Z)
              ! a bare address: berth can't tell whose it is
24763926cbd4  api.example.net  (requested 1x, last 2026-12-16T13:58:02Z)
answer with: berth fw acme answer <id> once|always|deny (allowing a name allows every name under it)
$ berth fw answer acme 3f1c9a2b7d10 once
allowed once: files.example.com, until 15:02 UTC (dropped at the next refresh, within 5 minutes of that)
```

| Answer | What it does |
|---|---|
| `once` | Allows it for an hour (`config/firewall.once`). The first apply after that (the 5-minute refresh at the latest) takes it out and cuts the connections it let through |
| `always` | Adds it to `firewall.txt`, as `fw allow` does |
| `deny` | Keeps it blocked and never asks again (`config/firewall.deny`). `fw allow` of the same entry takes the denial back |

A refusal of something that isn't one host, such as a lookup of `co.uk` or `compute.amazonaws.com` (a public or shared domain, as [below](#who-may-widen-the-firewall)), is still listed so that you see it, with the flag `owner-only` and `deny` as its only answer: `once` and `always` are refused for it. To allow such a domain, add it yourself with `berth fw allow`.

`berth fw show acme` says how many asks wait, the [dashboard](web.md) lists them on the org's Firewall tab with the three answers, and the [API](../api.md#asks) has them as documents and as an event stream. In the container, `berth-asks` shows what was refused and what became of it, and a Claude Code hook tells the session `host X refused, owner asked` right after the tool call that hit it.

**What is recorded.** Refused lookups (the name), `CONNECT`s the [egress proxy](#the-egress-proxy) refused (the host and port), and refused connections made by address (the address and port). A record holds only what was measured: the host, the port, how often and when. No text from the program that tried, and only a plain hostname or IPv4 address. Which process or session tried is not recorded: by the time anything could ask, the socket is gone. A name the program chose can still carry data to *you*, and allowing it would carry it to whoever runs that domain, so look at the flags an ask comes with (a name that looks like it encodes data, one nearly the same as a common registry, a host anyone can receive data on, punycode, a private or public-resolver address).

**Limits.** 100 hosts are kept at once and 20 new ones are taken a minute; a full list makes room only by dropping one unseen for an hour. `fw asks` shows five, the newest first (`--all` for the rest). What is past a limit stays blocked and is counted. IPv6 addresses aren't recorded (IPv6 egress is dropped).

**Nothing is asked** while the firewall is off or [narrowed](#narrowing-for-a-while).

**When the recorder isn't there**, blocks hold exactly as before and `fw show` and `fw asks` say `asks are not recorded`. That is the case for a container made by a berth from before asks, until it is restarted; `once` is refused there too, since its firewall wouldn't read it.

## Who may widen the firewall

Widening is the owner's. You are the owner on the host's command line, through the API's socket, and with an `admin` token. Everyone else (every MCP server, and a `write` or `restart` token) may only ask:

- `fw allow` of something not already listed, and `fw off`, change nothing. They file an ask, answer `NOT changed: …` with an error (`refused`, 403), and appear in the audit log as `asked`. At most ten requests wait per org, and a denied entry can't be asked for again.
- An ask is for one host: an exact name or a single address, as the recorder names what it refused. A wildcard (`*.example.com`), a preset (`@node`), a range (`203.0.113.0/24`), or a public or shared domain (`com`, `co.uk`, `github.io`, `amazonaws.com`: the [Public Suffix List](https://publicsuffix.org), and the parents of domains anyone can run a host under) is refused and nothing is filed, not even the request's other entries; the owner adds those directly with `berth fw allow`. An allowed name still covers the names under it ([Domains and wildcards](#domains-and-wildcards)), so look at what an ask names before answering `always`.
- `fw deny` and `fw on` still work: they only narrow. A `deny` of the `provider` or `mode` line is refused, since removing one can widen.
- A [held narrowing](#held-narrowings) can be set and lifted with the `write` scope: it takes only what the allowlist has.
- `fw answer`, `fw edit`, `fw narrow` and `fw unnarrow` are refused. No MCP server has a tool for them.

This doesn't cover what recreates a container from other settings: a caller with the `restart` scope (or `berth mcp --allow-restarts`) can restore a backup whose `firewall.txt` is wider, and `org create` with a profile writes the profile's entries.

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
[Asks](#asks) keep three more files beside it: `firewall.once` (`<expiry> <entry>`), `firewall.deny` (one entry per line) and `firewall.requests` (`<time> <entry>`). A [held narrowing](#held-narrowings) is `firewall.held`; berth writes it, so change it only through the API or `fw unnarrow`.

An entry the firewall can't use (written by `berth fw edit acme`, or by an older berth) is **skipped**, and the
rest of the list applies. berth says so each time the list is applied, and ends with exit code 3:

```console
$ berth fw reload acme
firewall: skipping 'web-git-*.example.app': a wildcard only works as a leading '*.' (list each host, or allow the whole domain, like '*.example.com')
firewall: ON (187 allowlisted networks)
firewall: WARNING skipped (see above): web-git-*.example.app. Remove each with: berth fw deny acme '<entry>'
```

`berth fw show acme` then shows `live: on 187 (1 skipped)`. At a container start, the same lines are in `berth logs acme`.

## The egress proxy

A session reaches a listed name through a proxy inside the container, and only through it. The proxy runs as its own user (`berth-proxy`) and listens on `127.0.0.1:3128`. The shell and every `docker exec` get `HTTPS_PROXY`, and Node's own `fetch` is told to use it (`NODE_USE_ENV_PROXY=1`), so `npm`, `pip`, `go`, `cargo`, `git` over HTTPS, `curl` and Claude Code need nothing set up. **This changes what the firewall protects**: before, the allowlist held the addresses a name resolved to and any program could connect to them, so a listed name that shared an address (a CDN, a cloud load balancer) opened every other name behind it. Now the rules let only the proxy connect to those addresses, and the proxy decides by name. Root (for the git guard) may connect only to GitHub's published ranges, on TCP 22 (SSH) and 443 (HTTPS), and to what `github.com` resolves to on TCP 22 alone (GitHub often refuses to give out its ranges, and the git guard's SSH must not depend on that), and the same when `gitlab.com` or `bitbucket.org` is listed (`@gitlab`, `@bitbucket`) (the resolver adds the addresses of the names under each too, which are GitHub's, GitLab's and Bitbucket's own). Each only while the allowlist (or the narrow list) has those addresses too: not to any other listed name's addresses, and not to another port. berth's own fetch of GitHub's ranges (`api.github.com/meta`) goes through the proxy like a session's request. Git over SSH to any other host has no route.

- **What the proxy allows** is what the rules allowed: the allowlist (or the [narrow list](#narrowing-for-a-while)), what an owner allowed once and until when, and not a host the owner answered `deny` for (`berth fw answer <id> deny`, which writes `firewall.deny`): that host exactly, not the names under it, whatever else allows it. `mode off` lets everything through it, denied hosts included, as before.
- **It doesn't open the traffic.** A `CONNECT` is a tunnel, and the proxy never sees what is inside: no token, no body. It checks the one thing it can read, the server name in the TLS hello, and refuses the tunnel unless that name is the host the program asked for. A tunnel with another name, with no name, or that hides it (Encrypted Client Hello), is refused, and so is anything that isn't TLS. Any hello that carries an Encrypted Client Hello extension is refused, even when its server name is the host asked for: that includes the placeholder ("GREASE") one Chromium- and Firefox-based clients send by default, so a browser (Playwright's Chromium, for one) pointed at the proxy is refused for every HTTPS site. Each such refusal is in the requests log with reason `ech`. It is not an ask: the host is allowed already, so allowing it can't help, and `berth-asks` doesn't show it. Letting a GREASE hello through is a possible follow-up; for now the proxy fails closed. That check stops a tunnel whose server name isn't the host asked for. It can't stop a program that sends the right server name and then a different HTTP `Host` header inside TLS, which some CDNs still route by (domain fronting): the proxy never sees inside the tunnel. The proxy resolves and dials the name itself, and refuses a name that points at a private or reserved address (the container's own network, the host, link-local, `10.0.0.0/8` and the like), unless you listed that address too. Such a refusal is an [ask](#asks) for the address, naming the listed host it was refused for (`! what registry.corp.example resolves to`): answer it, or list the address with `berth fw allow`.
- **A program that ignores the proxy has no route.** Java and other programs that don't read `HTTPS_PROXY`, plain `http://` to a listed name, and protocols other than HTTPS and root's SSH (to GitHub, and to a listed GitLab or Bitbucket) fail at once, like any blocked host. Give such a program the proxy (`-Dhttps.proxyHost=127.0.0.1 -Dhttps.proxyPort=3128`) or use HTTPS. Addresses you listed (`172.18.0.1`, `10.20.0.0/16`) and the [package mirror](mirror.md) are reached directly, so `http://` to them works.
- **It fails closed.** If the proxy stops, nothing leaves the container by name until it is running again: berth checks it every few seconds and starts it again. While it is down, `berth fw show` says `live: on 187 (egress proxy down)`, and `berth-asks` says so in the container.
- **A session can't reach the proxy's user, its policy or its logs.** The policy (`/run/berth-egress.policy`) is root's and read-only to everyone else, the proxy's folder under `/var/log` is its own and root's alone, and a session can't signal the proxy or change its rules.
- **Every request is logged** in that folder (root only, read with `docker exec claude-acme /bin/cat /var/log/berth-egress/requests.log`): time, host, port, what was decided and why. Never what was sent. A refused `CONNECT` also feeds [the asks](#asks), as a refused lookup does.

Limits to know: a different `Host` header inside the tunnel can't be seen (above). Plain DNS lookups are still answered by the container's own resolver only for listed names, so a name can't be carried out in a lookup.

An org that is not recreated keeps the old rules and the old address-based allowlist until its container is recreated onto an image that has the proxy.

## DNS

Names resolve through a resolver inside the container (dnsmasq), and only it may ask the one Docker gave the container.
It forwards a name only when the allowlist has it, or a domain above it, and adds each answer to the allowlist as it
goes. Every other name is **refused** inside the container, so a lookup of an unlisted name can't carry data out; DNS
to any other resolver is refused too. A program sees a refused name as one that doesn't resolve
(`Could not resolve host`, `Temporary failure in name resolution`).

- **The name has to be listed**, even when its address is already allowed (the [proxy](#the-egress-proxy) decides by name). If you allow an address or a range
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
- **Nothing inside `firewall.txt` widens it.** The owner's `fw allow`, `fw off` and `fw edit` still write the file, and it applies again once the list is cleared. `fw reload` and the 5-minute refresh keep the list.
- **It stays until `fw unnarrow`, or until the container is recreated** (`up`, `restart`, or `down` then `up`). It survives a restart of the container, and whoever set it going away. The list is root's, in the container, so nothing running as `node` can change it.
- **A list that can't be read allows nothing,** until `fw narrow` sets it again or `fw unnarrow` clears it.

`narrow` succeeds only when the container says the list is in force (`fw show` says `A NARROW OR UNNARROW DID NOT FINISH` when either was cut short: the rules in force may not match the list, and `fw reload` applies it), so a program that runs something behind it must not run it when `narrow` fails. It needs the org running. An org whose container was created by a berth from before `narrow` can't be narrowed until it is restarted, and `narrow` says so.

Through the [API](../api.md), both need the `admin` scope, and no MCP server offers them: the list is the caller's to choose, so it can add a host as well as take hosts away. A caller with the `restart` scope can recreate a container, which drops its list.

Like the allowlist, a narrow list's names are reached through the [egress proxy](#the-egress-proxy), which decides by name, so a listed name on a shared address (a CDN) doesn't open whatever else answers there. With `@provider`, the provider's own hosts are reachable with any account's key.

## Held narrowings

A program that runs an agent in an org container can hold that container to one run's hosts, through the [API](../api.md):

```bash
curl --unix-socket "$XDG_RUNTIME_DIR/berth.sock" -X PUT http://berth/v1/orgs/acme/egress/run-42 -d '{"hosts": ["@provider", "proxy.golang.org"]}'
# the run
curl --unix-socket "$XDG_RUNTIME_DIR/berth.sock" -X DELETE http://berth/v1/orgs/acme/egress/run-42
```

It works as [narrowing](#narrowing-for-a-while) does (only the list is allowed, open connections elsewhere are cut, the whole container is held to it), with one difference that lets the `write` scope use it: **it can only take away.** Every entry must be allowed by the org's allowlist already.

- **What it takes.** Domains, IPv4 addresses and ranges, `@presets` and `@provider`, at most 256. The allowlist is `firewall.txt`, GitHub, npm (or the [mirror](mirror.md)) and the model provider. An entry it doesn't have whole is a 400 that names it, and nothing changes. What was [allowed once](#asks) doesn't count, and neither does a host the owner answered `deny` for. `"hosts": []` allows no host at all. Mounted sockets keep working in every case.
- **The allowlist stays the ceiling.** The container checks the list against it again at every apply: a change, a start, the 5-minute refresh. A host that `fw deny` takes off drops out of the narrowing too, and `fw allow` adds nothing to it. With `mode off` a held narrowing still holds, against the entries `firewall.txt` lists.
- **DNS follows.** Only the names in the set resolve (and the names under them); every other lookup is `REFUSED`, for an allowlisted host outside the set too.
- **It answers once it is in force.** A 200 means the container's firewall enforces this list. On an error berth puts back what was held before, and until that has applied the container reaches no more than it did. Don't start the run on anything but a 200.
- **If putting it back can't be confirmed**, because the container doesn't answer, say, the org stays on the tighter side and the error says who holds it, and to what. After a `PUT` with nothing held before, that is the new list, under the new holder. After a `PUT` over another narrowing, it is only the entries both lists have, under the earlier holder. After a `DELETE`, it is the narrowing that was to be lifted. The container's 5-minute refresh applies it. Repeat the request, or lift what is held.
- **It stays until it is lifted.** It survives a restart of the container, and unlike the owner's narrow list it survives a recreate (`berth restart`, `down` then `up`) as well: the host keeps it, in the org's `config/firewall.held`. It has no expiry, so a program that dies without lifting its own leaves the org narrowed; the owner sees that in `fw show`. Backups and `org migrate` carry the file with the rest of the org's config.
- **One per container.** A new `PUT` replaces the list, whoever held it, without passing through the full allowlist on the way.
- **One change at a time.** A `PUT` or `DELETE` waits up to two minutes for another one of the same org to finish, putting back what was held included, and then answers for what is there. If it is still not its turn, it changes nothing and answers 409. A caller that hangs up while its request waits changes nothing either. Repeating a request is safe.

**Holders.** A holder is a name (letters, digits, `.`, `_` and `-`, up to 64), **not a secret**: anyone who may read sees it in `GET /v1/orgs/{org}/egress`. It keeps programs from lifting each other's narrowing by mistake, and does not keep a hostile one out:

| A caller with the `write` scope | |
|---|---|
| can | replace a narrowing somebody else holds, with any list within the allowlist |
| can | lift one by naming its holder: the org's allowlist applies again |
| can't | reach anything the allowlist doesn't have |
| can't | replace, widen or lift the owner's own `fw narrow` |

A `DELETE` by anyone but the holder changes nothing, and answers 200 as well: look at `narrowing` in the answer.

**The owner's `fw narrow` comes first.** While it is in force it is the ceiling: a held narrowing takes only what it has, and only what both have is reachable. Lifting the held one leaves the owner's.

**The owner sees it and can lift it.** `berth fw show acme` names the holder, and `berth fw unnarrow acme` lifts a held narrowing as well as the owner's own, also while the org is down. It waits only a few seconds for a `PUT` or `DELETE` in progress, and one that then fails doesn't put back what the owner lifted:

```console
$ berth fw show acme
…
live: on 14 narrowed
NARROWED, held by run-42: only these are allowed, as far as the list above has them (@provider is anthropic), until its holder lifts it, or: berth fw unnarrow acme
  @provider
  proxy.golang.org
```

**When it can't be held**, nothing changes, except as above when the firewall didn't apply and the undo couldn't be confirmed either:

| | `PUT` answers |
|---|---|
| the org is down | 409, `not-running`. A narrowing held already stays, and applies when the org starts |
| the container's image is from before held narrowings | 501, `unsupported`. `berth restart` updates it, and stops the work running in it. `supported` in `GET /v1/orgs/{org}/egress` says so beforehand |
| another `PUT` or `DELETE` of the org is still in progress after two minutes | 409, `state` |
| the firewall didn't apply, or didn't say afterwards what is in force | 500, `command`, or 409, `state` |

An older berth has no such endpoint: 404. Going back to an older image also ends the enforcement: it doesn't read `firewall.held`.

## On a registered host

The [host guard](../hosts.md#the-host-guard) adds a host-level layer beneath the org's firewall. Org containers can't
reach the host's own services or cloud metadata (`169.254.169.254`), whatever the allowlist says.
