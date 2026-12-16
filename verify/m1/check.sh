#!/bin/bash
# M1 案例分派：只呼叫已部署產品的主機測試，不啟動 sudo、登入或手機。
set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
verify_dir="$(cd "$script_dir/.." && pwd -P)"
repo_root="$(cd "$verify_dir/.." && pwd -P)"
cd "$repo_root"

usage() {
  echo "用法: bash verify/m1/check.sh [R1|R2|R3|R4|R5|R6|R7|R8|P1|P2|P3|H1|H2|H3]" >&2
  echo "省略案例時執行 hosttests 提供的全部 M1 案例。" >&2
}

emit() {
  printf '%s\n' "$1"
}

case_id=""
case "$#" in
  0) ;;
  1)
    case_id="$(printf '%s' "$1" | tr '[:lower:]' '[:upper:]')"
    ;;
  *)
    usage
    exit 2
    ;;
esac

case "$case_id" in
  ""|R1|R2|R3|R4|R5|R6|R7|R8|P1|P2|P3|H1|H2|H3) ;;
  *)
    usage
    exit 2
    ;;
esac

hosttest_run=""
case "$case_id" in
  "")
    hosttest_run='TestHost'
    ;;
  R3)
    hosttest_run='^TestHostClaudeReadCancelResume$'
    ;;
  R7)
    hosttest_run='^TestHostPhoneR7$'
    ;;
  P1)
    hosttest_run='^TestHostHumanFileHandoff$'
    ;;
  P2)
    hosttest_run='^TestHostP2OSAndApplicationIsolation$'
    ;;
  P3)
    hosttest_run='^TestHostP3WorkerUIDMismatch$'
    ;;
  H1)
    hosttest_run='^TestHostH1ProvisionRecovery$'
    ;;
  H2)
    hosttest_run='^TestHostH2WorkerOnDemand$'
    ;;
  H3)
    hosttest_run='^TestHostH3Disable$'
    ;;
  *)
    emit "RESULT	${case_id}	INFO	needs-host: 此案例尚無 hosttests 項目；依 verify/m1/manual.md 由授權人員在真機完成後重跑。"
    exit 0
    ;;
esac

case "${ALCA_M1_GO:-}" in
  "")
    go_cmd=(go -C spikes test -tags host github.com/ihsieh31/alca-bots/server/hosttests -run "$hosttest_run" -v)
    ;;
  fake-pass)
    go_cmd=(bash -c "printf 'RESULT\\t${case_id}\\tPASS\\tpassed\\n'")
    ;;
  fake-info)
    go_cmd=(bash -c "printf 'RESULT\\t${case_id}\\tINFO\\tneeds-host: 缺少部署\\n'")
    ;;
  fake-fail)
    go_cmd=(bash -c "printf 'RESULT\\t${case_id}\\tFAIL\\tcheck_failed\\n'; exit 1")
    ;;
  *)
    echo "ALCA_M1_GO 只接受 fake-pass、fake-info、fake-fail" >&2
    exit 2
    ;;
esac

normalize_results() {
  awk '
    BEGIN { FS = "\t"; OFS = "\t" }
    $1 == "RESULT" || $1 == "MEASURE" {
      id = $2
      if (id ~ /^TestHostH1ProvisionRecovery/) id = "H1"
      else if (id ~ /^TestHostH2WorkerOnDemand/) id = "H2"
      else if (id ~ /^TestHostH3Disable/) id = "H3"
      else if (id ~ /^TestHostP2OSAndApplicationIsolation/) id = "P2"
      else if (id ~ /^TestHostP3WorkerUIDMismatch/) id = "P3"
      else if (id ~ /^TestHostHumanFileHandoff/) id = "P1"
      else if (id ~ /^TestHostPhoneR7$/) id = "R7"
      else if (id ~ /^TestHostClaudeReadCancelResume$/) id = "R3"
      else if (id ~ /^TestHost/) id = "CONFIG"
      $2 = id
      if ($1 == "RESULT" && $3 == "INFO" && $4 !~ /^needs-host:/) {
        $4 = "needs-host: 真機缺失；待真人在 iPhone Safari 補做；" $4
      }
    }
    { print }
  '
}

set +e
"${go_cmd[@]}" 2>&1 | normalize_results \
  | tee "${ALCA_RUN_DIR:-$verify_dir/local/check}/m1-hosttests.log"
test_rc="${PIPESTATUS[0]}"
set -e
exit "$test_rc"
