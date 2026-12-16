#!/usr/bin/env bash
set -euo pipefail

if [ "${EUID:-$(id -u)}" -ne 0 ]; then
  echo "INFO	teardown-users.sh 需要 root 權限，才能刪除 macOS 測試帳號 alcaspike-a、alcaspike-b 與 /Users/Shared/AlcaSpike。"
  echo "INFO	請在有管理員權限的 Mac 主機上執行：sudo spikes/teardown-users.sh"
  exit 1
fi

USERS="alcaspike-a alcaspike-b"
DATA_ROOT="/Users/Shared/AlcaSpike"

CONSOLE_USER="$(stat -f '%Su' /dev/console 2>/dev/null || true)"
if [ -z "$CONSOLE_USER" ] || [ "$CONSOLE_USER" = "root" ] || [ "$CONSOLE_USER" = "loginwindow" ]; then
  CONSOLE_USER="${SUDO_USER:-root}"
fi

for user in $USERS; do
  if [ "$CONSOLE_USER" != "root" ]; then
    sudo -H -u "$CONSOLE_USER" security delete-generic-password -s alcaspike -a "$user" >/dev/null 2>&1 || true
  fi

  if id "$user" >/dev/null 2>&1; then
    sysadminctl -deleteUser "$user" -keepHome >/dev/null 2>&1 || dscl . -delete "/Users/$user"
    echo "INFO	已刪除測試帳號：$user"
  else
    echo "INFO	帳號不存在，略過：$user"
  fi

  if [ -d "/Users/$user" ]; then
    rm -rf "/Users/$user"
  fi
done

if [ -e "$DATA_ROOT" ]; then
  rm -rf "$DATA_ROOT"
  echo "INFO	已刪除測試資料目錄：$DATA_ROOT"
else
  echo "INFO	測試資料目錄不存在，略過：$DATA_ROOT"
fi
