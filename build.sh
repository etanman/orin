#!/usr/bin/env bash
# Orin player build script (Linux)
# Usage:
#   ./build.sh            # release: orin (stripped)
#   ./build.sh -debug     # debug: keep symbols, allow console log
set -euo pipefail
cd "$(dirname "$0")"

OUTPUT="${OUTPUT:-orin}"
DEBUG=0
for arg in "$@"; do
  case "$arg" in
    -debug|-d) DEBUG=1 ;;
  esac
done

# -tags gtk3：wails v3 在 Linux 默认走 GTK4/webkitgtk-6.0 分支；加 gtk3 强制走
# GTK3/webkit2gtk-4.1（覆盖 Ubuntu 20.04~24.04 更广），产物链接 libwebkit2gtk-4.1。
TAGS="${TAGS:-gtk3}"

if [ "$DEBUG" -eq 1 ]; then
  echo "Building (debug): go build -tags $TAGS -o $OUTPUT ."
  go build -tags "$TAGS" -o "$OUTPUT" .
else
  echo "Building (release): go build -tags $TAGS -trimpath -ldflags '-s -w' -o $OUTPUT ."
  go build -tags "$TAGS" -trimpath -ldflags "-s -w" -o "$OUTPUT" .
fi

SIZE=$(stat -c%s "$OUTPUT" 2>/dev/null || echo 0)
echo "Build OK: $OUTPUT ($(awk -v n="$SIZE" 'BEGIN{printf "%.2f", n/1048576}') MB)"
