#!/bin/sh
# Build and locally sign a single-origin host app without installing or launching it.
set -eu
if [ "$#" -ne 1 ]; then
    echo "Usage: ./build-host.sh https://your-authorized-host.example.test" >&2
    exit 2
fi
if [ "$(uname -s)" != Darwin ] || [ "$(id -u)" = 0 ]; then
    echo "Requires a non-root macOS host with Xcode." >&2
    exit 1
fi
cd "$(dirname "$0")"
umask 077
xcrun --sdk macosx --show-sdk-path >/dev/null
/usr/bin/plutil -lint Info.plist
xcrun swift test -c release
xcrun swift build -c release --product PinOrigin
bin=$(xcrun swift build -c release --show-bin-path)
pin=$("$bin/PinOrigin" "$1")
test -n "$pin"
xcrun swift build -c release --product Alca
out=$(mktemp -d "$PWD/.build/host.XXXXXXXX")
app="$out/Alca.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp Info.plist "$app/Contents/Info.plist"
cp "$bin/Alca" "$app/Contents/MacOS/Alca"
printf '%s' "$pin" > "$app/Contents/Resources/TrustedOrigin.txt"
/usr/bin/lipo "$app/Contents/MacOS/Alca" -verify_arch "$(uname -m)"
/usr/bin/codesign --force --sign - --timestamp=none "$app"
/usr/bin/codesign --verify --deep --strict "$app"
printf '%s\n' "$app"
