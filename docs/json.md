# JSON output

Commands that return data accept `--output json`. It's a global flag, so it goes before the command, as `--home` and
`--read-only` do:

```bash
berth --output json ls
berth --output json info acme
berth --output json account whoami
berth --output json account remote status acme
berth --output json env ls acme
berth --output json fw show acme
berth --output json host ls
berth --output json org use
berth --output json repo ls acme
berth --output json repo audit acme
berth --output json repo policy acme
berth --output json repo checkouts acme
berth --output json fw presets acme
berth --output json fw test acme pypi.org
berth --output json pkg ls acme
berth --output json pkg presets acme
berth --output json backup schedule status
berth --output json host guard box1 status
```

Every command that only reads returns data, except the few that can't. The long operations, and the ones that
stream, report [events](#progress-bertheventv1) instead. Asking one of those for JSON, or a command
that changes things, fails right away and changes nothing:

```console
$ berth --output json system completion
berth: --output json isn't available for "completion": it is a shell script
```

| No JSON for | Why |
|---|---|
| `system completion` | a shell script |
| `org connect` | it holds an SSH tunnel open until interrupted |
| `org password show <org>` | a secret, and secrets never appear in JSON |
| `system parity-check` | a line diff against ccenv, for the cutover |

`internal/ops` holds the list (`JSON` or `NoJSON` on each operation), and a test fails for a reading command with
neither.

Each command's document below has a golden file in `test/parity/testdata/json/`, which the tests compare byte for byte.

## Rules
- **Every document names its schema and version:** `"schema": "berth.<kind>/v<N>"`.
  - Adding a field doesn't change the version.
  - Removing or renaming one, or changing its meaning, bumps it.
- **Secrets are never included.** Tokens show only as present or absent, and custom variables only by name.
- **Nothing extra on stdout.** stdout holds only the document, and diagnostics go to stderr, so
  `berth --output json … | jq` works.
- **The text output is unchanged.** It's the same data rendered as ccenv did, and the parity suite checks it.

## Schemas

Every document has a [JSON Schema](https://json-schema.org) (draft 2020-12), generated from the Go type that
produces it. In a schema every field is required and no other field is allowed, so a consumer can generate types
from it; a field that may be `null` says so.

| Document | From | Schema |
|---|---|---|
| `berth.api/v1` | `GET /v1` (the API, not a command) | in [`openapi.json`](api/openapi.json) |
| `berth.orgs/v1` | `ls` | [`orgs.v1.json`](schemas/orgs.v1.json) |
| `berth.info/v1` | `info <org>` | [`info.v1.json`](schemas/info.v1.json) |
| `berth.whoami/v1` | `account whoami [org...]` | [`whoami.v1.json`](schemas/whoami.v1.json) |
| `berth.remote/v1` | `account remote status <org>` | [`remote.v1.json`](schemas/remote.v1.json) |
| `berth.env/v1` | `env ls <org>` | [`env.v1.json`](schemas/env.v1.json) |
| `berth.firewall/v1` | `fw show <org>` | [`firewall.v1.json`](schemas/firewall.v1.json) |
| `berth.egress/v1` | `GET /v1/orgs/{org}/egress` (the API, not a command) | [`egress.v1.json`](schemas/egress.v1.json) |
| `berth.firewall-presets/v1` | `fw presets <org>` | [`firewall-presets.v1.json`](schemas/firewall-presets.v1.json) |
| `berth.firewall-test/v1` | `fw test <org> [host...]` | [`firewall-test.v1.json`](schemas/firewall-test.v1.json) |
| `berth.firewall-asks/v1` | `fw asks <org>` | [`firewall-asks.v1.json`](schemas/firewall-asks.v1.json) |
| `berth.asks/v1` | `GET /v1/asks` (the API, not a command) | [`asks.v1.json`](schemas/asks.v1.json) |
| `berth.repos/v1` | `repo ls <org>` | [`repos.v1.json`](schemas/repos.v1.json) |
| `berth.repo-audit/v1` | `repo audit <org>` | [`repo-audit.v1.json`](schemas/repo-audit.v1.json) |
| `berth.repo-policy/v1` | `repo policy <org>` | [`repo-policy.v1.json`](schemas/repo-policy.v1.json) |
| `berth.checkouts/v1` | `repo checkouts <org>` | [`checkouts.v1.json`](schemas/checkouts.v1.json) |
| `berth.checkout/v1` | `PUT /v1/orgs/{org}/checkouts/{prefix}` | [`checkout.v1.json`](schemas/checkout.v1.json) |
| `berth.schedule/v1` | `backup schedule status` | [`schedule.v1.json`](schemas/schedule.v1.json) |
| `berth.hosts/v1` | `host ls` | [`hosts.v1.json`](schemas/hosts.v1.json) |
| `berth.host-guard/v1` | `host guard <name> status` | [`host-guard.v1.json`](schemas/host-guard.v1.json) |
| `berth.packages/v1` | `pkg ls <org>` | [`packages.v1.json`](schemas/packages.v1.json) |
| `berth.package-presets/v1` | `pkg presets <org>` | [`package-presets.v1.json`](schemas/package-presets.v1.json) |
| `berth.mounts/v1` | `mount ls <org>` | [`mounts.v1.json`](schemas/mounts.v1.json) |
| `berth.mount/v1` | `PUT /v1/orgs/{org}/mounts/{name}` | [`mount.v1.json`](schemas/mount.v1.json) |
| `berth.credentials/v1` | `org credentials <org>` | [`credentials.v1.json`](schemas/credentials.v1.json) |
| `berth.inspect/v1` | `GET /v1/orgs/{org}/inspect` (the API, not a command) | [`inspect.v1.json`](schemas/inspect.v1.json) |
| `berth.tools/v1` | `tool ls <org>` | [`tools.v1.json`](schemas/tools.v1.json) |
| `berth.placement-keys/v1` | `placement keys` | [`placement-keys.v1.json`](schemas/placement-keys.v1.json) |
| `berth.processes/v1` | `proc ls <org>` | [`processes.v1.json`](schemas/processes.v1.json) |
| `berth.process/v1` | `proc show <org> <name>` | [`process.v1.json`](schemas/process.v1.json) |
| `berth.default-org/v1` | `org use` | [`default-org.v1.json`](schemas/default-org.v1.json) |
| `berth.image/v1` | `image-tag` | [`image.v1.json`](schemas/image.v1.json) |
| `berth.error/v1` | any command that fails (on stderr) | [`error.v1.json`](schemas/error.v1.json) |
| `berth.event/v1` | the long operations (one per line) | [`event.v1.json`](schemas/event.v1.json) |

The files are in `docs/schemas/` and published with these docs. The tests keep them honest: a schema that no
longer matches its type fails, and so does a golden document that doesn't validate against its schema
(`internal/ops/schema_test.go`). `BERTH_UPDATE_GOLDEN=1 go test ./internal/ops` rewrites the files after an
intended change. Adding a field changes the file and keeps the version, so read documents leniently: ignore fields
you don't know.

## Errors: `berth.error/v1`

With `--output json`, a failure is one document on **stderr**. stdout stays empty, and the exit code is the one
the text output ends with.

```console
$ berth --output json info nope
{
  "schema": "berth.error/v1",
  "kind": "not-found",
  "code": 1,
  "message": "unknown org 'nope'",
  "hint": "run: berth org create nope"
}
```

| Field | Meaning |
|---|---|
| `kind` | what sort of failure, for a program that acts on it (below) |
| `code` | the exit code |
| `message` | what went wrong |
| `hint` | what to do about it; `""` for none |

| `kind` | When |
|---|---|
| `usage` | the command line is wrong, or the command returns no JSON |
| `not-found` | the org named doesn't exist |
| `not-running` | the org's container isn't running, and the command needs it |
| `starting` | the org's container is still starting (its supervised processes aren't ready yet); try again in a few seconds |
| `refused` | berth won't do it: `--read-only`, or an org ccenv manages |
| `state` | the org's own state is incomplete (no ports in `org.env`, never started, …) |
| `unsupported` | the org's container can't do it, because its image is from before it; nothing changed |
| `command` | a command berth ran (docker, systemctl, …) failed; `code` is its exit code |
| `failed` | anything else |

Without `--output json` nothing changes: berth prints `berth: <message> (<hint>)`. In the few places where ccenv
ends with an exit code and no message, the text output stays silent too, and the document still says what
happened.

## Progress: `berth.event/v1`

`up`, `restart`, `system build`, `system pull`, `backup create`, `backup restore`, `logs` and `account remote logs <org>` take a while, or never end.
With `--output json` they print one event per line on stdout as they go, and nothing on stderr:

```console
$ berth --output json up acme
{"schema":"berth.event/v1","time":"2026-10-06T12:00:00.1Z","op":"up","org":"acme","type":"start","step":"","stream":"","message":"","error":null}
{"schema":"berth.event/v1","time":"2026-10-06T12:00:00.2Z","op":"up","org":"acme","type":"step","step":"image","stream":"","message":"getting the image","error":null}
{"schema":"berth.event/v1","time":"2026-10-06T12:00:01.4Z","op":"up","org":"acme","type":"step","step":"container","stream":"","message":"recreating claude-acme","error":null}
{"schema":"berth.event/v1","time":"2026-10-06T12:00:02.9Z","op":"up","org":"acme","type":"output","step":"","stream":"stdout","message":" Container claude-acme  Started","error":null}
{"schema":"berth.event/v1","time":"2026-10-06T12:00:06.0Z","op":"up","org":"acme","type":"done","step":"","stream":"","message":"","error":null}
```

| Field | Meaning |
|---|---|
| `time` | when it happened (RFC 3339, UTC) |
| `op`, `org` | the operation (`up`, `remote logs`, …) and the org named on the command line; `""` when there is none |
| `type` | `start`, `step`, `output`, `done` or `failed` |
| `step` | for `step`: which step begins (below); `message` describes it |
| `stream` | for `output`: `stdout` or `stderr`; `message` is one line the operation, or a command it ran, printed |
| `error` | for `failed`: the failure, as a [`berth.error/v1`](#errors-bertherrorv1) document; `null` otherwise |

The first event is always `start` and the last is `done` or `failed`. The exit code is 0 after `done`, and the
error's `code` after `failed`.

| Operation | Steps |
|---|---|
| `up` | `image`, `container`, `ready` |
| `restart` | `image`, `container` |
| `build` | `build` |
| `pull` | `pull` |
| `backup` | `org`, once per org (`message` is its name) |
| `restore` | `restore`, then `start` when the restored org is started |
| `logs`, `remote <org> logs` | none: every line is an `output` event |

An operation keeps one name whatever the command is called: the event's `op` is `build` for `berth system build`,
`backup` for `berth backup create`, `restore` for `berth backup restore`, and `remote logs` for
`berth account remote logs <org>`.

Steps may be added without changing the schema's version. `backup -o -` writes the backup itself to stdout, so it
can't be combined with `--output json`.

## `berth.api/v1`: `GET /v1`

What is serving, and what this caller may do ([the API](api.md)). It is the API's own document, with no command of
its own; the OpenAPI document (`GET /v1/openapi.json`) has its schema.

```json
{ "schema": "berth.api/v1", "version": "0.13.0", "read_only": false, "writes": true, "restarts": true, "admin": false }
```

| Field | Meaning |
|---|---|
| `version` | the berth that is serving |
| `read_only` | whether the server was started with `--read-only`: every write is refused (403) |
| `writes`, `restarts` | whether this caller may change things, and restart, start or stop containers (with `confirm`) |
| `admin` | whether this caller may also do what can't be undone, or what takes or shows a secret: the socket's owner, or a token with the `admin` scope |

## `berth.orgs/v1`: `ls`

```json
{
  "schema": "berth.orgs/v1",
  "orgs": [
    {
      "name": "acme",
      "manager": "berth",
      "state": "up",
      "ssh_port": 2201,
      "ttyd_port": 7701,
      "token": true,
      "remote": "on",
      "host": "local",
      "started_at": "2026-11-27T18:00:00.123456789Z"
    }
  ],
  "unreachable": [],
  "destroyed": [ { "name": "initech", "host": "local", "at": "2026-09-30T20:00:00Z" } ]
}
```

| Field | Meaning |
|---|---|
| `manager` | `berth` or `ccenv` (an org with no `MANAGER` line is ccenv's) |
| `state` | `up` or `down` |
| `ssh_port`, `ttyd_port` | numbers, or `null` when `org.env` has no valid value |
| `token` | whether a Claude token or API key is set |
| `remote` | Remote Control: `-` (down), `off`, `login-needed`, `on`, `blocked-by-org` or `restarting` |
| `host` | where the org is: `local`, or a registered host's name (docs/hosts.md). This machine's orgs come first. |
| `started_at` | when the org's running container was last started, as `berth.info/v1` has it; `null` when it is down, or when its engine doesn't report a start time (Apple's container) |
| `unreachable` | the registered hosts whose orgs couldn't be listed: `{"host": "box1", "error": "…"}`. Always present, `[]` when none. |
| `destroyed` | orgs `destroy` removed (offboarded), where, and when (UTC), that don't exist again since. Always present, `[]` when none. |

## `berth.env/v1`: `env ls <org>`

```json
{ "schema": "berth.env/v1", "org": "acme", "vars": [ { "name": "OPENROUTER_API_KEY", "present": true } ] }
```

`present` is `false` when `CCENV_ENV_KEYS` lists the variable but `org.env` has no line for it. The text output
shows the same case as `(listed but missing)`.

## `berth.firewall/v1`: `fw show <org>`

```json
{
  "schema": "berth.firewall/v1",
  "org": "acme",
  "file": "/path/to/orgs/acme/config/firewall.txt",
  "entries": ["mode on", "@python", "pypi.org"],
  "live": "on 159",
  "narrow": null
}
```

- `entries` are the file's lines that aren't blank or comments, as written.
- `live` is the running container's `/run/firewall.status` (`on <N>` or `off`). It's `unknown` if it can't be read,
  and `null` when the org is down. A note in parentheses follows when the list applied with a problem:
  `on 187 (1 skipped)`, `on 187 (dnsmasq isn't running, DNS not answering)`, `on 187 (egress proxy down)`.
- `narrow` is the [narrow list](guides/firewall.md#narrowing-for-a-while) in force in the running container, in place of `entries`: `{"holder": "", "provider": "anthropic", "entries": ["@provider", "proxy.golang.org"], "dropped": [], "owner_list": false, "applied": true}`, and `live` then reads `on 14 narrowed`. `provider` is the provider an `@provider` entry stands for. `applied` is `false` while a narrow or unnarrow hasn't finished (`live` reads `on 0 narrowed (not applied yet)`): the rules in force may not match the list. It is `null` when there is none, or the org is down. A list the container can't read has `"provider": ""` and no entries: nothing is allowed.
  A [held narrowing](guides/firewall.md#held-narrowings) is there too, with its `holder` (`""` for the owner's own list), also while the org is down (`applied` is `false` then). `dropped` are the hosts of it that the allowlist doesn't have any more, which aren't reachable. `owner_list` is `true` when the owner's own narrow list is in force as well: only what both have is reachable.
- An empty allowlist is `"entries": []` with exit 0. The text output exits 1 in that case, as ccenv does.

## `berth.egress/v1`: `GET /v1/orgs/{org}/egress`

What an org's container can reach now. The `PUT` and `DELETE` of a [held narrowing](guides/firewall.md#held-narrowings) answer with it too.

```json
{
  "schema": "berth.egress/v1",
  "org": "acme",
  "state": "narrowed",
  "supported": true,
  "narrowing": { "holder": "run-42", "provider": "anthropic", "entries": ["proxy.golang.org"], "dropped": [], "owner_list": false, "applied": true },
  "hosts": ["proxy.golang.org"],
  "live": "on 1 narrowed"
}
```

- `state` is `narrowed`, `allowlist` (the org's whole allowlist is in force), `off` (the firewall is: everything is reachable), `down` (the org is) or `unknown` (the container didn't say).
- `supported` is whether the running container can hold a narrowing: `false` for an image from before them, `null` when the org is down.
- `narrowing` is `berth.firewall/v1`'s `narrow`.
- `hosts` are the names (each with every name under it) and addresses that are reachable, with presets and the provider written out. It is `[]` when nothing is, when `state` is `off` or `down`, and when `supported` is `false`.
- `live` is as in `berth.firewall/v1`.

## `berth.hosts/v1`: `host ls`

```json
{
  "schema": "berth.hosts/v1",
  "hosts": [
    { "name": "local", "kind": "local", "address": "", "home": "/home/op/.local/share/berth",
      "reachable": true, "engine": "docker", "docker": "27.3.1", "orgs": 3, "error": "", "jump": "" },
    { "name": "box1", "kind": "ssh", "address": "ops@box1.example:22", "home": "/home/ops/.local/share/berth",
      "reachable": false, "docker": "", "orgs": null, "error": "ssh ops@box1.example:22: dial tcp …: i/o timeout", "jump": "" }
  ]
}
```

- `local`, this machine, is always first.
- `engine` is the host's container engine, `docker` or `podman`; `docker` holds that engine's version (#57).
- `orgs` is `null` when it couldn't be counted. `error` says what failed, and is `""` otherwise.
- `jump` is the jump host the host is reached through (`user@host:port`; #99), and `""` for none.
- A host that can't be reached is still listed, and the exit code is 0.

## `berth.info/v1`: `info <org>`

```json
{
  "schema": "berth.info/v1",
  "org": "acme",
  "container": "claude-acme",
  "state": "running",
  "remote_url": "https://claude.ai/code?environment=env_0123",
  "address": "100.64.0.7",
  "local_only": false,
  "ssh_port": 2201,
  "ttyd_port": 7701,
  "user": "node",
  "ssh_host": "claude-acme",
  "git_public_key": "ssh-ed25519 AAAA… claude-acme@box",
  "tunnel": null,
  "started_at": "2026-11-27T18:00:00.123456789Z"
}
```

| Field | Meaning |
|---|---|
| `state` | `running` or `stopped` |
| `remote_url` | the org's claude.ai/code environment; `""` until Remote Control is set up, or when the org is stopped |
| `address` | where other devices reach the org's ports; `""` if its bind can't be resolved (the reason is on stderr) |
| `local_only` | `true` when the ports are bound to this machine only (`127.0.0.1`) |
| `ssh_port`, `ttyd_port` | numbers, or `null` when `org.env` has no valid value |
| `user`, `ssh_host` | the account SSH uses, and the `Host` alias berth suggests for `~/.ssh/config` |
| `git_public_key` | the org's git key; `""` if it can't be read (the reason is on stderr) |
| `tunnel` | `null`, or `{"connect": "acme@box1", "ssh_target": "ops@box1.example"}` for an org reached through an SSH tunnel: the argument for `berth org connect`, and where to tunnel by hand (`""` when unknown) |
| `started_at` | when the running container was last started (RFC 3339, UTC, with the engine's precision), as the engine says: it changes with every up, restart, migrate and restore, by any caller (the command line, a dashboard, the API, MCP), and when the engine restarts the container. `null` when the org is stopped, or when its engine doesn't report a start time (Apple's container). A supervisor that started the org can tell from it whether someone else has restarted it since |

The browser terminal's password is never included: `berth org password show acme` prints it.

## `berth.whoami/v1`: `account whoami [org...]`

```json
{
  "schema": "berth.whoami/v1",
  "orgs": [
    {
      "org": "acme",
      "running": true,
      "token": true,
      "github": "octo-acme",
      "claude": { "email": "dev@example.com", "organization": "Acme Corp", "organization_id": "org-acme" }
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `token` | whether a Claude token is set |
| `github` | the gh CLI's login in the container; `""` when it isn't signed in, or the org is down |
| `claude` | the Remote Control login; `null` when not logged in, or the org is down |

## `berth.remote/v1`: `account remote status <org>`

```json
{ "schema": "berth.remote/v1", "org": "acme", "state": "on", "url": "https://claude.ai/code?environment=env_0123", "capacity": "Capacity: 1/8 sessions" }
```

| Field | Meaning |
|---|---|
| `state` | `login-needed`, `on`, `blocked-by-org` or `restarting` |
| `url`, `capacity` | when `on`: the environment's link and the service's last capacity line; `""` otherwise, or not logged yet |

The org must be running: otherwise the command fails as the text one does. Where the text output ends with exit 1
because the service hasn't logged a capacity line yet, the JSON has `"capacity": ""` and exit 0.

## `berth.default-org/v1`: `org use`

```json
{ "schema": "berth.default-org/v1", "org": "acme@box1" }
```

`org` is `null` when no default org is set.

## `berth.image/v1`: `image-tag`

```json
{ "schema": "berth.image/v1", "tag": "berth/claude-env:0123456789ab" }
```

## `berth.repos/v1`: `repo ls <org>`

```json
{
  "schema": "berth.repos/v1",
  "org": "acme",
  "repos": [
    { "dir": "app", "repo": "github.com/acme/app", "url": "git@github.com:acme/app.git", "local": false, "branch": "feature/x", "state": "cloned", "changed": 3 }
  ],
  "policy": "enforce",
  "unregistered": ["stray"],
  "quarantine_dir": "/path/to/orgs/acme/quarantine",
  "quarantined": ["old.20260101-0000"]
}
```

| Field | Meaning |
|---|---|
| `repo` | the canonical form, `host/path` ([Repo policy](repo-policy.md)); `""` for a local repo, or a URL with no canonical form |
| `local` | `true` for a repo with no remote yet (`repo new --local`) |
| `branch` | the checked-out branch when the running container reports it, else the registered one; `""` is the remote's default |
| `state` | `cloned`, `missing`, or `unknown` (the container is down and the folder is there) |
| `changed` | the number of uncommitted changes; `null` unless the running container reported it |
| `policy`, `unregistered`, `quarantine_dir`, `quarantined` | the audit, as in `berth.repo-audit/v1` |

## `berth.repo-audit/v1`: `repo audit <org>`

```json
{ "schema": "berth.repo-audit/v1", "org": "acme", "policy": "enforce", "unregistered": ["stray"], "quarantine_dir": "/path/to/orgs/acme/quarantine", "quarantined": [] }
```

`unregistered` are the folders in `/workspace` that aren't registered repos or
[managed checkouts](repo-policy.md#managed-checkouts), and `quarantined` what the policy has moved out. `policy` is `""` when `org.env` has no `REPO_POLICY` line. An org that has never started has no
quarantine folder: the command then fails with exit 2, as the text one does.

## `berth.repo-policy/v1`: `repo policy <org>`

```json
{ "schema": "berth.repo-policy/v1", "org": "acme", "policy": "enforce" }
```

## `berth.checkouts/v1`: `repo checkouts <org>`

An org's [managed checkouts](repo-policy.md#managed-checkouts) (`GET /v1/orgs/{org}/checkouts`, and the answer of the
`DELETE`).

```json
{
  "schema": "berth.checkouts/v1",
  "org": "acme",
  "checkouts": [
    { "prefix": "runner-1a2b3c-", "repo": "github.com/acme/app", "relay": "/usr/local/bin/runner", "socket_dir": "/run/berth-mounts/runner", "active": true }
  ]
}
```

| Field | Meaning |
|---|---|
| `checkouts[].prefix` | what the folders' names under `/workspace` start with |
| `checkouts[].repo` | the registered repo they are checkouts of, `host/path` |
| `checkouts[].relay` | the relay program's path in the container |
| `checkouts[].socket_dir` | the directory of the relay's sockets in the container |
| `checkouts[].active` | `false` while the repo isn't registered: the prefix then allows nothing |

## `berth.checkout/v1`: `PUT /v1/orgs/{org}/checkouts/{prefix}`

One managed checkout, as it was set: the fields of a `checkouts[]` entry but `active`, with `schema` and `org`.

```json
{ "schema": "berth.checkout/v1", "org": "acme", "prefix": "runner-1a2b3c-", "repo": "github.com/acme/app", "relay": "/usr/local/bin/runner", "socket_dir": "/run/berth-mounts/runner" }
```

## `berth.firewall-presets/v1`: `fw presets <org>`

```json
{ "schema": "berth.firewall-presets/v1", "presets": [ { "name": "@python", "hosts": ["pypi.org", "files.pythonhosted.org"] } ] }
```

## `berth.firewall-test/v1`: `fw test <org> [host...]`

```json
{ "schema": "berth.firewall-test/v1", "org": "acme", "results": [ { "url": "https://pypi.org", "allowed": true } ] }
```

Each `url` is tried from inside the running container; a bare host is tried over `https`.

## `berth.firewall-asks/v1`: `fw asks <org>`

What the firewall refused, or was asked to open by a caller that may not widen it, and the owner hasn't answered ([asks](guides/firewall.md#asks)). `GET /v1/orgs/{org}/firewall/asks` returns the same document. It is what a tool that puts the question to the owner reads: `question` is ready to show, `flags` are what to look at before saying yes, and the answer goes to `POST /v1/orgs/{org}/firewall/asks/{id}` as `{"answer": "once"}` with an admin token.

```json
{
  "schema": "berth.firewall-asks/v1",
  "org": "acme",
  "recording": true,
  "dropped": 0,
  "more": 0,
  "asks": [
    {
      "id": "87b8e7e9d5a4",
      "entry": "registry.example.com",
      "kind": "name",
      "sources": ["refused"],
      "ports": [],
      "count": 3,
      "first": "2026-12-16T14:00:00Z",
      "last": "2026-12-16T14:02:00Z",
      "flags": [],
      "question": "Let acme reach registry.example.com (and every name under it)? The firewall refused it 3 times, last at 2026-12-16T14:02:00Z.",
      "answers": ["once", "always", "deny"]
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `recording` | whether refusals are being recorded in the running container: `false` means they stay blocked and nobody is asked; `null` when the org is down or it can't be told |
| `dropped`, `more` | refusals past the recorder's limits (blocked, not asked), and open asks left out of `asks` (`?all=true` lists all) |
| `id` | names the entry: the same host always has the same id |
| `entry`, `kind` | what an answer allows or denies, as `firewall.txt` takes it: `name`, `address`, `range`, `preset`, or `off` (the entry is `mode off`) |
| `sources` | `refused` (the firewall refused it), `requested` (a caller that may not widen asked for it), or both |
| `ports`, `count`, `first`, `last` | the ports of refused connections (none for a refused lookup), how often, and when |
| `flags` | warnings, each a `code` (`lookalike`, `punycode`, `random`, `uploads`, `private`, `resolver`, `broad`, `address`, `off`, `owner-only`, `via`: a private address the [egress proxy](guides/firewall.md#the-egress-proxy) refused for the listed names it names) and a `text` |
| `question`, `answers` | the ask in words, and what the owner can answer: `once`, `always`, `deny`. An `owner-only` ask (a refused public or shared domain, which would allow names nobody asked about) has `deny` alone; the owner allows such a domain with `berth fw allow` |

## `berth.asks/v1`: `GET /v1/asks`

Every org on this machine that has an open ask, or whose refusals aren't being recorded: `{ "schema": "berth.asks/v1", "orgs": [ … ] }`, each a `berth.firewall-asks/v1` document. `GET /v1/asks/follow` streams them as they open and close ([the API](api.md)).

## `berth.schedule/v1`: `backup schedule status`

```json
{ "schema": "berth.schedule/v1", "kind": "systemd", "timer": ["NEXT …", "Tue 2026-10-06 02:30:00 …"], "runs": ["== acme", "Wrote …"], "jobs": [], "log": "" }
```

| Field | Meaning |
|---|---|
| `kind` | `systemd` (a user timer), `cron` (a crontab line) or `none` |
| `timer`, `runs` | systemd: `list-timers`' header and the timer's line, and the last runs' lines from the journal |
| `jobs`, `log` | cron: the crontab's lines for the schedule, and where their output goes |

## `berth.host-guard/v1`: `host guard <name> status`

```json
{ "schema": "berth.host-guard/v1", "host": "box1", "installed": true, "state": "running", "rules": "Chain BERTH-INPUT …" }
```

`rules` is the guard's own report of its chains. When the guard isn't installed, `installed` is `false` and the
other two are `""`.

## `berth.packages/v1`: `pkg ls <org>`

```json
{
  "schema": "berth.packages/v1",
  "org": "acme",
  "file": "/path/to/orgs/acme/config/packages.txt",
  "entries": ["@playwright-chromium", "libpq-dev"],
  "packages": ["fonts-freefont-ttf", "…", "libpq-dev", "…"],
  "invalid": [],
  "base_image": "berth/claude-env:0123456789ab",
  "image": "berth/claude-env-acme:0123456789ab-ba9876543210",
  "built": true
}
```

| Field | Meaning |
|---|---|
| `entries` | the list as written: package names and `@presets` |
| `packages` | the packages they stand for: presets expanded, sorted |
| `invalid` | entries that are neither a package name nor a known preset; they are left out of the image |
| `base_image`, `image` | berth's image, and the one this org runs on (the same when it lists no packages) |
| `built` | whether `image` exists on the org's host now |

## `berth.package-presets/v1`: `pkg presets <org>`

```json
{ "schema": "berth.package-presets/v1", "presets": [ { "name": "@playwright-chromium", "packages": ["libasound2", "…"] } ] }
```

## `berth.mounts/v1`: `mount ls <org>`

An org's socket mounts (`GET /v1/orgs/{org}/mounts`): Unix sockets of its host, in its container under
`/run/berth-mounts/` ([the API](api.md#socket-mounts)).

```json
{
  "schema": "berth.mounts/v1",
  "org": "acme",
  "mounts": [
    { "name": "agent", "source": "/run/agent/agent.sock", "target": "/run/berth-mounts/agent/agent.sock", "mode": "rw", "applied": true }
  ],
  "pending": false
}
```

| Field | Meaning |
|---|---|
| `mounts[].source` | the socket on the org's host |
| `mounts[].target` | where it is in the container: the socket's directory is mounted at the target's |
| `mounts[].mode` | `rw`, the only mode |
| `mounts[].applied` | whether the running container has it; `false` while the org is stopped, and until its next up or restart |
| `pending` | whether the running container's socket mounts differ from the list: a change waits for the org's next restart |

## `berth.mount/v1`: `PUT /v1/orgs/{org}/mounts/{name}`

One socket mount, as it was set: the fields of a `mounts[]` entry, with `schema` and `org`.

```json
{ "schema": "berth.mount/v1", "org": "acme", "name": "agent", "source": "/run/agent/agent.sock", "target": "/run/berth-mounts/agent/agent.sock", "mode": "rw", "applied": false }
```

## `berth.credentials/v1`: `org credentials <org>`

Whether an org's container gets its credentials (`GET /v1/orgs/{org}/credentials`, and the answer of the `PUT`;
[mediated credentials](api.md#mediated-credentials)). Never a value.

```json
{ "schema": "berth.credentials/v1", "org": "acme", "mode": "mediated", "pending": true, "withheld": ["GH_TOKEN"] }
```

| Field | Meaning |
|---|---|
| `mode` | `stored` (the default) or `mediated`: what the org's next up or restart does |
| `pending` | whether the running container was made under the other mode |
| `withheld` | the names of the org's variables its container isn't given under `mediated`; empty when `stored` |

## `berth.inspect/v1`: `GET /v1/orgs/{org}/inspect`

What a running org's container holds in its environment, by name and kind of value, and every mount
([the API](api.md#what-a-container-holds)). It never has a value.

```json
{
  "schema": "berth.inspect/v1",
  "org": "acme",
  "state": "running",
  "inspected": true,
  "reason": "",
  "sources": [
    { "name": "image", "status": "inspected", "reason": "" },
    { "name": "compose", "status": "inspected", "reason": "" },
    { "name": "org", "status": "inspected", "reason": "" },
    { "name": "processes", "status": "inspected", "reason": "" }
  ],
  "environment": [
    { "name": "API_TOKEN", "source": "processes", "process": "worker", "kind": "generic-high-entropy-secret" },
    { "name": "GH_TOKEN", "source": "org", "process": "", "kind": "github-token" },
    { "name": "PATH", "source": "image", "process": "", "kind": "none" }
  ],
  "mounts": [
    { "kind": "bind", "target": "/home/node/.claude", "read_only": false, "flags": ["credentials"] },
    { "kind": "bind", "target": "/workspace", "read_only": false, "flags": [] }
  ]
}
```

| Field | Meaning |
|---|---|
| `state` | `running`, `stopped`, or `unknown` when the engine didn't say |
| `inspected` | `true` only for a running container whose configuration was read. When `false`, the lists are empty, every source is `unknown`, and `reason` says why: nothing here says the org is clean |
| `sources[]` | where variables come from: `image`, `compose`, `org` (`org.env` and the variables kept as files) and `processes` (the supervised processes' own). `status` is `inspected`, or `unknown` with a `reason` when berth couldn't see all of it |
| `environment[].source` | one of those, or `container` for a variable set in the container's configuration that none of them accounts for |
| `environment[].process` | the supervised process that has it, for `processes`; else `""` |
| `environment[].kind` | what the value looks like (below) |
| `mounts[].kind` | `bind`, `volume`, `socket`, `tmpfs`, or another the engine names |
| `mounts[].flags` | `daemon-socket`, `credentials`, `host-root`, `unknown` ([what each is](api.md#what-a-container-holds)) |

A variable appears once for each source that has it, so a name can be listed twice with different kinds: one kept
as a file and in the container's configuration too, say. A consumer should judge every entry, and take no
`unknown`, in `kind` or in a source's `status`, for a pass.

| `kind` | A value that |
|---|---|
| `none` | isn't recognised as a secret, an empty one included. It is not a promise: a short password looks like any word |
| `github-token` | holds a GitHub token (`ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_`) |
| `github-app-key` | is a PEM private key, in a variable named for a GitHub app (`GITHUB_APP_…`, `GH_APP_…`) |
| `private-key-pem` | is any other PEM private key |
| `anthropic-key` | holds an Anthropic API key or a Claude token (`sk-ant-`) |
| `openai-key` | holds an OpenAI key (`sk-`, `sk-proj-`, `sk-svcacct-`, `sk-admin-`) |
| `other` | holds a credential of another known shape (AWS, Google, Slack, Stripe, GitLab, npm, Hugging Face, OpenRouter, age, a JSON web token), or a URL that carries a password, or a random-looking user name, path segment or query parameter (a webhook) |
| `generic-high-entropy-secret` | has a long random-looking word: 20 characters or more of mixed kinds, 32 hex digits or more, or a UUID. A commit hash or an id reads as one too. A name made of words (joined by `-`, `_`, `.`, `/` or `#`) and a path, under a `$VARIABLE` too, don't |
| `unknown` | couldn't be read |

## `berth.tools/v1`: `tool ls <org>`

An org's pinned tools (`GET /v1/orgs/{org}/tools`, [the API](api.md#pinned-tools)); `PUT` and `DELETE` answer with
the list after the change.

```json
{
  "schema": "berth.tools/v1",
  "org": "acme",
  "tools": [ { "name": "gadget", "source": "github:acme/gadget", "version": "1.4.2", "installed": true } ]
}
```

| Field | Meaning |
|---|---|
| `source` | the mise backend it comes from: `github:owner/repo` or `aqua:owner/repo` |
| `version` | the one version installed |
| `installed` | whether the running container installed that version at its start; `false` while the org is stopped, and until its next up or restart |

## `berth.processes/v1`: `proc ls <org>`

An org's supervised processes (`GET /v1/orgs/{org}/processes`, [the API](api.md#supervised-processes)). A stopped
org has none: a process lives as long as its container.

```json
{
  "schema": "berth.processes/v1",
  "org": "acme",
  "processes": [
    { "name": "worker", "state": "running", "pid": 41, "started_at": "2026-11-27T18:00:00Z", "exit_code": null,
      "restarts": 1, "argv": ["worker", "--once"], "env_names": ["API_URL"] }
  ]
}
```

| Field | Meaning |
|---|---|
| `state` | `starting`, `running`, `exited` (it ended, and isn't started again), or `backoff` (it failed, and is started again after a wait) |
| `pid` | its pid in the container while it runs, else `null` |
| `started_at` | when it was last started (RFC 3339, UTC), or `null` before its first start |
| `exit_code` | how it last ended, or `null` before it has |
| `restarts` | how many times its supervisor started it again after a failure |
| `env_names` | its variables, by name: their values are never shown |

## `berth.process/v1`: `proc show <org> <name>`

One process, as each of `processes[]`, with `schema` and `org`. `POST /v1/orgs/{org}/processes/{name}` answers with
it once the process has started, and `DELETE` with its last state once it has stopped.


## `berth.placement-keys/v1`: `placement keys`

The public keys that verify supervised processes' placement tokens (`GET /v1/placement/keys`,
[the API](api.md#placement-proofs)): the one signing now, the next one from 1 hour 15 minutes before it signs,
and older ones until their last token has expired. Newest first. Fetch it once, and again when a token names a key
it doesn't list.

```json
{
  "schema": "berth.placement-keys/v1",
  "keys": [ { "id": "3f9a1c0d2b4e6f80", "alg": "Ed25519", "public_key": "u8V0…=", "not_after": "2026-12-04T18:15:00Z" } ]
}
```

| Field | Meaning |
|---|---|
| `id` | the key's id: a token's header names it as `kid` |
| `alg` | `Ed25519`: tokens are signed with EdDSA (RFC 8037) |
| `public_key` | the key's 32 bytes, base64 (standard, padded) |
| `not_after` | when its last token expires (RFC 3339, UTC); after it, it verifies nothing and is no longer listed |
