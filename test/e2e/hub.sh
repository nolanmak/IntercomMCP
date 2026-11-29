#!/bin/sh
# Stage 2 integration test: a local hub (wrangler dev, fake GitHub) and two
# daemons acting as two machines. Agents are simulated: a fake `codex` binary
# accepts queued messages and hook events are sent with `intercom hook`.
# Needs: Go-built intercom ($IC), node + the hub's node_modules, python3.
set -eu
: "${IC:=$(command -v intercom)}"
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
W=$(mktemp -d /tmp/intercom-hub-e2e.XXXX)
PORT=${PORT:-8787}
AGENT=""; DA=""; DB=""; GHPID=""; HUBPID=""
GHPORT=${GHPORT:-8790}
pass=0 fail=0
ok()  { pass=$((pass+1)); echo "PASS: $*"; }
bad() { fail=$((fail+1)); echo "FAIL: $*"; }
cleanup() { kill $GHPID $HUBPID $DA $DB $AGENT 2>/dev/null || true; wait 2>/dev/null || true; }
trap cleanup EXIT

# Fake GitHub: token "gh-<id>-<login>" is user <id>.
cat > "$W/gh.py" <<'PY'
import http.server, json, re, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        m = re.match(r"Bearer gh-(\d+)-([a-z0-9-]+)$", self.headers.get("authorization", ""))
        if self.path != "/user" or not m:
            self.send_response(401); self.end_headers(); return
        b = json.dumps({"id": int(m[1]), "login": m[2]}).encode()
        self.send_response(200); self.send_header("content-type", "application/json"); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
python3 "$W/gh.py" $GHPORT & GHPID=$!

(cd "$ROOT/hub" && npx wrangler dev --port $PORT --var GITHUB_API:http://127.0.0.1:$GHPORT --persist-to "$W/hubstate" > "$W/hub.log" 2>&1) & HUBPID=$!
i=0; until curl -sf "http://127.0.0.1:$PORT/v1/healthz" >/dev/null; do i=$((i+1)); [ $i -gt 60 ] && { cat "$W/hub.log"; exit 1; }; sleep 1; done

# Fake codex: records queued messages.
cat > "$W/codex" <<'SH'
#!/bin/sh
[ "$1" = queue ] || exit 1
shift; while [ $# -gt 0 ]; do case $1 in --thread) T=$2; shift;; --message) M=$2; shift;; esac; shift; done
printf '%s\n' "$M" > "$FAKE_DIR/queued-$T.txt"
echo "Queued message x for thread $T."
SH
chmod +x "$W/codex"

start() { # start <name>
	mkdir -p "$W/$1"
	INTERCOM_HOME="$W/$1" INTERCOM_CODEX_BIN="$W/codex" FAKE_DIR="$W" "$IC" daemon > "$W/$1.log" 2>&1 &
}
ic() { h=$1; shift; INTERCOM_HOME="$W/$h" "$IC" "$@"; }
hook() { # hook <home> <agent> <event> <session> [last message]
	printf '{"session_id":"%s","cwd":"%s","last_assistant_message":"%s"}' "$4" "$W/work-$4" "${5:-}" |
		INTERCOM_HOME="$W/$1" INTERCOM_AGENT_PID=$AGENT "$IC" hook "$2" "$3" > /dev/null
}

sleep 3600 & AGENT=$!
start a; DA=$!; start b; DB=$!; sleep 1
ic a login --hub "http://127.0.0.1:$PORT" --github-token gh-42-tester --machine dev-a > /dev/null && ok "login a" || bad "login a"
ic b login --hub "http://127.0.0.1:$PORT" --github-token gh-42-tester --machine dev-b > /dev/null && ok "login b" || bad "login b"
sleep 2

mkdir -p "$W/work-cx1"
hook b codex SessionStart cx1
sleep 1
ic a sessions | grep -q "dev-b/work-cx1" && ok "cross-device session list" || bad "session list: $(ic a sessions 2>&1)"

# a -> b with a simulated Codex turn and auto-reply
id=$(ic a send dev-b/work-cx1 "say hi")
sleep 2
[ -f "$W/queued-cx1.txt" ] && grep -q "say hi" "$W/queued-cx1.txt" && ok "delivered via hub to codex-queue" || bad "not delivered: $(ic a status "$id")"
hook b codex UserPromptSubmit cx1
hook b codex Stop cx1 "hi from b"
sleep 2
ic a status "$id" | grep -q "hi from b" && ok "reply routed back across devices" || bad "reply: $(ic a status "$id")"

# offline delivery: stop b, send, restart b
kill $DB; wait $DB 2>/dev/null || true; rm -f "$W/queued-cx1.txt"
id2=$(ic a send dev-b/work-cx1 "while you were away")
sleep 1
ic a status "$id2" | grep -q stored_at_hub && ok "stored at hub while offline" || bad "offline status: $(ic a status "$id2")"
start b; DB=$!; sleep 4
[ -f "$W/queued-cx1.txt" ] && ok "delivered after reconnect" || bad "no delivery after reconnect: $(ic a status "$id2")"

# unknown session fails fast
id3=$(ic a send dev-b/nope "x" 2>/dev/null || true)
sleep 1
ic a status "$id3" 2>/dev/null | grep -q no_such_session && ok "unknown remote session fails" || bad "unknown session: $id3"

# cross-user is rejected before sending
ic a send someone-else/dev-b/x "x" 2>&1 | grep -q rejected_cross_user && ok "cross-user rejected" || bad "cross-user"

# revoke b from a: b is signed out
ic a revoke dev-b > /dev/null && sleep 2 && ic b whoami | grep -q "signed_out" && ok "revoked device signs out" || bad "revoke: $(ic b whoami)"

echo "== $pass passed, $fail failed"
[ $fail -eq 0 ]
