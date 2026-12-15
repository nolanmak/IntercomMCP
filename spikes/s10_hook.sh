#!/bin/sh
# Capture the synthetic prompt and whether a delayed hook can finish.
set -eu

probe=$1
delay=$2
out=$3
umask 077
case "$probe" in claude|codex) ;; *) exit 2 ;; esac
case "$delay" in ''|*[!0-9]*) exit 2 ;; esac

run=$(mktemp -d "$out/$probe.XXXXXXXX")
jq -er 'select(.hook_event_name == "UserPromptSubmit") | .prompt | strings' >"$run/prompt"
date +%s >"$run/started"
sleep "$delay"
date +%s >"$run/finished"

case "$probe" in
    claude)
        printf '%s\n' '{"decision":"block","reason":"S10 Claude hook finished"}'
        ;;
    codex)
        nonce="S10-${run##*.}"
        printf '%s\n' "$nonce" >"$run/expected"
        jq -cn --arg context "Reply with exactly $nonce." \
            '{hookSpecificOutput:{hookEventName:"UserPromptSubmit",additionalContext:$context}}'
        ;;
esac
