#!/bin/sh
# Stage 1 exit test (spec §14): one Claude and one Codex session on this
# machine, driven through tmux, exchange messages through intercom.
#
# Assumes: Claude Code and Codex installed and logged in, tmux available,
# `intercom` built (pass IC=/path/to/intercom). Uses an isolated INTERCOM_HOME
# and CODEX_HOME under $E2E; never edits ~/.claude or ~/.codex.
#
# Real model calls: each case asks the receiver to echo a random nonce.
# Set CLAUDE_INTERFACE=mcp to exercise the channel and MCP path instead.
set -eu
: "${IC:=$(command -v intercom)}"
: "${E2E:=/tmp/intercom-e2e}"
: "${CLAUDE_INTERFACE:=cli}"
case "$CLAUDE_INTERFACE" in cli|mcp) ;; *) exit 2 ;; esac
export IC E2E
HERE=$(cd "$(dirname "$0")" && pwd)
S=intercom-e2e
pass=0 fail=0

ok()   { pass=$((pass+1)); echo "PASS: $*"; }
bad()  { fail=$((fail+1)); echo "FAIL: $*"; }
nonce() { printf '%s-%s' "$1" "$(od -An -N3 -tu4 /dev/urandom | tr -d ' ')"; }
icx()  { INTERCOM_HOME="$E2E/home" "$IC" "$@"; }
pane() { tmux capture-pane -p -t "$S:$1" | grep -v '^$' | tail -"${2:-8}"; }
waitfor() { # waitfor <window> <text> <seconds>
	i=0; while [ $i -lt "$3" ]; do pane "$1" 30 | grep -q "$2" && return 0; sleep 1; i=$((i+1)); done; return 1
}
logwait() { # logwait <regex> <seconds>: wait for a daemon log line (agents' final answers are logged)
	i=0; while [ $i -lt "$2" ]; do grep -qE "$1" "$E2E/daemon.log" && return 0; sleep 1; i=$((i+1)); done; return 1
}
session_state() { icx sessions --json | python3 -c "import json,sys;print({s['name']:s['state'] for s in json.load(sys.stdin)}.get('$1',''))"; }

# Stop Codex app-servers left over from a previous run of this test (they
# hold a control socket inside the CODEX_HOME we are about to delete).
pkill -f "$E2E/codex/packages" 2>/dev/null || true
pkill -f "$(cd /tmp && pwd -P)/intercom-e2e/codex/packages" 2>/dev/null || true
sleep 1
rm -rf "$E2E"
sh "$HERE/env.sh"

# Codex CLI mode is refused: S9 found that its sandbox blocks the daemon socket.
rc=0
refusal=$(CODEX_HOME="$E2E/codex" icx interface cli codex 2>&1) || rc=$?
if [ "$rc" -eq 2 ] && printf '%s\n' "$refusal" | grep -q S9; then
	ok "Codex CLI interface refused with S9 reason"
else
	bad "Codex CLI interface refusal: exit $rc ($refusal)"
fi

claude_settings="$E2E/claude/settings.json"
claude_mcp="--mcp-config $E2E/claude/mcp.json --dangerously-load-development-channels server:intercom"
agent_path="$PATH"
if [ "$CLAUDE_INTERFACE" = cli ]; then
	# Exercise the switch against isolated settings. There is no registration
	# in this fixture, and the stub keeps the real Claude user scope untouched.
	claude_home="$E2E/cli-home"
	mkdir -p "$claude_home/.claude" "$claude_home/stub"
	cp "$claude_settings" "$claude_home/.claude/settings.json"
	cat > "$claude_home/stub/claude" <<'SH'
#!/bin/sh
[ "$*" = 'mcp remove --scope user intercom' ]
SH
	chmod +x "$claude_home/stub/claude"
	# A subshell: in sh, assignments before a function call would stay set, and
	# the Claude session below would then start the stub instead of Claude.
	(export HOME="$claude_home" PATH="$claude_home/stub:$PATH"; icx interface cli claude)
	claude_settings="$claude_home/.claude/settings.json"
	printf '{"mcpServers":{}}\n' > "$E2E/claude/empty-mcp.json"
	claude_mcp="--strict-mcp-config --mcp-config $E2E/claude/empty-mcp.json"
	agent_path="$claude_home/.local/bin:$PATH"
