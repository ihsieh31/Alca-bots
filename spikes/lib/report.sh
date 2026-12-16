# shellcheck shell=bash
# spikes 共用的輸出與計時函式。用法：source spikes/lib/report.sh

if [ -z "${SPIKES:-}" ]; then
  _spikes_lib_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  SPIKES="$(cd "$_spikes_lib_dir/.." && pwd)"
  unset _spikes_lib_dir
fi
export SPIKES
BIN="$SPIKES/bin"
export BIN

pass() {
  printf 'RESULT\t%s\tPASS\t%s\n' "$1" "$2"
}

fail() {
  printf 'RESULT\t%s\tFAIL\t%s\n' "$1" "$2"
}

info() {
  printf 'RESULT\t%s\tINFO\t%s\n' "$1" "$2"
}

measure() {
  printf 'MEASURE\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4"
}

_timeit_now() {
  perl -MTime::HiRes=time -e 'printf "%.6f\n", time'
}

# timeit CMD...：執行 CMD，把 CMD 的 stdout 導到 stderr，只在 stdout 印出秒數（3 位小數），
# 並回傳 CMD 的退出碼。
timeit() {
  local start end status
  start="$(_timeit_now)"
  "$@" >&2
  status=$?
  end="$(_timeit_now)"
  awk -v s="$start" -v e="$end" 'BEGIN { printf "%.3f\n", e - s }'
  return "$status"
}
