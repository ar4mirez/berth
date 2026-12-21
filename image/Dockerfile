# One image for every org. Org-specific state lives in bind mounts, never in the image.
# Every version below is pinned, and every download is checked against its sha256 before use (#39).
# A bump changes a version and its checksums together (#69; the checksums come
# from the project's own published checksum file). Debian's packages come from the digest-pinned
# base's signed apt repos.
FROM node:26-bookworm-slim@sha256:4a5807762790d6e489c993634938788d597859e636be4c5219f4f3690119ba2f

# pin: datasource=npm depName=@anthropic-ai/claude-code
ARG CLAUDE_CODE_PINNED=2.1.345
ARG CLAUDE_CODE_INTEGRITY=sha512-mwifXFrbs/WOR1o1l8ID+yRf4WJX8NHnsJa9ptIXQ6fa0x3V2daTM+reUH+1TweENbxwLVa05UwdPDbCiiL3cg==
# pin: datasource=github-releases depName=tsl0922/ttyd
ARG TTYD_VERSION=1.7.7
ARG TTYD_SHA256_AMD64=8a217c968aba172e0dbf3f34447218dc015bc4d5e59bf51db2f2cd12b7be4f55
ARG TTYD_SHA256_ARM64=b38acadd89d1d396a0f5649aa52c539edbad07f4bc7348b27b4f4b7219dd4165
# pin: datasource=github-releases depName=jdx/mise
ARG MISE_VERSION=v2026.12.14
ARG MISE_SHA256_AMD64=84f22ab67d913ff12e98d6275c0a5aa4d11bcfa6cd2e55deda364982575c336a
ARG MISE_SHA256_ARM64=ccb47c46a9e728ab2fb7943219d8ea42ab290084febd5fe090253d1a6484aba7
# pin: datasource=github-releases depName=cli/cli
ARG GH_VERSION=v2.107.0
ARG GH_SHA256_AMD64=3ff57ee1d323cf8ccb836f8fa4e59b9490aec0ebf596478e90f2ddd796bbb270
ARG GH_SHA256_ARM64=2aa49071b5cc4665ae6f3af7d513f874fa9a648daf0aa4107f0630444ffbca1f
# CLAUDE_CODE_VERSION (from org.env, through compose) overrides the pin; empty means the pin.
ARG CLAUDE_CODE_VERSION=
ARG TARGETARCH

