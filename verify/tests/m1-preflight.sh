#!/bin/bash
# 只驗 verify/m1 腳本的分派與 needs-host 行為；不是引擎或手機整合測試。
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
verify_dir="$(cd "$script_dir/.." && pwd -P)"
repo_root="$(cd "$verify_dir/.." && pwd -P)"
work_dir="$(mktemp -d "${TMPDIR:-/tmp}/alca-m1-test.XXXXXX")"
trap 'rm -rf "$work_dir"' EXIT

# Never inherit a deployment or invoke the real host test suite.
unset ALCA_HOST_HELPER ALCA_HOST_CONTROL ALCA_HOST_ORIGIN ALCA_HOST_SESSIONS_FILE
unset ALCA_HOST_EVIDENCE_DIR ALCA_HOST_SERVICE_UID ALCA_M1_GO
pass_count=0
fail_count=0

pass() {
  printf 'PASS\t%s\n' "$1"
  pass_count=$((pass_count + 1))
}

fail() {
  printf 'FAIL\t%s\t%s\n' "$1" "$2"
  fail_count=$((fail_count + 1))
}

write_stub() {
  local name="$1"
  local body="$2"
  printf '%s\n' '#!/bin/bash' "$body" > "$work_dir/$name"
  chmod +x "$work_dir/$name"
}

make_command_log() {
  cat > "$work_dir/command-log.sh" <<'EOF'
#!/bin/bash
set -uo pipefail
entry="$(printf '%q ' "$@")"
printf '%s\n' "${entry% }" >> "${ALCA_TEST_COMMAND_LOG:?}"
case "${ALCA_TEST_MODE:-}" in
  block-sudo)
    exit 99
    ;;
  block-login)
    exit 98
    ;;
esac
printf '%s\n' "$entry" >&2
exit "${ALCA_TEST_EXIT_CODE:-0}"
EOF
  chmod +x "$work_dir/command-log.sh"
}

sample_log="$work_dir/results.log"
check_stub_says() {
  local needle="$1"
  if grep -Fq "$needle" "$sample_log"; then
    return 0
  fi
  return 1
}

test_missing_helper_info() {
  sample_log="$work_dir/missing-helper.log"
  if env -u ALCA_HOST_HELPER -u ALCA_RUN_DIR ALCA_RUN_DIR="$work_dir/helper" \
    bash "$verify_dir/m1/preflight.sh" > "$sample_log" 2>&1; then
    if check_stub_says "RESULT	CONFIG	INFO	缺 ALCA_HOST_HELPER"; then
      pass test_missing_helper_info
    else
      fail test_missing_helper_info "未輸出 ALCA_HOST_HELPER 的 INFO"
    fi
  else
    fail test_missing_helper_info "preflight 缺少 helper 時應以 0 結束"
  fi
}

test_missing_phone_info() {
  sample_log="$work_dir/missing-phone.log"
  if env -u ALCA_HOST_SESSIONS_FILE -u ALCA_HOST_EVIDENCE_DIR \
    ALCA_RUN_DIR="$work_dir/phone" bash "$verify_dir/m1/preflight.sh" > "$sample_log" 2>&1; then
    if check_stub_says "RESULT	PHONE	INFO" && check_stub_says "RESULT	U1	INFO	needs-host:"; then
      pass test_missing_phone_info
    else
      fail test_missing_phone_info "未輸出手机或 U1 的 needs-host INFO"
    fi
  else
    fail test_missing_phone_info "preflight 缺少手机前置時應以 0 結束"
  fi
}

