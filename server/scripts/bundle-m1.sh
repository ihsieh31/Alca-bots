#!/bin/sh
# 只打包已建置的產品與部署範本；實際主機設定由管理者完成。
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
output=${1:-"$root/dist/alca-m1-$(go env GOOS)-$(go env GOARCH).tar.gz"}
case "$output" in
  /*) ;;
  *) output="$PWD/$output" ;;
esac
if [ -e "$output" ]; then
  printf '%s\n' "輸出已存在：$output" >&2
  exit 1
fi

# 使用已鎖定的依賴；在編譯 alcad 之前，把當次 Web 產物嵌入 binary。
npm --prefix "$root/web" ci
make -C "$root" web
"$root/server/scripts/embed-web.sh"
make -C "$root" server

mkdir -p "$(dirname -- "$output")"
work=$(mktemp -d "$(dirname -- "$output")/.alca-bundle.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
name=alca-m1
bundle="$work/$name"
mkdir -p "$bundle/bin" "$bundle/deploy"
cp "$root/server/bin/alcad" "$root/server/bin/alca-helper" "$root/server/scripts/prepare-m1.py" "$bundle/bin/"
cp "$root/server/config/alca.example.toml" "$root/version.json" "$root/LICENSE" "$bundle/"
cp "$root/server/deploy/dev.alca.alcad.plist.tmpl" \
  "$root/server/deploy/dev.alca.helper.plist.tmpl" \
  "$root/server/deploy/dev.alca.worker.plist.tmpl" "$bundle/deploy/"
printf '%s\n' 'https://github.com/ihsieh31/Alca-bots/blob/m1/dev/docs/systems/server.md#m1-的部署' > "$bundle/部署說明.txt"
tar -C "$work" -czf "$work/bundle.tar.gz" "$name"
# link fails rather than overwriting if a parallel build just published the same path.
ln "$work/bundle.tar.gz" "$output"
printf '%s\n' "$output"
