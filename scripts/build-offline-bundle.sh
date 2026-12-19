#!/usr/bin/env bash
# 构建离线部署包：在联网主机打包平台/第三方/Runtime 镜像、Helm Charts、Compose、Node Agent 二进制、三语言 SDK 与校验清单。
#
# 用法：
#   scripts/build-offline-bundle.sh --version v0.2.0 --runtime-image <带 digest 的镜像> [--arch amd64|arm64]
#       [--from-registry registry.cn-hangzhou.aliyuncs.com/opengent | --build] [--output dist/offline]
#
#   --from-registry  从镜像仓库拉取平台镜像（默认，标签为 --version）
#   --build          本机 buildx 构建（--platform linux/<arch>，需 T3_ARTIFACT 等构建参数）
set -euo pipefail

VERSION="" RUNTIME_IMAGE="" ARCH=amd64 SOURCE=registry REGISTRY=registry.cn-hangzhou.aliyuncs.com/opengent OUTPUT=dist/offline INCLUDE_OPTIONAL=0 LIST_THIRD_PARTY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION=$2; shift 2 ;;
    --runtime-image) RUNTIME_IMAGE=$2; shift 2 ;;
    --arch) ARCH=$2; shift 2 ;;
    --from-registry) SOURCE=registry; REGISTRY=$2; shift 2 ;;
    --build) SOURCE=build; shift ;;
    --include-optional) INCLUDE_OPTIONAL=1; shift ;;
    --list-third-party) LIST_THIRD_PARTY=1; shift ;;
    --output) OUTPUT=$2; shift 2 ;;
    -h|--help) sed -n '2,9p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

ROOT=$(cd "$(dirname "$0")/.." && pwd)

# 按 docker-compose.yml 的实际服务定义提取第三方镜像：
# 默认（INCLUDE_OPTIONAL=0）包含全部未配置 profiles 的默认启动服务（如 postgres、mailpit、registry），
# 保证离线 install.sh compose --pull never 镜像闭包完整；传入 --include-optional 时额外打包含 profiles 的可选服务。
resolve_third_party_images() {
  awk -v inc_opt="$INCLUDE_OPTIONAL" '
    function flush() {
      if (svc != "" && img != "" && img !~ /^opengent\//) {
        if (inc_opt == 1 || has_profiles == 0) {
          print img
        }
      }
      svc = ""; img = ""; has_profiles = 0
    }
    /^services:[[:space:]]*$/ { in_services = 1; next }
    in_services && /^[^[:space:]#]/ { flush(); in_services = 0; next }
    !in_services { next }
    /^  [A-Za-z0-9_.-]+:[[:space:]]*(#.*)?$/ {
      flush()
      svc = $1
      sub(/:$/, "", svc)
      next
    }
    /^    profiles:[[:space:]]*/ { has_profiles = 1; next }
    /^    image:[[:space:]]*/ {
      line = $0
      sub(/^    image:[[:space:]]*/, "", line)
      sub(/[[:space:]]+#.*$/, "", line)
      gsub(/^["'\'']|["'\'']$/, "", line)
      img = line
      next
    }
    END { flush() }
  ' "$ROOT/deploy/compose/docker-compose.yml" | LC_ALL=C sort -u
}

if [ "$LIST_THIRD_PARTY" -eq 1 ]; then
  resolve_third_party_images
  exit 0
fi

[ -n "$VERSION" ] || { echo "--version is required" >&2; exit 2; }
[ -n "$RUNTIME_IMAGE" ] || { echo "--runtime-image is required (a digest-pinned Runtime image)" >&2; exit 2; }
case "$RUNTIME_IMAGE" in *@sha256:*) ;; *) echo "--runtime-image must be pinned by digest" >&2; exit 2 ;; esac
case "$ARCH" in amd64|arm64) ;; *) echo "--arch must be amd64 or arm64" >&2; exit 2 ;; esac

