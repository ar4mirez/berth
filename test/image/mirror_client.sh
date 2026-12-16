#!/usr/bin/env bash
# The package mirror from inside an org (.github/workflows/image.yml). Run as node, twice over the
# same /work: `baseline`, with the registries reachable, writes the lockfiles; `mirror`, in an org
# in mirror mode behind the firewall, installs from them and writes them again, and they must be the
# same, byte for byte. go is mounted at /opt/go and uv at /opt/uv.
set -euo pipefail
mode=$1
export PATH="/opt/go/bin:/opt/uv:$PATH"
export GOTOOLCHAIN=local GOMODCACHE=/tmp/gomod GOFLAGS=-modcacherw
export UV_PYTHON_INSTALL_DIR=/work/python UV_PYTHON=3.13 UV_CACHE_DIR=/tmp/uvcache UV_LINK_MODE=copy
export npm_config_cache=/tmp/npmcache npm_config_fund=false npm_config_update_notifier=false
PNPM=pnpm@12.26.0

projects() { # projects <dir>: the manifests, no lockfiles
  mkdir -p "$1"/go "$1"/npm "$1"/pnpm "$1"/uv
  printf 'module example.com/probe\n\ngo 1.24\n\nrequire (\n\tgithub.com/google/uuid v1.6.0\n\tgolang.org/x/text v0.21.0\n)\n' > "$1/go/go.mod"
  printf 'package main\n\nimport (\n\t"github.com/google/uuid"\n\t"golang.org/x/text/language"\n)\n\nfunc main() { _, _ = uuid.NewString(), language.English }\n' > "$1/go/main.go"
  printf '{"name":"probe","version":"1.0.0","dependencies":{"@types/ms":"0.7.34","ms":"2.1.3"}}\n' > "$1/npm/package.json"
  cp "$1/npm/package.json" "$1/pnpm/package.json"
  printf '[project]\nname = "probe"\nversion = "1.0.0"\nrequires-python = ">=3.13"\ndependencies = ["idna==3.10", "six==1.17.0"]\n' > "$1/uv/pyproject.toml"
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
  echo "ok: lockfiles made against the registries"
  exit 0
fi

mirror=$(cat /etc/claude-env/mirror)
# shellcheck disable=SC2154  # set by mirror-env.sh, under the name npm reads
[ "$GOPROXY" = "$mirror/go" ] && [ "$npm_config_registry" = "$mirror/npm/" ] && [ "$PIP_INDEX_URL" = "$mirror/pypi/simple/" ] \
  || { echo "the shell doesn't point at the mirror: GOPROXY=${GOPROXY:-} npm=${npm_config_registry:-} pip=${PIP_INDEX_URL:-}"; exit 1; }
for url in https://registry.npmjs.org/ms https://proxy.golang.org/golang.org/x/text/@v/list https://sum.golang.org/latest \
    https://pypi.org/simple/six/ https://files.pythonhosted.org/; do
  if curl -sS -o /dev/null --max-time 8 "$url" 2>/dev/null; then echo "a registry is reachable: $url"; exit 1; fi
done
export UV_PYTHON_DOWNLOADS=never
m=/work/mirror
projects "$m"

# Go: from the lockfile, then from nothing. The checksum database is asked through the mirror.
(cd "$m/go" && cp "$d/go/go.sum" . && go build ./... && same "$d/go/go.sum" go.sum && same "$d/go/go.mod" go.mod)
(cd "$m/go" && rm go.sum && GOMODCACHE=/tmp/gomod2 GOPATH=/tmp/gopath2 go mod tidy && same "$d/go/go.sum" go.sum && same "$d/go/go.mod" go.mod)
echo "ok: go"

# npm: ci leaves the lockfile alone, and install writes the registry's addresses, not the mirror's.
(cd "$m/npm" && cp "$d/npm/package-lock.json" . && npm ci >/dev/null && same "$d/npm/package-lock.json" package-lock.json)
(cd "$m/npm" && rm -r node_modules package-lock.json && npm_config_cache=/tmp/npmcache2 npm install >/dev/null && same "$d/npm/package-lock.json" package-lock.json)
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
echo "ok: POST and PUT refused; a module host that isn't listed refused"
