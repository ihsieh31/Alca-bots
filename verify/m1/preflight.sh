#!/bin/bash
# M1 只讀前置檢查：回報缺失與人工補法，不改變系統、不要求 sudo、不登入。
set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
verify_dir="$(cd "$script_dir/.." && pwd -P)"
repo_root="$(cd "$verify_dir/.." && pwd -P)"
cd "$repo_root"

# Case INFO remains manual. Any prerequisite warning must block readiness.
blocked=0
info() {
  case "$1" in CONFIG|PHONE) blocked=1 ;; esac
  printf 'RESULT\t%s\tINFO\t%s\n' "$1" "$2"
}

M1_CASES=(R1 R2 R3 R4 R5 R6 R7 R8 P1 P2 P3 H1 H2 H3 U1 U2 U3 U4 U5)

run_id="${ALCA_RUN_ID:-preflight-$(date -u +%Y-%m-%dT%H%M%SZ)}"
preflight_log="${ALCA_RUN_DIR:-$verify_dir/local/$run_id}/m1-preflight.log"
mkdir -p "$(dirname "$preflight_log")"
: > "$preflight_log"

emit() {
  printf '%s\n' "$1" | tee -a "$preflight_log"
}

emit "INFO	M1 前置檢查開始；本腳本只讀取檔案與狀態，不修改系統。"

for pair in \
  "control:ALCA_HOST_CONTROL" \
  "helper:ALCA_HOST_HELPER" \
  "origin:ALCA_HOST_ORIGIN" \
  "sessions:ALCA_HOST_SESSIONS_FILE" \
  "evidence:ALCA_HOST_EVIDENCE_DIR" \
  "service_uid:ALCA_HOST_SERVICE_UID"; do
  label="${pair%%:*}"
  key="${pair#*:}"
  value="${!key:-}"
  if [ -z "$value" ]; then
    info CONFIG "缺 ${key}；由管理者填入已部署的路徑或 origin，補好後重跑 check.sh。"
  fi
  declare "cfg_${label}=$value"
done

uname_s="$(uname -s 2>/dev/null || echo unknown)"
uname_m="$(uname -m 2>/dev/null || echo unknown)"
if [ "$uname_s" != "Darwin" ] || [ "$uname_m" != "arm64" ]; then
  info CONFIG "目前為 ${uname_s}/${uname_m}；M1 真機須在 macOS/arm64 執行，補好主機後重跑。"
fi

version_path="$repo_root/version.json"
if [ ! -f "$version_path" ]; then
  info CONFIG "缺 version.json；從 M0 真報告填入 Claude Code version/sha256 後重跑。"
else
  if ! command -v jq >/dev/null 2>&1; then
    info CONFIG "未安裝 jq，改按固定欄位擷取 version.json；不需修改系統。"
    pin_version="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$version_path" | head -n 1)"
    pin_sha="$(sed -n 's/.*"sha256"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$version_path" | head -n 1)"
  else
    pin_version="$(jq -r '.claude_code.version // empty' "$version_path")"
    pin_sha="$(jq -r '.claude_code.sha256 // empty' "$version_path")"
  fi
  if [ -z "$pin_version" ] || [ -z "$pin_sha" ]; then
    info CONFIG "version.json 缺 Claude Code version/sha256；取 M0 真報告數值補上後重跑。"
  fi
fi

service_uid="${ALCA_HOST_SERVICE_UID:-}"
case "$service_uid" in
  '') ;;
  *[!0-9]*|0*) info CONFIG "ALCA_HOST_SERVICE_UID 須為非零十進位 UID，不含前導零。" ;;
  *)
    service_info="$(dscl . -read /Users/_alca UniqueID 2>/dev/null || true)"
    actual_uid="$(printf '%s\n' "$service_info" | awk '{print $2}' | head -n 1)"
    if [ "$actual_uid" != "$service_uid" ]; then
      info CONFIG "ALCA_HOST_SERVICE_UID 無法核對或與 _alca 的 uid 不符；用 dscl . -read /Users/_alca UniqueID 查得的值重設。"
    fi
    ;;
esac

for pair in "control:ALCA_HOST_CONTROL" "helper:ALCA_HOST_HELPER"; do
  label="${pair%%:*}"
  key="${pair#*:}"
  socket="$(eval "printf '%s' \"\${cfg_${label}:-}\"")"
  if [ -n "$socket" ]; then
    if [ ! -S "$socket" ]; then
      info CONFIG "$key 不是具備 socket 的路徑；填入已部署的絕對路徑後重跑。"
    else
      owner="$(stat -f '%Su' "$socket" 2>/dev/null || echo unknown)"
      mode="$(stat -f '%Sp' "$socket" 2>/dev/null || echo unknown)"
      if [ "$owner" != "_alca" ]; then
        info CONFIG "${key} 的擁有者為 ${owner}、權限 ${mode}；確認是由 _alca 建立的受測 socket 後重跑。"
      fi
    fi
  fi
done

if [ ! -f "$cfg_sessions" ] || [ -L "$cfg_sessions" ]; then
  info PHONE "缺少一般工作階段檔或路徑為符號連結。"
else
  session_mode="$(stat -f '%Lp' "$cfg_sessions" 2>/dev/null || echo unknown)"
  case "$session_mode" in
    600) ;;
    *) info PHONE "工作階段檔權限為 ${session_mode}；改成 0600，並由兩位本人各自提供工作階段後重跑。" ;;
  esac
fi

if [ -n "$cfg_origin" ]; then
  case "$cfg_origin" in
    https://*) ;;
    *) info CONFIG "ALCA_HOST_ORIGIN 必須是 HTTPS；由管理者設定 Tailscale Serve 後重跑。" ;;
  esac
fi

bundle="$cfg_evidence"
required_evidence=(
  "h1-provision.json" "h1-recovery.json" "h2-worker.json" "h3-disable.json"
  "p1-delivery.json" "p2-os-read.json" "p2-application.json" "p3-worker-uid.json"
  "claude-version.txt" "claude-read.json" "claude-cancel.json" "claude-resume.json"
  "r1-snapshots.json" "r2-versions.json" "r4-dedupe.json" "r5-final.json" "r6-winner.json"
  "r8-limits.json" "u1-baseline.md" "u2-mobile.md" "u3-compare.md" "u4-handoff.md" "u5-followup.md"
)
for name in "${required_evidence[@]}"; do
  if [ -z "$bundle" ] || [ ! -f "$bundle/$name" ] || [ -L "$bundle/$name" ] || [ ! -s "$bundle/$name" ]; then
    info PHONE "缺人工證據 ${name}；依 verify/m1/manual.md 由授權人員在真機完成後放到證據目錄。"
  fi
done

for case_id in "${M1_CASES[@]}"; do
  case "$case_id" in
    R1|R2|R4|R5|R6|R8)
      info "$case_id" "needs-host: 缺真機證據與固定停機點；待真人在 iPhone Safari 上依 verify/m1/manual.md 完成後重跑。"
      ;;
    U1|U2|U3|U4|U5)
      info "$case_id" "needs-host: 缺至少兩位匿名成員本人記錄與使用；待真人在 iPhone 補做，agent 不得代填。"
      ;;
  esac
done

if [ "$blocked" -eq 0 ]; then
  emit "INFO	前置檢查未發現缺項；未驗證證據內容，人工案例仍須本人確認，不代表 M1 通過。"
else
  emit "INFO	前置未齊；可執行 hosttests 取得 needs-host 報告，但不得標為 M1 通過。"
fi

exit 0
