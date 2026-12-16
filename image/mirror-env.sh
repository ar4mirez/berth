# Sourced by entrypoint.sh, by every shell (bashrc.sh) and by berth's `docker exec`, so it is POSIX
# sh: for an org in mirror mode (berth fw <org> mirror on, docs/guides/mirror.md), point each
# package client at the mirror. A variable the org or the shell already has is left as it is. The
# address is the host's (/config/mirror), which entrypoint.sh copies here at each start.
if [ -r /etc/claude-env/mirror ]; then
  _m=""
  read -r _m < /etc/claude-env/mirror || :
  case "$_m" in
    http://*)
      _h=${_m#http://}; _h=${_h%%:*}
      # Go: no ",direct", so a module the mirror refuses is not fetched another way. The checksum
      # database stays on, and is reached through the mirror.
      export GOPROXY="${GOPROXY:-$_m/go}"
      # npm keeps registry.npmjs.org's addresses in package-lock.json. It can't audit here: that is
      # a POST, which the mirror refuses.
      export npm_config_registry="${npm_config_registry:-$_m/npm/}"
      export npm_config_audit="${npm_config_audit:-false}"
      # pnpm, yarn, corepack and bun each read their own.
      export PNPM_CONFIG_REGISTRY="${PNPM_CONFIG_REGISTRY:-$_m/npm/}"
      export YARN_NPM_REGISTRY_SERVER="${YARN_NPM_REGISTRY_SERVER:-$_m/npm}"
      export YARN_UNSAFE_HTTP_WHITELIST="${YARN_UNSAFE_HTTP_WHITELIST:-$_h}"
      export COREPACK_NPM_REGISTRY="${COREPACK_NPM_REGISTRY:-$_m/npm}"
      export BUN_CONFIG_REGISTRY="${BUN_CONFIG_REGISTRY:-$_m/npm/}"
      # pip
      export PIP_INDEX_URL="${PIP_INDEX_URL:-$_m/pypi/simple/}"
      export PIP_TRUSTED_HOST="${PIP_TRUSTED_HOST:-$_h}"
      # uv (0.13.13 and later): a proxy index keeps PyPI's addresses in uv.lock. Variables, not
      # uv.toml: an older uv ignores them, and refuses a config file with settings it doesn't know.
      if [ -z "${UV_PROXY_INDEX:-}" ]; then
        export UV_PROXY_INDEX="berth=$_m/pypi/simple/"
        export UV_PROXY_INDEX_BERTH_PROXY_FOR="https://pypi.org/simple/"
        export UV_PROXY_INDEX_BERTH_ARTIFACT_BASE_URL="$_m/pypi/files/packages/"
        case ",${UV_PREVIEW_FEATURES:-}," in
          *,proxy-index,*) ;;
          *) export UV_PREVIEW_FEATURES="${UV_PREVIEW_FEATURES:+$UV_PREVIEW_FEATURES,}proxy-index" ;;
        esac
      fi
      ;;
  esac
  unset _m _h
fi
