#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"

app="${1:?Pass the absolute path to Route Monitor.app}"
version="${2:?Pass the Route Monitor version}"
extension="$app/Contents/PlugIns/RouteMonitorWidget.appex"
scratch="$(mktemp -d)"
trap 'rm -r "$scratch"' EXIT

mkdir -p "$extension/Contents/MacOS"
cat > "$extension/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>local.route-monitor.widget</string>
  <key>CFBundleExecutable</key><string>RouteMonitorWidget</string>
  <key>CFBundleName</key><string>Route Monitor Widget</string>
  <key>CFBundleDisplayName</key><string>路由器状态</string>
  <key>CFBundlePackageType</key><string>XPC!</string>
  <key>CFBundleShortVersionString</key><string>$version</string>
  <key>CFBundleVersion</key><string>2</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>NSExtension</key>
  <dict>
    <key>NSExtensionPointIdentifier</key><string>com.apple.widgetkit-extension</string>
  </dict>
</dict>
</plist>
PLIST

for arch in arm64 x86_64; do
  # Use the native app-extension entry point expected by WidgetKit.
  xcrun swiftc -target "$arch-apple-macos14.0" -O -parse-as-library -application-extension \
    -Xlinker -e -Xlinker _NSExtensionMain \
    Snapshot.swift SnapshotLink.swift StatusCard.swift RouterDashboard.swift NetworkStatusWidget.swift \
    -o "$scratch/RouteMonitorWidget-$arch"
done
lipo -create "$scratch/RouteMonitorWidget-arm64" "$scratch/RouteMonitorWidget-x86_64" \
  -output "$extension/Contents/MacOS/RouteMonitorWidget"

if [[ -n "${CODESIGN_IDENTITY:-}" ]]; then
  codesign --force --options runtime --timestamp --sign "$CODESIGN_IDENTITY" \
    --entitlements Widget.entitlements "$extension"
fi
