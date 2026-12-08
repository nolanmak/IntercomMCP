#!/bin/sh
# S7: launch an agent interactively in tmux the way a visible spawn does (spec §7.9),
# with hook logging, then print the pane and the hook log.
# Usage: s7_visible.sh <claude|codex> <cwd> <prompt> [agent flags...]
# Claude: hooks come from spikes/s7_settings.json (HOOKLOG); Codex uses its configured hooks.
set -eu
agent=$1; cwd=$2; prompt=$3; shift 3
here=$(cd "$(dirname "$0")" && pwd)
pf=$(mktemp); printf '%s' "$prompt" > "$pf"
export HOOKLOG=${HOOKLOG:-/tmp/s7-hooks.log}
extra=""
[ "$agent" = claude ] && extra="--settings $here/s7_settings.json"
tmux -L s7spike start-server \; set -g remain-on-exit on
tmux -L s7spike new-session -d -P -F '#{socket_path} #{pane_id} #{pane_pid}' -s "s7-$agent" -x 200 -y 50 -c "$cwd" -- \
  /bin/sh -c 'p=$(cat "$1"); rm -f "$1"; shift; exec "$@" "$p"' sh "$pf" \
  /usr/bin/env -u INTERCOM_RUN -u INTERCOM_SESSION_ID INTERCOM_SPAWN=spike-token PATH="$PATH" HOOKLOG="$HOOKLOG" \
  "$(command -v "$agent")" "$@" $extra
sleep 25
tmux -L s7spike capture-pane -p -t "s7-$agent" | grep -v '^[[:space:]]*$' | tail -20
echo "--- hooks ($HOOKLOG)"; grep -E '^===|INTERCOM_SPAWN' "$HOOKLOG" 2>/dev/null || echo "(none)"
echo "cleanup: tmux -L s7spike kill-server"
