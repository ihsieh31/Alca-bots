#!/bin/sh
# Emit only the two disabled unit files. Never install or contact a running manager.
set -eu
cd "$(dirname "$0")"
tar --format=ustar --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 \
    --transform='s,^,usr/lib/systemd/system/,' \
    -cf - alca-helper.service alcad.service
