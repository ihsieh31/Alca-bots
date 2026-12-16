#!/bin/bash
# 根目錄 make verify-host 的入口：依階段跑 M0/M1 檢查、保存原始輸出並檢查報告。
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
repo_root="$(cd "$script_dir/.." && pwd -P)"
cd "$repo_root"

require_pass=0
stage=""
while [ "$#" -gt 0 ]; do
  arg="$1"
  shift
  case "$arg" in
    --require-pass)
      require_pass=1
      ;;
    --stage)
      if [ "$#" -eq 0 ]; then
        echo "--stage 需要 M0 或 M1" >&2
        exit 2
      fi
      if [ -n "$stage" ]; then
        echo "重複指定階段：$stage 與 $1" >&2
        exit 2
      fi
      stage="$1"
      shift
      ;;
    --stage=*)
      if [ -n "$stage" ]; then
        echo "重複指定階段：$stage 與 ${arg#--stage=}" >&2
        exit 2
      fi
      stage="${arg#--stage=}"
      ;;
    -*)
      echo "未知參數：$arg" >&2
      exit 2
      ;;
    *)
      if [ -n "$stage" ] || [[ "$arg" != M[0-9] ]]; then
        echo "未知參數：$arg" >&2
        exit 2
      fi
      stage="$arg"
      ;;
  esac
done

if [ -z "$stage" ]; then
  stage="$(sed -n 's/^目前階段：\*\*\(M[0-9]\+\)\*\*.*/\1/p' "$repo_root/docs/STAGES.md" | head -n 1)"
fi
case "$stage" in
  M0|M1) ;;
  *) echo "無效階段：$stage（只允許 M0、M1）" >&2; exit 2 ;;
esac
export ALCA_STAGE="$stage"

ALCA_RUN_ID="$(date -u +%Y-%m-%dT%H%M%SZ)"
ALCA_RUN_DIR="$repo_root/verify/local/$ALCA_RUN_ID"
export ALCA_RUN_ID ALCA_RUN_DIR
mkdir -p "$ALCA_RUN_DIR"

if [ -z "${CLAUDE_BIN:-}" ]; then
  CLAUDE_BIN="/Users/Shared/AlcaSpike/bin/claude"
