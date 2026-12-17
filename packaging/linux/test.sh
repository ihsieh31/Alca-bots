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
# Compare the ordered service directives before rewriting paths for syntax checks.
# A matching line alone can hide a later override or an ExecStart reset.
check_service() {
    awk '
        /^[[:space:]]*\[/ { service = ($0 ~ /^[[:space:]]*\[Service\][[:space:]]*$/) }
        service && /^[[:space:]]*(User|Group|ExecStart|ExecStartPre|OpenFile|WorkingDirectory|Environment|ReadWritePaths)[[:space:]]*=/ { print }
    ' "$1" > "$tmp/directives" || return 1
    diff -u - "$tmp/directives"
}
check_service "$units/alcad.service" <<'EOF'
User=_alca
Group=_alca
OpenFile=/etc/alca/vault.key:alca-vault:read-only
ExecStartPre=/usr/bin/test -S /run/alca/helper.sock
ExecStart=/usr/libexec/alca/alcad serve -config /etc/alca/alca.toml
ReadWritePaths=/var/lib/alca
EOF
check_helper() {
    check_service "$1" <<'EOF'
User=root
Group=root
ExecStart=/usr/libexec/alca/alca-helper -socket /run/alca/helper.sock -root /var/lib/alca
EOF
}
check_helper "$units/alca-helper.service"
# Exercise drift even when both the source and the archive would agree.
sed 's|/run/alca/helper.sock|/run/alca/other.sock|' "$units/alca-helper.service" > "$tmp/mismatch"
if check_helper "$tmp/mismatch" >/dev/null; then
    echo "accepted helper socket outside the drill contract" >&2
    exit 1
fi
for name in m7test-a m7test-b; do
    file="$units/alca-worker@$name.service"
    check_service "$file" <<EOF
User=alca-$name
Group=alca-$name
WorkingDirectory=/var/lib/alca/homes/$name
Environment=HOME=/var/lib/alca/homes/$name
ExecStart=/usr/libexec/alca/alcad worker -member $name -config /etc/alca/alca.toml
ReadWritePaths=/var/lib/alca/homes/$name /var/lib/alca/run/workers/$name
EOF
    grep -Fxq 'ConditionPathExists=/etc/alca/linux-worker-drill' "$file"
    grep -Fxq 'ConditionPathExists=/etc/alca/linux-host-ready' "$file"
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
