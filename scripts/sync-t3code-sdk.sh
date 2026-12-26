#!/usr/bin/env bash
# 将 TS SDK 构建产物（ESM + .d.ts）同步到 t3code/packages/opengent-sdk/lib（--check 仅校验）。
# 复制构建产物而非源码：T3 的 TS/Effect 规则更严格，消费方只需经 skipLibCheck 读取类型声明。
set -euo pipefail
cd "$(dirname "$0")/.."
if [ -x sdk/typescript/node_modules/.bin/vp ]; then
  (cd sdk/typescript && ./node_modules/.bin/vp pack >/dev/null)
else
  pnpm -C sdk/typescript build >/dev/null
fi
pkg=t3code/packages/opengent-sdk
place() {
  rm -rf "$pkg/$1" && mkdir -p "$pkg/$1"
  cp sdk/typescript/dist/index.js sdk/typescript/dist/index.d.ts "$pkg/$1/"
  if [ -x t3code/node_modules/.bin/vp ]; then
    (cd t3code && ./node_modules/.bin/vp fmt "packages/opengent-sdk/$1" >/dev/null)
  else
    (cd t3code && pnpm exec vp fmt "packages/opengent-sdk/$1" >/dev/null)
  fi
}
if [ "${1:-}" = --check ]; then
  trap 'rm -rf "$pkg/.sync-check"' EXIT
  place .sync-check
  status=0
  for f in index.js index.d.ts; do cmp -s "$pkg/.sync-check/$f" "$pkg/lib/$f" || { echo "out of date: $pkg/lib/$f" >&2; status=1; }; done
  [ $status -eq 0 ] || echo "run scripts/sync-t3code-sdk.sh" >&2
  exit $status
fi
place lib
echo "synced the SDK build to $pkg/lib"
