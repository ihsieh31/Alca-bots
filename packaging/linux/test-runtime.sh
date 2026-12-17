#!/bin/sh
# Unprivileged Linux smoke tests. No unit installation or service manager access.
set -eu
cd "$(dirname "$0")/../../server"
if [ "$(id -u)" = 0 ] || [ "$(uname -s)" != Linux ]; then
    echo "Run as an unprivileged Linux user" >&2
    exit 1
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -tags alca_m7 -o "$tmp/alcad" ./cmd/alcad
go build -tags alca_m7 -o "$tmp/alca-helper" ./cmd/alca-helper
go build -tags alca_m7 -o "$tmp/alca-worker-drill" ./cmd/alca-worker-drill
# Invalid path must stop the worker before user lookup or socket creation.
if "$tmp/alcad" worker -member fixture -config "$tmp/alternate.toml" 2>"$tmp/err"; then
    echo "accepted alternate settings" >&2
    exit 1
fi
grep -Fq 'linux: expected /etc/alca/alca.toml' "$tmp/err"
go test -count=1 -tags alca_m7 -run '^TestLinux' -v ./cmd/alcad ./internal/foundation/host ./internal/edge/control ./cmd/alca-worker-drill ./internal/foundation/vault
