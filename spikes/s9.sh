#!/bin/sh
# Build the disposable S9 intercom fixture and print its bin directory.
# See docs/spikes.md for the live run matrix.
set -eu

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
root=$(mktemp -d /tmp/intercom-s9.XXXXXX)
cleanup() {
    for file in "$root/.local/bin/intercom" "$root/intercom"; do
        if [ -e "$file" ] || [ -L "$file" ]; then
            rm "$file"
        fi
    done
    rmdir "$root/.local/bin" "$root/.local" "$root" 2>/dev/null || :
}
trap cleanup EXIT
mkdir -p "$root/.local/bin"
cd "$repo"
GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local go build -o "$root/intercom" ./spikes/s9
ln -s ../../intercom "$root/.local/bin/intercom"
trap - EXIT
printf '%s\n' "$root"
