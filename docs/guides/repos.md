# Repos

An org can only use the repos registered for it. You register them from the host, and Claude can't add any itself.
[Concepts](../concepts.md#the-repo-allowlist) explains the three layers that enforce this.

```bash
berth repo add acme acme/webapp                        # register and clone (owner/repo, an ssh or https URL)
berth repo add acme acme/api --branch develop --dir api-dev
berth repo add acme acme/webapp --no-clone             # register only; cloned by the next repo sync
berth repo ls acme                                     # registered repos, branch, uncommitted changes, strays
berth repo audit acme                                  # check the registry against what's in /workspace
berth repo rm acme api-dev [--delete]                  # unregister (the folder is quarantined, or deleted)
berth repo adopt acme <dir>... | --all                 # register folders already there, or bring one back from quarantine
berth repo sync acme                                   # clone what's registered but missing (rehydrate does it too)
berth repo policy acme [enforce|warn|off]              # show or set the policy (setting it restarts a running org)
```

## New repos

```bash
berth repo new acme acme/new-svc --private -d "New service" --gitignore Node   # create on GitHub, register, clone
berth repo new acme acme/new-app --template acme/app-template                  # from a template repo
berth repo new acme prototype --local                 # no GitHub repo yet: git init; Claude can commit locally
berth repo publish acme prototype acme/prototype --private   # later: create it on GitHub, push, switch the remote
```

Repos are created on GitHub from the **host**, with your own `gh` login. When the host has no `gh`, berth uses the
container's (`berth account gh acme`).

## How git reaches GitHub

An org reaches github.com in one of two ways. Both only connect for registered repos.

| The org has | git uses | It can push to |
|---|---|---|
| a gh login (`berth account gh acme`) | HTTPS, with that login's token | every registered repo the account can write to |
| no gh login | SSH, with the org's key | every registered repo the key can write to |

`berth account gh` switches a running org at once, and says so. A repo cloned before keeps working: its `origin` isn't
touched. gitlab.com and bitbucket.org always use the org's key. Their SSH goes through the git guard, as root, which the firewall lets reach `gitlab.com` or `bitbucket.org` on port 22 only while that name is listed (`@gitlab`, `@bitbucket`); GitHub's SSH needs nothing listed ([the egress proxy](firewall.md#the-egress-proxy)).

To keep the org's key even with a gh login (the token is then for PRs, issues and the API only), put
`GIT_TRANSPORT=ssh` in `org.env` and restart the org.

**Account key, not deploy key.** Without a gh login, add the org's key to the GitHub **account**. A deploy key
belongs to one repository: the org could push to that one, and only read every other repo you register.
`berth repo add` warns when the org can't push to the repo it just registered:

```console
$ berth repo add acme acme/widgets
Registered github.com/acme/widgets as /workspace/widgets
Cloned into /workspace/widgets
WARNING: acme can clone github.com/acme/widgets but can't push to it: ERROR: Permission to acme/widgets.git denied to deploy key
  git uses the org's SSH key there. A key added as a deploy key writes to one repo only.
  Fix: berth account gh acme (git then uses that login's token for every registered repo),
       or add the key to the GitHub account instead of as a deploy key (berth info acme prints it).
```

The repo stays registered, because reading it is a legitimate use.

## The policy

`REPO_POLICY` in `org.env`:

| Value | Effect |
|---|---|
| `enforce` (default) | Claude and git are blocked for unregistered repos, and anything else in `/workspace` is quarantined |
| `warn` | Nothing is blocked; unregistered items are logged in `/run/repo-policy.log` |
| `off` | No checks |

## An orchestrator's own checkouts

A tool that runs work inside an org can make its own checkouts under `/workspace`, one per run, under names it picks.
Under `enforce` they would be swept into quarantine mid-run. Don't relax the policy for that: allow their name prefix
from the host, bound to one registered repo and to the relay the tool serves the code through.

```bash
berth repo add acme acme/webapp --no-clone              # the repo must be registered
berth mount add acme runner /srv/runner/runner.sock /run/berth-mounts/runner/runner.sock   # then: berth restart acme
berth repo checkouts acme add runner-1a2b3c- acme/webapp /usr/local/bin/runner /run/berth-mounts/runner
berth repo checkouts acme                               # the prefixes, and whether each is active
berth repo checkouts acme rm runner-1a2b3c-               # its folders are then quarantined again
```

- Folders named `runner-1a2b3c-…` may stay in `/workspace`, and Claude may work in them.
- The tool makes each checkout itself, with `ext::/usr/local/bin/runner git-relay /run/berth-mounts/runner/<socket> %S` as
  origin and `protocol.ext.allow=always` in the checkout's config. Claude then uses ordinary git in it (`git push origin
  HEAD`); a command that names `ext::` is still refused. The socket directory must be in one of the org's socket mounts.
- The relay program is its path inside the container. For a [pinned tool](tools.md) that path has the version in it,
  so register it again after pinning a new version: the same prefix replaces its entry.
- A running org applies a change within 30 seconds, and nothing restarts. Its container must run an image that has
  managed checkouts.

[Repo policy](../repo-policy.md#managed-checkouts) has the exact rules.

## Things to know

- **Registered form:** a registered repo's URL is compared in a canonical form, `host/path`, lowercased, with no
  `.git` and no default port. [Repo policy](../repo-policy.md) has the exact rules.
- **Access:** the org's gh login, or without one its SSH key, needs access to the repo on GitHub
  ([How git reaches GitHub](#how-git-reaches-github)). `berth info acme` prints the public key.
- **A known limit:** someone typing commands in the container (not Claude) could fetch an unregistered repo's code
  with a signed-in `gh` or a public tarball URL. The sweep quarantines whatever lands in `/workspace`, but files kept
  elsewhere, such as `/tmp`, stay. For the strictest setup, don't run `berth account gh` in that org.
