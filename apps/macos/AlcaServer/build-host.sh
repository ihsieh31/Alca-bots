#!/bin/sh
# Local D19 build only. Never install, launch, modify services or contact Apple.
set -eu
if [ "$(uname -s)" != Darwin ] || [ "$(id -u)" = 0 ]; then
    echo "Requires a non-root macOS host with Xcode." >&2
    exit 1
fi
cd "$(dirname "$0")"
umask 077
export GOPROXY=off GOTOOLCHAIN=local
xcrun --sdk macosx --show-sdk-path >/dev/null
/usr/bin/plutil -lint Info.plist
xcrun swift test
xcrun swift build -c release --product AlcaServer
bin=$(xcrun swift build -c release --show-bin-path)
out=$(mktemp -d "$PWD/.build/host.XXXXXXXX")
app="$out/Alca Server.app"
helper="$app/Contents/Helpers/alca-maintenance"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers"
cp Info.plist "$app/Contents/Info.plist"
cp "$bin/AlcaServer" "$app/Contents/MacOS/AlcaServer"
go -C ../../../server build -trimpath -tags alca_m6 -o "$helper" ./cmd/alca-maintenance
/usr/bin/lipo "$helper" -verify_arch "$(uname -m)"
/usr/bin/lipo "$app/Contents/MacOS/AlcaServer" -verify_arch "$(uname -m)"
/usr/bin/codesign --force --sign - --timestamp=none "$helper"
/usr/bin/codesign --force --sign - --timestamp=none "$app"
/usr/bin/codesign --verify --strict "$helper"
/usr/bin/codesign --verify --deep --strict "$app"
printf '%s\n' "$app"
