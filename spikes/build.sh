#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"
mkdir -p bin logs

mains="$(go list -f '{{if eq .Name "main"}}{{.ImportPath}}{{end}}' ./...)"
if [ -n "$mains" ]; then
  go build -o bin/ ./...
else
  echo "INFO	目前沒有 main 套件，改執行 go build ./... 確認所有套件可編譯。"
  go build ./...
fi
