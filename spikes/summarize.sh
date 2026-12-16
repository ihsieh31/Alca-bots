#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "用法：spikes/summarize.sh <log>" >&2
  exit 2
fi

log="$1"
if [ ! -r "$log" ]; then
  echo "錯誤：無法讀取 log 檔：$log" >&2
  exit 1
fi

awk -F '\t' '
function esc(s) {
  gsub(/\|/, "\\|", s)
  return s
}
$1 == "RESULT" && NF >= 4 {
  detail = $4
  for (i = 5; i <= NF; i++) detail = detail "\t" $i
  nres++
  rid[nres] = $2
  rstatus[nres] = $3
  rdetail[nres] = detail
  next
}
$1 == "MEASURE" && NF >= 5 {
  nmeas++
  mid[nmeas] = $2
  mname[nmeas] = $3
  mval[nmeas] = $4
  munit[nmeas] = $5
  next
}
END {
  print "| ID | 狀態 | 說明 |"
  print "|---|---|---|"
  for (i = 1; i <= nres; i++) {
    printf "| %s | %s | %s |\n", esc(rid[i]), esc(rstatus[i]), esc(rdetail[i])
  }
  print ""
  print "| ID | 名稱 | 值 | 單位 |"
  print "|---|---|---|---|"
  for (i = 1; i <= nmeas; i++) {
    printf "| %s | %s | %s | %s |\n", esc(mid[i]), esc(mname[i]), esc(mval[i]), esc(munit[i])
  }
}
' "$log"
