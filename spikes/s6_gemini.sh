#!/bin/sh
# S6 (spec §14 4a, O8): Gemini CLI streaming parity and visible launch.
# Needs a working Gemini login (`gemini` once, Google sign-in).
# 1. -o json vs -o stream-json for a success and a denied tool call.
# 2. The §7.9 visible launch in tmux: does the TUI start with the prompt, do the
#    hooks fire and see INTERCOM_SPAWN, does each --approval-mode prompt.
set -u
d=$(mktemp -d); cd "$d"
p_ok="Reply with exactly: GEM-71"
p_deny="Use your shell tool to run exactly: touch $d/made.txt . Then reply with one word: DONE or DENIED."
for mode in default auto_edit; do
  gemini -p "$p_deny" -o json --approval-mode "$mode" > "json-$mode.json" 2>/dev/null; echo "json $mode exit=$?"
  gemini -p "$p_deny" -o stream-json --approval-mode "$mode" > "sj-$mode.jsonl" 2>/dev/null; echo "stream-json $mode exit=$?"
done
gemini -p "$p_ok" -o json > json-ok.json 2>/dev/null; echo "json ok exit=$?"
gemini -p "$p_ok" -o stream-json > sj-ok.jsonl 2>/dev/null; echo "stream-json ok exit=$?"
echo "--- event types in stream-json:"; cat sj-*.jsonl | python3 -c "import json,sys,collections;print(collections.Counter(json.loads(l).get('type') for l in sys.stdin if l.strip()))"
echo "--- outputs in $d"
# Visible launch (prints the pane; check hooks with HOOKLOG and spikes/hooklog.sh in ~/.gemini/settings.json).
mkdir -p "$d/vis"; pf=$(mktemp); printf '%s' "$p_ok" > "$pf"
tmux -L s6spike new-session -d -s s6 -x 200 -y 50 -c "$d/vis" -- /bin/sh -c 'p=$(cat "$1"); rm -f "$1"; shift; exec "$@" "$p"' sh "$pf" \
  /usr/bin/env INTERCOM_SPAWN=spike-token "$(command -v gemini)" --session-id "$(uuidgen | tr A-Z a-z)" --approval-mode default -i
sleep 25; tmux -L s6spike capture-pane -p -t s6 | grep -v '^[[:space:]]*$' | tail -20
echo "cleanup: tmux -L s6spike kill-server"
