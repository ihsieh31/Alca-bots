#!/bin/sh
# Emit only the disabled units. Never install or contact a running manager.
set -eu
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp alca-helper.service alcad.service "$tmp/"
# Do not ship an instantiable template for arbitrary accounts.
for name in m7test-a m7test-b; do
    sed "s/%i/$name/g" alca-worker.service.in > "$tmp/alca-worker@$name.service"
done
tar --format=ustar --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 \
    --transform='s,^,usr/lib/systemd/system/,' \
    -C "$tmp" -cf - alca-helper.service alcad.service alca-worker@m7test-a.service alca-worker@m7test-b.service