fi
tmux kill-session -t "=$S" 2>/dev/null || true
tmux new-session -d -s $S -n daemon "INTERCOM_HOME=$E2E/home $IC daemon 2>&1 | tee $E2E/daemon.log"
sleep 1

# Claude in alpha, with intercom hooks and the selected interface.
tmux new-window -t $S -n claude -c "$E2E/work/alpha" \
	"PATH='$agent_path' INTERCOM_HOME=$E2E/home claude --settings $claude_settings $claude_mcp; sleep 3600"
waitfor claude "trust this folder" 20 && { tmux send-keys -t $S:claude Down Enter; sleep 3; }
if [ "$CLAUDE_INTERFACE" = mcp ]; then
	waitfor claude "local development" 20 && tmux send-keys -t $S:claude Enter
fi
# Codex in bravo, with intercom's hooks and MCP server.
tmux new-window -t $S -n codex -c "$E2E/work/bravo" "CODEX_HOME=$E2E/codex INTERCOM_HOME=$E2E/home codex; sleep 3600"
waitfor codex "Hooks need review" 40 && { tmux send-keys -t $S:codex 2; sleep 0.5; tmux send-keys -t $S:codex Enter; }
waitfor codex "Ask Codex" 20 || true
sleep 2
tmux send-keys -t $S:codex -l "Reply with exactly READY."; sleep 0.5; tmux send-keys -t $S:codex Enter
waitfor codex "READY" 60 || true
sleep 3
icx sessions

# 1. CLI -> Codex (codex-queue adapter) with wait.
n=$(nonce CX); r=$(icx send bravo "Reply with exactly $n and nothing else." --wait --timeout 3m || true)
echo "$r" | grep -q "$n" && ok "cli -> codex ($n)" || bad "cli -> codex: $r"

# 2. CLI -> Claude (tmux in CLI mode, channel in MCP mode) with wait.
n=$(nonce CC); r=$(icx send alpha "Reply with exactly $n and nothing else." --wait --timeout 3m || true)
echo "$r" | grep -q "$n" && ok "cli -> claude ($n)" || bad "cli -> claude: $r"

# 3. Claude -> Codex through the selected agent interface.
n=$(nonce AB)
case "$CLAUDE_INTERFACE" in
	cli) prompt="Run intercom agent send bravo 'Reply with exactly $n' --agent claude --wait-s 120 using Bash with timeout 150000. Then repeat exactly what came back." ;;
	mcp) prompt="Use the intercom send tool to send session bravo the prompt 'Reply with exactly $n'. Then repeat exactly what came back." ;;
esac
tmux send-keys -t $S:claude -l "$prompt"
sleep 0.5; tmux send-keys -t $S:claude Enter
logwait "event claude Stop session=alpha .*$n" 180 && ok "claude -> codex via $CLAUDE_INTERFACE ($n)" || bad "claude -> codex via $CLAUDE_INTERFACE"

# 4. Codex -> Claude through the MCP send tool (first call needs approval).
sleep 5; n=$(nonce BA)
tmux send-keys -t $S:codex -l "Use the intercom send tool to send session alpha the prompt 'Reply with exactly $n'. Then repeat exactly what came back."
sleep 0.5; tmux send-keys -t $S:codex Enter
# Codex can take an Enter that follows a long line as part of a paste. The nonce still in the last
# lines means the prompt was not sent.
sleep 3; if pane codex 6 | grep -q "$n"; then tmux send-keys -t $S:codex Enter; fi
if waitfor codex "Allow the intercom MCP server" 60; then tmux send-keys -t $S:codex 3; sleep 0.5; tmux send-keys -t $S:codex Enter; fi
logwait "event codex Stop session=bravo .*$n" 240 && ok "codex -> claude via MCP ($n)" || bad "codex -> claude via MCP"

# 5. Policy: a denied cwd is rejected.
sleep 5
printf '[deny]\ncwd = ["%s/**"]\n' "$(cd "$E2E/work/bravo" && pwd -P)" > "$E2E/home/policy.toml"
r=$(icx send bravo "hello" 2>&1 || true)
icx status "$(echo "$r" | head -1)" 2>/dev/null | grep -q rejected_by_policy && ok "deny.cwd rejected" || bad "deny.cwd: $r"
rm -f "$E2E/home/policy.toml"

