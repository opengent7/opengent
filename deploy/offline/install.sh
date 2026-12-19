#!/usr/bin/env bash
# OpenGent 离线部署包安装脚本（在内网解压目录中执行，不访问外网）。
#
# 用法：
#   ./install.sh verify
#   ./install.sh compose [--dir /opt/opengent] [--public-url URL] [--http-bind 0.0.0.0]
#   ./install.sh push --registry registry.example.com/opengent [--values-out values-offline.yaml]
#   ./install.sh render-values --registry registry.example.com/opengent [--runtime-ref REF] [--values-out values-offline.yaml]
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
VERSION=$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$HERE/manifest.json" | head -1)
[ -n "$VERSION" ] || { echo "manifest.json is missing or invalid" >&2; exit 1; }

verify() {
  echo "==> verifying checksums"
  if command -v sha256sum >/dev/null 2>&1; then
    (cd "$HERE" && sha256sum --quiet -c SHA256SUMS)
  else
    (cd "$HERE" && shasum -a 256 -q -c SHA256SUMS)
  fi
}

sed_escape() {
  printf '%s' "$1" | sed -e 's/[\\&|]/\\&/g'
}

set_env_kv() {
  local file=$1 key=$2 val=$3 tmp
  tmp=$(mktemp)
  local esc
  esc=$(sed_escape "$val")
  sed -e "s|^${key}=.*|${key}=${esc}|" "$file" > "$tmp"
  mv "$tmp" "$file"
}

load_images() {
  echo "==> loading images"
  for f in platform third-party runtime; do
    gunzip -c "$HERE/images/$f.tar.gz" | docker load -q
  done
}

random_key() { head -c 32 /dev/urandom | base64 | tr -d '\n'; }

compose() {
  local dir=/opt/opengent public_url="" http_bind=127.0.0.1
  while [ $# -gt 0 ]; do
    case "$1" in
      --dir) dir=$2; shift 2 ;;
      --public-url) public_url=$2; shift 2 ;;
      --http-bind) http_bind=$2; shift 2 ;;
      *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
  done
  command -v docker >/dev/null || { echo "docker is required" >&2; exit 1; }
  docker compose version >/dev/null 2>&1 || { echo "docker compose v2 is required" >&2; exit 1; }
  verify
  load_images
  mkdir -p "$dir"
  if [ -f "$HERE/compose/sub2api-init-db.sh" ]; then
    cp "$HERE/compose/sub2api-init-db.sh" "$dir/sub2api-init-db.sh"
    sed 's|\.\./helm/opengent/files/sub2api-init-db\.sh|./sub2api-init-db.sh|g' \
      "$HERE/compose/docker-compose.yml" > "$dir/docker-compose.yml"
  else
    cp "$HERE/compose/docker-compose.yml" "$dir/docker-compose.yml"
  fi
  if [ ! -f "$dir/.env" ]; then
    echo "==> writing $dir/.env (new keys; keep this file secret and backed up)"
    (
      umask 077
      sed -e "s|^OPENGENT_AUTH__SIGNING_KEY=.*|OPENGENT_AUTH__SIGNING_KEY=$(sed_escape "$(random_key)")|" \
          -e "s|^OPENGENT_SECRETS__MASTER_KEY=.*|OPENGENT_SECRETS__MASTER_KEY=$(sed_escape "$(random_key)")|" \
          -e "s|^OPENGENT_DB_PASSWORD=.*|OPENGENT_DB_PASSWORD=$(random_key | tr -d '/+=' | head -c 24)|" \
          -e "s|^OPENGENT_IMAGE_TAG=.*|OPENGENT_IMAGE_TAG=$(sed_escape "$VERSION")|" \
          -e "s|^OPENGENT_HTTP_BIND=.*|OPENGENT_HTTP_BIND=$(sed_escape "$http_bind")|" \
          "$HERE/compose/.env.example" > "$dir/.env"
      if [ -n "$public_url" ]; then
        set_env_kv "$dir/.env" "OPENGENT_PUBLIC_URL" "$public_url"
        set_env_kv "$dir/.env" "OPENGENT_PUBLIC_SCHEME" "${public_url%%:*}"
      fi
    )
  else
    echo "==> keeping the existing $dir/.env; setting OPENGENT_IMAGE_TAG=$VERSION"
    set_env_kv "$dir/.env" "OPENGENT_IMAGE_TAG" "$VERSION"
  fi
  echo "==> starting the platform"
  (cd "$dir" && docker compose --env-file .env up -d --no-build --pull never)

  local port
  port=$(sed -n 's/^OPENGENT_REGISTRY_PORT=//p' "$dir/.env" | head -1)
  port=${port:-5000}
  echo "==> pushing the Runtime and egress images to the platform registry (127.0.0.1:$port)"
  local reg_ready=0
  for _ in $(seq 30); do
    if curl -fsS "http://127.0.0.1:$port/v2/" >/dev/null 2>&1; then
      reg_ready=1
      break
    fi
    sleep 2
  done
  [ "$reg_ready" -eq 1 ] || { echo "local registry 127.0.0.1:$port did not become ready within 60s" >&2; exit 1; }
  local runtime_ref egress_ref
  docker tag "opengent/runtime:$VERSION" "127.0.0.1:$port/opengent/runtime:$VERSION"
  docker push -q "127.0.0.1:$port/opengent/runtime:$VERSION" >/dev/null
  runtime_ref=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "127.0.0.1:$port/opengent/runtime:$VERSION" | grep "^127.0.0.1:$port/" | head -1)
  docker tag "opengent/egress:$VERSION" "127.0.0.1:$port/opengent/egress:$VERSION"
  docker push -q "127.0.0.1:$port/opengent/egress:$VERSION" >/dev/null
  egress_ref="127.0.0.1:$port/opengent/egress:$VERSION"

  cat <<MSG

