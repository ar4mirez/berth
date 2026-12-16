# Repo allowlist helpers, shared by the git guard and the workspace sweep (sourced, not executed).
# Registry: /config/repos.txt, one repo per line:  <dir> <clone-url> [branch]   (# comments)
# <clone-url> "local" = a repo created with `berth repo new --local` that has no remote yet.
# It lives on the read-only /config mount, so nothing inside the container can add to it.

REPOS_FILE="${REPOS_FILE:-/config/repos.txt}"
# Managed checkouts (`berth repo checkouts`), one per line:  <dir prefix> <repo> <relay program> <socket dir>
# Read-only in the container, like repos.txt. Not taken from the environment.
CHECKOUTS_FILE=/config/checkouts.txt

# repo_canon <url|owner/repo|upload-pack path> [host] -> host/path, or nothing if it isn't an acceptable repo.
# The rules are in docs/repo-policy.md, and testdata/canon.tsv pins them for this, repo-guard.js and berth.
# Always returns 0 (callers run under set -e). Written for bash 3.2 too: ccenv sources it on macOS.
repo_canon() {
  local LC_ALL=C   # ASCII-only matching and tr, whatever the caller's locale
  local u="${1:-}" host="${2:-}" path rest scheme auth port def last
  # Regexes live in variables: bash 3.2 and 5 disagree on quoting inside [[ =~ ]].
  local re_port='^[0-9]{1,5}$' re_seg='^[a-z0-9._~-]+$'
  local re_host='^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'
  case "$u" in ""|*[!!-~]*) return 0 ;; esac   # printable ASCII only, no spaces
  case "$host" in *[!!-~]*) return 0 ;; esac
  u=$(printf '%s' "$u" | tr 'A-Z' 'a-z')
  host=$(printf '%s' "$host" | tr 'A-Z' 'a-z')

  if [[ "$u" == *://* ]]; then                                       # URL
    scheme="${u%%://*}" rest="${u#*://}"
    case "$scheme" in ssh|git+ssh|ssh+git) def=22 ;; https) def=443 ;; http) def=80 ;; *) return 0 ;; esac
    case "$rest" in */*) ;; *) return 0 ;; esac
    auth="${rest%%/*}" path="${rest#*/}"
    auth="${auth##*@}"
    if [[ "$auth" == *:* ]]; then
      port="${auth##*:}" auth="${auth%:*}"
      [[ "$port" =~ $re_port ]] || return 0
      [ "$((10#$port))" -eq "$def" ] || return 0
    fi
    host="$auth"
    [ -n "$host" ] || return 0
  elif [[ "$u" == *:* && "${u%%:*}" != */* ]]; then                  # scp-like [user@]host:path
    auth="${u%%:*}" path="${u#*:}"
    host="${auth##*@}"
    [ -n "$host" ] || return 0
  else                                                               # bare path
    path="$u"
  fi

  local parts=() segs=() p
  IFS=/ read -r -a parts <<< "$path"
  for p in "${parts[@]+"${parts[@]}"}"; do
    if [ -n "$p" ]; then segs+=("$p"); fi
  done
  if [ -z "$host" ]; then
    if [ "${#segs[@]}" -ge 2 ] && [[ "${segs[0]}" == *.* ]]; then
      host="${segs[0]}" segs=("${segs[@]:1}")
    else
      host=github.com
    fi
  fi
  [ "${#segs[@]}" -ge 1 ] || return 0
  last="${segs[${#segs[@]}-1]}"
  while [[ "$last" == *.git && "${#last}" -gt 4 ]]; do last="${last%.git}"; done
  segs[${#segs[@]}-1]="$last"
  for p in "${segs[@]}"; do
    [[ "$p" =~ $re_seg ]] || return 0
    case "$p" in .|..) return 0 ;; esac
  done
  [[ "$host" =~ $re_host ]] || return 0
  local IFS=/
  printf '%s/%s\n' "$host" "${segs[*]}"
}

repo_entries() {  # prints "dir canon url branch" for each registered repo
  [ -f "$REPOS_FILE" ] || return 0
  local line dir url branch c
  # "|| [ -n "$line" ]" keeps a last line that has no newline; a trailing CR is ignored.
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    IFS=$' \t' read -r dir url branch _ <<< "$line"
    case "$dir" in ""|\#*) continue ;; esac
    [ -n "$url" ] || continue
    if [ "$url" = local ]; then printf '%s local/%s local %s\n' "$dir" "$dir" "${branch:--}"; continue; fi
    c=$(repo_canon "$url")
    # No canonical form: the dir stays registered (not swept), but "-" matches no repo.
    printf '%s %s %s %s\n' "$dir" "${c:--}" "$url" "${branch:--}"
  done < "$REPOS_FILE"
}

repo_allowed_canon() { [ -n "$1" ] && [ "$1" != - ] && repo_entries | awk '{print $2}' | grep -qxF "$1"; }
repo_allowed_dir()   { repo_entries | awk '{print $1}' | grep -qxF "$1"; }

# checkout_path <path>: absolute and plain: no . or .., no empty segment, nothing a shell or ext:: splits.
checkout_path() {
  local LC_ALL=C re='^(/[A-Za-z0-9._+@-]+)+$'
  [[ "$1" =~ $re ]] || return 1
  case "$1/" in */./*|*/../*) return 1 ;; esac
}

# checkout_entries: "<prefix> <canon> <relay program> <socket dir>" for each line of checkouts.txt
# that keeps every rule (docs/repo-policy.md#managed-checkouts). Any other line allows nothing.
checkout_entries() {
  [ -f "$CHECKOUTS_FILE" ] || return 0
  local LC_ALL=C line prefix repo prog dir extra c
  local re_prefix='^[A-Za-z0-9][A-Za-z0-9._-]*-$'
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    IFS=$' \t' read -r prefix repo prog dir extra <<< "$line"
    case "$prefix" in ""|\#*) continue ;; esac
    [ -n "$dir" ] && [ -z "$extra" ] || continue
    [[ "$prefix" =~ $re_prefix ]] || continue
    checkout_path "$prog" && checkout_path "$dir" || continue
    case "$prog" in /workspace/*|/tmp/*) continue ;; esac
    case "$dir" in /run/berth-mounts/*) ;; *) continue ;; esac
    c=$(repo_canon "$repo")
    [ -n "$c" ] || continue
    printf '%s %s %s %s\n' "$prefix" "$c" "$prog" "$dir"
  done < "$CHECKOUTS_FILE"
}

# repo_checkout_dir <name>: is /workspace/<name> a managed checkout: its name starts with a registered
# prefix (and is longer than it), and the repo that prefix is bound to is still in repos.txt.
repo_checkout_dir() {
  local LC_ALL=C name="$1" prefix canon rest re='^[A-Za-z0-9._-]+$'
  [[ "$name" =~ $re ]] || return 1
  while read -r prefix canon rest; do
    if [[ "$name" == "$prefix"?* ]] && repo_allowed_canon "$canon"; then return 0; fi
  done < <(checkout_entries)
  return 1
}

# repo_sweep [workspace] [quarantine] [log]: what entrypoint.sh runs every 30 seconds. Whatever is in
# the workspace and is neither a registered repo nor a managed checkout (a real folder, not a link)
# is moved to quarantine (REPO_POLICY=enforce), or only logged (warn). .claude (Claude's project
# settings) is always allowed.
repo_sweep() {
  local ws="${1:-/workspace}" q="${2:-/quarantine}" log="${3:-/run/repo-policy.log}" e name into="" at dest n
  [[ "$OSTYPE" != linux* ]] || into=-T
  for e in "$ws"/* "$ws"/.[!.]* "$ws"/..?*; do
    [ -e "$e" ] || [ -L "$e" ] || continue
    name=$(basename "$e")
    [ "$name" = .claude ] && continue
    repo_allowed_dir "$name" && continue
    [ -d "$e" ] && [ ! -L "$e" ] && repo_checkout_dir "$name" && continue
    if [ "${REPO_POLICY:-enforce}" = enforce ] && [ -d "$q" ]; then
      # /quarantine is node's: something left at the name is passed over for a free one, and -T keeps
      # a link that appears there anyway from taking root's move into the folder it points at.
      # (GNU mv's; the image's.)
      at=$(date +%Y%m%d-%H%M%S) n=0
      dest="$q/$name.$at"
      while [ -e "$dest" ] || [ -L "$dest" ]; do n=$((n + 1)); dest="$q/$name.$at.$n"; done
      if mv $into "$e" "$dest"; then
        echo "$(date -Is) quarantined /workspace/$name (not a registered repo)" >> "$log"
      else
        echo "$(date -Is) could not quarantine /workspace/$name (not a registered repo)" >> "$log"
      fi
    else
      echo "$(date -Is) unregistered: /workspace/$name" >> "$log"
    fi
  done
}
