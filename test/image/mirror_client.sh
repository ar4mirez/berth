#!/usr/bin/env bash
# The package mirror from inside an org (.github/workflows/image.yml). Run as node over the same
# /work: `baseline`, with the registries reachable, writes the lockfiles; `mirror`, in an org in
# mirror mode behind the firewall with no registry host allowed, installs from them and writes them
# again, and they must be the same, byte for byte; `yarn1`, in that org with registry.yarnpkg.com
# allowed, does the same for yarn 1, whose tarballs don't come through the mirror. go is mounted at
# /opt/go and uv at /opt/uv; the other toolchains are mise's, downloaded in each run.
set -euo pipefail
mode=$1
export PATH="/opt/go/bin:/opt/uv:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/tmp/gomod GOFLAGS=-modcacherw
export UV_PYTHON_INSTALL_DIR=/work/python UV_PYTHON=3.13 UV_CACHE_DIR=/tmp/uvcache UV_LINK_MODE=copy
export npm_config_cache=/tmp/npmcache npm_config_fund=false npm_config_update_notifier=false
export MISE_TRUSTED_CONFIG_PATHS=/work MISE_LOCKFILE=1
export BUNDLE_PATH=/tmp/bundle BUN_INSTALL_CACHE_DIR=/tmp/buncache COREPACK_HOME=/tmp/corepack COREPACK_ENABLE_DOWNLOAD_PROMPT=0
export YARN_ENABLE_TELEMETRY=0 YARN_GLOBAL_FOLDER=/tmp/yarnberry YARN_CACHE_FOLDER=/tmp/yarncache
PNPM=pnpm@12.26.0

# yarn 1 and corepack share a prefix; Yarn 4 has its own, since both bring a `yarn`.
yarn1() { node /tmp/yarn1/lib/node_modules/yarn/bin/yarn.js "$@"; }
berry() { node /tmp/berry/lib/node_modules/@yarnpkg/cli-dist/bin/yarn.js "$@"; }
corepack() { node /tmp/yarn1/lib/node_modules/corepack/dist/corepack.js "$@"; }
client_tools() {
  npm install -g --prefix /tmp/yarn1 yarn@1.22.22 corepack@0.37.0 >/dev/null
  npm install -g --prefix /tmp/berry @yarnpkg/cli-dist@4.19.0 >/dev/null
}
toolchains() { # toolchains <dir>: install the tools its mise.toml names, and put them on PATH
  (cd "$1" && mise install -q)
  eval "$(cd "$1" && mise env -s bash)"
}
PINS="berry:yarn@4.19.0 pnpm:pnpm@10.12.1 classic:yarn@1.22.22"
pins() { # pins <dir>: corepack writes each package manager, and its hash, into a package.json
  local p
  for p in $PINS; do (cd "$1/corepack/${p%%:*}" && corepack use "${p#*:}" >/dev/null); done
}

projects() { # projects <dir>: the manifests, no lockfiles
  mkdir -p "$1"/go "$1"/npm "$1"/pnpm "$1"/uv
  printf 'module example.com/probe\n\ngo 1.24\n\nrequire (\n\tgithub.com/google/uuid v1.6.0\n\tgolang.org/x/text v0.21.0\n)\n' > "$1/go/go.mod"
  printf 'package main\n\nimport (\n\t"github.com/google/uuid"\n\t"golang.org/x/text/language"\n)\n\nfunc main() { _, _ = uuid.NewString(), language.English }\n' > "$1/go/main.go"
  printf '{"name":"probe","version":"1.0.0","dependencies":{"@types/ms":"0.7.34","ms":"2.1.3"}}\n' > "$1/npm/package.json"
  cp "$1/npm/package.json" "$1/pnpm/package.json"
  printf '[project]\nname = "probe"\nversion = "1.0.0"\nrequires-python = ">=3.13"\ndependencies = ["idna==3.10", "six==1.17.0"]\n' > "$1/uv/pyproject.toml"
  # The tools berth's presets install.
  mkdir -p "$1"/mise "$1"/cargo/src "$1"/ruby "$1"/bun "$1"/yarn1 "$1"/berry "$1"/corepack/berry "$1"/corepack/pnpm "$1"/corepack/classic
  printf '[tools]\nnode = "26.14.0"\ngo = "1.27.5"\npython = "3.13.18"\nruby = "3.4.7"\nrust = "1.100.1"\nbun = "1.4.5"\nuv = "0.13.15"\n' > "$1/mise/mise.toml"
  printf '[package]\nname = "probe"\nversion = "1.0.0"\nedition = "2021"\n\n[dependencies]\ncfg-if = "=1.0.0"\nitoa = "=1.0.14"\n' > "$1/cargo/Cargo.toml"
  : > "$1/cargo/src/lib.rs"
  printf 'source "https://rubygems.org"\n\ngem "rack", "3.1.8"\ngem "rake", "13.2.1"\n' > "$1/ruby/Gemfile"
  printf '{"name":"probe","version":"1.0.0","dependencies":{"@types/ms":"0.7.34","esbuild":"0.25.0","ms":"2.1.3"}}\n' > "$1/bun/package.json"
  cp "$1/bun/package.json" "$1/berry/package.json"
  cp "$1/npm/package.json" "$1/yarn1/package.json"
  local p
  for p in $PINS; do printf '{"name":"probe","version":"1.0.0"}\n' > "$1/corepack/${p%%:*}/package.json"; done
}
same() { cmp -s "$1" "$2" || { echo "$2 differs from the one made against the registry:"; diff "$1" "$2" | head -20; exit 1; }; }