OpenGent $VERSION is starting in $dir.

Next steps:
  1. Initial super admin password (admin@opengent.local; change it at first login):
       docker cp "\$(docker compose -f $dir/docker-compose.yml ps -q server)":/var/lib/opengent/initial-admin-password - | tar -xO
  2. Open ${public_url:-http://localhost:8080}/admin/ and, under Platform > Runtime versions, register and publish:
       $runtime_ref
     then set it as the default. Nodes pull it from this host's registry, so publish the registry port to them
     or mirror the image into a registry they can reach.
  3. Install Node Agents without internet access with the binaries in $HERE/bin and the egress image above:
       sudo bash $HERE/scripts/install-node.sh --binary $HERE/bin/opengent-node-linux-<arch> --egress-image $egress_ref …
  4. SDKs are in $HERE/sdk (Go module zip, Python wheel, npm package).
MSG
}

third_party_leaf() {
  local img=$1
  local base_no_digest="${img%%@*}"
  local leaf="${base_no_digest##*/}"
  case "$leaf" in *:*) ;; *) leaf="${leaf}:latest" ;; esac
  printf '%s' "$leaf"
}

manifest_third_party_images() {
  local third_line
  third_line=$(sed -n 's/.*"third_party_images": *\[\(.*\)\].*/\1/p' "$HERE/manifest.json" | head -1)
  [ -n "$third_line" ] || return 0
  printf '%s\n' "$third_line" | tr ',' '\n' | sed -E 's/^[[:space:]]*"([^"]+)"[[:space:]]*$/\1/'
}