test_no_sudo_or_login_executed() {
  make_command_log
  write_stub go 'printf "%s\n" "$*" >> "$ALCA_TEST_COMMAND_LOG"'
  mkdir -p "$work_dir/no-login"
  : > "$work_dir/commands.log"
  if PATH="$work_dir:$PATH" ALCA_TEST_MODE=block-sudo \
    ALCA_TEST_COMMAND_LOG="$work_dir/commands.log" \
    ALCA_RUN_DIR="$work_dir/no-sudo" bash "$verify_dir/m1/preflight.sh" > "$sample_log" 2>&1; then
    pass test_no_sudo_or_login_executed
  else
    fail test_no_sudo_or_login_executed "preflight 不應呼叫 sudo 或登入程式"
  fi

  : > "$work_dir/commands.log"
  if PATH="$work_dir:$PATH" ALCA_TEST_MODE=block-login \
    ALCA_TEST_COMMAND_LOG="$work_dir/commands.log" \
    ALCA_RUN_DIR="$work_dir/no-login" bash "$verify_dir/m1/check.sh" H1 > "$sample_log" 2>&1 && grep -Fq 'TestHostH1ProvisionRecovery' "$work_dir/commands.log"; then
    pass test_check_dispatch_uses_replacement_go
  else
    fail test_check_dispatch_uses_replacement_go "check.sh 應照 ALCA_M1_GO 替身分派"
  fi
}

test_fail_not_reclassified_as_info() {
  sample_log="$work_dir/fail.log"
  set +e
  ALCA_M1_GO=fake-fail ALCA_RUN_DIR="$work_dir/fail" \
    bash "$verify_dir/m1/check.sh" H1 > "$sample_log" 2>&1
  fail_rc=$?
  set -e
  if [ "$fail_rc" -ne 0 ] && check_stub_says "RESULT	H1	FAIL"; then
    pass test_fail_not_reclassified_as_info
  else
    fail test_fail_not_reclassified_as_info "明確 FAIL 不得被改寫成 INFO 或 exit 0"
  fi

  sample_log="$work_dir/info.log"
  if ALCA_M1_GO=fake-info ALCA_RUN_DIR="$work_dir/info" \
    bash "$verify_dir/m1/check.sh" H1 > "$sample_log" 2>&1 \
    && check_stub_says "RESULT	H1	INFO	needs-host:"; then
    pass test_info_stays_needs_host
  else
    fail test_info_stays_needs_host "needs-host INFO 應保留為 INFO 且 exit 0"
  fi
}

test_populated_inputs_do_not_mask_blockers() {
  local bundle="$work_dir/synthetic" name
  mkdir -p "$bundle"
  # Populate every required filename discovered by the missing-phone fixture.
  while read -r name; do
    printf 'fixture only\n' > "$bundle/$name"
  done < <(sed -n 's/^RESULT	PHONE	INFO	缺人工證據 \([a-z0-9.-]*\)；.*/\1/p' "$work_dir/missing-phone.log")
  sample_log="$work_dir/blocked.log"
  ALCA_HOST_CONTROL="$work_dir/no-control" ALCA_HOST_HELPER="$work_dir/no-helper" \
    ALCA_HOST_ORIGIN=https://fixture.invalid ALCA_HOST_SERVICE_UID=0 \
    ALCA_HOST_SESSIONS_FILE="$work_dir/no-session" ALCA_HOST_EVIDENCE_DIR="$bundle" \
    ALCA_RUN_DIR="$work_dir/blocked" bash "$verify_dir/m1/preflight.sh" > "$sample_log" 2>&1
  if ! check_stub_says '缺人工證據' && check_stub_says 'ALCA_HOST_SERVICE_UID 須為' \
    && check_stub_says '缺少一般工作階段檔' && check_stub_says '前置未齊' \
    && ! check_stub_says '前置檢查未發現缺項'; then
    pass test_populated_inputs_do_not_mask_blockers
  else
    fail test_populated_inputs_do_not_mask_blockers "有前置錯誤時不能宣稱已就緒"
  fi
}

test_missing_helper_info
test_missing_phone_info
test_populated_inputs_do_not_mask_blockers
test_no_sudo_or_login_executed
test_fail_not_reclassified_as_info

printf 'INFO	%d 項通過，%d 項失敗。\n' "$pass_count" "$fail_count"
if [ "$fail_count" -ne 0 ]; then
  exit 1
fi
