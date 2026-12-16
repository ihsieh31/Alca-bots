#!/usr/bin/env bash
set -euo pipefail

if [ "${EUID:-$(id -u)}" -ne 0 ]; then
  echo "INFO	setup-users.sh 需要 root 權限，才能建立 macOS 測試帳號 alcaspike-a、alcaspike-b 與 /Users/Shared/AlcaSpike。"
  echo "INFO	請在有管理員權限的 Mac 主機上執行：sudo spikes/setup-users.sh"
  exit 1
fi

USERS="alcaspike-a alcaspike-b"
DATA_ROOT="/Users/Shared/AlcaSpike"
CLAUDE_SRC="${CLAUDE_SRC:-}"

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
  # sysadminctl 只指定家目錄不建立；claude 需要真的家目錄。
  createhomedir -c -u "$user" >/dev/null

  echo "INFO	已建立隱藏測試帳號：${user}（密碼存在 Keychain 的 alcaspike/${user}）"
done

mkdir -p "$DATA_ROOT" "$DATA_ROOT/bin" "$DATA_ROOT/outside"
chown "$CONSOLE_USER":staff "$DATA_ROOT" "$DATA_ROOT/outside"
chmod 755 "$DATA_ROOT"
chmod 700 "$DATA_ROOT/outside"
chown root:wheel "$DATA_ROOT/bin"
chmod 755 "$DATA_ROOT/bin"
echo "INFO	測試資料目錄已就緒：${DATA_ROOT}（擁有者 ${CONSOLE_USER}，權限 0755；outside 權限 0700）"

console_home() {
  local home=""
  home="$(dscl . -read "/Users/$1" NFSHomeDirectory 2>/dev/null | awk '{print $2}' || true)"
  if [ -z "$home" ]; then
    home="/Users/$1"
  fi
  printf '%s' "$home"
}

# 預設從主控台帳號（或執行 sudo 的帳號）的 ~/.local/bin/claude 找實體執行檔；
# 也可用 CLAUDE_SRC 指定。複製到測試帳號可讀寫執行的共用位置，避免主控台家目錄 0700 讓 a 無法穿越。
if [ -z "$CLAUDE_SRC" ]; then
  for owner in "${SUDO_USER:-}" "$CONSOLE_USER"; do
    if [ -z "$owner" ] || [ "$owner" = "root" ]; then
      continue
    fi
    owner_home="$(console_home "$owner")"
    if [ -e "$owner_home/.local/bin/claude" ]; then
      CLAUDE_SRC="$owner_home/.local/bin/claude"
      break
    fi
  done
fi
if [ -z "$CLAUDE_SRC" ]; then
  for candidate in /usr/local/bin/claude /opt/homebrew/bin/claude; do
    if [ -e "$candidate" ]; then
      CLAUDE_SRC="$candidate"
      break
    fi
  done
fi

if [ -n "$CLAUDE_SRC" ] && [ -e "$CLAUDE_SRC" ]; then
  real_src="$(perl -MCwd=abs_path -e 'my $p = abs_path($ARGV[0]); print $p if defined $p' "$CLAUDE_SRC" 2>/dev/null || true)"
  if [ -n "$real_src" ] && [ -f "$real_src" ]; then
    cp -f "$real_src" "$DATA_ROOT/bin/claude"
    chown root:wheel "$DATA_ROOT/bin/claude"
    chmod 0755 "$DATA_ROOT/bin/claude"
    version=""
    if id alcaspike-a >/dev/null 2>&1; then
      test_home="$(console_home alcaspike-a)"
      version="$(sudo -n -u alcaspike-a -H env -i "PATH=$DATA_ROOT/bin:/usr/bin:/bin" "HOME=$test_home" "$DATA_ROOT/bin/claude" --version 2>/dev/null | head -n 1 | tr -d '\r' || true)"
    fi
    if [ -z "$version" ]; then
      version="unknown"
    fi
    printf '%s\n' "$version" > "$DATA_ROOT/bin/claude.version"
    chmod 0644 "$DATA_ROOT/bin/claude.version"
    echo "INFO	已安裝 claude 執行檔：${DATA_ROOT}/bin/claude（來源 ${real_src}，版本 ${version}）"
    if [ "$version" = "unknown" ]; then
      echo "INFO	無法以測試帳號執行 ${DATA_ROOT}/bin/claude --version；請確認測試帳號可執行該檔後重跑檢查。"
    fi
  else
    echo "INFO	CLAUDE_SRC 無法解析為實體檔案：${CLAUDE_SRC}；略過安裝 claude 執行檔。"
  fi
else
  echo "INFO	找不到 claude 執行檔（主控台帳號的 ~/.local/bin/claude 或 CLAUDE_SRC）；請先安裝 Claude Code，或以 sudo CLAUDE_SRC=/path/to/claude spikes/setup-users.sh 指定。"
fi
