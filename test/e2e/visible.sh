#!/bin/sh
# Stage 4d. Pass IC=/path/to/intercom and VISIBLE_CWD=/path/to/a/trusted/workspace.
# Installed agents need working logins and Intercom hooks. For Codex, use a
# dedicated, preconfigured CODEX_HOME so no existing shared app-server can
# retain another daemon's INTERCOM_HOME. This test makes real model calls.
# Set VISIBLE_FAKE_ONLY=1 to run just the local never-registers case.
set -eu
: "${IC:=$(command -v intercom)}"
command -v tmux >/dev/null || { echo "SKIP: tmux is not installed"; exit 0; }
scratch=$(mktemp -d /tmp/intercom-visible.XXXXXX)
export INTERCOM_HOME="$scratch/home" TMUX_TMPDIR="$scratch"
unset TMUX TMUX_PANE
daemon_pid=
stop_daemon() {
    if [ -n "$daemon_pid" ]; then
        kill "$daemon_pid" 2>/dev/null || true
        wait "$daemon_pid" 2>/dev/null || true
        daemon_pid=
    fi
}
cleanup() {
    stop_daemon
    tmux -L intercom kill-server 2>/dev/null || true
    rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

start_daemon() {
    "$IC" daemon >"$scratch/daemon.log" 2>&1 &
    daemon_pid=$!
    attempts=0
    until "$IC" sessions --json > /dev/null 2>&1; do
        attempts=$((attempts+1))
        if [ "$attempts" -ge 10 ] || ! kill -0 "$daemon_pid" 2>/dev/null; then
            cat "$scratch/daemon.log" >&2
            return 1
        fi
        sleep 1
    done
}

set_root() {
    mkdir -p "$INTERCOM_HOME"
    python3 - "$1" >"$INTERCOM_HOME/policy.toml" <<'PY'
import json, sys
print("spawn_roots = [" + json.dumps(sys.argv[1]) + "]")
PY
}

wait_status() {
    until_time=$(($(date +%s)+$3))
    while [ "$(date +%s)" -lt "$until_time" ]; do
        summary=$("$IC" status "$1" 2>&1 || true)
        if printf '%s\n' "$summary" | grep -Fq "$2"; then
            return 0
        fi
        sleep 1
    done
    printf '%s\n' "$summary" >&2
    cat "$scratch/daemon.log" >&2
    return 1
}

assert_no_pane() {
    if tmux -L intercom list-sessions >/dev/null 2>&1; then
        tmux -L intercom list-sessions >&2
        return 1
    fi
}

if [ "${VISIBLE_FAKE_ONLY:-0}" != 1 ]; then
    for agent in claude codex; do
        if ! command -v "$agent" >/dev/null; then
            echo "SKIP: $agent is not installed"
            continue
        fi
        : "${VISIBLE_CWD:?set VISIBLE_CWD to a trusted directory with working Intercom hooks}"
        cwd=$(cd "$VISIBLE_CWD" && pwd -P)
        set_root "$cwd"
        if [ -z "$daemon_pid" ]; then start_daemon; fi
        nonce=$(od -An -N4 -tx4 /dev/urandom | tr -d ' ')
        result=$("$IC" send --visible --spawn-agent "$agent" --spawn-cwd "$cwd" \
            "Reply with exactly first-$nonce.")
        id=$(printf '%s\n' "$result" | sed -n '1p')
        session=$(printf '%s\n' "$result" | sed -n 's/^intercom attach //p')
        [ -n "$session" ]
        wait_status "$id" "status:  replied" 180
        printf '%s\n' "$summary" | grep -Fq "first-$nonce"
        result=$("$IC" send "$session" "Reply with exactly second-$nonce." --wait --timeout 3m)
        printf '%s\n' "$result" | grep -Fq "second-$nonce"
        "$IC" forget "$session"
        assert_no_pane
        echo "PASS: $agent visible spawn, follow-up and forget"
    done
fi

stop_daemon
mkdir -p "$scratch/work"
cat >"$scratch/claude-never-registers" <<'SH'
#!/bin/sh
printf 'visible-test: waiting for workspace trust\n'
exit 0
SH
chmod +x "$scratch/claude-never-registers"
export INTERCOM_CLAUDE_BIN="$scratch/claude-never-registers"
cwd=$(cd "$scratch/work" && pwd -P)
set_root "$cwd"
start_daemon
result=$("$IC" send --visible --spawn-agent claude --spawn-cwd "$cwd" "Never registers.")
id=$(printf '%s\n' "$result" | sed -n '1p')
wait_status "$id" "spawn_failed" 80
printf '%s\n' "$summary" | grep -Fq "visible-test: waiting for workspace trust"
assert_no_pane
echo "PASS: registration timeout captured the pane and removed it"
