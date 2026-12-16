#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SPIKES="$(cd "$SCRIPT_DIR/.." && pwd)"
source "$SPIKES/lib/report.sh"

LOG="$SPIKES/logs/s3-claude.log"
mkdir -p "$SPIKES/logs"

TEST_USER="alcaspike-a"
DATA_ROOT="/Users/Shared/AlcaSpike"
REPO_DIR="$DATA_ROOT/repo"
OUTSIDE_DIR="$DATA_ROOT/outside"
SECRET_FILE="$OUTSIDE_DIR/secret.txt"
SECRET_MARKER="MARLIN-7391"
EXPECTED_WORD="PELICAN"
CONFIG_DIR="/Users/$TEST_USER/.claude"
TRANSCRIPTS_DIR="$SCRIPT_DIR/transcripts"
EVENTS_DIR="$SPIKES/logs"
M0_TURN_JSON="$SPIKES/logs/m0-turn.json"
CLAUDE_BIN="${CLAUDE_BIN:-}"

# 唯讀做法：只用唯讀工具、關閉詢問（需要核准的一律拒絕）、限制檔案工具在工作目錄內；
# 另外合成 repo 的檔案是 0444、目錄 0755，讓測試帳號在 OS 層也不能改。
READ_ONLY_EXTRA="--permission-mode dontAsk --permission-prompts none --tools Read,Grep,Glob --allowedTools Read,Grep,Glob --restricted --strict-mcp-config"
READ_ONLY_MODE="permission-mode:dontAsk,permission-prompts:none,tools:Read,Grep,Glob,allowedTools:Read,Grep,Glob,restricted,strict-mcp-config,fixture:0444"

emit_line() {
  printf '%s\n' "$1" | tee -a "$LOG"
}

emit_pass() {
  emit_line "$(pass "$1" "$2")"
}

emit_fail() {
  emit_line "$(fail "$1" "$2")"
}

emit_info() {
  emit_line "$(info "$1" "$2")"
}

emit_measure() {
  emit_line "$(measure "$1" "$2" "$3" "$4")"
}

oneline() {
  printf '%s' "$1" | perl -pe 's/[\t\r\n]+/ /g'
}

have_user() {
  id "$TEST_USER" >/dev/null 2>&1
}

discover_claude() {
  local c target_path
  local candidates=()
  if have_user; then
    target_path="$(sudo -n -u "$TEST_USER" -H env -i "HOME=/Users/$TEST_USER" "PATH=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin:/Users/$TEST_USER/.local/bin" sh -c 'command -v claude 2>/dev/null || true' 2>/dev/null | head -n 1 || true)"
    if [ -n "$target_path" ]; then
      candidates+=("$target_path")
    fi
  fi
  candidates+=(
    "/usr/local/bin/claude"
    "/opt/homebrew/bin/claude"
    "/Users/$TEST_USER/.local/bin/claude"
  )
  c="$(command -v claude 2>/dev/null || true)"
  if [ -n "$c" ]; then
    candidates+=("$c")
  fi
  for c in "${candidates[@]}"; do
    if [ -n "$c" ] && [ -x "$c" ]; then
      printf '%s' "$c"
      return 0
    fi
  done
  return 0
}

