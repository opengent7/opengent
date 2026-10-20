#!/usr/bin/env bash
# 构建离线部署包（需求文档 §12.4，M5 D1）：在能联网的机器上执行，产物拷贝到内网后用包内的 install.sh 安装。
#
# 用法：
#   scripts/build-offline-bundle.sh --version v0.2.0 --runtime-image <带 digest 的 Runtime 镜像> [--arch amd64|arm64]
#       [--from-registry registry.cn-hangzhou.aliyuncs.com/opengent | --build] [--output dist/offline]
#
#   --from-registry  从已发布的镜像仓库拉取平台镜像（默认，标签为 --version）
#   --build          在本机构建平台镜像（docker buildx，--platform linux/<arch>），需要 T3_ARTIFACT 等与 make dev 相同的构建参数
#
# 包内容：平台镜像（server、gateway、node、egress、operator）、Compose 依赖的第三方镜像、Runtime 镜像，打包为 docker save 的
# tar.gz；两个 Helm Chart；Compose 文件与 .env.example；Node Agent 安装 / 卸载脚本与两种架构的 Node Agent 二进制（取自
# Gateway 镜像）；三种 SDK（Go 模块 zip、Python wheel 与 sdist、npm 包）；install.sh；manifest.json 与 SHA256SUMS。
set -euo pipefail

VERSION="" RUNTIME_IMAGE="" ARCH=amd64 SOURCE=registry REGISTRY=registry.cn-hangzhou.aliyuncs.com/opengent OUTPUT=dist/offline
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION=$2; shift 2 ;;
    --runtime-image) RUNTIME_IMAGE=$2; shift 2 ;;
    --arch) ARCH=$2; shift 2 ;;
    --from-registry) SOURCE=registry; REGISTRY=$2; shift 2 ;;
    --build) SOURCE=build; shift ;;
    --output) OUTPUT=$2; shift 2 ;;
    -h|--help) sed -n '2,16p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[ -n "$VERSION" ] || { echo "--version is required" >&2; exit 2; }
[ -n "$RUNTIME_IMAGE" ] || { echo "--runtime-image is required (a digest-pinned Runtime image)" >&2; exit 2; }
case "$RUNTIME_IMAGE" in *@sha256:*) ;; *) echo "--runtime-image must be pinned by digest" >&2; exit 2 ;; esac
case "$ARCH" in amd64|arm64) ;; *) echo "--arch must be amd64 or arm64" >&2; exit 2 ;; esac

ROOT=$(cd "$(dirname "$0")/.." && pwd)
NAME="opengent-offline-${VERSION}-linux-${ARCH}"
OUT="$OUTPUT/$NAME"
rm -rf "$OUT"
mkdir -p "$OUT"/{images,charts,compose,bin,scripts,sdk}
PLATFORM="linux/$ARCH"
COMPONENTS=(server gateway node egress operator)

echo "==> platform images ($SOURCE)"
for c in "${COMPONENTS[@]}"; do
  if [ "$SOURCE" = build ]; then
    docker buildx build --platform "$PLATFORM" --load -q -f "$ROOT/deploy/docker/Dockerfile" --target "$c" \
      --build-arg VERSION="$VERSION" ${T3_ARTIFACT:+--build-arg T3_ARTIFACT="$T3_ARTIFACT"} \
      ${GOPROXY:+--build-arg GOPROXY="$GOPROXY"} -t "opengent/$c:$VERSION" "$ROOT" >/dev/null
  else
    docker pull -q --platform "$PLATFORM" "$REGISTRY/$c:$VERSION" >/dev/null
    docker tag "$REGISTRY/$c:$VERSION" "opengent/$c:$VERSION"
  fi
done

echo "==> third-party images"
# Compose 文件中固定的第三方镜像（PostgreSQL、Mailpit、对象存储、本地镜像仓库）。
THIRD=()
while IFS= read -r img; do THIRD+=("$img"); done < <(
  grep -E '^[[:space:]]+image:' "$ROOT/deploy/compose/docker-compose.yml" | sed -E 's/^[[:space:]]+image:[[:space:]]*//' |
    grep -v '^opengent/' | sort -u)
