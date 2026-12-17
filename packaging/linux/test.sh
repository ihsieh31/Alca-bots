#!/bin/sh
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
./package.sh > "$tmp/units.tar"
./package.sh > "$tmp/repeat.tar"
cmp "$tmp/units.tar" "$tmp/repeat.tar"
root=$tmp/root
mkdir -p "$root/usr/libexec/alca" "$root/usr/bin"
tar -xf "$tmp/units.tar" -C "$root"
units=$root/usr/lib/systemd/system
test "$(find "$root" -type f | wc -l)" -eq 2
for name in alcad alca-helper; do
    cmp "$name.service" "$units/$name.service"
    grep -Fxq 'ConditionPathExists=/etc/alca/linux-host-ready' "$units/$name.service"
done
grep -Fxq 'User=_alca' "$units/alcad.service"
grep -Fxq 'User=root' "$units/alca-helper.service"
# systemd checks executable presence only. No daemon starts in this test.
for path in libexec/alca/alcad libexec/alca/alca-helper bin/test; do
    install -m755 /usr/bin/false "$root/usr/$path"
done
if [ "${1:-}" = "--system" ]; then
    systemd-analyze verify --root="$root" --man=no --recursive-errors=no alcad.service alca-helper.service
    exit 0
fi
mkdir -m700 "$tmp/runtime"
# User-mode analysis avoids writing /run/systemd in restricted build environments.
sed -i "s|^\\(ExecStart[A-Za-z]*=\\)/usr/|\\1$root/usr/|" "$units"/*.service
XDG_RUNTIME_DIR="$tmp/runtime" SYSTEMD_UNIT_PATH="$units" \
    systemd-analyze --user verify --man=no --recursive-errors=no "$units/alcad.service" "$units/alca-helper.service"