write_offline_values() {
  local registry=$1 values_out=$2 runtime_ref=$3
  local pg_img="" reg_img="" silo_img="" sub2api_img="" valkey_img=""
  local img dst
  while IFS= read -r img; do
    [ -n "$img" ] || continue
    dst="$registry/third-party/$(third_party_leaf "$img")"
    case "$img" in
      *postgres*) pg_img=$dst ;;
      *registry:*) reg_img=$dst ;;
      *silo*) silo_img=$dst ;;
      *sub2api*) sub2api_img=$dst ;;
      *valkey*) valkey_img=$dst ;;
    esac
  done < <(manifest_third_party_images)

  local reg_host="${registry%%/*}"
  mkdir -p "$(dirname "$values_out")"
  {
    echo "# Generated by install.sh for offline Helm deployment ($VERSION)."
    echo "image:"
    echo "  registry: $registry"
    echo "  tag: \"$VERSION\""
    echo "tunnel:"
    echo "  k8sOperatorImage: \"$registry/operator:$VERSION\""
    echo "  k8sEgressImage: \"$registry/egress:$VERSION\""
    if [ -n "$pg_img" ]; then
      echo "postgresql:"
      echo "  image: $pg_img"
    fi
    if [ -n "$reg_img" ]; then
      echo "registry:"
      echo "  image: $reg_img"
    fi
    if [ -n "$valkey_img" ]; then
      echo "redis:"
      echo "  bundled:"
      echo "    image: $valkey_img"
    fi
    if [ -n "$silo_img" ]; then
      echo "objectstore:"
      echo "  silo:"
      echo "    image: $silo_img"
    fi
    if [ -n "$sub2api_img" ] || [ -n "$valkey_img" ]; then
      echo "sub2api:"
      [ -n "$sub2api_img" ] && echo "  image: $sub2api_img"
      [ -n "$valkey_img" ] && echo "  redisImage: $valkey_img"
    fi
    echo "runtime:"
    if [ -n "$reg_host" ]; then
      echo "  privateRegistries:"
      echo "    - \"$reg_host\""
    fi
    if [ -n "$runtime_ref" ]; then
      echo "  bootstrapImageRef: \"$runtime_ref\""
    else
      echo "  # 离线环境若未自动解析到内网 digest，置空避免控制面尝试访问默认公网仓库；推完镜像后按内网 digest 手工或补填登记。"
      echo "  bootstrapImageRef: \"\""
    fi
  } > "$values_out"
}

render_values() {
  local registry="" values_out="$HERE/values-offline.yaml" runtime_ref=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --registry) registry=${2%/}; shift 2 ;;
      --values-out) values_out=$2; shift 2 ;;
      --runtime-ref) runtime_ref=$2; shift 2 ;;
      *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
  done
  [ -n "$registry" ] || { echo "--registry is required" >&2; exit 2; }
  write_offline_values "$registry" "$values_out" "$runtime_ref"
  echo "wrote offline Helm values: $values_out"
}

push() {
  local registry="" values_out="$HERE/values-offline.yaml"
  while [ $# -gt 0 ]; do
    case "$1" in
      --registry) registry=${2%/}; shift 2 ;;
      --values-out) values_out=$2; shift 2 ;;
      *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
  done
  [ -n "$registry" ] || { echo "--registry is required" >&2; exit 2; }
  verify
  load_images
  echo "==> pushing images to $registry"
  for c in server gateway node egress operator relay runtime; do
    if ! docker image inspect "opengent/$c:$VERSION" >/dev/null 2>&1; then
      continue
    fi
    docker tag "opengent/$c:$VERSION" "$registry/$c:$VERSION"
    docker push -q "$registry/$c:$VERSION" >/dev/null
    echo "  $registry/$c:$VERSION"
  done
  local img
  while IFS= read -r img; do
    [ -n "$img" ] || continue
    local leaf
    leaf=$(third_party_leaf "$img")
    local dst="$registry/third-party/$leaf"
    docker tag "$img" "$dst"
    docker push -q "$dst" >/dev/null
    echo "  $dst (from $img)"
  done < <(manifest_third_party_images)

  local runtime_ref=""
  runtime_ref=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$registry/runtime:$VERSION" 2>/dev/null | grep "^${registry}/runtime@sha256:" | head -1 || true)
  write_offline_values "$registry" "$values_out" "$runtime_ref"
  echo "==> wrote offline Helm values: $values_out"

  cat <<MSG

Install with Helm from the bundled charts (see docs/runtime/ops-offline-bundle.md & ops-deploy-helm.md):
  helm install opengent $HERE/charts/opengent-$VERSION.tgz -f $values_out …
Verify zero external registry references before installing:
  helm template opengent $HERE/charts/opengent-$VERSION.tgz -f $values_out | grep -E 'image:'
Register the Runtime version with the pushed image's digest (or use runtime.bootstrapImageRef already written to $values_out):
  docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' $registry/runtime:$VERSION
MSG
}

case "${1:-}" in
  verify) verify; echo "ok" ;;
  compose) shift; compose "$@" ;;
  push) shift; push "$@" ;;
  render-values) shift; render_values "$@" ;;
  *) sed -n '2,8p' "$0"; exit 2 ;;
esac
