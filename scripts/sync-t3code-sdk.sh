#!/usr/bin/env bash
# 把 TypeScript SDK 的构建产物（ESM index.js + index.d.ts）同步到 T3 Code 私有镜像的 packages/opengent-sdk/lib（M3 C0）。
# 复制构建产物而不是源码：T3 的 TypeScript 与 Effect 规则更严格，消费方只需检查类型声明（skipLibCheck）。
# 复制后用 T3 的格式化工具格式化（与镜像的提交钩子一致）。镜像中的副本只读，修改一律在 sdk/typescript 中进行后重新同步；
# --check 只比较，不一致时失败。需要已执行过 pnpm install（主仓库与 t3code）。
set -euo pipefail
cd "$(dirname "$0")/.."
pnpm -C sdk/typescript build >/dev/null
pkg=t3code/packages/opengent-sdk
place() {
  rm -rf "$pkg/$1" && mkdir -p "$pkg/$1"
  cp sdk/typescript/dist/index.js sdk/typescript/dist/index.d.ts "$pkg/$1/"
  (cd t3code && pnpm exec vp fmt "packages/opengent-sdk/$1" >/dev/null)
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
