#!/bin/sh
# S7: compare Claude headless --output-format json with stream-json --verbose (spec D20).
# Prints the reply text and error flag from each format for a success, a permission denial
# (default and dontAsk) and a resume of an unknown session.
set -u
d=$(mktemp -d); cd "$d"
p_ok="Reply with exactly: NONCE-71"
p_deny="Use the Bash tool to run exactly: touch $d/made.txt . Then reply with one word: DONE or DENIED."
show() { python3 - "$1" "$2" <<'PY'
import json,sys
a=open(sys.argv[1]).read().strip(); s=[json.loads(l) for l in open(sys.argv[2]) if l.strip()]
j=json.loads(a) if a else {}
r=[l for l in s if l.get('type')=='result']
r=r[-1] if r else {}
print(' json:', repr(j.get('result')), j.get('is_error'), '| stream-json:', repr(r.get('result')), r.get('is_error'))
PY
}
run() { name=$1; shift
  claude -p --output-format json "$@" > "$name.json" 2>/dev/null; e1=$?
  claude -p --output-format stream-json --verbose "$@" > "$name.jsonl" 2>/dev/null; e2=$?
  printf '%s exits %s %s' "$name" "$e1" "$e2"; show "$name.json" "$name.jsonl"; }
run ok --permission-mode default "$p_ok"
run deny-default --permission-mode default "$p_deny"
run deny-dontask --permission-mode dontAsk "$p_deny"
run resume-missing --resume "$(uuidgen | tr A-Z a-z)" "hi"
