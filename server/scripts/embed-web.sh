#!/bin/sh
# 把 web/dist 複製到 gateway/static/dist，讓 Go embed 能取得 Web 建置產物。
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
source_dir="$root/web/dist"
target_dir="$root/server/internal/edge/gateway/static/dist"

if [ ! -f "$source_dir/index.html" ]; then
  echo "INFO 尚未建置 Web：找不到 $source_dir/index.html；請先執行 npm --prefix web run build。" >&2
  exit 1
fi

mkdir -p "$target_dir"
find "$target_dir" -mindepth 1 ! -name .gitkeep -exec rm -rf -- {} +
cp -R "$source_dir"/. "$target_dir"/
echo "INFO 已複製 Web 建置產物到 $target_dir"
