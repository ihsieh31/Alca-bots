#!/usr/bin/env bash
set -euo pipefail

if [ "${EUID:-$(id -u)}" -ne 0 ]; then
  echo "INFO	setup-users.sh 需要 root 權限，才能建立 macOS 測試帳號 alcaspike-a、alcaspike-b 與 /Users/Shared/AlcaSpike。"
  echo "INFO	請在有管理員權限的 Mac 主機上執行：sudo spikes/setup-users.sh"
  exit 1
fi

USERS="alcaspike-a alcaspike-b"
DATA_ROOT="/Users/Shared/AlcaSpike"

CONSOLE_USER="$(stat -f '%Su' /dev/console 2>/dev/null || true)"
if [ -z "$CONSOLE_USER" ] || [ "$CONSOLE_USER" = "root" ] || [ "$CONSOLE_USER" = "loginwindow" ]; then
  CONSOLE_USER="${SUDO_USER:-root}"
fi

if [ "$CONSOLE_USER" = "root" ]; then
  echo "INFO	找不到主控台帳號；請先以管理員帳號登入主控台再執行。" >&2
  exit 1
fi

STAFF_GID="$(dscl . -read /Groups/staff PrimaryGroupID 2>/dev/null | awk '{print $2}' || true)"
if [ -z "$STAFF_GID" ]; then
  STAFF_GID=20
fi

for user in $USERS; do
  if id "$user" >/dev/null 2>&1; then
    echo "INFO	帳號已存在，略過建立：$user"
    continue
  fi

  password="$(openssl rand -base64 24)"

  # 先存進主控台帳號的 Keychain，失敗就不建立帳號，避免密碼遺失。
  if ! sudo -H -u "$CONSOLE_USER" security add-generic-password -s alcaspike -a "$user" -w "$password" -U; then
    echo "INFO	無法寫入主控台帳號 $CONSOLE_USER 的 Keychain；請確認已登入主控台且 Keychain 已解鎖後重跑。" >&2
    exit 1
  fi

  sysadminctl -addUser "$user" \
    -fullName "Alca Spike $user" \
    -shell /bin/bash \
    -home "/Users/$user" \
    -GID "$STAFF_GID" \
    -password "$password"
  dscl . -create "/Users/$user" IsHidden 1

  echo "INFO	已建立隱藏測試帳號：$user（密碼存在 Keychain 的 alcaspike/$user）"
done

mkdir -p "$DATA_ROOT"
chown "$CONSOLE_USER":staff "$DATA_ROOT"
chmod 755 "$DATA_ROOT"
echo "INFO	測試資料目錄已就緒：$DATA_ROOT（擁有者 $CONSOLE_USER，權限 0755）"