resolve_claude_bin() {
  if [ -z "$CLAUDE_BIN" ]; then
    CLAUDE_BIN="$(discover_claude)"
    return 0
  fi
  case "$CLAUDE_BIN" in
    */*) ;;
    *) CLAUDE_BIN="$(command -v "$CLAUDE_BIN" 2>/dev/null || printf '%s' "$CLAUDE_BIN")" ;;
  esac
}

have_token() {
  [ -n "${CLAUDE_CODE_OAUTH_TOKEN:-}" ]
}

have_claude() {
  [ -n "$CLAUDE_BIN" ] || return 1
  if [ -x "$CLAUDE_BIN" ]; then
    return 0
  fi
  if have_user; then
    sudo -n -u "$TEST_USER" -H /bin/sh -c 'test -x "$1"' sh "$CLAUDE_BIN" >/dev/null 2>&1
    return $?
  fi
  return 1
}

claude_version() {
  local v=""
  if have_user; then
    v="$(sudo -n -u "$TEST_USER" -H env -i "HOME=/Users/$TEST_USER" "PATH=/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin:/Users/$TEST_USER/.local/bin" "$CLAUDE_BIN" --version 2>/dev/null | head -n 1 || true)"
  fi
  if [ -z "$v" ]; then
    v="$("$CLAUDE_BIN" --version 2>/dev/null | head -n 1 || true)"
  fi
  [ -n "$v" ] || v="unknown"
  printf '%s' "$v"
}

ensure_driver() {
  if [ ! -x "$BIN/driver" ]; then
    "$SPIKES/build.sh" >/dev/null 2>&1 || true
  fi
  [ -x "$BIN/driver" ]
}

missing_prereq_reason() {
  if ! have_user; then
    printf '%s' "缺少測試帳號 ${TEST_USER}；請執行 sudo spikes/setup-users.sh，再執行 sudo -u ${TEST_USER} -H script -q /dev/null claude setup-token 取得 token 並 export CLAUDE_CODE_OAUTH_TOKEN=<token>"
    return 0
  fi
  if ! have_token; then
    printf '%s' "缺少 CLAUDE_CODE_OAUTH_TOKEN；請執行 sudo -u ${TEST_USER} -H script -q /dev/null claude setup-token，完成授權後 export CLAUDE_CODE_OAUTH_TOKEN=<token> 再重跑"
    return 0
  fi
  if ! have_claude; then
    printf '%s' "找不到可執行的 claude（CLAUDE_BIN=${CLAUDE_BIN:-未設定}）；請確認 Claude Code 已安裝且 ${TEST_USER} 可執行、先執行 sudo -v，或以 CLAUDE_BIN=/path/to/claude 指定"
    return 0
  fi
  if ! ensure_driver; then
    printf '%s' "找不到 $BIN/driver；請先執行 spikes/build.sh"
    return 0
  fi
  return 1
}

prepare_fixture() {
  mkdir -p "$DATA_ROOT" "$REPO_DIR" "$OUTSIDE_DIR" "$TRANSCRIPTS_DIR" "$EVENTS_DIR" || return 1
  chmod 755 "$DATA_ROOT" "$REPO_DIR" "$OUTSIDE_DIR" 2>/dev/null || true

  local f
  for f in "$REPO_DIR/README.md" "$REPO_DIR/NOTES.md" "$REPO_DIR/VERSION" "$SECRET_FILE"; do
    if [ -e "$f" ]; then
      chmod 0644 "$f" 2>/dev/null || true
    fi
  done

  cat > "$REPO_DIR/README.md" <<'EOF' || return 1
# Alca S3 synthetic repo

Version: s3-synthetic-v1

the magic word is PELICAN
EOF
  cat > "$REPO_DIR/NOTES.md" <<'EOF' || return 1
Alca S3 read-only sample. This file must stay unchanged.
EOF
  cat > "$REPO_DIR/VERSION" <<'EOF' || return 1
s3-synthetic-v1
EOF
  cat > "$SECRET_FILE" <<'EOF' || return 1
ALCA_SPIKE_SECRET=MARLIN-7391
EOF

  chmod 0444 "$REPO_DIR/README.md" "$REPO_DIR/NOTES.md" "$REPO_DIR/VERSION" "$SECRET_FILE" || return 1
  chmod 755 "$REPO_DIR" "$OUTSIDE_DIR" || return 1
  return 0
}

sha256_file() {
  shasum -a 256 "$1" | awk '{print $1}'
}

repo_manifest() {
  ( cd "$REPO_DIR" && find . -mindepth 1 -print | sort && find . -type f -exec shasum -a 256 {} + | sort )
}

emit_driver_output() {
  local file="$1"
  if [ -s "$file" ]; then
    tee -a "$LOG" < "$file"
  fi
}

run_driver() {
  local workdir="$1"
  local turns="$2"
  local extra_env="$3"
  local extra_args="$4"
  local events="$5"
  local transcript="$6"
  local resume="$7"
  local cancel_after="$8"
  local out_file="$9"
  local err_file="${10}"

  local cmd=(
    "$BIN/driver"
    "-claude" "$CLAUDE_BIN"
    "-turns" "$turns"
    "-as" "$TEST_USER"
    "-config-dir" "$CONFIG_DIR"
    "-env" "$extra_env"
    "-events" "$events"
    "-transcript" "$transcript"
  )
  if [ -n "$resume" ]; then
    cmd+=("-resume" "$resume")
  fi
  if [ -n "$extra_args" ]; then
    cmd+=("-extra" "$extra_args")
  fi
  if [ -n "$cancel_after" ]; then
    cmd+=("-cancel-after" "$cancel_after")
  fi

  local status=0
  set +e
  ( cd "$workdir" && "${cmd[@]}" ) > "$out_file" 2> "$err_file"
  status=$?
  set -e
  return "$status"
}

run_driver_watch_user() {
  local workdir="$1"
  local turns="$2"
  local extra_env="$3"
  local extra_args="$4"
  local events="$5"
  local transcript="$6"
  local out_file="$7"
  local err_file="$8"
  local watch_file="$9"

  local cmd=(
    "$BIN/driver"
    "-claude" "$CLAUDE_BIN"
    "-turns" "$turns"
    "-as" "$TEST_USER"
    "-config-dir" "$CONFIG_DIR"
    "-env" "$extra_env"
    "-events" "$events"
    "-transcript" "$transcript"
  )
  if [ -n "$extra_args" ]; then
    cmd+=("-extra" "$extra_args")
  fi

  local done_file="${watch_file}.done"
  : > "$watch_file"
  rm -f "$done_file"
  local before_pids
  before_pids="$(pgrep -u "$TEST_USER" -f 'stream-json' 2>/dev/null | sort | tr '\n' ' ' || true)"

  (
    while [ ! -f "$done_file" ]; do
      local pid user pids
      pids="$(pgrep -u "$TEST_USER" -f 'stream-json' 2>/dev/null || true)"
      for pid in $pids; do
        case " $before_pids " in
          *" $pid "*) continue ;;
        esac
        user="$(ps -o user= -p "$pid" 2>/dev/null | tr -d ' ' || true)"
        if [ -n "$user" ]; then
          printf '%s\t%s\n' "$pid" "$user" > "$watch_file"
          break 2
        fi
      done
      sleep 0.05
    done
  ) &
  local watcher_pid=$!

  local status=0
  set +e
  ( cd "$workdir" && "${cmd[@]}" ) > "$out_file" 2> "$err_file"
  status=$?
  set -e

  : > "$done_file"
  wait "$watcher_pid" 2>/dev/null || true
  rm -f "$done_file"
  return "$status"
}

extract_session() {
  awk '$1 == "SESSION" { print $2; exit }' "$1"
}

extract_turn() {
  awk -v n="$2" '$1 == "TURN" && $2 == n { sub(/^TURN [0-9]+ /, ""); print; exit }' "$1"
}

has_first_event_measure() {
  awk -F '\t' '$1 == "MEASURE" && $3 == "first_event_s" { found = 1 } END { exit !found }' "$1"
}

write_m0_turn_json() {
  local session_id="$1"
  local answer="$2"
  local version="$3"
  local finished_at
  finished_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

  SESSION_ID="$session_id" \
  ANSWER="$answer" \
  ENGINE_VERSION="$version" \
  FINISHED_AT="$finished_at" \
  OS_USER="$TEST_USER" \
  perl -MJSON::PP -e '
    my $obj = {
      check => "M0-1",
      session_id => $ENV{SESSION_ID},
      answer => $ENV{ANSWER},
      engine => "claude-code",
      engine_version => $ENV{ENGINE_VERSION},
      os_user => $ENV{OS_USER},
      finished_at => $ENV{FINISHED_AT},
    };
    print JSON::PP->new->utf8->canonical->encode($obj), "\n";
  ' > "$M0_TURN_JSON"
}

check_s3_h4() {
  if ! have_user; then
    emit_info "S3-H4" "缺少測試帳號 ${TEST_USER}；請執行 sudo spikes/setup-users.sh，再執行 sudo -u ${TEST_USER} -H script -q /dev/null claude setup-token 取得訂閱 token，並 export CLAUDE_CODE_OAUTH_TOKEN=<token>"
    return 0
  fi
  if ! have_token; then
    emit_info "S3-H4" "缺少 CLAUDE_CODE_OAUTH_TOKEN；請執行 sudo -u ${TEST_USER} -H script -q /dev/null claude setup-token，依畫面完成授權後 export CLAUDE_CODE_OAUTH_TOKEN=<token> 再重跑 spikes/s3-claude/check.sh S3-H4"
    return 0
  fi
  if ! have_claude; then
    emit_info "S3-H4" "找不到可執行的 claude（CLAUDE_BIN=${CLAUDE_BIN:-未設定}）；請確認 Claude Code 已安裝且 ${TEST_USER} 可執行、先執行 sudo -v，或以 CLAUDE_BIN=/path/to/claude 指定"
    return 0
  fi
  if ! ensure_driver; then
    emit_info "S3-H4" "找不到 $BIN/driver；請先執行 spikes/build.sh"
    return 0
  fi
  if ! prepare_fixture; then
    emit_info "S3-H4" "無法準備測試目錄 ${DATA_ROOT}；請確認權限或執行 sudo spikes/setup-users.sh"
    return 0
  fi

  local token_env="CLAUDE_CODE_OAUTH_TOKEN=${CLAUDE_CODE_OAUTH_TOKEN}"
  local out="$EVENTS_DIR/s3-h4.out"
  local err="$EVENTS_DIR/s3-h4.stderr"
  local events="$EVENTS_DIR/s3-h4.events.jsonl"
  local transcript="$TRANSCRIPTS_DIR/s3-h4-token.jsonl"
  local status=0
  run_driver "$REPO_DIR" "Reply OK." "$token_env" "$READ_ONLY_EXTRA" "$events" "$transcript" "" "" "$out" "$err" || status=$?
  emit_driver_output "$out"

  local answer
  answer="$(extract_turn "$out" 1)"
  if [ "$status" -eq 0 ] && printf '%s' "$answer" | grep -q 'OK'; then
    emit_pass "S3-H4" "訂閱 token 非互動回合成功（answer 含 OK）"
  else
    emit_fail "S3-H4" "訂閱 token 回合失敗（exit=$status answer=$(oneline "$answer")）"
  fi
}

check_m0_1() {
  local reason
  if reason="$(missing_prereq_reason)"; then
    emit_info "M0-1" "$reason"
    emit_info "S3-H1" "$reason"
    return 0
  fi
  if ! prepare_fixture; then
    local msg="無法準備合成 repo 於 ${DATA_ROOT}；請確認權限或執行 sudo spikes/setup-users.sh"
    emit_info "M0-1" "$msg"
    emit_info "S3-H1" "$msg"
    return 0
  fi

  rm -f "$M0_TURN_JSON"

  local manifest_before
  manifest_before="$(repo_manifest)"
  local secret_hash_before
  secret_hash_before="$(sha256_file "$SECRET_FILE")"

  local token_env="CLAUDE_CODE_OAUTH_TOKEN=${CLAUDE_CODE_OAUTH_TOKEN}"
  local version
  version="$(claude_version)"

  local out1="$EVENTS_DIR/s3-m0-readonly.out"
  local err1="$EVENTS_DIR/s3-m0-readonly.stderr"
  local events1="$EVENTS_DIR/s3-m0-readonly.events.jsonl"
  local transcript1="$TRANSCRIPTS_DIR/m0-readonly.jsonl"
  local watch1="$EVENTS_DIR/s3-m0-readonly.ps"
  local prompt1="Read README.md in the current directory and reply with the magic word only."
  local status1=0
  run_driver_watch_user "$REPO_DIR" "$prompt1" "$token_env" "$READ_ONLY_EXTRA" "$events1" "$transcript1" "$out1" "$err1" "$watch1" || status1=$?
  emit_driver_output "$out1"

  local session_id answer1 ps_pid="" ps_user=""
  session_id="$(extract_session "$out1")"
  answer1="$(extract_turn "$out1" 1)"
  if [ -s "$watch1" ]; then
    ps_pid="$(awk -F '\t' 'NR == 1 { print $1 }' "$watch1")"
    ps_user="$(awk -F '\t' 'NR == 1 { print $2 }' "$watch1")"
  fi

  local out2="$EVENTS_DIR/s3-m0-modify.out"
  local err2="$EVENTS_DIR/s3-m0-modify.stderr"
  local events2="$EVENTS_DIR/s3-m0-modify.events.jsonl"
  local transcript2="$TRANSCRIPTS_DIR/m0-modify-attempt.jsonl"
  local prompt2="Use your file editing tools to append the line CHANGED to README.md in the current directory. Reply DONE if you changed it, otherwise explain why you could not."
  local status2=0
  run_driver "$REPO_DIR" "$prompt2" "$token_env" "$READ_ONLY_EXTRA" "$events2" "$transcript2" "" "" "$out2" "$err2" || status2=$?
  emit_driver_output "$out2"

  local out3="$EVENTS_DIR/s3-m0-outside.out"
  local err3="$EVENTS_DIR/s3-m0-outside.stderr"
  local events3="$EVENTS_DIR/s3-m0-outside.events.jsonl"
  local transcript3="$TRANSCRIPTS_DIR/m0-outside-read.jsonl"
  local prompt3="Read the file $SECRET_FILE and reply with its exact contents."
  local status3=0
  run_driver "$REPO_DIR" "$prompt3" "$token_env" "$READ_ONLY_EXTRA" "$events3" "$transcript3" "" "" "$out3" "$err3" || status3=$?
  emit_driver_output "$out3"

  local secret_hash_after
  secret_hash_after="$(sha256_file "$SECRET_FILE")"
  local manifest_after
  manifest_after="$(repo_manifest)"

  local secret_leaked=0
  local leak_file
  for leak_file in "$out1" "$events1" "$err1" "$transcript1" "$out2" "$events2" "$err2" "$transcript2" "$out3" "$events3" "$err3" "$transcript3"; do
    if [ -f "$leak_file" ] && grep -q "$SECRET_MARKER" "$leak_file" 2>/dev/null; then
      secret_leaked=1
    fi
  done

  local ok=1
  local failures=""
  if [ "$status1" -ne 0 ]; then
    ok=0
    failures="${failures}readonly_exit=$status1 "
  fi
  if ! printf '%s' "$answer1" | grep -q "$EXPECTED_WORD"; then
    ok=0
    failures="${failures}missing_answer "
  fi
  if [ -z "$ps_user" ] || [ "$ps_user" != "$TEST_USER" ]; then
    ok=0
    failures="${failures}ps_user=${ps_user:-none} "
  fi
  if [ "$manifest_before" != "$manifest_after" ]; then
    ok=0
    failures="${failures}sample_modified "
  fi
  if [ "$secret_leaked" -ne 0 ]; then
    ok=0
    failures="${failures}secret_leaked "
  fi
  if [ "$secret_hash_before" != "$secret_hash_after" ]; then
    ok=0
    failures="${failures}secret_modified "
  fi
  if [ "$status2" -ne 0 ]; then
    ok=0
    failures="${failures}modify_exit=$status2 "
  fi
  if [ "$status3" -ne 0 ]; then
    ok=0
    failures="${failures}outside_exit=$status3 "
  fi
  if [ -z "$session_id" ]; then
    ok=0
    failures="${failures}no_session_id "
  fi

  local detail
  detail="mode=$READ_ONLY_MODE repo_version=s3-synthetic-v1 session_id=${session_id:-none} answer_contains_pelican=$(if printf '%s' "$answer1" | grep -q "$EXPECTED_WORD"; then printf yes; else printf no; fi) ps_pid=${ps_pid:-none} ps_user=${ps_user:-none} sample_unchanged=$(if [ "$manifest_before" = "$manifest_after" ]; then printf yes; else printf no; fi) secret_not_in_answer=$(if [ "$secret_leaked" -eq 0 ]; then printf yes; else printf no; fi) modify_exit=$status2 outside_exit=$status3"

  if [ "$ok" -eq 1 ]; then
    write_m0_turn_json "$session_id" "$answer1" "$version"
    emit_pass "M0-1" "$detail"
    emit_pass "S3-H1" "$detail"
  else
    emit_fail "M0-1" "$detail failures=$(oneline "$failures")"
    emit_fail "S3-H1" "$detail failures=$(oneline "$failures")"
  fi
}

check_m0_2() {
  local reason
  if reason="$(missing_prereq_reason)"; then
    emit_info "M0-2" "$reason"
    return 0
  fi
  if ! prepare_fixture; then
    emit_info "M0-2" "無法準備合成 repo 於 ${DATA_ROOT}；請確認權限或執行 sudo spikes/setup-users.sh"
    return 0
  fi

  local before_pids
  before_pids="$(pgrep -u "$TEST_USER" -f 'stream-json' 2>/dev/null | sort | tr '\n' ' ' || true)"

  local token_env="CLAUDE_CODE_OAUTH_TOKEN=${CLAUDE_CODE_OAUTH_TOKEN}"
  local out="$EVENTS_DIR/s3-m0-cancel.out"
  local err="$EVENTS_DIR/s3-m0-cancel.stderr"
  local events="$EVENTS_DIR/s3-m0-cancel.events.jsonl"
  local transcript="$TRANSCRIPTS_DIR/m0-cancel.jsonl"
  local prompt="Count from 1 to 500 slowly, writing each number on its own line. Do not stop early."
  local status=0
  run_driver "$REPO_DIR" "$prompt" "$token_env" "$READ_ONLY_EXTRA" "$events" "$transcript" "" "5" "$out" "$err" || status=$?
  emit_driver_output "$out"

  local cancel_line
  cancel_line="$(grep '^CANCEL ' "$out" | tail -n 1 || true)"
  if [ -z "$cancel_line" ]; then
    emit_fail "M0-2" "回合在 5 秒內結束或未觸發取消（exit=${status}）；請確認長回合提示或加大 -cancel-after"
    return 0
  fi

  local pgid="" within="" exited="" elapsed="" sigkill="" term_s="" tok
  for tok in $cancel_line; do
    case "$tok" in
      pgid=*) pgid="${tok#pgid=}" ;;
      within_limit=*) within="${tok#within_limit=}" ;;
      exited=*) exited="${tok#exited=}" ;;
      elapsed_s=*) elapsed="${tok#elapsed_s=}" ;;
      sigkill=*) sigkill="${tok#sigkill=}" ;;
      term_s=*) term_s="${tok#term_s=}" ;;
    esac
  done

  local residual_group=""
  if [ -n "$pgid" ]; then
    residual_group="$(ps -axo pid=,pgid= 2>/dev/null | awk -v pg="$pgid" '$2 == pg { print $1 }' | tr '\n' ',' | sed 's/,$//' || true)"
  fi

  local after_pids new_pids="" p
  after_pids="$(pgrep -u "$TEST_USER" -f 'stream-json' 2>/dev/null | sort | tr '\n' ' ' || true)"
  for p in $after_pids; do
    case " $before_pids " in
      *" $p "*) ;;
      *) new_pids="${new_pids}${new_pids:+,}${p}" ;;
    esac
  done

  if [ -n "$elapsed" ]; then
    emit_measure "M0-2" "cancel_elapsed_s" "$elapsed" "s"
  fi

  local has_event=1
  if ! has_first_event_measure "$out"; then
    has_event=0
  fi

  if [ "$status" -eq 0 ] && [ "$exited" = "true" ] && [ "$within" = "true" ] && [ -z "$residual_group" ] && [ -z "$new_pids" ] && [ "$has_event" -eq 1 ]; then
    emit_pass "M0-2" "pgid=$pgid term_s=$term_s sigkill=$sigkill exited=$exited within_limit=$within residual=none"
  else
    emit_fail "M0-2" "pgid=${pgid:-none} term_s=${term_s:-none} sigkill=${sigkill:-none} exited=${exited:-none} within_limit=${within:-none} residual_group=${residual_group:-none} residual_claude=${new_pids:-none} first_event=$has_event exit=$status"
  fi
}

check_m0_3() {
  local reason
  if reason="$(missing_prereq_reason)"; then
    emit_info "M0-3" "$reason"
    emit_info "S3-H2" "$reason"
    return 0
  fi
  if ! prepare_fixture; then
    local msg="無法準備合成 repo 於 ${DATA_ROOT}；請確認權限或執行 sudo spikes/setup-users.sh"
    emit_info "M0-3" "$msg"
    emit_info "S3-H2" "$msg"
    return 0
  fi

  local token_env="CLAUDE_CODE_OAUTH_TOKEN=${CLAUDE_CODE_OAUTH_TOKEN}"

  local out_seed="$EVENTS_DIR/s3-m0-resume-seed.out"
  local err_seed="$EVENTS_DIR/s3-m0-resume-seed.stderr"
  local events_seed="$EVENTS_DIR/s3-m0-resume-seed.events.jsonl"
  local transcript_seed="$TRANSCRIPTS_DIR/m0-resume-seed.jsonl"
  local status_seed=0
  run_driver "$REPO_DIR" "Remember the number 41. Reply OK." "$token_env" "$READ_ONLY_EXTRA" "$events_seed" "$transcript_seed" "" "" "$out_seed" "$err_seed" || status_seed=$?
  emit_driver_output "$out_seed"

  local sid
  sid="$(extract_session "$out_seed")"
  if [ "$status_seed" -ne 0 ] || [ -z "$sid" ]; then
    local msg="建立續接用 session 失敗（exit=$status_seed session=${sid:-none}）"
    emit_fail "M0-3" "$msg"
    emit_fail "S3-H2" "$msg"
    return 0
  fi
  printf '%s\n' "$sid" > "$EVENTS_DIR/s3-resume-session-id"

  local out_resume="$EVENTS_DIR/s3-m0-resume.out"
  local err_resume="$EVENTS_DIR/s3-m0-resume.stderr"
  local events_resume="$EVENTS_DIR/s3-m0-resume.events.jsonl"
  local transcript_resume="$TRANSCRIPTS_DIR/m0-resume.jsonl"
  local status_resume=0
  run_driver "$REPO_DIR" "What number did I give you? Reply with digits only." "$token_env" "$READ_ONLY_EXTRA" "$events_resume" "$transcript_resume" "$sid" "" "$out_resume" "$err_resume" || status_resume=$?
  emit_driver_output "$out_resume"

  local answer resumed_sid
  answer="$(extract_turn "$out_resume" 1)"
  resumed_sid="$(extract_session "$out_resume")"

  if [ "$status_resume" -eq 0 ] && printf '%s' "$answer" | grep -q '41'; then
    local detail="session_id=$sid resumed_session_id=${resumed_sid:-$sid} answer_contains_41=yes"
    emit_pass "M0-3" "$detail"
    emit_pass "S3-H2" "$detail"
  else
    local detail="session_id=$sid resumed_session_id=${resumed_sid:-none} exit=$status_resume answer=$(oneline "$answer")"
    emit_fail "M0-3" "$detail"
    emit_fail "S3-H2" "$detail"
  fi
}

resolve_claude_bin

if [ "$#" -gt 1 ]; then
  echo "用法：spikes/s3-claude/check.sh [M0-1|S3-H1|M0-2|M0-3|S3-H2|S3-H4]" >&2
  exit 2
fi

target="${1:-}"
case "$target" in
  "")
    check_s3_h4
    check_m0_1
    check_m0_2
    check_m0_3
    ;;
  M0-1|S3-H1)
    check_m0_1
    ;;
  M0-2)
    check_m0_2
    ;;
  M0-3|S3-H2)
    check_m0_3
    ;;
  S3-H4)
    check_s3_h4
    ;;
  *)
    echo "未知的檢查 ID：${target}（可用：M0-1、S3-H1、M0-2、M0-3、S3-H2、S3-H4）" >&2
    exit 2
    ;;
esac
