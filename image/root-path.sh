# shellcheck shell=bash
# shellcheck disable=SC2123  # PATH is what is being rebuilt
# Sourced by the image's scripts that run as root. The image's PATH starts with folders node writes
# to (mise shims, ~/.local/bin), where a session could leave a file named like anything root runs.
# Root drops them; BERTH_SESSION_PATH keeps the whole PATH for what is then started as node.
: "${BERTH_SESSION_PATH:=$PATH}"
export BERTH_SESSION_PATH
IFS=: read -r -a _berth_dirs <<< "$PATH"
PATH=""
for _berth_dir in "${_berth_dirs[@]}"; do
  case "$_berth_dir" in
    /home/*|/workspace*) ;;
    /*) PATH="${PATH:+$PATH:}$_berth_dir" ;;
  esac
done
unset _berth_dirs _berth_dir
export PATH
