#!/usr/bin/env bash
# CI：下载 server/go.mod 固定版本的预编译生成工具（Linux amd64，校验 SHA-256），避免冷缓存编译耗约 3 分钟。
# 安装到 $1（默认 ~/.local/bin），依赖 gh（GH_TOKEN）；无预编译包的工具仍走 go tool。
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
