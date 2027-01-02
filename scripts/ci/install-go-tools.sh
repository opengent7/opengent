#!/usr/bin/env bash
# CI：下载 server/go.mod 固定版本的预编译生成工具（Linux amd64，校验 SHA-256）并编译缓存 oapi-codegen，避免冷缓存编译耗约 3 分钟；
# 传入 --govulncheck 时按 Makefile 固定版本编译安装 govulncheck；传入 --golangci-lint 时按 server/go.mod 下载校验 golangci-lint。
# 安装到 $1（默认 ~/.local/bin），生成工具与 golangci-lint 模式依赖 gh（GH_TOKEN）；无预编译包的工具仍走 go tool。
set -euo pipefail
cd "$(dirname "$0")/../.."

mode="gen"
if [ "${1:-}" = "--govulncheck" ]; then
  mode="govulncheck"
  shift
elif [ "${1:-}" = "--golangci-lint" ]; then
  mode="golangci-lint"
  shift
fi

bin=${1:-$HOME/.local/bin}
mkdir -p "$bin"
bin="$(cd "$bin" && pwd)"

if [ "$mode" = "govulncheck" ]; then
  v=$(awk '/^GOVULNCHECK[[:space:]]*\?=/ { sub(/.*@/, ""); print $1; exit }' Makefile)
  if [ -z "$v" ]; then
    echo "install-go-tools.sh: failed to parse GOVULNCHECK version from Makefile" >&2
    exit 1
  fi
  (cd server && GOBIN="$bin" go install "golang.org/x/vuln/cmd/govulncheck@${v}")
  "$bin/govulncheck" -version
  exit 0
fi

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

if [ "$mode" = "golangci-lint" ]; then
  v=$(version github.com/golangci/golangci-lint/v2)
  [ -n "$v" ] || { echo "install-go-tools.sh: failed to parse golangci-lint version from server/go.mod" >&2; exit 1; }
  ver_no_v=${v#v}
  arch=$(uname -m)
  case "$arch" in
    x86_64|amd64) gl_arch=amd64 ;;
    aarch64|arm64) gl_arch=arm64 ;;
    *) echo "install-go-tools.sh: unsupported arch for golangci-lint: $arch" >&2; exit 1 ;;
  esac
  archive="golangci-lint-${ver_no_v}-linux-${gl_arch}.tar.gz"
  fetch golangci/golangci-lint "$v" "$archive"
  tar -xzf "$tmp/$archive" -C "$tmp" "golangci-lint-${ver_no_v}-linux-${gl_arch}/golangci-lint"
  install -m 0755 "$tmp/golangci-lint-${ver_no_v}-linux-${gl_arch}/golangci-lint" "$bin/golangci-lint"
  "$bin/golangci-lint" version
  exit 0
fi

v=$(version github.com/sqlc-dev/sqlc)
fetch sqlc-dev/sqlc "$v" "sqlc_${v#v}_linux_amd64.tar.gz"
tar -xzf "$tmp/sqlc_${v#v}_linux_amd64.tar.gz" -C "$bin" sqlc

v=$(version github.com/bufbuild/buf)
fetch bufbuild/buf "$v" buf-Linux-x86_64
install -m 0755 "$tmp/buf-Linux-x86_64" "$bin/buf"

v=$(version sigs.k8s.io/controller-tools)
fetch kubernetes-sigs/controller-tools "$v" controller-gen-linux-amd64
install -m 0755 "$tmp/controller-gen-linux-amd64" "$bin/controller-gen"

# oapi-codegen 无官方单二进制发行包；在缓存 miss 时按 server/go.mod 精确版本编译一次并落盘到 ~/.local/bin 复用。
(cd server && go build -o "$bin/oapi-codegen" github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen)

"$bin/sqlc" version && "$bin/buf" --version && "$bin/controller-gen" --version && "$bin/oapi-codegen" -version
