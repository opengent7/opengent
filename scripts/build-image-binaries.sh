#!/usr/bin/env bash
# 交叉编译平台 Go 二进制到 .build/images/（供 Dockerfile GO_BINARIES=go-prebuilt 复用宿主机/CI 构建缓存）。
# 用法：
#   scripts/build-image-binaries.sh [--parallel] [--targets "server gateway"] [架构...]
#   也可通过环境变量 IMAGE_TARGETS 指定待编译组件（空格或逗号分隔）；默认全部 6 个组件、双架构 amd64 arm64。
#   传入 --parallel 时并行交叉编译多架构（共享 Go 模块缓存、输出目录隔离）。
#   仅当目标包含 gateway / gateway-plugins 时生成 .build/images/install/ 双架构 Node 安装二进制。
set -euo pipefail
cd "$(dirname "$0")/.."

targets_raw=${IMAGE_TARGETS:-}
parallel=0
archs=()
while [ $# -gt 0 ]; do
  case "$1" in
    --targets) targets_raw=$2; shift 2 ;;
    --parallel) parallel=1; shift ;;
    -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
    --) shift; archs+=("$@"); break ;;
    -*) echo "build-image-binaries: unknown option: $1" >&2; exit 2 ;;
    *) archs+=("$1"); shift ;;
  esac
done

[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)

# 架构参数按首次出现顺序去重，防止重复架构（如 amd64 amd64）在 --parallel 下并发写入同一输出目录。
unique_archs=()
for a in "${archs[@]}"; do
  seen=0
  for existing in "${unique_archs[@]+"${unique_archs[@]}"}"; do
    [ "$existing" = "$a" ] && { seen=1; break; }
  done
  [ "$seen" -eq 0 ] && unique_archs+=("$a")
done
archs=("${unique_archs[@]}")

cmds=()
need_install=0
add_cmd() {
  local name=$1 existing
  for existing in "${cmds[@]+"${cmds[@]}"}"; do
    [ "$existing" = "$name" ] && return 0
  done
  cmds+=("$name")
}

if [ -z "$targets_raw" ] || [ "$targets_raw" = "all" ]; then
  cmds=(server gateway node egress operator relay)
  need_install=1
else
  # 支持逗号或空格分隔
  normalized=${targets_raw//,/ }
  for t in $normalized; do
    case "$t" in
      server|node|egress|operator|relay)
        add_cmd "$t"
        ;;
      gateway|gateway-plugins)
        add_cmd gateway
        need_install=1
        ;;
      *)
        echo "build-image-binaries: unknown target '$t' (expected server, gateway, gateway-plugins, node, egress, operator, relay)" >&2
        exit 2
        ;;
    esac
  done
fi

if [ ${#cmds[@]} -eq 0 ]; then
  echo "build-image-binaries: no targets selected; nothing to build"
  exit 0
fi

version=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
commit=${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}
ldflags="-s -w -X github.com/opengent7/opengent/server/internal/version.Version=${version} -X github.com/opengent7/opengent/server/internal/version.Commit=${commit}"
out=$PWD/.build/images
rm -rf "$out"

has_node_cmd=0
for existing in "${cmds[@]+"${cmds[@]}"}"; do
  [ "$existing" = "node" ] && { has_node_cmd=1; break; }
done

# 当需要生成 gateway 的双架构 node 安装二进制且本次未显式包含 node 目标时，
# 仅对 amd64/arm64 把 node 并入同架构的首次 go build 调用（复用单次包加载与公共依赖编译），
# 编译完成后再将 node 移入 .build/images/install/，不污染 .build/images/linux-<arch>/，
# 也不为其他自定义架构（如 386）编译多余的 node 二进制。
bundled_node_install=0
if [ "$need_install" -eq 1 ] && [ "$has_node_cmd" -eq 0 ]; then
  bundled_node_install=1
fi

is_install_arch() {
  [ "$1" = "amd64" ] || [ "$1" = "arm64" ]
}

build() { # 架构 输出目录 组件...（一次 go build 并行链接多个组件）
  local arch=$1 dir=$2
  shift 2
  mkdir -p "$dir"
  (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$dir/" "${@/#/./cmd/}")
}

build_for_arch() {
  local arch=$1
  if [ "$bundled_node_install" -eq 1 ] && is_install_arch "$arch"; then
    build "$arch" "$out/linux-$arch" "${cmds[@]}" node
  else
    build "$arch" "$out/linux-$arch" "${cmds[@]}"
  fi
}

arch_selected() {
  local want=$1 a
  for a in "${archs[@]}"; do
    [ "$a" = "$want" ] && return 0
  done
  return 1
}

if [ "$parallel" -eq 1 ]; then
  pids=()
  for arch in "${archs[@]}"; do
    build_for_arch "$arch" &
    pids+=("$!")
  done
  if [ "$need_install" -eq 1 ]; then
    for arch in amd64 arm64; do
      if ! arch_selected "$arch"; then
        build "$arch" "$out/node-$arch" node &
        pids+=("$!")
      fi
    done
  fi
  status=0
  for pid in "${pids[@]}"; do
    wait "$pid" || status=1
  done
  [ "$status" -eq 0 ] || exit "$status"
else
  for arch in "${archs[@]}"; do
    build_for_arch "$arch"
  done
  if [ "$need_install" -eq 1 ]; then
    for arch in amd64 arm64; do
      if ! arch_selected "$arch"; then
        build "$arch" "$out/node-$arch" node
      fi
    done
  fi
fi

if [ "$need_install" -eq 1 ]; then
  mkdir -p "$out/install"
  for arch in amd64 arm64; do
    if [ -f "$out/linux-$arch/node" ]; then
      if [ "$bundled_node_install" -eq 1 ]; then
        mv "$out/linux-$arch/node" "$out/install/opengent-node-linux-$arch"
      else
        cp "$out/linux-$arch/node" "$out/install/opengent-node-linux-$arch"
      fi
    elif [ -f "$out/node-$arch/node" ]; then
      mv "$out/node-$arch/node" "$out/install/opengent-node-linux-$arch"
    else
      build "$arch" "$out/node-$arch" node
      mv "$out/node-$arch/node" "$out/install/opengent-node-linux-$arch"
    fi
    (cd "$out/install" && sha256sum "opengent-node-linux-$arch" > "opengent-node-linux-$arch.sha256")
  done
  rm -rf "$out"/node-*
fi

echo "binaries in $out (targets: ${cmds[*]}; archs: ${archs[*]}; version $version)"
