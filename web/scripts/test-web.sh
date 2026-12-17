#!/usr/bin/env bash
# T36：Web 行為、版面與效能驗收。
# 先建置並檢查首次載入預算，再用已安裝的 Playwright Chromium 跑手機與桌面行為測試。
# 測試的後端是 tests/support/api.ts 的假世界：結果只算 UI 單元與流程測試，不是真手機或真主機證據。
# 找不到瀏覽器時只輸出 INFO 並以 2 結束，不下載任何東西，也不算 PASS。
# ALCA_PW_SINGLE_PROCESS=1：Chromium 以單一程序執行（給禁止 Mach port 註冊的沙盒），
# 這個模式一個瀏覽器只能開一個 context，所以每個案例各自啟動一次 Playwright
# （額外參數只用來篩選案例清單）。
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

if [[ ! -x node_modules/.bin/playwright ]]; then
  echo "INFO: 找不到 node_modules/.bin/playwright，請先執行 npm --prefix web install --offline"
  echo "INFO: 需人工提供Playwright瀏覽器後重跑"
  exit 2
fi

find_browser() {
  local roots=()
  if [[ -n "${PLAYWRIGHT_BROWSERS_PATH:-}" && "${PLAYWRIGHT_BROWSERS_PATH}" != "0" ]]; then
    roots+=("${PLAYWRIGHT_BROWSERS_PATH}")
  else
    roots+=("${HOME}/Library/Caches/ms-playwright" "${HOME}/.cache/ms-playwright")
  fi
  roots+=("node_modules/playwright-core/.local-browsers")
  local root dir
  for root in "${roots[@]}"; do
    [[ -d "${root}" ]] || continue
    for dir in "${root}"/chromium_headless_shell-* "${root}"/chromium-*; do
      [[ -d "${dir}" ]] && return 0
    done
  done
  return 1
}

if [[ -n "${ALCA_PW_CHROMIUM:-}" ]] && [[ ! -x "${ALCA_PW_CHROMIUM}" ]]; then
  echo "INFO: ALCA_PW_CHROMIUM 不是可執行的 Chromium"
  exit 2
fi

if [[ -z "${ALCA_PW_CHROMIUM:-}" ]] && ! find_browser; then
  echo "INFO: 需人工提供Playwright瀏覽器後重跑"
  exit 2
fi

export PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1

npm run --silent typecheck
npm run --silent protocol:check
npm run --silent build
npm run --silent budget

playwright=node_modules/.bin/playwright

if [[ "${ALCA_PW_SINGLE_PROCESS:-}" == "1" ]]; then
  cases=()
  while IFS= read -r line; do
    cases+=("${line}")
  done < <("${playwright}" test --list "$@" | sed -n 's/^ *\[\([a-z]*\)\] › \([^:]*:[0-9]*\):[0-9]* › .*/\1 \2/p')
  if [[ ${#cases[@]} -eq 0 ]]; then
    echo "FAIL: 沒有找到任何測試案例"
    exit 1
  fi
  failed=0
  for entry in "${cases[@]}"; do
    project="${entry%% *}"
    location="${entry#* }"
    if ! "${playwright}" test "tests/${location#tests/}" --project="${project}"; then
      failed=$((failed + 1))
    fi
  done
  if [[ ${failed} -gt 0 ]]; then
    echo "FAIL: ${failed}/${#cases[@]} 個 Web 行為案例失敗"
    exit 1
  fi
  echo "PASS: ${#cases[@]} 個 Web 行為案例（假後端，非真主機證據）"
  exit 0
fi

"${playwright}" test "$@"
echo "PASS: Web 行為測試（假後端，非真主機證據）"
