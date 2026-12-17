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
test "$(find "$root" -type f | wc -l)" -eq 4
for name in alcad alca-helper; do
    cmp "$name.service" "$units/$name.service"
    grep -Fxq 'ConditionPathExists=/etc/alca/linux-host-ready' "$units/$name.service"
done
grep -Fxq 'User=_alca' "$units/alcad.service"
grep -Fxq "OpenFile=/etc/alca/vault.key:alca-vault:read-only" "$units/alcad.service"
if grep -q "^OpenFile=" "$units"/alca-helper.service "$units"/alca-worker@*.service; then exit 1; fi
grep -Fxq 'User=root' "$units/alca-helper.service"
for name in m7test-a m7test-b; do
    file="$units/alca-worker@$name.service"
    grep -Fxq "User=alca-$name" "$file"
    grep -Fxq "Group=alca-$name" "$file"
    grep -Fxq 'ConditionPathExists=/etc/alca/linux-worker-drill' "$file"
    grep -Fxq 'ConditionPathExists=/etc/alca/linux-host-ready' "$file"
    grep -Fxq "ExecStart=/usr/libexec/alca/alcad worker -member $name -config /etc/alca/alca.toml" "$file"
    grep -Fxq 'Restart=no' "$file"
done
# systemd checks executable presence only. No daemon starts in this test.
for path in libexec/alca/alcad libexec/alca/alca-helper bin/test; do
    install -m755 /usr/bin/false "$root/usr/$path"
done
if [ "${1:-}" = "--system" ]; then
    systemd-analyze verify --root="$root" --man=no --recursive-errors=no alcad.service alca-helper.service alca-worker@m7test-a.service alca-worker@m7test-b.service
    exit 0
fi
mkdir -m700 "$tmp/runtime"
# User-mode analysis avoids writing /run/systemd in restricted build environments.
sed -i "s|^\\(ExecStart[A-Za-z]*=\\)/usr/|\\1$root/usr/|" "$units"/*.service
XDG_RUNTIME_DIR="$tmp/runtime" SYSTEMD_UNIT_PATH="$units" \
    systemd-analyze --user verify --man=no --recursive-errors=no "$units/alcad.service" "$units/alca-helper.service" "$units/alca-worker@m7test-a.service" "$units/alca-worker@m7test-b.service"