else
  case "$CLAUDE_BIN" in
    */*) ;;
    *)
      resolved_claude_bin="$(command -v "$CLAUDE_BIN" 2>/dev/null || true)"
      if [ -n "$resolved_claude_bin" ]; then
        CLAUDE_BIN="$resolved_claude_bin"
      fi
      ;;
  esac
fi
export CLAUDE_BIN

local_dir="$ALCA_RUN_DIR"
time_utc="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
git_status_porcelain="$(git status --porcelain=v1 2>/dev/null || true)"
dirty_tree=0
if [ -n "$git_status_porcelain" ]; then
  dirty_tree=1
fi

commit_full="$(git rev-parse HEAD 2>/dev/null || true)"
if [[ "$commit_full" =~ ^[0-9a-fA-F]{7,40}$ ]]; then
  commit_full="$(printf '%s' "$commit_full" | tr '[:upper:]' '[:lower:]')"
  commit_short="$(printf '%s' "$commit_full" | cut -c1-7)"
else
  commit_full="0000000"
  commit_short="0000000"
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
  build_status="build OK"
else
  echo "INFO	spikes/build.sh 失敗，詳見 verify/local/${ALCA_RUN_ID}/build.log。"
  tail -n 20 "$build_log" || true
  build_status="build FAIL"
fi

go_check_module() {
  go -C spikes "$@"
}

go_report_module() {
  local tool="$1"
  shift
  go -C spikes run "github.com/ihsieh31/alca-bots/verify/cmd/${tool}" "$@"
}

if [ "$stage" = "M1" ]; then
  : > "$local_dir/m1-preflight.log"
  set +e
  bash "$repo_root/verify/m1/preflight.sh" 2>&1 | tee "$local_dir/m1-preflight.log"
  preflight_rc="${PIPESTATUS[0]}"
  set -e
  echo "INFO	M1 前置檢查退出碼 ${preflight_rc}；INFO 不代表案例通過。"

  : > "$local_dir/m1-hosttests.log"
  set +e
  bash "$repo_root/verify/m1/check.sh" 2>&1 | tee "$local_dir/m1-hosttests.log"
  check_rc="${PIPESTATUS[0]}"
  set -e
  if [ "$check_rc" -ne 0 ]; then
    echo "INFO	M1 案例檢查退出碼 ${check_rc}；已執行的 FAIL 保留，未執行的案例記 needs-host。"
  fi

  if [ -f "$local_dir/m1-hosttests.log" ] \
    && grep -Eq $'^RESULT[[:space:]]+[^[:space:]]+[[:space:]]+FAIL' "$local_dir/m1-hosttests.log"; then
    m1_report_status=fail
  else
    m1_report_status=pending
  fi

  if [ -f "$local_dir/m1-preflight.log" ] \
    && grep -Eq '^RESULT[[:space:]]+CONFIG[[:space:]]+INFO' "$local_dir/m1-preflight.log"; then
    m1_report_status=not_run
  fi

  engine_version="unknown"
  engine_sha256="unknown"
  version_file="$repo_root/version.json"
  if [ -f "$version_file" ]; then
    engine_version="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$version_file" | head -n 1)"
    engine_sha256="$(sed -n 's/.*"sha256"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$version_file" | head -n 1)"
  fi
  case "$m1_report_status" in
  fail)
    programs="engine ${engine_version:-unknown} sha256 ${engine_sha256:-unknown} ${build_status} m1 FAIL"
    ;;
  not_run)
    programs="engine ${engine_version:-unknown} sha256 ${engine_sha256:-unknown} ${build_status} m1 not_run"
    ;;
  *)
    programs="engine ${engine_version:-unknown} sha256 ${engine_sha256:-unknown} ${build_status} m1 needs-host"
    ;;
  esac

  {
    printf 'commit=%s\n' "$commit_full"
    printf 'device=%s\n' "$device"
    printf 'os=%s\n' "$os_value"
    printf 'programs=%s\n' "$programs"
    printf 'time=%s\n' "$time_utc"
  } > "$local_dir/meta.env"
  if [ "$dirty_tree" -eq 1 ]; then
    printf 'INFO	dirty tree：目前工作樹有未提交修改；Commit 僅是 HEAD，不代表該 commit 已完整實測。\n' \
      >> "$local_dir/m1-preflight.log"
  fi

  mkdir -p "$repo_root/verify/reports"
  report_name="${ALCA_RUN_ID}-${commit_short}.md"
  report_path="$repo_root/verify/reports/${report_name}"
  report_args=(-results "$local_dir/m1-preflight.log" -results "$local_dir/m1-hosttests.log" \
    -env "$local_dir/meta.env" -out "$report_path" -stage M1)

  go_report_module mkreport "${report_args[@]}"
  set +e
  go_report_module reportcheck ../verify/reports
  draft_rc=$?
  set -e

  if [ "$m1_report_status" = "fail" ]; then
    echo "INFO	已執行的 M1 案例 FAIL；報告保留 FAIL，不偽裝成草稿通過。"
  fi
  go_report_module mkreport "${report_args[@]}"
  set +e
  go_report_module reportcheck ../verify/reports
  final_rc=$?
  set -e

  echo "INFO	原始輸出：verify/local/${ALCA_RUN_ID}/"
  echo "INFO	清理摘要：verify/reports/${report_name}"
  if [ "$draft_rc" -ne 0 ] || [ "$final_rc" -ne 0 ]; then
    echo "INFO	報告檢查未通過（草稿 ${draft_rc}、最終 ${final_rc}），報告與原始檔已保留。"
    exit 1
  fi
  if [ "$require_pass" -eq 1 ]; then
    set +e
    go_report_module reportcheck -require-pass ../verify/reports
    require_rc=$?
    set -e
    if [ "$require_rc" -ne 0 ]; then
      echo "INFO	--require-pass 下有案例未執行或 FAIL；M1 尚未通過。"
      exit 1
    fi
  fi
  exit 0
fi

s3_log="$local_dir/s3-claude.log"
s3_status_log="$local_dir/s3-status.log"
: > "$s3_log"
: > "$s3_status_log"
s3_check="$repo_root/spikes/s3-claude/check.sh"

has_s3_terminal() {
  local id_re="$1"
  if grep -Eq "^RESULT[[:space:]]+(${id_re})[[:space:]]+(PASS|FAIL)" "$s3_log" 2>/dev/null; then
    return 0
  fi
  return 1
}

if [ ! -f "$s3_check" ]; then
  echo "INFO	找不到 spikes/s3-claude/check.sh，M0-1~M0-3 記為未執行。"
  {
    printf 'RESULT\tM0-1\tSKIP\tnot_run\n'
    printf 'RESULT\tM0-2\tSKIP\tnot_run\n'
    printf 'RESULT\tM0-3\tSKIP\tnot_run\n'
  } > "$s3_log"
elif [ "$build_ok" -ne 1 ]; then
  {
    printf 'RESULT\tM0-1\tFAIL\tbuild_failed\n'
    printf 'RESULT\tM0-2\tFAIL\tbuild_failed\n'
    printf 'RESULT\tM0-3\tFAIL\tbuild_failed\n'
  } > "$s3_log"
else
  set +e
  bash "$s3_check" 2>&1 | tee "$s3_log"
  s3_exit="${PIPESTATUS[0]}"
  set -e
  if [ "$s3_exit" -ne 0 ]; then
    echo "INFO	spikes/s3-claude/check.sh 退出碼 ${s3_exit}，未產生結果的案例記為 FAIL。"
    if ! has_s3_terminal "M0-1|S3-H1"; then
      printf 'RESULT\tM0-1\tFAIL\tcheck_failed\n' >> "$s3_status_log"
    fi
    if ! has_s3_terminal "M0-2"; then
      printf 'RESULT\tM0-2\tFAIL\tcheck_failed\n' >> "$s3_status_log"
    fi
    if ! has_s3_terminal "M0-3|S3-H2"; then
      printf 'RESULT\tM0-3\tFAIL\tcheck_failed\n' >> "$s3_status_log"
    fi
  fi
fi

m0_1_passed=0
if grep -Eq '^RESULT[[:space:]]+(M0-1|S3-H1)[[:space:]]+PASS' "$s3_log" "$s3_status_log" 2>/dev/null \
  && ! grep -Eq '^RESULT[[:space:]]+(M0-1|S3-H1)[[:space:]]+FAIL' "$s3_log" "$s3_status_log" 2>/dev/null; then
  m0_1_passed=1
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
m0_4_note_file="$local_dir/m0-4-note.txt"
: > "$m0_4_log"
: > "$m0_4_note_file"
diag_bin="$repo_root/spikes/bin/diag"
env_m0_4_result="${M0_4_RESULT:-}"
m0_4_note="${M0_4_NOTE:-}"

write_m04_result() {
  printf 'RESULT\tM0-4\t%s\t%s\n' "$1" "$2" > "$m0_4_log"
}

if [ "$m0_1_passed" -ne 1 ]; then
  echo "INFO	M0-1 未通過，M0-4 記為未執行（m0_1_not_passed）。"
  m0_4_note="M0-1 未通過，M0-4 未執行"
  write_m04_result "SKIP" "m0_1_not_passed"
elif [ -n "$env_m0_4_result" ]; then
  norm="$(normalize_m04 "$env_m0_4_result")"
  if [ -z "$norm" ]; then
    echo "INFO	M0_4_RESULT 不是 PASS/FAIL/SKIP，改記為未執行。"
    m0_4_note="M0_4_RESULT 無效"
    write_m04_result "SKIP" "manual_not_run"
  else
    case "$norm" in
      PASS) write_m04_result "PASS" "passed" ;;
      FAIL) write_m04_result "FAIL" "manual_failed" ;;
      *) write_m04_result "SKIP" "manual_not_run" ;;
    esac
  fi
elif [ ! -x "$diag_bin" ]; then
  echo "INFO	找不到 spikes/bin/diag（M0-4 診斷頁尚未提供），M0-4 記為未執行。"
  m0_4_note="缺少 spikes/bin/diag，M0-4 未執行"
  write_m04_result "SKIP" "manual_not_run"
elif [ ! -t 0 ]; then
  echo "INFO	非互動執行且未設定 M0_4_RESULT，M0-4 記為未執行。"
  m0_4_note="非互動執行且未設定 M0_4_RESULT"
  write_m04_result "SKIP" "manual_not_run"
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
  "$diag_bin" -addr 127.0.0.1:7801 -turn "$ALCA_RUN_DIR/m0-turn.json" -run-id "$ALCA_RUN_ID" -ttl 15m -token "$token" > "$local_dir/diag.log" 2>&1 &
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
    echo "INFO	M0-4 診斷頁啟動失敗，M0-4 記為未執行；詳見 verify/local/${ALCA_RUN_ID}/diag.log。"
    tail -n 10 "$local_dir/diag.log" 2>/dev/null || true
    m0_4_note="診斷頁啟動失敗"
    write_m04_result "SKIP" "manual_not_run"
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
    echo "3. 確認憑證有效，頁面顯示本次 run 的 M0-1 回合識別與結果。"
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
    printf '一行說明（只寫入 verify/local，不進公開報告）：'
    IFS= read -r m0_4_note || m0_4_note=""
    case "$norm" in
      PASS) write_m04_result "PASS" "passed" ;;
      FAIL) write_m04_result "FAIL" "manual_failed" ;;
      *) write_m04_result "SKIP" "manual_not_run" ;;
    esac
    if command -v curl >/dev/null 2>&1; then
      curl -fsS "http://127.0.0.1:7801/report.json?k=${token}" > "$local_dir/diag-report.json" 2>/dev/null || true
    fi
    cleanup_diag
  fi
fi

if [ -z "$m0_4_note" ]; then
  m0_4_note="（未提供說明）"
fi
m0_4_note="$(printf '%s' "$m0_4_note" | tr $'\n\r\t' '   ')"
printf '%s\n' "$m0_4_note" > "$m0_4_note_file"

engine_version="unknown"
engine_sha256="unknown"
if [ -f "$local_dir/engine.env" ]; then
  engine_version_value="$(sed -n 's/^ENGINE_VERSION=//p' "$local_dir/engine.env" | head -n 1 || true)"
  if [ -n "$engine_version_value" ]; then
    engine_version="$engine_version_value"
  fi
  engine_sha256_value="$(sed -n 's/^ENGINE_SHA256=//p' "$local_dir/engine.env" | head -n 1 || true)"
  if [ -n "$engine_sha256_value" ]; then
    engine_sha256="$engine_sha256_value"
  fi
fi
programs="engine ${engine_version} sha256 ${engine_sha256} ${build_status}"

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
  echo "== CLAUDE_BIN =="
  echo "$CLAUDE_BIN"
  echo "== engine.env =="
  if [ -f "$local_dir/engine.env" ]; then
    cat "$local_dir/engine.env" 2>/dev/null || true
  else
    echo "缺少 engine.env"
  fi
} > "$local_dir/env.txt"

programs="$(printf '%s' "$programs" | tr $'\n\r\t' '   ')"
{
  printf 'commit=%s\n' "$commit_full"
  printf 'device=%s\n' "$device"
  printf 'os=%s\n' "$os_value"
  printf 'programs=%s\n' "$programs"
  printf 'time=%s\n' "$time_utc"
} > "$local_dir/meta.env"

mkdir -p "$repo_root/verify/reports"
report_name="${ALCA_RUN_ID}-${commit_short}.md"
report_path="$repo_root/verify/reports/${report_name}"
report_args=(-results "$s3_log" -results "$s3_status_log" -results "$m0_4_log" -env "$local_dir/meta.env" -out "$report_path")

go_report_module mkreport "${report_args[@]}" -m0-5 pending

set +e
go_report_module reportcheck ../verify/reports
draft_rc=$?
set -e

if [ "$draft_rc" -eq 0 ]; then
  m05_status="pass"
else
  m05_status="fail"
fi
go_report_module mkreport "${report_args[@]}" -m0-5 "$m05_status"

set +e
go_report_module reportcheck ../verify/reports
final_rc=$?
set -e

echo "INFO	原始輸出：verify/local/${ALCA_RUN_ID}/"
echo "INFO	清理摘要：verify/reports/${report_name}"

if [ "$draft_rc" -ne 0 ] || [ "$final_rc" -ne 0 ]; then
  echo "INFO	報告檢查未通過（草稿 ${draft_rc}、最終 ${final_rc}），報告與原始檔已保留。"
  exit 1
fi
