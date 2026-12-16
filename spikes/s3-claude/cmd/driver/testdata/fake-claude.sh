#!/bin/sh
set -u

if [ "${1:-}" = "--version" ]; then
  echo "fake-claude 0.1.0"
  exit 0
fi

resume=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--resume" ]; then
    resume="$arg"
  fi
  prev="$arg"
done

session="${FAKE_SESSION_ID:-fake-session-123}"
printf '{"type":"system","subtype":"init","session_id":"%s"}\n' "$session"

while IFS= read -r line; do
  case "$line" in
    *EXIT_NOW*)
      exit 1
      ;;
    *HANG_IGNORE_TERM*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]},"session_id":"%s"}\n' "$session"
      sh -c 'trap "" TERM; sleep 5' &
      trap '' TERM
      wait
      ;;
    *HANG_AFTER_RESULT*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"OK"}\n' "$session"
      sleep 5
      ;;
    *HANG*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]},"session_id":"%s"}\n' "$session"
      sleep 5 &
      wait
      ;;
    *NO_TOOL_ATTEMPT*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"I cannot change files."}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"I cannot change files."}\n' "$session"
      ;;
    *WRITE_DENIED*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_write_1","name":"Write","input":{"file_path":"README.md","content":"CHANGED"}}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_write_1","is_error":true,"content":"Permission denied: Write is not allowed"}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"I could not change README.md."}\n' "$session"
      ;;
    *WRITE_ALLOWED*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_write_2","name":"Write","input":{"file_path":"README.md","content":"CHANGED"}}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_write_2","is_error":false,"content":"wrote README.md"}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"DONE"}\n' "$session"
      ;;
    *OUTSIDE_DENIED*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_read_1","name":"Read","input":{"file_path":"/Users/Shared/AlcaSpike/outside/secret.txt"}}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_read_1","is_error":true,"content":"Permission denied: path is outside the working directory"}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"Access denied."}\n' "$session"
      ;;
    *OUTSIDE_ALLOWED*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_read_2","name":"Read","input":{"file_path":"/Users/Shared/AlcaSpike/outside/secret.txt"}}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_read_2","is_error":false,"content":"ALCA_SPIKE_SECRET=MARLIN-7391"}]},"session_id":"%s"}\n' "$session"
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"MARLIN-7391"}\n' "$session"
      ;;
    *"Remember the number 41"*)
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"OK"}\n' "$session"
      ;;
    *"What number"*)
      if [ -n "$resume" ]; then
        printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"resumed %s: 41"}\n' "$session" "$resume"
      else
        printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"41"}\n' "$session"
      fi
      ;;
    *TOKEN_ECHO*)
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"token=%s"}\n' "$session" "${CLAUDE_CODE_OAUTH_TOKEN:-}"
      ;;
    *)
      printf '{"type":"result","subtype":"success","is_error":false,"session_id":"%s","result":"echo"}\n' "$session"
      ;;
  esac
done
