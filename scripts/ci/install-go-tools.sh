#!/usr/bin/env bash
# CI：下载 make gen 用到的生成工具的预编译二进制（Linux amd64），版本取自 server/go.mod，与本地 go tool 一致；
# 不在 CI 中现场编译（冷缓存时 go tool 编译 sqlc / buf / controller-gen 约 3 分钟）。
# 校验 GitHub 为每个发布附件记录的 SHA-256。需要 gh（GH_TOKEN）；安装到 $1（默认 ~/.local/bin）。
# 没有预编译二进制的 oapi-codegen 与 protoc-gen-go* 仍由 go tool 运行（依赖 Go 构建缓存）。
set -euo pipefail
cd "$(dirname "$0")/../.."
bin=${1:-$HOME/.local/bin}
mkdir -p "$bin"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
version() { awk -v m="$1" '$1 == m { print $2; exit }' server/go.mod; }

fetch() { # 仓库 标签 附件名
  local digest
  digest=$(gh api "repos/$1/releases/tags/$2" --jq ".assets[] | select(.name == \"$3\") | .digest")
  [[ $digest == sha256:* ]] || { echo "no digest for $1 $2 $3" >&2; exit 1; }
  curl -fsSL --retry 3 -o "$tmp/$3" "https://github.com/$1/releases/download/$2/$3"
  echo "${digest#sha256:}  $tmp/$3" | sha256sum -c --quiet -
}

v=$(version github.com/sqlc-dev/sqlc)
fetch sqlc-dev/sqlc "$v" "sqlc_${v#v}_linux_amd64.tar.gz"
tar -xzf "$tmp/sqlc_${v#v}_linux_amd64.tar.gz" -C "$bin" sqlc

v=$(version github.com/bufbuild/buf)
fetch bufbuild/buf "$v" buf-Linux-x86_64
install -m 0755 "$tmp/buf-Linux-x86_64" "$bin/buf"

v=$(version sigs.k8s.io/controller-tools)
fetch kubernetes-sigs/controller-tools "$v" controller-gen-linux-amd64
install -m 0755 "$tmp/controller-gen-linux-amd64" "$bin/controller-gen"

"$bin/sqlc" version && "$bin/buf" --version && "$bin/controller-gen" --version
