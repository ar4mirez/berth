# Sourced by entrypoint.sh, by every shell (bashrc.sh) and by berth's `docker exec`, so it is POSIX
# sh: for an org in mirror mode (berth fw <org> mirror on, docs/guides/mirror.md), point each
# package client at the mirror. A variable the org or the shell already has is left as it is. The
# address is the host's (/config/mirror), which entrypoint.sh copies here at each start. What a
# client can only be told in a file (cargo, gem), entrypoint.sh writes.
#
# No client's lockfile may change because of the mirror (test/image/mirror_client.sh).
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
      # pnpm reads its own.
      export PNPM_CONFIG_REGISTRY="${PNPM_CONFIG_REGISTRY:-$_m/npm/}"
      # corepack, for the package manager a package.json names
      export COREPACK_NPM_REGISTRY="${COREPACK_NPM_REGISTRY:-$_m/npm}"
      # Yarn 2 and later; yarn.lock has no addresses. Yarn 1 reads npm's setting above, and the
      # mirror hands it registry.yarnpkg.com's tarball addresses (docs/guides/mirror.md).
      export YARN_NPM_REGISTRY_SERVER="${YARN_NPM_REGISTRY_SERVER:-$_m/npm}"
      export YARN_UNSAFE_HTTP_WHITELIST="${YARN_UNSAFE_HTTP_WHITELIST:-$_h}"
      # Bun reads its own.
      export BUN_CONFIG_REGISTRY="${BUN_CONFIG_REGISTRY:-$_m/npm/}"
      # Bundler: the mirror stands in for rubygems.org, which Gemfile and Gemfile.lock go on naming.
      export BUNDLE_MIRROR__RUBYGEMS__ORG="${BUNDLE_MIRROR__RUBYGEMS__ORG:-$_m/rubygems/}"
      export BUNDLE_MIRROR__INDEX__RUBYGEMS__ORG="${BUNDLE_MIRROR__INDEX__RUBYGEMS__ORG:-$_m/rubygems/}"
      # gem
      if [ -z "${GEMRC:-}" ] && [ -r /etc/claude-env/gemrc ]; then
        export GEMRC=/etc/claude-env/gemrc
      fi
      # Toolchains. mise downloads through the mirror, and mise.lock keeps the real addresses. This
      # takes the place of any url_replacements in a mise config file.
      if [ -z "${MISE_URL_REPLACEMENTS:-}" ]; then
        _r="\"https://mise-versions.jdx.dev/\":\"$_m/mise-versions/\""
        _r="$_r,\"https://tuf-repo-cdn.sigstore.dev\":\"$_m/sigstore-tuf\""
        _r="$_r,\"https://nodejs.org/dist/\":\"$_m/nodejs/\""
        _r="$_r,\"https://unofficial-builds.nodejs.org/download/release/\":\"$_m/nodejs-unofficial/\""
        _r="$_r,\"https://dl.google.com/go/\":\"$_m/godl/\""
        _r="$_r,\"https://static.rust-lang.org/\":\"$_m/rust/\""
        _r="$_r,\"https://cache.ruby-lang.org/pub/ruby/\":\"$_m/ruby/\""
        # The versions mise's cargo:, pipx: and gem: tools choose from.
        _r="$_r,\"https://index.crates.io/\":\"$_m/crates/index/\""
        _r="$_r,\"https://pypi.org/pypi/\":\"$_m/pypi/pypi/\""
        _r="$_r,\"https://rubygems.org/api/\":\"$_m/rubygems/api/\""
        # The GitHub releases of the tools berth's presets install, and no other repo's.
        _r="$_r,\"regex:^https://github[.]com/(astral-sh/python-build-standalone|astral-sh/uv|jdx/ruby|oven-sh/bun)/releases/download/\":\"$_m/github/\$1/releases/download/\""
        export MISE_URL_REPLACEMENTS="{$_r}"
        unset _r
      fi
      # rustup, and the Node headers node-gyp builds against.
      export RUSTUP_DIST_SERVER="${RUSTUP_DIST_SERVER:-$_m/rust}"
      export RUSTUP_UPDATE_ROOT="${RUSTUP_UPDATE_ROOT:-$_m/rust/rustup}"
      export NODEJS_ORG_MIRROR="${NODEJS_ORG_MIRROR:-$_m/nodejs}"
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
