#!/usr/bin/env bash
# 根目錄 make verify-host 的入口：跑 M0 檢查、保存原始輸出、產生清理摘要並檢查報告。
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd "$script_dir/.." && pwd -P)"
cd "$repo_root"

now_file="$(date -u +%Y-%m-%dT%H%M%SZ)"
time_utc="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
local_dir="$repo_root/verify/local/$now_file"
mkdir -p "$local_dir"

commit_full="$(git rev-parse HEAD 2>/dev/null || true)"
if [[ "$commit_full" =~ ^[0-9a-fA-F]{7,40}$ ]]; then
  commit_full="$(printf '%s' "$commit_full" | tr '[:upper:]' '[:lower:]')"
  commit_short="$(printf '%s' "$commit_full" | cut -c1-7)"
else
  commit_full="unknown"
  commit_short="unknown"
fi

device="$(sysctl -n hw.model 2>/dev/null || true)"
if [ -z "$device" ] && command -v system_profiler >/dev/null 2>&1; then
  device="$(system_profiler SPHardwareDataType 2>/dev/null | sed -n 's/.*Model Identifier: *//p' | head -n 1 || true)"
fi
if [ -z "$device" ]; then
  device="$(uname -m 2>/dev/null || echo unknown)"
fi
device="$(printf '%s' "$device" | tr $'\n\r\t' '   ')"

if command -v sw_vers >/dev/null 2>&1; then
  os_name="$(sw_vers -productName 2>/dev/null || echo macOS)"
  os_ver="$(sw_vers -productVersion 2>/dev/null || echo unknown)"
  os_value="$os_name $os_ver ($(uname -m 2>/dev/null || echo unknown))"
else
  os_value="$(uname -srm 2>/dev/null || echo unknown)"
fi
os_value="$(printf '%s' "$os_value" | tr $'\n\r\t' '   ')"

claude_version=""
if command -v claude >/dev/null 2>&1; then
  claude_version="$(claude --version 2>&1 | head -n 1 | tr $'\n\r\t' '   ' | sed 's/[[:space:]]*$//' || true)"
fi
if [ -z "$claude_version" ]; then
  claude_version="claude 未安裝或無法取得版本"
else
  case "$claude_version" in
    [Cc]laude*) ;;
    *) claude_version="claude $claude_version" ;;
  esac
fi

{
  echo "== sw_vers =="
  if command -v sw_vers >/dev/null 2>&1; then sw_vers 2>&1 || true; else uname -srm 2>&1 || true; fi
  echo "== uname -m =="
  uname -m 2>&1 || true
  echo "== hw.model =="
  sysctl -n hw.model 2>&1 || true
  echo "== system_profiler Model Identifier =="
  if command -v system_profiler >/dev/null 2>&1; then
    system_profiler SPHardwareDataType 2>/dev/null | sed -n 's/.*Model Identifier: *//p' | head -n 1 || true
  fi
  echo "== git commit =="
  echo "$commit_full"
  echo "== claude --version =="
  if command -v claude >/dev/null 2>&1; then claude --version 2>&1 | head -n 1 || true; else echo "claude 未安裝"; fi
} > "$local_dir/env.txt"

build_ok=1
build_log="$local_dir/build.log"
if [ -f "$repo_root/spikes/build.sh" ]; then
  if ! bash "$repo_root/spikes/build.sh" > "$build_log" 2>&1; then
    build_ok=0
  fi
else
  echo "找不到 spikes/build.sh" > "$build_log"
  build_ok=0
fi
if [ "$build_ok" -eq 1 ]; then
  echo "INFO	spikes/build.sh 完成。"
  programs="$claude_version; spikes build OK"
else
  echo "INFO	spikes/build.sh 失敗，詳見 verify/local/$now_file/build.log。"
  tail -n 20 "$build_log" || true
  programs="$claude_version; spikes build FAIL"
fi

s3_log="$local_dir/s3-claude.log"
s3_status_log="$local_dir/s3-status.log"
: > "$s3_log"
: > "$s3_status_log"
s3_check="$repo_root/spikes/s3-claude/check.sh"
s3_extra_log=""

has_s3_terminal() {
  local id_re="$1"
  if grep -Eq "^RESULT[[:space:]]+(${id_re})[[:space:]]+(PASS|FAIL)" "$s3_log" 2>/dev/null; then
    return 0
  fi
  if [ -n "$s3_extra_log" ] && grep -Eq "^RESULT[[:space:]]+(${id_re})[[:space:]]+(PASS|FAIL)" "$s3_extra_log" 2>/dev/null; then
    return 0
  fi
  return 1
}

