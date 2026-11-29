#!/usr/bin/env python3
"""Spike S1: minimal MCP stdio server declaring claude/channel. When the file
$S1_TRIGGER appears, it pushes its contents as a channel notification."""
import json, os, sys, threading, time
LOG = os.environ.get("S1_LOG", "/tmp/s1.log")
TRIG = os.environ.get("S1_TRIGGER", "/tmp/s1-trigger")
lock = threading.Lock()
def log(*a):
    with open(LOG, "a") as f: f.write(time.strftime("%H:%M:%S ") + " ".join(map(str, a)) + "\n")
def send(obj):
    with lock:
        sys.stdout.write(json.dumps(obj) + "\n"); sys.stdout.flush()
    log("OUT", json.dumps(obj)[:300])
def watcher():
    while True:
        if os.path.exists(TRIG):
            body = open(TRIG).read(); os.remove(TRIG)
            send({"jsonrpc": "2.0", "method": "notifications/claude/channel",
                  "params": {"content": body, "meta": {"msg_id": "msg_spike", "sender": "spike"}}})
        time.sleep(0.5)
log("start pid", os.getpid(), "ppid", os.getppid(), "env CLAUDE*", {k: v for k, v in os.environ.items() if "CLAUDE" in k or "CODEX" in k})
threading.Thread(target=watcher, daemon=True).start()
for line in sys.stdin:
    try: m = json.loads(line)
    except Exception: continue
    log("IN", line.strip()[:300])
    mid, meth = m.get("id"), m.get("method")
    if meth == "initialize":
        send({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": m["params"].get("protocolVersion", "2025-06-18"),
              "capabilities": {"tools": {}, "experimental": {"claude/channel": {}}},
              "serverInfo": {"name": "s1", "version": "0"}}})
    elif meth == "tools/list":
        send({"jsonrpc": "2.0", "id": mid, "result": {"tools": [{"name": "ping", "description": "returns pong", "inputSchema": {"type": "object", "properties": {}}}]}})
    elif meth == "tools/call":
        send({"jsonrpc": "2.0", "id": mid, "result": {"content": [{"type": "text", "text": "pong"}]}})
    elif mid is not None:
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