NAME="opengent-offline-${VERSION}-linux-${ARCH}"
OUT="$OUTPUT/$NAME"
rm -rf "$OUT"
mkdir -p "$OUT"/{images,charts,compose,bin,scripts,sdk}
PLATFORM="linux/$ARCH"
COMPONENTS=(server gateway node egress operator relay)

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
THIRD=()
while IFS= read -r img; do
  [ -n "$img" ] || continue
  THIRD+=("$img")
done < <(resolve_third_party_images)
for img in "${THIRD[@]}"; do
  docker pull -q --platform "$PLATFORM" "$img" >/dev/null
done

echo "==> runtime image"
docker pull -q --platform "$PLATFORM" "$RUNTIME_IMAGE" >/dev/null
docker tag "$RUNTIME_IMAGE" "opengent/runtime:$VERSION"
echo "==> offline runtime manifest (from image labels)"
runtime_labels=$(docker image inspect --format '{{json .Config.Labels}}' "opengent/runtime:$VERSION")
RUNTIME_LABELS_JSON="$runtime_labels" python3 - "$OUT/runtime-manifest.json" <<'PY'
import json, os, sys
out_path = sys.argv[1]
labels = json.loads(os.environ.get("RUNTIME_LABELS_JSON") or "{}") or {}
prefix = "io.opengent.runtime."
schema = int(labels.get(prefix + "schema", "0") or 0)
version = (labels.get(prefix + "version") or "").strip()
t3_version = (labels.get(prefix + "t3_version") or "").strip()
if schema == 1 and version and t3_version:
    features = sorted({f.strip() for f in (labels.get(prefix + "features") or "").split(",") if f.strip()})
    clis = {}
    cli_prefix = prefix + "cli."
    for k, v in labels.items():
        if k.startswith(cli_prefix) and v:
            clis[k[len(cli_prefix):]] = v.strip()
    doc = {
        "schema": schema,
        "version": version,
        "t3_version": t3_version,
        "features": features,
        "clis": dict(sorted(clis.items())),
    }
    min_client = (labels.get(prefix + "min_client_version") or "").strip()
    if min_client:
        doc["min_client_version"] = min_client
    variant = (labels.get(prefix + "variant") or "").strip()
    if variant:
        doc["variant"] = variant
    cli_order = [k.strip() for k in (labels.get(prefix + "cli_order") or "").split(",") if k.strip()]
    if cli_order:
        doc["cli_order"] = cli_order
    with open(out_path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps(doc, indent=2, sort_keys=True) + "\n")
PY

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
if command -v helm >/dev/null 2>&1; then
  chart_ver="${VERSION#v}"
  case "$VERSION" in v[0-9]*) ;; *) chart_ver="0.0.0-${VERSION}" ;; esac
  helm package "$ROOT/deploy/helm/opengent" --version "$chart_ver" --app-version "$VERSION" -d "$OUT/charts" >/dev/null
  if [ -f "$OUT/charts/opengent-${chart_ver}.tgz" ] && [ "opengent-${chart_ver}.tgz" != "opengent-${VERSION}.tgz" ]; then
    mv "$OUT/charts/opengent-${chart_ver}.tgz" "$OUT/charts/opengent-${VERSION}.tgz"
  fi
else
  tar -czf "$OUT/charts/opengent-$VERSION.tgz" -C "$ROOT/deploy/helm" opengent
fi
cp "$ROOT/deploy/compose/docker-compose.yml" "$ROOT/deploy/compose/.env.example" "$ROOT/deploy/helm/opengent/files/sub2api-init-db.sh" "$OUT/compose/"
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
# 禁用 macOS 扩展属性，避免 Linux 解包报 com.apple.* 警告。
COPYFILE_DISABLE=1 tar --no-xattrs -C "$OUTPUT" -cf "$OUTPUT/$NAME.tar" "$NAME"
echo "bundle: $OUTPUT/$NAME.tar ($(du -h "$OUTPUT/$NAME.tar" | cut -f1))"