# 6. Dormant resume: end the Codex session, then message it (headless resume).
tmux kill-window -t $S:codex
i=0; while [ $i -lt 40 ] && [ "$(session_state bravo)" != dormant ]; do sleep 1; i=$((i+1)); done
st=$(session_state bravo); [ "$st" = dormant ] && ok "codex session went dormant" || bad "state after exit: $st"
n=$(nonce DR); r=$(icx send bravo "Reply with exactly $n and nothing else." --wait --timeout 5m || true)
echo "$r" | grep -q "$n" && ok "dormant resume ($n)" || bad "dormant resume: $r"

# 7. Spawn a new headless Claude session.
mkdir -p "$E2E/work/spawned"
printf 'spawn_roots = ["%s"]\n' "$(cd "$E2E/work" && pwd -P)" > "$E2E/home/policy.toml"
n=$(nonce SP); r=$(icx send --spawn-agent claude --spawn-cwd "$E2E/work/spawned" "Reply with exactly $n and nothing else." --wait --timeout 5m || true)
echo "$r" | grep -q "$n" && ok "spawn ($n)" || bad "spawn: $r"

# 7b. Watch: a headless Claude spawn's events arrive in the §7.12 order.
icx watch --json --no-backfill > "$E2E/watch.jsonl" 2>/dev/null &
wpid=$!; sleep 1
n=$(nonce WA); r=$(icx send --spawn-agent claude --spawn-cwd "$E2E/work/spawned" "Reply with exactly $n and nothing else." --wait --timeout 5m || true)
sleep 1; kill $wpid 2>/dev/null || true
order=$(python3 - "$E2E/watch.jsonl" <<'PY'
import json,sys
evs=[json.loads(l) for l in open(sys.argv[1]) if l.strip()]
mid=next((e["msg_id"] for e in evs if e.get("kind")=="msg.sent"),None)
ks=[]
for e in evs:
    if e.get("msg_id")==mid and e["kind"] not in ks: ks.append(e["kind"])
print(",".join(k for k in ks if not k.startswith("run.") or k in ("run.started","run.ended")))
PY
)
want="msg.sent,session.spawned,msg.received,run.started,run.ended,reply.sent,reply.received"
[ "$order" = "$want" ] && ok "watch event order ($n)" || bad "watch order: $order"

# 8. Daemon restart keeps sessions.
tmux respawn-window -k -t $S:daemon "INTERCOM_HOME=$E2E/home $IC daemon 2>&1 | tee -a $E2E/daemon.log"; sleep 2
icx sessions | grep -q alpha && ok "sessions survive daemon restart" || bad "sessions after restart"

# 9. Antigravity CLI (AGY=1; needs a signed-in agy): a message sent while it works arrives at its turn
# end, and its answer comes back. Hooks come from the workspace, so ~/.gemini is not touched.
if [ "${AGY:-0}" = 1 ]; then
	mkdir -p "$E2E/work/charlie/.agents"
	python3 - "$IC" "$E2E" <<'PY'
import json, sys
ic, e2e = sys.argv[1], sys.argv[2]
hook = lambda ev: [{"type": "command", "command": f"env INTERCOM_HOME={e2e}/home {ic} hook agy {ev}"}]
json.dump({"intercom": {ev: hook(ev) for ev in ["SessionStart", "PreInvocation", "Stop"]}},
          open(f"{e2e}/work/charlie/.agents/hooks.json", "w"))
PY
	(cd "$E2E/work/charlie" && agy -p "Run the shell command: sleep 15 . Then reply with exactly DONE." \
		--dangerously-skip-permissions </dev/null >/dev/null 2>&1) &
	apid=$!
	i=0; while [ $i -lt 30 ] && [ "$(session_state charlie)" != busy ]; do sleep 1; i=$((i+1)); done
	n=$(nonce AG); r=$(icx send charlie "Reply with exactly $n and nothing else." --wait --timeout 3m || true)
	echo "$r" | grep -q "$n" && ok "cli -> agy at turn end ($n)" || bad "cli -> agy: $r"
	wait $apid || true
	n=$(nonce AS); r=$(icx ask google "Reply with exactly $n and nothing else." || true)
	echo "$r" | grep -q "$n" && ok "ask google ($n)" || bad "ask google: $r"
else
	echo "SKIP: Antigravity CLI (set AGY=1)"
fi

echo "== $pass passed, $fail failed"
[ "${KEEP:-0}" = 1 ] || { tmux kill-session -t "=$S"; pkill -f "$E2E/codex/packages" 2>/dev/null || true; }
[ $fail -eq 0 ]