d=/work/direct
if [ "$mode" = baseline ]; then
  uv python install 3.13 >/dev/null
  projects "$d"
  (cd "$d/go" && go mod tidy)
  (cd "$d/npm" && npm install >/dev/null)
  (cd "$d/pnpm" && npx -y "$PNPM" install --lockfile-only >/dev/null)
  (cd "$d/uv" && uv lock -q)
  client_tools
  # `mise install` adds to the lockfile `mise lock` wrote: each is kept.
  (cd "$d/mise" && : > mise.lock && mise lock -q && cp mise.lock mise.lock.fresh)
  toolchains "$d/mise"
  (cd "$d/cargo" && cargo generate-lockfile -q)
  (cd "$d/ruby" && bundle install >/dev/null)
  (cd "$d/bun" && bun install >/dev/null)
  (cd "$d/yarn1" && yarn1 install >/dev/null)
  (cd "$d/berry" && berry install >/dev/null)
  pins "$d"
  echo "ok: lockfiles made against the registries"
  exit 0
fi

m=/work/mirror
if [ "$mode" = yarn1 ]; then
  (cd "$m/yarn1" && cp "$d/yarn1/yarn.lock" . && yarn1 install --frozen-lockfile --cache-folder /tmp/yarn1a >/dev/null && same "$d/yarn1/yarn.lock" yarn.lock)
  (cd "$m/yarn1" && rm -rf node_modules yarn.lock && yarn1 install --cache-folder /tmp/yarn1b >/dev/null && same "$d/yarn1/yarn.lock" yarn.lock)
  echo "ok: yarn 1, with registry.yarnpkg.com allowed"
  exit 0
fi

mirror=$(cat /etc/claude-env/mirror)
# shellcheck disable=SC2154  # set by mirror-env.sh, under the name npm reads
[ "$GOPROXY" = "$mirror/go" ] && [ "$npm_config_registry" = "$mirror/npm/" ] && [ "$PIP_INDEX_URL" = "$mirror/pypi/simple/" ] \
  || { echo "the shell doesn't point at the mirror: GOPROXY=${GOPROXY:-} npm=${npm_config_registry:-} pip=${PIP_INDEX_URL:-}"; exit 1; }
for url in https://registry.npmjs.org/ms https://proxy.golang.org/golang.org/x/text/@v/list https://sum.golang.org/latest \
    https://pypi.org/simple/six/ https://files.pythonhosted.org/ https://registry.yarnpkg.com/ms \
    https://index.crates.io/config.json https://static.crates.io/ https://rubygems.org/names https://static.rust-lang.org/ \
    https://dl.google.com/go/ https://nodejs.org/dist/index.json https://mise-versions.jdx.dev/data/node.toml; do
  if curl -sS -o /dev/null --max-time 8 "$url" 2>/dev/null; then echo "a registry is reachable: $url"; exit 1; fi
done
export UV_PYTHON_DOWNLOADS=never
projects "$m"

# Go: from the lockfile, then from nothing. The checksum database is asked through the mirror.
(cd "$m/go" && cp "$d/go/go.sum" . && go build ./... && same "$d/go/go.sum" go.sum && same "$d/go/go.mod" go.mod)
(cd "$m/go" && rm go.sum && GOMODCACHE=/tmp/gomod2 GOPATH=/tmp/gopath2 go mod tidy && same "$d/go/go.sum" go.sum && same "$d/go/go.mod" go.mod)
echo "ok: go"

# npm: ci leaves the lockfile alone, and install writes the registry's addresses, not the mirror's.
(cd "$m/npm" && cp "$d/npm/package-lock.json" . && npm ci >/dev/null && same "$d/npm/package-lock.json" package-lock.json)
(cd "$m/npm" && rm -rf node_modules package-lock.json && npm_config_cache=/tmp/npmcache2 npm install >/dev/null && same "$d/npm/package-lock.json" package-lock.json)
echo "ok: npm"
# pnpm takes tarball addresses as they are: the mirror's, for it.
(cd "$m/pnpm" && cp "$d/pnpm/pnpm-lock.yaml" . && npx -y "$PNPM" install --frozen-lockfile >/dev/null && same "$d/pnpm/pnpm-lock.yaml" pnpm-lock.yaml)
echo "ok: pnpm"

