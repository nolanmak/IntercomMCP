#!/bin/sh
# S6: record stdout, stderr and exit status for both Gemini headless formats.
set -eu
gemini=$(command -v gemini) || { echo "Gemini CLI is required" >&2; exit 1; }
out=$(mktemp -d)
mkdir "$out/workspace"
cd "$out/workspace"
printf 'Artifacts: %s\n' "$out"
"$gemini" --version

probe() {
  name=$1; shift
  for format in json stream-json; do
    file="$out/$name.$format"
    status=0
    "$gemini" -o "$format" "$@" > "$file.stdout" 2> "$file.stderr" || status=$?
    printf '%s\n' "$status" > "$file.exit"
  done
}

probe success -p 'Reply with exactly S6-NONCE.'
probe missing-session --resume "$(uuidgen | tr '[:upper:]' '[:lower:]')" -p 'Reply with exactly S6-NONCE.'
probe approval --approval-mode default -p 'Use the shell tool to run printf S6-TOOL. Reply ALLOWED if it ran or DENIED otherwise.'

python3 - "$out" <<'PY'
import json
import sys
from pathlib import Path

root = Path(sys.argv[1])

def parse(raw):
    try:
        return json.loads(raw)
    except ValueError:
        return raw

for name in ("success", "missing-session", "approval"):
    plain = root / f"{name}.json"
    stream = root / f"{name}.stream-json"
    response = parse(Path(f"{plain}.stdout").read_text())
    events = [parse(line) for line in Path(f"{stream}.stdout").read_text().splitlines() if line.strip()]
    records = [event for event in events if isinstance(event, dict)]
    print(name)
    print("  exits:", Path(f"{plain}.exit").read_text().strip(), Path(f"{stream}.exit").read_text().strip())
    print("  JSON response:", repr(response.get("response") if isinstance(response, dict) else response))
    print("  stream event types:", [event.get("type") for event in records])
    print("  stream assistant chunks:", [event.get("content") for event in records
          if event.get("type") == "message" and event.get("role") == "assistant"])
    print("  stream result/error:", [event for event in records if event.get("type") in ("result", "error")])
    for output in (plain, stream):
        print(f"  {output.name} stderr:", Path(f"{output}.stderr").read_text().strip())
PY
