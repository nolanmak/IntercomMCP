#!/bin/sh
# Logs hook event name, stdin payload, pid ancestry and env to $HOOKLOG.
LOG=${HOOKLOG:-/tmp/hooks.log}
{ echo "=== $(date +%T) event=$1 pid=$$ ppid=$PPID"; ps -o pid=,ppid=,comm= -p $PPID; env | grep -E '^(CLAUDE|CODEX|INTERCOM)' ; cat; echo; } >> "$LOG"