if [ ! -f "$s3_check" ]; then
  echo "INFO	找不到 spikes/s3-claude/check.sh，M0-1~M0-3 記為未執行。"
  {
    echo "INFO	找不到 spikes/s3-claude/check.sh，M0-1~M0-3 尚未執行。"
    printf 'RESULT\tM0-1\tINFO\t找不到 spikes/s3-claude/check.sh，M0-1 未執行\n'
    printf 'RESULT\tM0-2\tINFO\t找不到 spikes/s3-claude/check.sh，M0-2 未執行\n'
    printf 'RESULT\tM0-3\tINFO\t找不到 spikes/s3-claude/check.sh，M0-3 未執行\n'
  } > "$s3_log"
elif [ "$build_ok" -ne 1 ]; then
  {
    printf 'RESULT\tM0-1\tFAIL\tspikes/build.sh 失敗，無法執行 M0-1\n'
    printf 'RESULT\tM0-2\tFAIL\tspikes/build.sh 失敗，無法執行 M0-2\n'
    printf 'RESULT\tM0-3\tFAIL\tspikes/build.sh 失敗，無法執行 M0-3\n'
  } > "$s3_log"
else
  marker="$local_dir/.s3-start"
  : > "$marker"
  set +e
  bash "$s3_check" 2>&1 | tee "$s3_log"
  s3_exit="${PIPESTATUS[0]}"
  set -e
  if ! grep -q '^RESULT' "$s3_log" 2>/dev/null; then
    spike_log="$repo_root/spikes/logs/s3-claude.log"
    if [ -f "$spike_log" ] && [ "$spike_log" -nt "$marker" ]; then
      cp "$spike_log" "$local_dir/s3-claude-spike-log.log"
      s3_extra_log="$local_dir/s3-claude-spike-log.log"
    fi
  fi
  rm -f "$marker"
  if [ "$s3_exit" -ne 0 ]; then
    echo "INFO	spikes/s3-claude/check.sh 退出碼 $s3_exit，未產生結果的案例記為 FAIL。"
    if ! has_s3_terminal "M0-1|S3-H1"; then
      printf 'RESULT\tM0-1\tFAIL\tspikes/s3-claude/check.sh 異常退出（exit %s）\n' "$s3_exit" >> "$s3_status_log"
    fi
    if ! has_s3_terminal "M0-2"; then
      printf 'RESULT\tM0-2\tFAIL\tspikes/s3-claude/check.sh 異常退出（exit %s）\n' "$s3_exit" >> "$s3_status_log"
    fi
    if ! has_s3_terminal "M0-3|S3-H2"; then
      printf 'RESULT\tM0-3\tFAIL\tspikes/s3-claude/check.sh 異常退出（exit %s）\n' "$s3_exit" >> "$s3_status_log"
    fi
  fi
fi

normalize_m04() {
  local upper
  upper="$(printf '%s' "$1" | tr '[:lower:]' '[:upper:]' | tr -d '[:space:]')"
  case "$upper" in
    PASS) echo "PASS" ;;
    FAIL) echo "FAIL" ;;
    SKIP) echo "SKIP" ;;
    未執行|未跑) echo "SKIP" ;;
    *) echo "" ;;
  esac
}

m0_4_log="$local_dir/m0-4.log"
: > "$m0_4_log"
diag_bin="$repo_root/spikes/bin/diag"
m0_4_result="${M0_4_RESULT:-}"
m0_4_note="${M0_4_NOTE:-}"

if [ -n "$m0_4_result" ]; then
  norm="$(normalize_m04 "$m0_4_result")"
  if [ -z "$norm" ]; then
    echo "INFO	M0_4_RESULT 不是 PASS/FAIL/SKIP，改記為未執行。"
    m0_4_note="M0_4_RESULT 無效：${m0_4_result}"
    norm="SKIP"
  fi
  m0_4_result="$norm"
elif [ ! -x "$diag_bin" ]; then
  echo "INFO	找不到 spikes/bin/diag（M0-4 診斷頁尚未提供），M0-4 記為未執行。"
  m0_4_result="SKIP"
  m0_4_note="缺少 spikes/bin/diag，M0-4 未執行"
elif [ ! -t 0 ]; then
  echo "INFO	非互動執行且未設定 M0_4_RESULT，M0-4 記為未執行。"
  m0_4_result="SKIP"
  m0_4_note="非互動執行且未設定 M0_4_RESULT"
