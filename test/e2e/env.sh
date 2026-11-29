#!/bin/sh
# Shared setup for the local e2e test: an isolated intercom home, plus Claude
# settings/MCP config and a Codex home that point at the binary under test.
# Never touches the user's real ~/.claude or ~/.codex config.
set -eu
: "${IC:=$(command -v intercom)}"
: "${E2E:=/tmp/intercom-e2e}"
export INTERCOM_HOME="$E2E/home"
mkdir -p "$INTERCOM_HOME" "$E2E/claude" "$E2E/codex" "$E2E/work/alpha" "$E2E/work/bravo"

python3 - "$IC" "$E2E" <<'PY'
import json, sys
ic, e2e = sys.argv[1], sys.argv[2]
ev = ["SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "SessionEnd"]
hooks = {e: [{"hooks": [{"type": "command", "command": f"{ic} hook claude {e}"}]}] for e in ev}
json.dump({"hooks": hooks}, open(f"{e2e}/claude/settings.json", "w"))
json.dump({"mcpServers": {"intercom": {"command": ic, "args": ["mcp", "--agent", "claude"],
          "env": {"INTERCOM_HOME": f"{e2e}/home", "INTERCOM_CHANNEL": "1"}}}}, open(f"{e2e}/claude/mcp.json", "w"))
PY

CX="$E2E/codex"
[ -f "$CX/auth.json" ] || cp "$HOME/.codex/auth.json" "$CX/auth.json"
if [ ! -f "$CX/config.toml" ] || ! grep -q "$IC" "$CX/config.toml"; then
  {
    printf '[features]\nhooks = true\n\n'
    printf '[mcp_servers.intercom]\ncommand = "%s"\nargs = ["mcp", "--agent", "codex"]\ntool_timeout_sec = 660\nenv = { INTERCOM_HOME = "%s" }\n\n' "$IC" "$INTERCOM_HOME"
    for e in SessionStart UserPromptSubmit Stop Interrupt SessionEnd; do
      printf '[[hooks.%s]]\n[[hooks.%s.hooks]]\ntype = "command"\ncommand = "env INTERCOM_HOME=%s %s hook codex %s"\n\n' "$e" "$e" "$INTERCOM_HOME" "$IC" "$e"
    done
  } > "$CX/config.toml"
fi
