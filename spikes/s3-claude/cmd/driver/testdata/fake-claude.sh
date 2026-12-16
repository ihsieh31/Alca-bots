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
    *HANG*)
      printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]},"session_id":"%s"}\n' "$session"
      sleep 5 &
      wait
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
