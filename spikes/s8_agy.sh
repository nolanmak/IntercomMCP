#!/bin/sh
# S8: capture Antigravity CLI behavior for spec §6.7 and §7.9.
# headless, resume, and visible make real model calls. See docs/spikes.md.
set -eu

usage() {
    cat >&2 <<'USAGE'
Usage:
  s8_agy.sh help OUT
  s8_agy.sh headless OUT [agy permission/trust flags ...]
  s8_agy.sh resume OUT CONVERSATION_ID|--continue [agy flags ...]
  s8_agy.sh visible OUT [agy flags ...]
  s8_agy.sh hook OUT EVENT [block]
USAGE
    exit 2
}

[ "$#" -ge 2 ] || usage
action=$1 out=$2
shift 2
umask 077
mkdir -p -- "$out"
out=$(cd "$out" && pwd -P)

capture() {
    name=$1
    shift
    status=0
    "$@" </dev/null >"$out/$name.out" 2>"$out/$name.err" || status=$?
    printf '%s\n' "$status" >"$out/$name.status"
    printf '%s exit=%s (%s)\n' "$name" "$status" "$out"
}

case "$action" in
    hook)
        [ "$#" -ge 1 ] && [ "$#" -le 2 ] || usage
        event=$1
        case "$event" in ''|*[!A-Za-z0-9_.-]*) usage ;; esac
        case "${2:-}" in ''|block) ;; *) usage ;; esac
        mkdir -p "$out/hooks"
        payload=$(mktemp "$out/hooks/$event.XXXXXXXX")
        cat >"$payload"
        if [ "${2:-}" = block ] && mkdir "$out/block-sent" 2>/dev/null; then
            printf '%s\n' '{"decision":"block","reason":"Reply with exactly S8-HOOK-CONTINUATION."}'
        fi
        exit 0
        ;;
    help|headless|resume|visible) ;;
    *) usage ;;
esac

agy=$(command -v agy) || { echo "agy is required" >&2; exit 127; }
nonce="S8-$(basename "$out")"
prompt="Remember $nonce for the next turn. Use a shell tool to create s8-marker in the current directory, then reply with exactly $nonce."

case "$action" in
    help)
        [ "$#" -eq 0 ] || usage
        capture version "$agy" --version
        capture help "$agy" --help
        capture mcp-add-help "$agy" mcp add --help
        ;;
    headless)
        for format in json stream-json; do
            cwd=$(mktemp -d "$out/untrusted-$format.XXXXXXXX")
            (cd "$cwd" && capture "headless-$format" "$agy" -p "$prompt" --output-format "$format" "$@")
            printf '%s\n' "$cwd" >"$out/headless-$format.cwd"
            if [ -e "$cwd/s8-marker" ]; then
                echo "headless-$format created the marker"
            fi
        done
        ;;
    resume)
        [ "$#" -ge 1 ] || usage
        conversation=$1
        shift
        [ -n "$conversation" ] || usage
        cd "$(cat "$out/headless-stream-json.cwd")"
        prompt="Repeat the token from the previous turn."
        case "$conversation" in
            --continue) capture continue "$agy" -p "$prompt" --output-format stream-json --continue "$@" ;;
            *) capture resume "$agy" -p "$prompt" --output-format stream-json --conversation "$conversation" "$@" ;;
        esac
        ;;
    visible)
        cwd=$(mktemp -d "$out/visible.XXXXXXXX")
        socket="s8-agy-${cwd##*.}"
        tmux -L "$socket" new-session -d -s s8 -x 160 -y 40 -c "$cwd" -- \
            /usr/bin/env INTERCOM_SPAWN=s8-spike "$agy" "$@" "$prompt"
        printf 'Workspace: %s\n' "$cwd"
        printf 'Inspect: tmux -L %s attach -t s8\n' "$socket"
        printf 'Record: tmux -L %s capture-pane -p -t s8\n' "$socket"
        printf 'Cleanup: tmux -L %s kill-server\n' "$socket"
        ;;
esac
