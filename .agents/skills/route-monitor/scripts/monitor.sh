#!/usr/bin/env bash
set -euo pipefail
binary="${ROUTE_MONITOR_BIN:-$HOME/Applications/Route Monitor.app/Contents/MacOS/route-monitor}"
if [[ "$binary" != /* || ! -f "$binary" || ! -x "$binary" ]]; then
  echo '{"ok":false,"schema_version":1,"error":"runtime_unavailable"}'
  exit 1
fi
exec "$binary" -query "$@"