# uv: the lockfile keeps PyPI's addresses.
(cd "$m/uv" && cp "$d/uv/uv.lock" . && uv sync -q --locked && same "$d/uv/uv.lock" uv.lock)
(cd "$m/uv" && rm -r uv.lock .venv && UV_CACHE_DIR=/tmp/uvcache2 uv lock -q && same "$d/uv/uv.lock" uv.lock)
echo "ok: uv"
"$(uv python find)" -m venv /tmp/pipvenv
/tmp/pipvenv/bin/pip install -q --disable-pip-version-check --no-cache-dir six==1.17.0 idna==3.10
echo "ok: pip"

# The toolchains come through the mirror, and mise.lock keeps their own addresses.
(cd "$m/mise" && : > mise.lock && mise lock -q && same "$d/mise/mise.lock.fresh" mise.lock && cp "$d/mise/mise.lock" .)
toolchains "$m/mise"
same "$d/mise/mise.lock" "$m/mise/mise.lock"
echo "ok: mise"
# The versions mise's package tools choose from.
for t in cargo:just gem:rake pipx:black; do
  [ -n "$(mise latest "$t")" ] || { echo "mise latest $t found nothing"; exit 1; }
done
echo "ok: mise's cargo:, gem: and pipx: versions"

(cd "$m/cargo" && cp "$d/cargo/Cargo.lock" . && cargo fetch -q --locked && same "$d/cargo/Cargo.lock" Cargo.lock)
(cd "$m/cargo" && rm Cargo.lock && cargo generate-lockfile -q && same "$d/cargo/Cargo.lock" Cargo.lock)
echo "ok: cargo"

(cd "$m/ruby" && cp "$d/ruby/Gemfile.lock" . && bundle install >/dev/null && same "$d/ruby/Gemfile.lock" Gemfile.lock)
(cd "$m/ruby" && rm Gemfile.lock && BUNDLE_PATH=/tmp/bundle2 bundle install >/dev/null && same "$d/ruby/Gemfile.lock" Gemfile.lock)
gem install --no-document thor -v 1.3.2 >/dev/null
echo "ok: bundler and gem"

(cd "$m/bun" && cp "$d/bun/bun.lock" . && bun install --frozen-lockfile >/dev/null && same "$d/bun/bun.lock" bun.lock)
(cd "$m/bun" && rm -rf node_modules bun.lock && BUN_INSTALL_CACHE_DIR=/tmp/buncache2 bun install >/dev/null && same "$d/bun/bun.lock" bun.lock)
echo "ok: bun"

client_tools
(cd "$m/berry" && cp "$d/berry/yarn.lock" . && berry install --immutable >/dev/null && same "$d/berry/yarn.lock" yarn.lock)
(cd "$m/berry" && rm -rf node_modules yarn.lock && YARN_GLOBAL_FOLDER=/tmp/yarnberry2 YARN_CACHE_FOLDER=/tmp/yarncache2 berry install >/dev/null && same "$d/berry/yarn.lock" yarn.lock)
echo "ok: yarn 4"

pins "$m"
for p in $PINS; do same "$d/corepack/${p%%:*}/package.json" "$m/corepack/${p%%:*}/package.json"; done
echo "ok: corepack"

# yarn 1 is not served: without its registry it fails, and writes no address of the mirror's.
(cd "$m/yarn1" && cp "$d/yarn1/yarn.lock" .)
if (cd "$m/yarn1" && yarn1 install --frozen-lockfile --cache-folder /tmp/yarn1c --network-timeout 5000 >/dev/null 2>&1); then echo "yarn 1 installed with no registry allowed"; exit 1; fi
same "$d/yarn1/yarn.lock" "$m/yarn1/yarn.lock"
rm "$m/yarn1/yarn.lock"
if (cd "$m/yarn1" && yarn1 install --cache-folder /tmp/yarn1d --network-timeout 5000 >/dev/null 2>&1); then echo "yarn 1 installed with no registry allowed"; exit 1; fi
if grep -q mirror.berth.internal "$m/yarn1/yarn.lock" 2>/dev/null; then echo "yarn 1 wrote the mirror's address"; exit 1; fi
echo "ok: yarn 1 fails closed"

# The mirror reads, and only the registries it names.
refused() { # refused <status> <curl args>...
  local want=$1 got; shift
  got=$(curl -s -o /dev/null -w '%{http_code}' --max-time 15 "$@")
  [ "$got" = "$want" ] || { echo "$*: $got, not $want"; exit 1; }
}
refused 405 -X POST "$mirror/npm/-/npm/v1/security/advisories/bulk"
refused 405 -X PUT --data x "$mirror/npm/probe"
refused 405 -X POST --data x "$mirror/pypi/simple/six/"
refused 403 "$mirror/go/example.org/x/@v/list"
refused 404 "$mirror/https://example.org/"
refused 405 -X POST --data x "$mirror/rubygems/api/v1/gems"
refused 405 -X PUT --data x "$mirror/crates/api/v1/crates/new"
refused 405 -X POST --data x "$mirror/github/oven-sh/bun/releases/download/v1/x"
refused 404 "$mirror/github/acme/widgets/releases/download/v1/x.tar.gz"
echo "ok: POST and PUT refused; a module host and a repo that aren't listed refused"
