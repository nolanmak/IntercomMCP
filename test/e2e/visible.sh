#!/bin/sh
# Stage 4d exit test (spec §14): visible spawns of each agent that passed its
# spike, driven for real in tmux. Skips an agent that isn't installed.
#
# Assumes: Claude Code and Codex installed and logged in, tmux >= 3.2,
# `intercom` built (pass IC=/path/to/intercom). Isolated INTERCOM_HOME and
# CODEX_HOME under $E2E; never edits ~/.claude or ~/.codex.
# Real model calls: each case asks the agent to echo a random nonce.
set -eu
: "${IC:=$(command -v intercom)}"
: "${E2E:=/tmp/intercom-e2e-visible}"
export IC E2E
HERE=$(cd "$(dirname "$0")" && pwd)
S=intercom-e2e-visible
pass=0 fail=0
ok()   { pass=$((pass+1)); echo "PASS: $*"; }
bad()  { fail=$((fail+1)); echo "FAIL: $*"; }
skip() { echo "SKIP: $*"; }
nonce() { printf '%s-%s' "$1" "$(od -An -N3 -tu4 /dev/urandom | tr -d ' ')"; }
icx()  { INTERCOM_HOME="$E2E/home" "$IC" "$@"; }
pane() { tmux capture-pane -p -t "$S:$1" | grep -v '^$' | tail -"${2:-8}"; }
waitfor() { i=0; while [ $i -lt "$3" ]; do pane "$1" 30 | grep -q "$2" && return 0; sleep 1; i=$((i+1)); done; return 1; }
icpanes() { tmux -L intercom ls -F '#{session_name}' 2>/dev/null || true; }

pkill -f "$E2E/codex/packages" 2>/dev/null || true
tmux -L intercom kill-server 2>/dev/null || true
rm -rf "$E2E"
sh "$HERE/env.sh"
mkdir -p "$E2E/bin" "$E2E/work/trusted" "$E2E/untrusted"
work=$(cd "$E2E/work" && pwd -P); untrusted=$(cd "$E2E/untrusted" && pwd -P)
# The daemon resolves agents on its PATH: wrap claude so it loads the test's
# hook settings (Codex reads hooks from the test CODEX_HOME).
real_claude=$(command -v claude || true)
if [ -n "$real_claude" ]; then
	printf '#!/bin/sh\nexec "%s" --settings "%s/claude/settings.json" "$@"\n' "$real_claude" "$E2E" > "$E2E/bin/claude"
	chmod +x "$E2E/bin/claude"
fi
printf 'spawn_roots = ["%s", "%s"]\n' "$work" "$untrusted" > "$E2E/home/policy.toml"

tmux kill-session -t "=$S" 2>/dev/null || true
tmux new-session -d -s $S -n daemon "PATH=$E2E/bin:\$PATH INTERCOM_HOME=$E2E/home CODEX_HOME=$E2E/codex $IC daemon 2>&1 | tee $E2E/daemon.log"
sleep 1

# One-time trust, as a human would (spec O10): Claude trusts the spawn root,
# Codex trusts the test hooks.
if [ -n "$real_claude" ]; then
	tmux new-window -t $S -n trust-claude -c "$work" "claude --settings $E2E/claude/settings.json; sleep 60"
	waitfor trust-claude "trust this folder" 30 && { tmux send-keys -t $S:trust-claude Down Enter; sleep 3; }
	tmux kill-window -t $S:trust-claude
fi
if command -v codex >/dev/null; then
	tmux new-window -t $S -n trust-codex -c "$work" "CODEX_HOME=$E2E/codex INTERCOM_HOME=$E2E/home codex; sleep 60"
	waitfor trust-codex "Hooks need review" 40 && { tmux send-keys -t $S:trust-codex 2; sleep 0.5; tmux send-keys -t $S:trust-codex Enter; }
	sleep 3; tmux kill-window -t $S:trust-codex
fi

case_agent() { # case_agent <agent>
	a=$1; dir="$work/vis-$a"; mkdir -p "$dir"
	n=$(nonce V$a); r=$(icx send --spawn-agent "$a" --spawn-cwd "$dir" --visible "Reply with exactly $n and nothing else." --wait --timeout 4m || true)
	echo "$r" | grep -q "$n" && ok "$a visible spawn ($n)" || { bad "$a visible spawn: $r"; return; }
	name="vis-$a"
	icpanes | grep -q "^ic-$name-" && ok "$a pane on tmux -L intercom" || bad "$a pane missing: $(icpanes)"
	sleep 3
	m=$(nonce W$a); r=$(icx send "$name" "Reply with exactly $m and nothing else." --wait --timeout 4m || true)
	echo "$r" | grep -q "$m" && ok "$a second message via normal adapters ($m)" || bad "$a second message: $r"
	icx forget "$name"; sleep 1
	icpanes | grep -q "^ic-$name-" && bad "$a pane left after forget" || ok "$a forget killed the pane"
}

if [ -n "$real_claude" ]; then case_agent claude; else skip "claude not installed"; fi
if command -v codex >/dev/null; then case_agent codex; else skip "codex not installed"; fi
skip "gemini: spike S6 not run (visible spawn refused)"

# Never registers: an untrusted folder shows Claude's trust dialog and no hook fires.
if [ -n "$real_claude" ]; then
	mkdir -p "$untrusted/never"
	id=$(icx send --spawn-agent claude --spawn-cwd "$untrusted/never" --visible "hi" 2>/dev/null | head -1)
	sleep 70 # spawn_deadline is 60 s
	st=$(icx status "$id" 2>&1 || true)
	echo "$st" | grep -q "spawn_failed" && echo "$st" | grep -qi "trust" && ok "unregistered spawn fails with the pane text" || bad "never registers: $st"
	icpanes | grep -q "^ic-never-" && bad "pane left after a failed spawn" || ok "failed spawn's pane killed"
fi

echo "== $pass passed, $fail failed"
[ "${KEEP:-0}" = 1 ] || { tmux kill-session -t "=$S"; tmux -L intercom kill-server 2>/dev/null; pkill -f "$E2E/codex/packages" 2>/dev/null || true; }
[ $fail -eq 0 ]
