#!/bin/sh
# Usage: s6_visible.sh <prompt> [Gemini approval flags...]
# Creates a fresh workspace and leaves the pane available to inspect or attach.
set -eu
if [ "$#" -lt 1 ]; then
  echo "Usage: $0 <prompt> [Gemini approval flags...]" >&2
  exit 2
fi
gemini=$(command -v gemini) || { echo "Gemini CLI is required" >&2; exit 1; }
prompt=$1; shift
work=$(mktemp -d)
mkdir -p "$work/cwd/.gemini"
printf 'S6-READ\n' > "$work/cwd/probe.txt"
pf=$(mktemp "$work/prompt.XXXXXX")
printf '%s' "$prompt" > "$pf"
id=$(uuidgen | tr '[:upper:]' '[:lower:]')
socket="s6-$id"

cat > "$work/hook.sh" <<'HOOK'
#!/bin/sh
{
  printf '\n=== %s INTERCOM_SPAWN=%s\n' "$1" "${INTERCOM_SPAWN-}"
  pid=$PPID
  while [ "$pid" -gt 1 ]; do
    ps -o pid=,ppid=,comm= -p "$pid" || break
    pid=$(ps -o ppid= -p "$pid" | tr -d ' ')
    [ -n "$pid" ] || break
  done
  cat
  printf '\n'
} >> "$HOOKLOG"
printf '{}\n'
HOOK

python3 - "$work/hook.sh" > "$work/cwd/.gemini/settings.json" <<'PY'
import json
import shlex
import sys

events = ("SessionStart", "BeforeAgent", "AfterAgent", "SessionEnd")
json.dump({
    "hooksConfig": {"enabled": True},
    "hooks": {event: [{"hooks": [{
        "type": "command", "command": f"/bin/sh {shlex.quote(sys.argv[1])} {event}",
        "timeout": 10000,
    }]}] for event in events},
}, sys.stdout)
PY

# Set remain-on-exit before the agent starts, including for immediate CLI errors.
printf 'set -g remain-on-exit on\n' > "$work/tmux.conf"
"$gemini" --version
printf 'Workspace: %s/cwd\nSession id: %s\nHook log: %s/hooks.log\n' "$work" "$id" "$work"
tmux -L "$socket" -f "$work/tmux.conf" new-session -d -P -F '#{socket_path} #{pane_id} #{pane_pid}' \
  -s gemini -c "$work/cwd" -- \
  /bin/sh -c 'p=$(cat "$1"); rm -f "$1"; shift; exec "$@" "$p"' sh "$pf" \
  /usr/bin/env -u INTERCOM_RUN -u INTERCOM_SESSION_ID INTERCOM_SPAWN="$id" PATH="$PATH" \
  HOOKLOG="$work/hooks.log" "$gemini" --session-id "$id" "$@" -i
printf 'Capture: tmux -L %s capture-pane -p -t gemini\n' "$socket"
printf 'Attach:  tmux -L %s attach -t gemini\n' "$socket"
printf 'Cleanup: tmux -L %s kill-server\n' "$socket"
