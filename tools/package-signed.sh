#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
APP='build/RouteMonitor/Route Monitor.app'
codesign --verify --deep --strict --all-architectures "$APP"
lipo "$APP/Contents/MacOS/route-monitor" -verify_arch arm64 x86_64
mkdir -p build/RouteMonitor/router
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o build/RouteMonitor/router/route-bridge-linux-arm64 ./cmd/route-bridge
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o build/RouteMonitor/router/route-bridge-linux-amd64 ./cmd/route-bridge
(cd build/RouteMonitor/router && shasum -a 256 route-bridge-linux-*) > build/RouteMonitor/router/SHA256SUMS
cp install.command 'build/RouteMonitor/安装.command'
cp README.md 'build/RouteMonitor/使用说明.md'
# Include the reviewed project Skill without installing it in the user's home.
for part in SKILL.md agents/openai.yaml references/queries.md scripts/monitor.sh; do
  dest="build/RouteMonitor/skills/route-monitor/$part"
  mkdir -p "$(dirname "$dest")"
  cp -p ".agents/skills/route-monitor/$part" "$dest"
done
{
  echo 'Third-party licenses (Go modules and Go runtime)'
  while IFS='|' read -r module directory; do
    [ -n "$directory" ] || continue
    for license in "$directory"/LICENSE "$directory"/LICENSE.txt "$directory"/LICENSE.md "$directory"/COPYING; do
      [ -f "$license" ] || continue
      printf '\nModule: %s\n\n' "$module"
      cat "$license"
    done
  done < <(go list -m -f '{{.Path}}|{{.Dir}}' all)
  printf '\nGo runtime license\n\n'
  runtime_license="$(go env GOROOT)/LICENSE"
  [ -f "$runtime_license" ] || runtime_license="$(go env GOROOT)/../LICENSE"
  cat "$runtime_license"
} > build/RouteMonitor/THIRD_PARTY_NOTICES.txt
chmod 755 'build/RouteMonitor/安装.command' "$APP/Contents/MacOS/route-monitor"
(cd build && /usr/bin/ditto --norsrc --noextattr -c -k --keepParent RouteMonitor RouteMonitor-macOS.zip)
shasum -a 256 build/RouteMonitor-macOS.zip
