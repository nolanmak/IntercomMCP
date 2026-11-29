#!/bin/sh
# Stop hook: if /tmp/s5-block exists, block the stop and feed its contents as the next input.
cat > /dev/null
if [ -f /tmp/s5-block ]; then
  python3 -c 'import json;print(json.dumps({"decision":"block","reason":open("/tmp/s5-block").read()}))'
  rm -f /tmp/s5-block
fi
exit 0