for img in "${THIRD[@]}"; do
  docker pull -q --platform "$PLATFORM" "$img" >/dev/null
done

echo "==> runtime image"
docker pull -q --platform "$PLATFORM" "$RUNTIME_IMAGE" >/dev/null
docker tag "$RUNTIME_IMAGE" "opengent/runtime:$VERSION"

echo "==> saving images"
PLATFORM_REFS=()
for c in "${COMPONENTS[@]}"; do PLATFORM_REFS+=("opengent/$c:$VERSION"); done
docker save "${PLATFORM_REFS[@]}" | gzip -1 > "$OUT/images/platform.tar.gz"
docker save "${THIRD[@]}" | gzip -1 > "$OUT/images/third-party.tar.gz"
docker save "opengent/runtime:$VERSION" | gzip -1 > "$OUT/images/runtime.tar.gz"

echo "==> node agent binaries and scripts (from the gateway image)"
cid=$(docker create --platform "$PLATFORM" "opengent/gateway:$VERSION")
trap 'docker rm -f "$cid" >/dev/null 2>&1 || true' EXIT
for a in amd64 arm64; do
  docker cp "$cid:/opt/opengent/install/opengent-node-linux-$a" "$OUT/bin/"
  docker cp "$cid:/opt/opengent/install/opengent-node-linux-$a.sha256" "$OUT/bin/"
done
docker cp "$cid:/opt/opengent/install/opengent-operator.tgz" "$OUT/charts/opengent-operator-$VERSION.tgz"
cp "$ROOT/deploy/scripts/install-node.sh" "$ROOT/deploy/scripts/uninstall-node.sh" "$OUT/scripts/"

echo "==> charts and compose"
tar -czf "$OUT/charts/opengent-$VERSION.tgz" -C "$ROOT/deploy/helm" opengent
cp "$ROOT/deploy/compose/docker-compose.yml" "$ROOT/deploy/compose/.env.example" "$OUT/compose/"
cp "$ROOT/deploy/offline/install.sh" "$OUT/install.sh"
chmod +x "$OUT/install.sh"

echo "==> SDKs"
(cd "$ROOT" && git archive --format=zip --prefix="opengent-sdk-go-$VERSION/" HEAD sdk/go) > "$OUT/sdk/opengent-sdk-go-$VERSION.zip"
SDK_OUT=$(cd "$OUT/sdk" && pwd)
(cd "$ROOT/sdk/python" && uv build --quiet --out-dir "$SDK_OUT")
(cd "$ROOT/sdk/typescript" && pnpm build >/dev/null && pnpm pack --pack-destination "$SDK_OUT" >/dev/null)

echo "==> manifest"
json_list() { local out="" x; for x in "$@"; do out+="${out:+, }\"$x\""; done; printf '%s' "$out"; }
sha256() { if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
RUNTIME_ID=$(docker image inspect --format '{{.Id}}' "opengent/runtime:$VERSION")
cat > "$OUT/manifest.json" <<JSON
{
  "version": "$VERSION",
  "arch": "$ARCH",
  "built_at": "$(date -u +%Y-%m-%dT%H:%M:%SZ)",
  "commit": "$(cd "$ROOT" && git rev-parse HEAD)",
  "platform_images": [$(json_list "${PLATFORM_REFS[@]}")],
  "third_party_images": [$(json_list "${THIRD[@]}")],
  "runtime_image": {"source": "$RUNTIME_IMAGE", "tag": "opengent/runtime:$VERSION", "id": "$RUNTIME_ID"}
}
JSON
(cd "$OUT" && find . -type f ! -name SHA256SUMS | LC_ALL=C sort | while IFS= read -r f; do sha256 "$f"; done > SHA256SUMS)
# 不写入扩展属性：macOS 上构建时 bsdtar 会带上 com.apple.* 属性，Linux 解包时报警告。
COPYFILE_DISABLE=1 tar --no-xattrs -C "$OUTPUT" -cf "$OUTPUT/$NAME.tar" "$NAME"
echo "bundle: $OUTPUT/$NAME.tar ($(du -h "$OUTPUT/$NAME.tar" | cut -f1))"