RUN apt-get update && apt-get install -y --no-install-recommends \
      git openssh-client openssh-server tmux tini sudo less vim-tiny \
      iptables ipset iproute2 dnsutils dnsmasq-base curl ca-certificates jq ripgrep fd-find \
      procps locales unzip xz-utils bzip2 zstd file age gnupg \
      build-essential pkg-config autoconf bison libssl-dev zlib1g-dev libyaml-dev libffi-dev \
      libreadline-dev libgdbm-dev libncurses-dev libsqlite3-dev libbz2-dev liblzma-dev \
    && sed -i 's/# en_US.UTF-8/en_US.UTF-8/' /etc/locale.gen && locale-gen \
    && rm -rf /var/lib/apt/lists/*

# gh: the upstream release (Debian's is years behind and lacks current auth flags).
RUN case "${TARGETARCH:-amd64}" in amd64) sum=$GH_SHA256_AMD64;; arm64) sum=$GH_SHA256_ARM64;; *) echo "unsupported arch" >&2; exit 1;; esac \
    && v="${GH_VERSION#v}" && t="gh_${v}_linux_${TARGETARCH:-amd64}" \
    && curl -fsSL -o /tmp/gh.tar.gz "https://github.com/cli/cli/releases/download/${GH_VERSION}/$t.tar.gz" \
    && echo "$sum  /tmp/gh.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/gh.tar.gz -C /tmp && install -m 755 "/tmp/$t/bin/gh" /usr/local/bin/gh \
    && rm -rf /tmp/gh.tar.gz "/tmp/$t" && gh --version | head -1

# ttyd isn't packaged for bookworm; use the upstream static build.
RUN case "${TARGETARCH:-amd64}" in amd64) a=x86_64 sum=$TTYD_SHA256_AMD64;; arm64) a=aarch64 sum=$TTYD_SHA256_ARM64;; *) echo "unsupported arch" >&2; exit 1;; esac \
    && curl -fsSL -o /usr/local/bin/ttyd "https://github.com/tsl0922/ttyd/releases/download/${TTYD_VERSION}/ttyd.$a" \
    && echo "$sum  /usr/local/bin/ttyd" | sha256sum -c - \
    && chmod +x /usr/local/bin/ttyd && ttyd --version

# mise: lets Claude install toolchains on demand (go, python/uv, ruby, rust, java...).
# Build deps above cover tools mise has to compile (e.g. ruby).
RUN case "${TARGETARCH:-amd64}" in amd64) a=x64 sum=$MISE_SHA256_AMD64;; arm64) a=arm64 sum=$MISE_SHA256_ARM64;; *) echo "unsupported arch" >&2; exit 1;; esac \
    && curl -fsSL -o /usr/local/bin/mise "https://github.com/jdx/mise/releases/download/${MISE_VERSION}/mise-${MISE_VERSION}-linux-$a" \
    && echo "$sum  /usr/local/bin/mise" | sha256sum -c - \
    && chmod +x /usr/local/bin/mise && mise --version

# node keeps the base image's UID/GID here; the entrypoint makes it the host user's at start
# (uid-remap.sh, #38), so one image fits every host user.
RUN usermod -p '*' node \
    && mkdir -p /workspace /home/node/.claude /home/node/.mise /run/sshd /etc/ssh/authorized_keys \
    && chown -R node:node /workspace /home/node

# dnsmasq's own user: only it may ask the resolver outside the container (init-firewall.sh).
RUN useradd --system --uid 453 --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin berth-dns
# The egress proxy's own user, and where it logs: its folder is its own and root's, so nothing a
# session runs reads what it was asked for (the names are the session's own choice).
RUN useradd --system --uid 454 --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin berth-proxy \
    && install -d -m 700 -o berth-proxy -g berth-proxy /var/log/berth-egress
# Where `berth fw <org> narrow` leaves its list: root's, and gone with the container.
RUN install -d -m 755 -o root -g root /var/lib/berth-firewall

# The pinned version: the registry's integrity for it must be the pinned one, and npm then checks
# the tarball against it. A version set in org.env is installed as asked (npm still verifies it).
RUN v="${CLAUDE_CODE_VERSION:-$CLAUDE_CODE_PINNED}" \
    && if [ "$v" = "$CLAUDE_CODE_PINNED" ]; then \
         test "$(npm view "@anthropic-ai/claude-code@$v" dist.integrity)" = "${CLAUDE_CODE_INTEGRITY}" \
           || { echo "claude-code $v: registry integrity differs from the pin" >&2; exit 1; }; \
       fi \
    && npm install -g "@anthropic-ai/claude-code@$v" && npm cache clean --force

COPY sshd_config /etc/ssh/sshd_config.d/claude-env.conf
COPY tmux.conf /etc/tmux.conf
COPY init-firewall.sh entrypoint.sh rc-supervisor.sh /usr/local/bin/
COPY bashrc.sh /etc/profile.d/claude-env.sh
# Enforced for every session (incl. ones spawned from claude.ai): latest Opus, no permission prompts, no attribution.
COPY managed-settings.json /etc/claude-code/managed-settings.json
# Org-independent instructions every session loads (how to install tools, firewall, layout, general rules).
# AGENTS.md links to the same file, so other agents get the same rules (Codex reads ~/.codex/AGENTS.md).
COPY CLAUDE.md /etc/claude-code/CLAUDE.md
RUN chmod +x /usr/local/bin/*.sh \
    && ln -s CLAUDE.md /etc/claude-code/AGENTS.md \
    && install -d -o node -g node /home/node/.codex && ln -s /etc/claude-code/AGENTS.md /home/node/.codex/AGENTS.md \
    && chown -h node:node /home/node/.codex/AGENTS.md \
    && sed -i '1i . /etc/profile.d/claude-env.sh  # before the non-interactive early return' /home/node/.bashrc

# Repo allowlist. The org's git key is mounted under a root-only dir; `node` reaches GitHub only through
# git-ssh-guard (via a single sudo rule), which checks every fetch/push against /config/repos.txt.
# repo-guard.js is the Claude-side PreToolUse hook (wired in managed-settings.json).
# mirror-env.sh points the package clients at berth's mirror, for an org in mirror mode.
# root-path.sh keeps node's own folders off the PATH of what runs as root.
COPY repo-policy.sh repo-guard.js mirror-env.sh root-path.sh secrets-env.sh uid-remap.sh /usr/local/lib/claude-env/
# github.com has a second transport (#103): when the org's gh CLI is signed in, git-transport points
# git at git-remote-berth, which uses gh's token over HTTPS for the same registered repos. Its rules
# are in a file git's system config includes; the image ships the SSH ones.
COPY git-ssh-guard git-remote-berth git-transport berth-secret-drop /usr/local/bin/
# berth-proc: supervised processes (#216), started with `docker exec -u node … berth-proc start`.
COPY berth-proc /usr/local/bin/
# berth-tools: the org's pinned tools (#216), installed by the entrypoint at each start.
COPY berth-tools /usr/local/bin/
# berth-asks: what the firewall refused and the owner is asked about. The entrypoint runs its
# recorder as root; a session runs it to see the state, and its Claude hook says what was refused.
COPY berth-asks /usr/local/bin/
# berth-egress-proxy: the way out for a session (docs/guides/firewall.md#the-egress-proxy). init-firewall.sh
# starts it as berth-proxy, and the rules let only that user reach what a name resolves to (root: GitHub's SSH and HTTPS, a listed GitLab's or Bitbucket's SSH).
COPY berth-egress-proxy /usr/local/bin/
RUN chmod 755 /usr/local/bin/git-ssh-guard /usr/local/bin/git-remote-berth /usr/local/bin/git-transport /usr/local/bin/berth-secret-drop /usr/local/bin/berth-proc /usr/local/bin/berth-tools /usr/local/bin/berth-asks /usr/local/bin/berth-egress-proxy \
    && chmod 644 /usr/local/lib/claude-env/* \
    && install -d -m 700 -o root -g root /opt/claude-secrets \
    && printf '%s\n' 'Defaults!/usr/local/bin/git-ssh-guard env_keep += "GIT_PROTOCOL"' \
         'node ALL=(root) NOPASSWD: /usr/local/bin/git-ssh-guard' > /etc/sudoers.d/git-ssh-guard \
    && chmod 440 /etc/sudoers.d/git-ssh-guard && visudo -cf /etc/sudoers.d/git-ssh-guard \
    && git config --system core.sshCommand "sudo -n /usr/local/bin/git-ssh-guard" \
    && git config --system ssh.variant ssh \
    && git config --system protocol.berth.allow always \
    && git config --system url."git@gitlab.com:".insteadOf "https://gitlab.com/" \
    && git config --system url."git@bitbucket.org:".insteadOf "https://bitbucket.org/" \
    && mkdir -p /etc/claude-env \
    && git config --system include.path /etc/claude-env/git-transport.gitconfig \
    && GIT_TRANSPORT=ssh /usr/local/bin/git-transport apply

# What a session reaches goes through the egress proxy (init-firewall.sh starts it): HTTPS_PROXY
# and NODE_USE_ENV_PROXY (Node's own fetch) say where, and a program that ignores them has no route.
# The mirror, and this container itself, are reached direct. After every RUN above, which download.
ENV HTTPS_PROXY=http://127.0.0.1:3128 \
    https_proxy=http://127.0.0.1:3128 \
    NO_PROXY=mirror.berth.internal,localhost,127.0.0.1 \
    no_proxy=mirror.berth.internal,localhost,127.0.0.1 \
    NODE_USE_ENV_PROXY=1

ENV LANG=en_US.UTF-8 \
    SHELL=/bin/bash \
    CLAUDE_CONFIG_DIR=/home/node/.claude \
    DISABLE_AUTOUPDATER=1 \
    ANTHROPIC_MODEL=opus \
    EDITOR=vi \
    MISE_DATA_DIR=/home/node/.mise/data \
    MISE_CONFIG_DIR=/home/node/.mise/config \
    MISE_CACHE_DIR=/home/node/.mise/cache \
    MISE_STATE_DIR=/home/node/.mise/state \
    MISE_YES=1 \
    MISE_TRUSTED_CONFIG_PATHS=/workspace \
    CARGO_HOME=/home/node/.mise/cargo \
    RUSTUP_HOME=/home/node/.mise/rustup \
    GOPATH=/home/node/.mise/go \
    XDG_CACHE_HOME=/home/node/.mise/xdg-cache \
    PATH=/home/node/.mise/data/shims:/home/node/.mise/cargo/bin:/home/node/.mise/go/bin:/home/node/.local/bin:$PATH

WORKDIR /workspace
EXPOSE 2222 7681
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/entrypoint.sh"]