else
  token="$(openssl rand -hex 16 2>/dev/null || (date +%s%N | shasum -a 256 | cut -c1-32))"
  diag_pid=""
  cleanup_diag() {
    if [ -n "$diag_pid" ]; then
      kill "$diag_pid" 2>/dev/null || true
      wait "$diag_pid" 2>/dev/null || true
      diag_pid=""
    fi
  }
  trap cleanup_diag EXIT
  "$diag_bin" -addr 127.0.0.1:7801 -turn "$repo_root/spikes/logs/m0-turn.json" -ttl 15m -token "$token" > "$local_dir/diag.log" 2>&1 &
  diag_pid=$!

  ready=0
  tries=0
  while [ "$tries" -lt 20 ]; do
    if ! kill -0 "$diag_pid" 2>/dev/null; then
      break
    fi
    if command -v curl >/dev/null 2>&1; then
      if curl -fsS http://127.0.0.1:7801/healthz >/dev/null 2>&1; then
        ready=1
        break
      fi
    else
      sleep 1
      ready=1
      break
    fi
    sleep 0.25
    tries=$((tries + 1))
  done

  if [ "$ready" -ne 1 ]; then
    echo "INFO	M0-4 診斷頁啟動失敗，M0-4 記為未執行；詳見 verify/local/$now_file/diag.log。"
    tail -n 10 "$local_dir/diag.log" 2>/dev/null || true
    m0_4_result="SKIP"
    m0_4_note="診斷頁啟動失敗"
    cleanup_diag
  else
    ts_bin=""
    if command -v tailscale >/dev/null 2>&1; then
      ts_bin="$(command -v tailscale)"
    elif [ -x "/Applications/Tailscale.app/Contents/MacOS/Tailscale" ]; then
      ts_bin="/Applications/Tailscale.app/Contents/MacOS/Tailscale"
    fi
    ts_host=""
    if [ -n "$ts_bin" ]; then
      ts_host="$("$ts_bin" status --json 2>/dev/null | sed -n '/"Self"[[:space:]]*:/,/^[[:space:]]*}/p' | sed -n 's/.*"DNSName"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 | sed 's/\.$//' || true)"
    fi
    if [ -n "$ts_host" ]; then
      url="https://${ts_host}/?k=${token}"
    else
      url="https://<這台主機的 MagicDNS 名稱>/?k=${token}"
    fi

    echo ""
    echo "==== M0-4 手機連線（人工檢查） ===="
    echo "1. 在另一個終端機執行："
    echo "   tailscale serve --bg --https=443 http://127.0.0.1:7801"
    echo "   （若 tailscale 不在 PATH，可用 /Applications/Tailscale.app/Contents/MacOS/Tailscale）"
    echo "2. 用 iPhone 開啟："
    echo "   $url"
    echo "3. 確認憑證有效，頁面顯示 M0-1 的回合識別與結果。"
    echo "4. 看完後執行：tailscale serve reset"
    echo "===================================="
    echo ""

    while true; do
      printf 'M0-4 結果 [PASS/FAIL/SKIP]（直接 Enter 視為 SKIP）：'
      IFS= read -r ans || ans=""
      if [ -z "$ans" ]; then
        norm="SKIP"
        break
      fi
      norm="$(normalize_m04 "$ans")"
      if [ -n "$norm" ]; then
        break
      fi
      printf '請輸入 PASS、FAIL 或 SKIP。\n'
    done
    printf '一行說明：'
    IFS= read -r m0_4_note || m0_4_note=""
    m0_4_result="$norm"
    if [ -z "$m0_4_note" ]; then
      if [ "$m0_4_result" = "SKIP" ]; then
        m0_4_note="人工略過"
      else
        m0_4_note="（未提供說明）"
      fi
    fi
    if command -v curl >/dev/null 2>&1; then
      curl -fsS "http://127.0.0.1:7801/report.json?k=${token}" > "$local_dir/diag-report.json" 2>/dev/null || true
    fi
    cleanup_diag
  fi
fi

m0_4_note="$(printf '%s' "$m0_4_note" | tr $'\n\r\t' '   ')"
case "$m0_4_result" in
  PASS|FAIL)
    if [ -z "$m0_4_note" ]; then
      m0_4_note="（未提供說明）"
    fi
    printf 'RESULT\tM0-4\t%s\t%s\n' "$m0_4_result" "$m0_4_note" > "$m0_4_log"
    ;;
  *)
    if [ -z "$m0_4_note" ]; then
      m0_4_note="人工略過"
    fi
    printf 'RESULT\tM0-4\tSKIP\t%s\n' "$m0_4_note" > "$m0_4_log"
    ;;
esac

programs="$(printf '%s' "$programs" | tr $'\n\r\t' '   ')"
{
  printf 'commit=%s\n' "$commit_full"
  printf 'device=%s\n' "$device"
  printf 'os=%s\n' "$os_value"
  printf 'programs=%s\n' "$programs"
  printf 'time=%s\n' "$time_utc"
} > "$local_dir/meta.env"

mkdir -p "$repo_root/verify/reports"
report_name="${now_file}-${commit_short}.md"
report_path="$repo_root/verify/reports/$report_name"
report_args=(-results "$s3_log" -results "$s3_status_log" -results "$m0_4_log" -env "$local_dir/meta.env" -out "$report_path")
if [ -n "$s3_extra_log" ]; then
  report_args+=(-results "$s3_extra_log")
fi
go -C verify run ./cmd/mkreport "${report_args[@]}"

echo "INFO	原始輸出：verify/local/$now_file/"
echo "INFO	清理摘要：verify/reports/$report_name"

go -C verify run ./cmd/reportcheck ../verify/reports
