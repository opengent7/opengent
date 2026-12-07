#!/usr/bin/env bash
# 逐个运行 server 中的 Fuzz 目标（go test -fuzz 一次只接受单目标）：scripts/go-fuzz.sh [时长，默认 20s]。
set -euo pipefail
fuzztime=${1:-20s}
cd "$(dirname "$0")/../server"
status=0
while read -r dir; do
  for name in $(grep -hoE '^func Fuzz[A-Za-z0-9_]+' "$dir"/*_test.go | awk '{print $2}' | sort -u); do
    echo "== $dir $name ($fuzztime)"
    go test "$dir" -run '^$' -fuzz "^$name\$" -fuzztime "$fuzztime" || status=1
  done
done < <(grep -rlE '^func Fuzz[A-Za-z0-9_]+\(f \*testing\.F\)' --include='*_test.go' . | xargs -n1 dirname | sort -u)
exit "$status"
