#!/usr/bin/env bash
# 端到端验收脚本：以独立 Compose 项目 opengent-e2e 启动平台，执行租户/项目/机器/实例/安全矩阵流程。
# 默认使用 deploy/e2e/runtime-test.Dockerfile（T3 替身）；真实 T3 验收见 docs/runtime/ops-deploy-compose.md。
#
# 用法：make e2e-m1a | e2e-m1b | e2e-m2 | e2e-m3 | e2e-m4 | sdk-contract
# 常用环境变量：
#   E2E_KEEP=1 / E2E_KEEP_INSTANCES=1   保留环境或 Docker 实例资源（供排障）
#   E2E_HTTP_PORT / E2E_REGISTRY_PORT / E2E_ENROLL_PORT / E2E_HUB_PORT / E2E_CREDENTIAL_PORT / E2E_MAILPIT_PORT / E2E_SUBNET_PREFIX / E2E_IMAGE_TAG
#                                       与本机其他平台（如 make dev）共存时覆盖端口、网段与镜像标签
#   E2E_RUNTIME_IMAGE=REF               使用真实 Runtime 镜像替代 T3 替身（跳过替身 verify）
#   E2E_RUNTIME_FEATURES=LIST           登记 Runtime 声明的能力（如 trusted_issuer）
#   E2E_M1B=1 / E2E_M2=1 / E2E_M3=1 / E2E_M5=1 / E2E_ACCEPT=1
#                                       启用的验收套件（M2/M3/M5/ACCEPT 需真实 E2E_RUNTIME_IMAGE）
#   E2E_MODEL_GATEWAY=1                 需 E2E_RUNTIME_IMAGE 与 E2E_MODEL_PROVIDERS；验证 /p/、/m/ 与账本无明文泄漏
#   E2E_DESKTOP_ROOT=PATH               附加 Electron 桌面端用例（放行 t3code-dev://app）
#   E2E_DESKTOP_LOCAL_MODELS=1          development 模式回环发布 model_gateway.public_url（E2E_MODEL_PUBLIC_URL 可覆盖）
#   E2E_TARGET=docker|k8s|opensandbox|ssh
#                                       执行目标；k8s 需 E2E_KUBECONTEXT（可选 E2E_K8S_IMPORT / E2E_K8S_PLATFORM_HOST / E2E_K8S_API_SERVER）；
#                                       ssh 需 E2E_SSH_HOST + E2E_K8S_PLATFORM_HOST；opensandbox 可设 E2E_OPENSANDBOX_ENDPOINT + E2E_OPENSANDBOX_KEY_FILE
#   E2E_NODE_EXTERNAL=1                 不注册本机 Node Agent，将参数与令牌留在 <E2E_STATE_FILE>.node-{args,token}
#   E2E_OBJECTSTORE=1 / E2E_IMAGE_BUILDS=1|runc|pool / E2E_POOL=1 / E2E_SANDBOX_LEVEL=gvisor
#                                       启用对象存储、自定义镜像构建、平台资源池或 gVisor 沙箱等级
#   E2E_NO_BUILD=1 / E2E_OGCTL=PATH / E2E_STATE_FILE=PATH
#                                       复用已存在镜像/预编译 ogctl，或保留状态文件（0600）
#   E2E_SDK=1 / E2E_SDK_ONLY=1 / E2E_BENCH=N（配合 E2E_BENCH_PATH / E2E_BENCH_JSON）
#                                       运行三语言 SDK 契约测试，或测量休眠/唤醒耗时
set -euo pipefail
cd "$(dirname "$0")/.."

# 禁止静默退回 T3 替身或无用户 Web 的 Gateway。
if [ "${E2E_MODEL_GATEWAY:-}" = 1 ] && [ -z "${E2E_MODEL_PROVIDERS:-}" ]; then
  echo "E2E_MODEL_GATEWAY requires E2E_MODEL_PROVIDERS (a private JSON file with a real model provider)." >&2
  exit 1
fi
if [ "${E2E_M3:-}" = 1 ] || [ "${E2E_MODEL_GATEWAY:-}" = 1 ]; then
  if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
    echo "M3 and E2E_MODEL_GATEWAY require E2E_RUNTIME_IMAGE: build a real T3 Runtime with make runtime-image first." >&2
    exit 1
  fi
  export T3_ARTIFACT=${T3_ARTIFACT:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code:$(git ls-tree HEAD t3code | awk '{print substr($3, 1, 10)}')}
  if [ "$T3_ARTIFACT" = no-t3-artifact ]; then
    echo "M3 requires T3_ARTIFACT with the OpenGent user Web (same default as make dev)." >&2
    exit 1
  fi
fi

TARGET=${E2E_TARGET:-docker}
case "$TARGET" in
  docker) ;;
  k8s)
    if [ -z "${E2E_KUBECONTEXT:-}" ]; then
      echo "E2E_TARGET=k8s requires E2E_KUBECONTEXT (a disposable cluster context)." >&2
      exit 1
    fi
    if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
      echo "E2E_TARGET=k8s runs only the member Web checks; set E2E_RUNTIME_IMAGE (and E2E_M3=1)." >&2
      exit 1
    fi
    ;;
  ssh)
    if [ -z "${E2E_SSH_HOST:-}" ] || [ -z "${E2E_K8S_PLATFORM_HOST:-}" ] || [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
      echo "E2E_TARGET=ssh requires E2E_SSH_HOST (user@host), E2E_K8S_PLATFORM_HOST (platform address reachable from it) and E2E_RUNTIME_IMAGE." >&2
      exit 1
    fi
    ;;
  opensandbox)
    if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
      echo "E2E_TARGET=opensandbox runs only the member Web checks; set E2E_RUNTIME_IMAGE (and E2E_M3=1)." >&2
      exit 1
    fi
    ;;
  *) echo "E2E_TARGET must be docker, k8s, ssh or opensandbox" >&2; exit 1 ;;
esac
IMAGE_BUILDS=${E2E_IMAGE_BUILDS:-}
case "$IMAGE_BUILDS" in
  ''|1|runc|pool) ;;
  *) echo "E2E_IMAGE_BUILDS must be 1 (gVisor builders), runc or pool" >&2; exit 1 ;;
esac
if [ "$IMAGE_BUILDS" = pool ] && [ "$TARGET" != ssh ]; then
  echo "E2E_IMAGE_BUILDS=pool needs E2E_TARGET=ssh (this host's Docker becomes the pool builder, instances run on the SSH host)." >&2
  exit 1
fi
if [ -n "$IMAGE_BUILDS" ] && [ "$IMAGE_BUILDS" != pool ] && { [ "$TARGET" != docker ] || [ "${E2E_NODE_EXTERNAL:-}" = 1 ] || [ -n "${E2E_POOL:-}" ]; }; then
  echo "E2E_IMAGE_BUILDS needs the local Docker machine (E2E_TARGET=docker, no E2E_NODE_EXTERNAL or E2E_POOL)." >&2
  exit 1
fi
# 实例访问平台用的宿主机地址（OpenSandbox 在默认网桥上，取网桥网关）。
PLATFORM_HOST=${E2E_K8S_PLATFORM_HOST:-}
if [ "$TARGET" = opensandbox ] && [ -z "$PLATFORM_HOST" ]; then
  PLATFORM_HOST=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
fi
if [ "${E2E_M2:-}" = 1 ] && [ "$TARGET" = docker ]; then
  echo "E2E_M2 requires E2E_TARGET=k8s, ssh or opensandbox." >&2
  exit 1
fi
# Docker 出站代理在独立网桥上无法访问 Compose 网络或回环（CONNECT 返回 403），
# 将注册（8443）与凭据代换（8446）发布在默认网桥网关供本机实例与 Node Agent 访问。
CREDENTIAL_HOST=
if [ "$TARGET" = docker ] && [ -z "$PLATFORM_HOST" ] && [ -n "${E2E_RUNTIME_IMAGE:-}" ]; then
  if [ "${E2E_NODE_EXTERNAL:-}" = 1 ]; then
    if [ "${E2E_MODEL_GATEWAY:-}" = 1 ]; then
      echo "E2E_MODEL_GATEWAY with E2E_NODE_EXTERNAL needs E2E_K8S_PLATFORM_HOST (a platform address the external node's instances can reach for the credential endpoint)." >&2
      exit 1
    fi
  else
    CREDENTIAL_HOST=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
    if [ -z "$CREDENTIAL_HOST" ] && [ "${E2E_MODEL_GATEWAY:-}" = 1 ]; then
      echo "E2E_MODEL_GATEWAY on the Docker target needs the gateway address of Docker's default bridge network (docker network inspect bridge)." >&2
      exit 1
    fi
  fi
fi
# 外部节点无法访问本机回环，有 PLATFORM_HOST 时把仓库额外发布在该地址。
REGISTRY_PULL_HOST=127.0.0.1
if [ "$TARGET" = docker ] && [ "${E2E_NODE_EXTERNAL:-}" = 1 ] && [ -n "$PLATFORM_HOST" ]; then
  REGISTRY_PULL_HOST=$PLATFORM_HOST
fi
SUBNET_PREFIX=${E2E_SUBNET_PREFIX:-172.30.42}
IMAGE_TAG=${E2E_IMAGE_TAG:-local}
kube() { kubectl --context "$E2E_KUBECONTEXT" "$@"; }

PROJECT=${E2E_PROJECT:-opengent-e2e}
REGISTRY=localhost:${E2E_REGISTRY_PORT:-5000}
WORK=$(mktemp -d)
ENV_FILE=$WORK/e2e.env
STATE=${E2E_STATE_FILE:-$WORK/state.json}
case "$STATE" in /*) ;; *) STATE="$PWD/$STATE" ;; esac
# 保留环境时将 SSH 控制连接放在状态文件旁，退出后仍可复用。
SSH_CTL=$WORK/ssh-ctl
if [ "${E2E_KEEP:-}" = 1 ]; then SSH_CTL="${STATE}.ssh-ctl"; fi
COMPOSE_FILES=(-f deploy/compose/docker-compose.yml)
# E2E 专用健康检查叠加：把 5s 轮询缩短到 1s，避免 compose up --wait 串行空等 postgres -> server -> gateway，不改生产默认值。
cat > "$WORK/fast-healthcheck.yml" <<'YAML'
services:
  postgres:
    healthcheck:
      interval: 1s
      start_period: 1s
  mailpit:
    healthcheck:
      interval: 1s
  registry:
    healthcheck:
      interval: 1s
  server:
    healthcheck:
      interval: 1s
      start_period: 1s
  gateway:
    healthcheck:
      interval: 1s
      start_period: 1s
YAML
COMPOSE_FILES+=(-f "$WORK/fast-healthcheck.yml")
if [ "$REGISTRY_PULL_HOST" != 127.0.0.1 ]; then
  # 叠加文件仅追加外部监听端口，不改主 Compose 默认值。
  printf 'services:\n  registry:\n    ports:\n      - "%s:%s:5000"\n' "$REGISTRY_PULL_HOST" "${E2E_REGISTRY_PORT:-5000}" > "$WORK/registry-external.yml"
  COMPOSE_FILES+=(-f "$WORK/registry-external.yml")
fi
PROFILES=(--profile node --profile objectstore)
if [ -n "$IMAGE_BUILDS" ]; then
  # 叠加控制面构建开关（pool 模式为独立构建机，不开启 allow_tenant_builders）。
  printf 'services:\n  server:\n    environment:\n      OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS: "%s"\n      OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS: "%s"\n' \
    "$([ "$IMAGE_BUILDS" = pool ] && echo false || echo true)" "$([ "$IMAGE_BUILDS" = runc ] && echo false || echo true)" > "$WORK/image-builds.yml"
  COMPOSE_FILES+=(-f "$WORK/image-builds.yml")
  PROFILES+=(--profile images)
fi
compose() { docker compose -p "$PROJECT" "${COMPOSE_FILES[@]}" --env-file "$ENV_FILE" "$@"; }

egress_diagnostics() {
  echo "--- docker $(docker version --format '{{.Server.Version}}')"
  docker ps -a --format '{{.Names}} {{.Status}}' | grep -E '^og-' || true
  docker logs --tail 40 opengent-egress 2>&1 || true
  docker run --rm --network host --cap-add NET_ADMIN --entrypoint nft "opengent/node:$IMAGE_TAG" list table inet opengent 2>&1 || true
  docker inspect opengent-egress --format '{{json .NetworkSettings.Networks}}' 2>&1 || true
  for c in $(docker ps -q --filter label=opengent.managed=true --filter label=opengent.instance_id); do
    echo "--- instance $c: $(docker inspect "$c" --format '{{json .HostConfig.DNS}}')"
    docker exec "$c" sh -c 'p=${OPENGENT_EGRESS_PROXY#http://}; nslookup github.com "${p%:*}"' 2>&1 || true
  done
}

# 仅清理本次运行带 opengent.scope 标签或新创建的资源；运行前已存在的共享资源一律保留。
EGRESS_OUT_NET=opengent-egress-out
EGRESS_VOLUME=${PROJECT}-egress

# 查询宿主机 nftables 表状态（present/absent/unknown），不触发拉取或构建镜像。
nft_table_state() {
  docker image inspect "opengent/node:$IMAGE_TAG" >/dev/null 2>&1 || { echo unknown; return; }
  local out
  if out=$(docker run --rm --network host --cap-add NET_ADMIN --entrypoint nft "opengent/node:$IMAGE_TAG" list table inet opengent 2>&1); then
    echo present
  elif printf '%s' "$out" | grep -qiE 'no such file|does not exist'; then
    echo absent
  else
    echo unknown
  fi
}

clean_scoped_docker() {
  local scope="label=opengent.scope=$PROJECT"
  docker ps -aq --filter label=opengent.managed=true --filter "$scope" | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker network ls -q --filter label=opengent.managed=true --filter "$scope" | xargs -r docker network rm >/dev/null 2>&1 || true
  docker volume ls -q --filter label=opengent.managed=true --filter "$scope" | xargs -r docker volume rm >/dev/null 2>&1 || true
  clean_egress_out_network
}

# opengent-egress-out 无作用域标签，仅当本次新建、带托管标签且无其他容器接入时删除。
clean_egress_out_network() {
  docker network inspect "$EGRESS_OUT_NET" >/dev/null 2>&1 || return 0
  if [ "$EGRESS_OUT_PREEXISTING" != 0 ]; then
    echo "kept network $EGRESS_OUT_NET: it existed before this run (shared name without a scope label)" >&2
    return 0
  fi
  local labels users
  labels=$(docker network inspect -f '{{index .Labels "opengent.managed"}}/{{index .Labels "opengent.egress"}}' "$EGRESS_OUT_NET" 2>/dev/null || true)
  if [ "$labels" != true/true ]; then
    echo "kept network $EGRESS_OUT_NET: not labeled as an OpenGent egress network" >&2
    return 0
  fi
  if ! users=$(docker ps -aq --filter "network=$EGRESS_OUT_NET"); then
    echo "kept network $EGRESS_OUT_NET: cannot list the containers attached to it" >&2
    return 0
  fi
  if [ -n "$users" ]; then
    echo "kept network $EGRESS_OUT_NET: containers outside this run are still attached" >&2
    return 0
  fi
  docker network rm "$EGRESS_OUT_NET" >/dev/null 2>&1 || echo "could not remove network $EGRESS_OUT_NET" >&2
}

clean_egress_volume() {
  docker volume inspect "$EGRESS_VOLUME" >/dev/null 2>&1 || return 0
  local owner
  owner=$(docker volume inspect -f '{{index .Labels "com.docker.compose.project"}}' "$EGRESS_VOLUME" 2>/dev/null || true)
  if [ "$owner" != "$PROJECT" ] && [ "$EGRESS_VOLUME_PREEXISTING" != 0 ]; then
    echo "kept volume $EGRESS_VOLUME: it existed before this run and is not labeled for Compose project $PROJECT" >&2
    return 0
  fi
  docker volume rm "$EGRESS_VOLUME" >/dev/null 2>&1 || echo "could not remove volume $EGRESS_VOLUME (still in use?)" >&2
}

# inet opengent 表跨部署共享，仅当宿主机已无任何托管实例网络时删除，避免撤掉其他部署的默认拒绝。
clean_host_firewall() {
  local before="state before this run: $NFT_TABLE_PREEXISTING" nets remaining
  if ! nets=$(docker network ls -q --filter label=opengent.managed=true --filter label=opengent.instance_id); then
    echo "kept nftables table inet opengent ($before): cannot list OpenGent instance networks" >&2
    return 0
  fi
  remaining=$(printf '%s' "$nets" | grep -c . || true)
  if [ "$remaining" != 0 ]; then
    echo "kept nftables table inet opengent ($before): $remaining OpenGent instance network(s) of other deployments remain on this host" >&2
    return 0
  fi
  case "$(nft_table_state)" in
    absent) echo "nftables table inet opengent is not present ($before)" >&2; return 0 ;;
    unknown)
      if ! docker image inspect "opengent/node:$IMAGE_TAG" >/dev/null 2>&1; then
        echo "left nftables table inet opengent unchecked ($before): no local opengent/node:$IMAGE_TAG image to run nft" >&2
        return 0
      fi
      ;;
  esac
  if docker run --rm --network host --cap-add NET_ADMIN --entrypoint nft "opengent/node:$IMAGE_TAG" delete table inet opengent >/dev/null 2>&1; then
    echo "deleted nftables table inet opengent ($before): no OpenGent instance networks remain on this host" >&2
  else
    echo "could not delete nftables table inet opengent ($before)" >&2
  fi
}

# 仅删除本次运行新建的 trivy 漏洞库卷（无作用域标签）。
clean_scan_db_volumes() {
  local v
  for v in $(docker volume ls -q --filter label=opengent.trivy_db); do
    case " $SCAN_DB_VOLUMES_PREEXISTING " in *" $v "*) continue ;; esac
    docker volume rm "$v" >/dev/null 2>&1 || echo "could not remove volume $v (still in use?)" >&2
  done
}

cleanup() {
  status=$?
  # E2E_NODE_EXTERNAL + E2E_KEEP 时保留令牌供外部节点注册。
  if [ "${E2E_NODE_EXTERNAL:-}" != 1 ] || [ "${E2E_KEEP:-}" != 1 ]; then rm -f "${STATE}.node-token"; fi
  if [ $status -ne 0 ]; then
    echo "e2e failed; recent logs:" >&2
    compose --profile node logs --tail 80 server gateway node >&2 || true
    if [ "$TARGET" = docker ]; then egress_diagnostics >&2 || true; fi
  fi
  if [ "$TARGET" = k8s ] && [ $status -ne 0 ]; then
    kube -n opengent-system logs deploy/opengent-operator --tail 60 >&2 || true
    kube get pods -A -l app.kubernetes.io/managed-by=opengent -o wide >&2 || true
  fi
  if [ "$TARGET" = k8s ] && [ "${E2E_KEEP:-}" != 1 ]; then
    kube get ns -l app.kubernetes.io/managed-by=opengent -o name 2>/dev/null | sort > "$WORK/ns-after" || true
    comm -13 "$WORK/ns-before" "$WORK/ns-after" 2>/dev/null | xargs -r kubectl --context "$E2E_KUBECONTEXT" delete --wait=false >/dev/null 2>&1 || true
    helm --kube-context "$E2E_KUBECONTEXT" uninstall opengent-operator -n opengent-system >/dev/null 2>&1 || true
    [ ! -f "$WORK/rbac.yaml" ] || kube delete -f "$WORK/rbac.yaml" --wait=false >/dev/null 2>&1 || true
    kube delete ns opengent-system --wait=false >/dev/null 2>&1 || true
  fi
  if [ "$TARGET" = ssh ] && [ -S "$SSH_CTL" ]; then
    if [ "${E2E_KEEP:-}" != 1 ]; then
      ssh -S "$SSH_CTL" "$E2E_SSH_HOST" "sudo bash /tmp/og-uninstall-node.sh --purge" >/dev/null 2>&1 || true
    fi
    if [ "${E2E_KEEP:-}" = 1 ]; then
      echo "==> the ssh forwards to $E2E_SSH_HOST stay up for the kept environment; close them with: ssh -S $SSH_CTL -O exit $E2E_SSH_HOST" >&2
    else
      ssh -S "$SSH_CTL" -O exit "$E2E_SSH_HOST" >/dev/null 2>&1 || true
    fi
  fi
  if [ "${E2E_KEEP:-}" != 1 ]; then
    if [ "$TARGET" = opensandbox ]; then
      docker rm -f "${PROJECT}-opensandbox" >/dev/null 2>&1 || true
    fi
    if { [ "$TARGET" = docker ] || [ "$IMAGE_BUILDS" = pool ]; } && [ "${E2E_KEEP_INSTANCES:-}" != 1 ]; then
      # 先停 Node Agent，防止清理期间重建代理或实例。
      compose --profile node stop node >/dev/null 2>&1 || true
      clean_scoped_docker
    fi
    compose "${PROFILES[@]}" down -v >/dev/null 2>&1 || true
    if { [ "$TARGET" = docker ] || [ "$IMAGE_BUILDS" = pool ]; } && [ "${E2E_KEEP_INSTANCES:-}" != 1 ]; then
      # 策略卷需在代理移除后删除。
      clean_egress_volume
      clean_host_firewall
      [ -z "$IMAGE_BUILDS" ] || clean_scan_db_volumes
    fi
    # 仅在 CI 或显式指定时跨作用域清理残留托管资源，避免误删 make dev 环境。
    if [ "${CI:-}" = true ] || [ "${E2E_CLEAN_INSTANCES:-}" = 1 ]; then
      docker ps -aq --filter label=opengent.managed=true | xargs -r docker rm -f >/dev/null 2>&1 || true
      docker volume ls -q --filter label=opengent.managed=true | grep '^og-ins_' | xargs -r docker volume rm >/dev/null 2>&1 || true
      docker network ls --filter label=opengent.managed=true --format '{{.Name}}' | grep -E '^(og-(tnt_|ins_.*-net$)|opengent-egress-out$)' | xargs -r docker network rm >/dev/null 2>&1 || true
      clean_egress_volume
      clean_host_firewall
    fi
  fi
  rm -rf "$WORK"
  exit $status
}
# 必须在启动 Compose 前记录共享资源初始状态，供清理阶段判断是否本次新建。
EGRESS_OUT_PREEXISTING=0
docker network inspect "$EGRESS_OUT_NET" >/dev/null 2>&1 && EGRESS_OUT_PREEXISTING=1
EGRESS_VOLUME_PREEXISTING=0
docker volume inspect "$EGRESS_VOLUME" >/dev/null 2>&1 && EGRESS_VOLUME_PREEXISTING=1
SCAN_DB_VOLUMES_PREEXISTING=$(docker volume ls -q --filter label=opengent.trivy_db | tr '\n' ' ')
NFT_TABLE_PREEXISTING=n/a
if [ "$TARGET" = docker ] && [ "${E2E_NODE_EXTERNAL:-}" != 1 ]; then
  NFT_TABLE_PREEXISTING=$(nft_table_state)
  [ "$EGRESS_OUT_PREEXISTING" = 0 ] || echo "note: network $EGRESS_OUT_NET already exists; this run will not remove it" >&2
fi
trap cleanup EXIT

cp deploy/compose/.env.example "$ENV_FILE"
{
  echo "OPENGENT_AUTH__SIGNING_KEY=$(openssl rand -base64 32)"
  echo "OPENGENT_SECRETS__MASTER_KEY=$(openssl rand -base64 32)"
  echo "OPENGENT_DB_PASSWORD=$(openssl rand -hex 16)"
  echo "OPENGENT_DB_PORT=${E2E_DB_PORT:-55432}"
  echo "OPENGENT_EGRESS_VOLUME=${PROJECT}-egress"
  echo "OPENGENT_AGENT_PACKAGE_VOLUME=${PROJECT}-agent-packages"
  echo "OPENGENT_REGISTRY_PORT=${E2E_REGISTRY_PORT:-5000}"
  echo "OPENGENT_COMPOSE_SUBNET_PREFIX=$SUBNET_PREFIX"
  echo "OPENGENT_IMAGE_TAG=$IMAGE_TAG"
  echo "OPENGENT_MAILPIT_PORT=${E2E_MAILPIT_PORT:-8025}"
  echo "OPENGENT_ENROLL_PORT=${E2E_ENROLL_PORT:-8443}"
  echo "OPENGENT_HUB_PORT=${E2E_HUB_PORT:-8444}"
  echo "OPENGENT_CREDENTIAL_PORT=${E2E_CREDENTIAL_PORT:-8446}"
  if [ -n "$PLATFORM_HOST" ]; then
    echo "OPENGENT_TUNNEL_BIND=$PLATFORM_HOST"
    echo "OPENGENT_ENROLL_PUBLIC_ADDR=$PLATFORM_HOST:${E2E_ENROLL_PORT:-8443}"
    echo "OPENGENT_HUB_PUBLIC_ADDR=$PLATFORM_HOST:${E2E_HUB_PORT:-8444}"
    echo "OPENGENT_CREDENTIAL_PUBLIC_ADDR=$PLATFORM_HOST:${E2E_CREDENTIAL_PORT:-8446}"
  elif [ "$TARGET" = k8s ]; then
    # K8s 集群直连 Compose 容器地址。
    echo "OPENGENT_ENROLL_PUBLIC_ADDR=$SUBNET_PREFIX.10:8443"
    echo "OPENGENT_HUB_PUBLIC_ADDR=$SUBNET_PREFIX.11:8444"
    echo "OPENGENT_CREDENTIAL_PUBLIC_ADDR=$SUBNET_PREFIX.11:8446"
  else
    echo "OPENGENT_HUB_PUBLIC_ADDR=127.0.0.1:${E2E_HUB_PORT:-8444}"
    if [ -n "$CREDENTIAL_HOST" ]; then
      # 真实 Runtime 经出站代理访问注册与代换端点；T3 替身保持直接注入。
      echo "OPENGENT_ENROLL_PUBLIC_ADDR=$CREDENTIAL_HOST:${E2E_ENROLL_PORT:-8443}"
      echo "OPENGENT_ENROLL_BIND=$CREDENTIAL_HOST"
      echo "OPENGENT_CREDENTIAL_PUBLIC_ADDR=$CREDENTIAL_HOST:${E2E_CREDENTIAL_PORT:-8446}"
      echo "OPENGENT_CREDENTIAL_BIND=$CREDENTIAL_HOST"
    else
      echo "OPENGENT_ENROLL_PUBLIC_ADDR=127.0.0.1:${E2E_ENROLL_PORT:-8443}"
    fi
  fi
  echo "OPENGENT_NODE_SCOPE=$PROJECT"
  if [ "${E2E_M2:-}" = 1 ] || [ "${E2E_OBJECTSTORE:-}" = 1 ]; then
    # 预签名 URL 需在实例内可达：按目标类型发布在宿主机、默认网桥网关或 Compose 地址。
    if [ -n "$PLATFORM_HOST" ]; then
      echo "OPENGENT_OBJECTSTORE__ENDPOINT=$PLATFORM_HOST:${E2E_OBJECTSTORE_PORT:-9100}"
      echo "OPENGENT_OBJECTSTORE_BIND=$PLATFORM_HOST"
    elif [ "$TARGET" = docker ]; then
      gw=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
      echo "OPENGENT_OBJECTSTORE__ENDPOINT=$gw:${E2E_OBJECTSTORE_PORT:-9100}"
      echo "OPENGENT_OBJECTSTORE_BIND=$gw"
    else
      echo "OPENGENT_OBJECTSTORE__ENDPOINT=$SUBNET_PREFIX.12:9000"
    fi
    echo "OPENGENT_OBJECTSTORE__SECURE=false"
    echo "OPENGENT_OBJECTSTORE__BUCKET=opengent"
    echo "OPENGENT_OBJECTSTORE__ACCESS_KEY=opengent"
    echo "OPENGENT_OBJECTSTORE__SECRET_KEY=$(openssl rand -hex 16)"
    echo "OPENGENT_OBJECTSTORE__ADDRESSING_STYLE=path"
    echo "OPENGENT_OBJECTSTORE_PORT=${E2E_OBJECTSTORE_PORT:-9100}"
    echo "OPENGENT_OBJECTSTORE_CONSOLE_PORT=${E2E_OBJECTSTORE_CONSOLE_PORT:-9101}"
    echo "OPENGENT_K8S_OPERATOR_IMAGE=opengent-e2e/operator:$IMAGE_TAG"
    echo "OPENGENT_K8S_EGRESS_IMAGE=opengent-e2e/egress:$IMAGE_TAG"
  fi
  if [ -n "$IMAGE_BUILDS" ]; then
    # 回环地址仓库被 Docker 视为 insecure，无需改守护进程配置；令牌 realm 与仓库同主机。
    echo "OPENGENT_REGISTRY_ENABLED=true"
    echo "OPENGENT_REGISTRY_HOST=localhost:${E2E_HTTP_PORT:-8080}"
    echo "OPENGENT_IMAGE_BUILD_ENABLED=true"
  fi
  echo "GOPROXY=${GOPROXY:-https://proxy.golang.org,direct}"
  if [ "${E2E_MODEL_GATEWAY:-}" = 1 ]; then
    echo "OPENGENT_MODEL_GATEWAY__ENABLED=true"
  fi
  # 本地模式明文 HTTP 推理入口需 development 模式（追加在 .env.example 后覆盖同名项）。
  if [ "${E2E_DESKTOP_LOCAL_MODELS:-}" = 1 ]; then
    echo "OPENGENT_MODE=development"
    echo "OPENGENT_MODEL_GATEWAY__PUBLIC_URL=${E2E_MODEL_PUBLIC_URL:-http://127.0.0.1:${E2E_HTTP_PORT:-8080}}"
  fi
  if [ -n "${E2E_HTTP_PORT:-}" ]; then
    echo "OPENGENT_HTTP_PORT=$E2E_HTTP_PORT"
    echo "OPENGENT_ENV_PORT=$E2E_HTTP_PORT"
    echo "OPENGENT_PUBLIC_URL=http://localhost:$E2E_HTTP_PORT"
  fi
  # 开发模式桌面端来源为 t3code-dev://app，需加入白名单。
  if [ -n "${E2E_DESKTOP_ROOT:-}" ]; then
    echo "OPENGENT_ALLOWED_ORIGINS=http://localhost:${E2E_HTTP_PORT:-8080},t3code://app,t3code-dev://app"
  fi
} >> "$ENV_FILE"
chmod 600 "$ENV_FILE"

echo "==> starting the platform (Compose project $PROJECT)"
BUILD_FLAG=--build
[ -z "${E2E_NO_BUILD:-}" ] || BUILD_FLAG=--no-build
if [ "${E2E_M2:-}" = 1 ] || [ "${E2E_OBJECTSTORE:-}" = 1 ]; then
  echo "==> starting the object store and creating the bucket"
  compose --profile objectstore up -d --wait objectstore
  secret=$(grep '^OPENGENT_OBJECTSTORE__SECRET_KEY=' "$ENV_FILE" | cut -d= -f2-)
  compose exec -T -e MC_HOST_s="http://opengent:$secret@127.0.0.1:9000" objectstore mc mb -p s/opengent >/dev/null
fi

wait_all_pids() {
  local rc=0 failure=0 pid
  for pid in "$@"; do
    failure=0
    wait "$pid" || failure=$?
    if [ "$failure" -ne 0 ] && [ "$rc" -eq 0 ]; then
      rc=$failure
    fi
  done
  return "$rc"
}

# 阶段 A：在 Docker 读取构建上下文前并行完成宿主机预编译（Admin Web、runtime-test 二进制与 ogctl），
# 各子进程写入完全不相交的目录，避免与 docker compose build 并发读上下文产生竞态。
prebuild_pids=()
prebuild_web=0
if [ -z "${E2E_NO_BUILD:-}" ] && [ "${GO_BINARIES:-}" = go-prebuilt ] && [ -z "${WEB_DIST:-}" ] \
  && command -v pnpm >/dev/null 2>&1 && [ -d admin-web/node_modules ]; then
  echo "==> prebuilding Admin Web on the host (WEB_DIST=web-prebuilt)"
  prebuild_web=1
  (
    VITE_SOURCEMAP=false pnpm -C admin-web build
    find admin-web/dist -name "*.map" -delete
    node scripts/precompress-static.mjs admin-web/dist
  ) &
  prebuild_pids+=("$!")
fi
if [ -z "${E2E_RUNTIME_IMAGE:-}" ] && [ "${GO_BINARIES:-}" = go-prebuilt ]; then
  if [ "${E2E_PREBUILT_RUNTIME_TEST:-}" = 1 ] \
    && [ -x .build/images/runtime-test/og-init ] \
    && [ -x .build/images/runtime-test/runtime-agent ] \
    && [ -x .build/images/runtime-test/t3 ]; then
    echo "==> reusing prebuilt runtime-test binaries (.build/images/runtime-test)"
  else
    # 宿主机预编译复用本地 Go 缓存（deploy/e2e/runtime-test.Dockerfile）。
    rt_arch=$(docker version -f '{{.Server.Arch}}')
    mkdir -p .build/images/runtime-test
    (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$rt_arch go build -o ../.build/images/runtime-test/ ./cmd/og-init ./cmd/runtime-agent) &
    prebuild_pids+=("$!")
    (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$rt_arch go build -o ../.build/images/runtime-test/t3 ./test/testdata/faket3) &
    prebuild_pids+=("$!")
  fi
fi
if [ -n "${E2E_OGCTL:-}" ]; then
  cp "$E2E_OGCTL" "$WORK/ogctl"
else
  (cd server && go build -o "$WORK/ogctl" ./cmd/ogctl) &
  prebuild_pids+=("$!")
fi
if [ "${#prebuild_pids[@]}" -gt 0 ]; then
  wait_all_pids "${prebuild_pids[@]}"
fi
if [ "$prebuild_web" -eq 1 ]; then
  rm -rf .build/images/admin-web
  mkdir -p .build/images/admin-web
  cp -R admin-web/dist/. .build/images/admin-web/
  export WEB_DIST=web-prebuilt
fi

# 阶段 B：并行启动平台服务、构建 e2e Runtime 镜像与本机 Docker 节点/出站镜像（此时 .build/images/ 已只读冻结）。
stage_pids=()
NODE_IMAGES_BUILT=0
(compose up -d "$BUILD_FLAG" --wait postgres mailpit registry server gateway) &
stage_pids+=("$!")
if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> building the e2e Runtime image and pushing it to the local registry"
  (docker build -q -f deploy/e2e/runtime-test.Dockerfile --build-arg GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" \
    --build-arg GO_BINARIES="${GO_BINARIES:-go-build}" -t opengent/runtime-e2e:local . >/dev/null) &
  stage_pids+=("$!")
fi
if [ "$TARGET" = docker ] && [ "${E2E_NODE_EXTERNAL:-}" != 1 ] && [ -z "${E2E_NO_BUILD:-}" ]; then
  NODE_IMAGES_BUILT=1
  (compose --profile node build -q node egress) &
  stage_pids+=("$!")
fi
wait_all_pids "${stage_pids[@]}"

echo "==> enabling environment-id rollout gate (D-118 / D-147)"
compose exec -T server /usr/local/bin/opengent-server rollout environment-id complete
if [ -n "$IMAGE_BUILDS" ]; then
  echo "==> starting the platform registry (custom image builds)"
  # 控制面首次启动生成令牌签名证书前，仓库会自动重试。
  compose --profile images up -d --wait image-registry
fi

if [ -n "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> pushing the Runtime image $E2E_RUNTIME_IMAGE to the local registry"
  docker tag "$E2E_RUNTIME_IMAGE" $REGISTRY/opengent/runtime-e2e:latest
else
  docker tag opengent/runtime-e2e:local $REGISTRY/opengent/runtime-e2e:latest
fi
docker push -q $REGISTRY/opengent/runtime-e2e:latest >/dev/null
IMAGE=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' $REGISTRY/opengent/runtime-e2e:latest | grep "^$REGISTRY/" | head -1)
IMAGE=${IMAGE/localhost:/$REGISTRY_PULL_HOST:}

if [ "$TARGET" = opensandbox ] && [ -n "${E2E_OPENSANDBOX_ENDPOINT:-}" ]; then
  # 从文件读取外部 OpenSandbox 密钥，避免出现在命令行。
  OPENGENT_E2E_SANDBOX_KEY=$(cat "${E2E_OPENSANDBOX_KEY_FILE:?E2E_OPENSANDBOX_ENDPOINT requires E2E_OPENSANDBOX_KEY_FILE}")
  export OPENGENT_E2E_SANDBOX_ENDPOINT="$E2E_OPENSANDBOX_ENDPOINT" OPENGENT_E2E_SANDBOX_KEY
  # gVisor 拒绝沙箱网络策略时改由集群 NetworkPolicy 限制出站。
  export OPENGENT_E2E_SANDBOX_EGRESS_POLICY="${E2E_OPENSANDBOX_EGRESS_POLICY:-sandbox}"
elif [ "$TARGET" = opensandbox ]; then
  echo "==> starting OpenSandbox (Docker backend) on $PLATFORM_HOST:${E2E_OPENSANDBOX_PORT:-18090}"
  OSB_KEY=$(openssl rand -hex 16)
  cat > "$WORK/opensandbox.toml" <<OSB
[server]
host = "0.0.0.0"
port = 8090
api_key = "$OSB_KEY"

[runtime]
type = "docker"
execd_image = "sandbox-registry.cn-zhangjiakou.cr.aliyuncs.com/opensandbox/execd:v1.1.0"

[egress]
image = "opensandbox/egress:v1.1.7"
readiness_timeout_seconds = 60.0
# 默认 dns 模式不拦截直连 IP，必须使用 dns+nft。
mode = "dns+nft"

[docker]
network_mode = "bridge"
host_ip = "$PLATFORM_HOST"
no_new_privileges = true
pids_limit = 4096

[ingress]
mode = "direct"
OSB
  docker rm -f "${PROJECT}-opensandbox" >/dev/null 2>&1 || true
  docker run -d --name "${PROJECT}-opensandbox" -p "$PLATFORM_HOST:${E2E_OPENSANDBOX_PORT:-18090}:8090" \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$WORK/opensandbox.toml:/etc/opensandbox/config.toml:ro" \
    -e SANDBOX_CONFIG_PATH=/etc/opensandbox/config.toml opensandbox/server:release-1.1.1 >/dev/null
  for _ in $(seq 60); do curl -fsS "http://$PLATFORM_HOST:${E2E_OPENSANDBOX_PORT:-18090}/health" >/dev/null 2>&1 && break; sleep 2; done
  export OPENGENT_E2E_SANDBOX_ENDPOINT="http://$PLATFORM_HOST:${E2E_OPENSANDBOX_PORT:-18090}" OPENGENT_E2E_SANDBOX_KEY="$OSB_KEY"
fi

export OPENGENT_BASE_URL=http://localhost:${E2E_HTTP_PORT:-8080}

echo "==> prepare: tenants, project, member invitation, Runtime version, model provider, machine"
# docker compose cp 会将进度写入 stdout 破坏 tar 流，改用 docker cp。
ARGS=$(docker cp "$(compose ps -q server)":/var/lib/opengent/initial-admin-password - 2>/dev/null | tar -xO | \
  "$WORK/ogctl" e2e-m1a prepare --state "$STATE" --runtime-image "$IMAGE" ${E2E_RUNTIME_FEATURES:+--runtime-features "$E2E_RUNTIME_FEATURES"} --mailpit "http://localhost:${E2E_MAILPIT_PORT:-8025}" \
    --target-type "$(case "$TARGET" in (k8s) echo kubernetes ;; (opensandbox) echo sandbox ;; (ssh) echo ssh ;; (*) echo docker ;; esac)" \
    --sandbox-level "${E2E_SANDBOX_LEVEL:-standard}" ${E2E_POOL:+--pool} $([ -n "$IMAGE_BUILDS" ] && [ "$IMAGE_BUILDS" != pool ] && echo --tenant-builder))

sdk_contracts() {
  echo "==> SDK contract tests (TypeScript, Go, Python in parallel)"
  local ts_log="$WORK/sdk-ts.log" go_log="$WORK/sdk-go.log" py_log="$WORK/sdk-py.log"
  local ts_pid go_pid py_pid rc=0 sub_rc=0
  (OPENGENT_CONTRACT_STATE="$STATE" pnpm -C sdk/typescript contract) >"$ts_log" 2>&1 &
  ts_pid=$!
  (cd sdk/go && OPENGENT_CONTRACT_STATE="$STATE" go test -count=1 -run TestContract -v ./... | grep -E '^(=== RUN|--- |ok|FAIL|PASS)') >"$go_log" 2>&1 &
  go_pid=$!
  (cd sdk/python && OPENGENT_CONTRACT_STATE="$STATE" uv run --frozen --python 3.10 pytest -q tests/test_contract.py) >"$py_log" 2>&1 &
  py_pid=$!

  local names=("TypeScript" "Go" "Python")
  local pids=("$ts_pid" "$go_pid" "$py_pid")
  local logs=("$ts_log" "$go_log" "$py_log")
  local i
  for i in 0 1 2; do
    sub_rc=0
    wait "${pids[$i]}" || sub_rc=$?
    echo "==> SDK contract tests (${names[$i]})"
    cat "${logs[$i]}"
    if [ "$sub_rc" -ne 0 ] && [ "$rc" -eq 0 ]; then
      rc=$sub_rc
    fi
  done
  return "$rc"
}

if [ "${E2E_SDK_ONLY:-}" = 1 ]; then
  sdk_contracts
  exit 0
fi

if [ "$TARGET" = k8s ]; then
  echo "==> installing the Operator (mode A) into $E2E_KUBECONTEXT"
  kube get ns -l app.kubernetes.io/managed-by=opengent -o name | sort > "$WORK/ns-before"
  # 上次清理异步删命名空间，需等终止完成否则 helm --create-namespace 失败。
  kube wait --for=delete ns/opengent-system --timeout=300s >/dev/null 2>&1 || true
  for c in operator egress; do
    [ -n "${E2E_NO_BUILD:-}" ] || docker build -q -f deploy/docker/Dockerfile --target $c --build-arg GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" --build-arg GO_BINARIES="${GO_BINARIES:-go-build}" \
      -t "opengent-e2e/$c:$IMAGE_TAG" . >/dev/null
    if [ -n "${E2E_K8S_IMPORT:-}" ]; then
      docker save "opengent-e2e/$c:$IMAGE_TAG" | sh -c "$E2E_K8S_IMPORT" >/dev/null
    fi
  done
  # shellcheck disable=SC2086 # ARGS 是多个参数
  helm --kube-context "$E2E_KUBECONTEXT" upgrade --install opengent-operator deploy/helm/opengent-operator \
    --namespace opengent-system --create-namespace $ARGS --set-file registration.token="${STATE}.node-token" \
    --set image.registry=opengent-e2e --set-string image.tag="$IMAGE_TAG" --set image.pullPolicy=Never --set replicaCount=1 \
    --wait --timeout 5m >/dev/null
  rm -f "${STATE}.node-token"
  echo "==> waiting for the Operator to register"
  for _ in $(seq 60); do
    kube -n opengent-system get secret opengent-operator-identity >/dev/null 2>&1 && break
    sleep 2
  done
  kube -n opengent-system get secret opengent-operator-identity >/dev/null
  if [ "${E2E_M2:-}" = 1 ]; then
    "$WORK/ogctl" e2e-m1a target-ready --state "$STATE" --within 2m
  fi
elif [ "$TARGET" = ssh ]; then
  echo "==> connecting $E2E_SSH_HOST as an SSH machine (install script, --mode ssh)"
  arch=$(ssh "$E2E_SSH_HOST" uname -m)
  case "$arch" in x86_64) goarch=amd64 ;; aarch64) goarch=arm64 ;; *) echo "unsupported architecture $arch" >&2; exit 1 ;; esac
  if [ -n "${E2E_NODE_BINARY:-}" ]; then
    cp "$E2E_NODE_BINARY" "$WORK/opengent-node"
  else
    (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$goarch go build -trimpath -o "$WORK/opengent-node" ./cmd/node)
  fi
  # 复用控制连接并反向转发本地仓库（主机即本机时跳过转发）；启用镜像构建时一并转发 Gateway。
  if ssh "$E2E_SSH_HOST" "curl -fsS -m 5 http://127.0.0.1:${E2E_REGISTRY_PORT:-5000}/v2/ >/dev/null" 2>/dev/null; then
    ssh -M -S "$SSH_CTL" -fN "$E2E_SSH_HOST"
  else
    ssh -M -S "$SSH_CTL" -fN -o ExitOnForwardFailure=yes -R "${E2E_REGISTRY_PORT:-5000}:127.0.0.1:${E2E_REGISTRY_PORT:-5000}" \
      ${IMAGE_BUILDS:+-R "${E2E_HTTP_PORT:-8080}:127.0.0.1:${E2E_HTTP_PORT:-8080}"} "$E2E_SSH_HOST"
  fi
  scp -q -o ControlPath="$SSH_CTL" "$WORK/opengent-node" deploy/scripts/install-node.sh "$E2E_SSH_HOST":/tmp/
  scp -q -o ControlPath="$SSH_CTL" deploy/scripts/uninstall-node.sh "$E2E_SSH_HOST":/tmp/og-uninstall-node.sh
  scp -q -o ControlPath="$SSH_CTL" "${STATE}.node-token" "$E2E_SSH_HOST":/tmp/og-node-token
  rm -f "${STATE}.node-token"
  # shellcheck disable=SC2086 # ARGS 是多个参数
  ssh -S "$SSH_CTL" "$E2E_SSH_HOST" "chmod 600 /tmp/og-node-token && sudo bash /tmp/install-node.sh --mode ssh --binary /tmp/opengent-node ${ARGS% --token-stdin} --token-file /tmp/og-node-token; rc=\$?; rm -f /tmp/og-node-token; exit \$rc"
  "$WORK/ogctl" e2e-m1a target-ready --state "$STATE" --within 3m
  if [ "$IMAGE_BUILDS" = pool ]; then
    echo "==> connecting this host's Docker as the platform pool builder"
    BUILDER_ARGS=$("$WORK/ogctl" e2e-m1a pool-builder --state "$STATE")
    [ -n "${E2E_NO_BUILD:-}" ] || compose --profile node build -q node egress
    # shellcheck disable=SC2086 # BUILDER_ARGS 是多个参数
    cat "${STATE}.builder-token" | compose --profile node run -T --rm --no-deps node register --state-dir /var/lib/opengent-node $BUILDER_ARGS
    rm -f "${STATE}.builder-token"
    compose --profile node up -d node
    "$WORK/ogctl" e2e-m1a builder-ready --state "$STATE" --within 3m
  fi
elif [ "$TARGET" = docker ] && [ "${E2E_NODE_EXTERNAL:-}" = 1 ]; then
  # 外部节点注册参数与令牌以 0600 落盘。
  (umask 077; echo "$ARGS" > "${STATE}.node-args")
  echo "==> register the external node with: opengent-node register $ARGS --token-file ${STATE}.node-token"
  if [ "$REGISTRY_PULL_HOST" != 127.0.0.1 ]; then
    echo "==> the Runtime image is $IMAGE; a Docker-mode node needs \"insecure-registries\": [\"$REGISTRY_PULL_HOST:${E2E_REGISTRY_PORT:-5000}\"] in /etc/docker/daemon.json"
  fi
elif [ "$TARGET" = docker ]; then
  echo "==> registering this host as a Docker machine"
  if [ -z "${E2E_NO_BUILD:-}" ] && [ "${NODE_IMAGES_BUILT:-0}" != 1 ]; then
    compose --profile node build -q node egress
  fi
  # shellcheck disable=SC2086 # ARGS 是多个参数
  cat "${STATE}.node-token" | compose --profile node run -T --rm --no-deps node register --state-dir /var/lib/opengent-node $ARGS
  rm -f "${STATE}.node-token"
  compose --profile node up -d node
fi

# verify 依赖 T3 替身与 busybox；真实 Runtime 镜像跳过。
if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> verify: instance lifecycle, connect, gateway access, security matrix"
  "$WORK/ogctl" e2e-m1a verify --state "$STATE" --check-egress ${E2E_M1B:+--m1b}
fi

SDK_CONTRACTS_RAN=0
if [ -n "${E2E_M1B:-}" ] && [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
  if { [ "${CI:-}" = true ] || [ "${E2E_SDK:-}" = 1 ]; } \
    && [ "${E2E_M3:-}" != 1 ] && [ "${E2E_M5:-}" != 1 ] && [ "${E2E_MODEL_GATEWAY:-}" != 1 ] \
    && [ "${E2E_M2:-}" != 1 ] && [ -z "${E2E_ACCEPT:-}" ] && [ -z "${E2E_BENCH:-}" ]; then
    echo "==> Admin Web (Playwright) and SDK contract tests (parallel read-only suites)"
    SDK_CONTRACTS_RAN=1
    web_log="$WORK/admin-e2e-live.log"
    sdk_log="$WORK/sdk-contracts-all.log"
    (E2E_BASE_URL="$OPENGENT_BASE_URL" OPENGENT_E2E_STATE="$STATE" pnpm -C admin-web e2e:live) >"$web_log" 2>&1 &
    web_pid=$!
    (sdk_contracts) >"$sdk_log" 2>&1 &
    sdk_pid=$!
    web_rc=0
    sdk_rc=0
    wait "$web_pid" || web_rc=$?
    wait "$sdk_pid" || sdk_rc=$?
    echo "==> Admin Web against the live platform (Playwright)"
    cat "$web_log"
    cat "$sdk_log"
    if [ "$web_rc" -ne 0 ]; then exit "$web_rc"; fi
    if [ "$sdk_rc" -ne 0 ]; then exit "$sdk_rc"; fi
  else
    echo "==> Admin Web against the live platform (Playwright)"
    E2E_BASE_URL="$OPENGENT_BASE_URL" OPENGENT_E2E_STATE="$STATE" pnpm -C admin-web e2e:live
  fi
fi

if [ "${E2E_M3:-}" = 1 ]; then
  echo "==> member Web against the real Runtime (Playwright)"
  # 必须清空 E2E_MODEL_GATEWAY，避免 playwright.live.config.ts 改选需要 RESULT 文件的网关用例。
  E2E_BASE_URL="$OPENGENT_BASE_URL" E2E_STATE_FILE="$STATE" E2E_MODEL_GATEWAY= pnpm -C admin-web e2e:live
fi

if [ "${E2E_M5:-}" = 1 ]; then
  echo "==> M5 break-glass and connect credentials against the real Runtime"
  case ",${E2E_RUNTIME_FEATURES:-}," in *,trusted_issuer,*) M5_ASSERT=--expect-assertion ;; *) M5_ASSERT= ;; esac
  "$WORK/ogctl" e2e-m1a m5 --state "$STATE" $M5_ASSERT
fi

# 校验 /p/ 与 /m/（原生及跨协议）请求账本（仅查元数据），并确认明文未落库或写入日志。
if [ "${E2E_MODEL_GATEWAY:-}" = 1 ]; then
  echo "==> M6 L: real agent turns through /p/ (substitution) and /m/ (model gateway)"
  RESULT=$WORK/model-gateway.json
  E2E_MODEL_GATEWAY=1 E2E_M3= E2E_BASE_URL="$OPENGENT_BASE_URL" E2E_STATE_FILE="$STATE" E2E_MODEL_GATEWAY_RESULT="$RESULT" \
    pnpm -C admin-web e2e:live
  echo "==> M6 L: request ledger (llm_usage_events)"
  psql_e2e() { compose exec -T postgres psql -U opengent -d opengent -v ON_ERROR_STOP=1 -At "$@"; }
  r() { jq -r "$1" "$RESULT"; }
  vars=(-v "tenant=$(r .tenant)" -v "project=$(r .project)" -v "member=$(r .user)"
    -v "pi=$(r .p_instance)" -v "mi=$(r .m_instance)" -v "xi=$(r .x_instance)"
    -v "rg=$(r .route_group)" -v "gp=$(r .gateway_provider)"
    -v "p_path=$(r .p_protocol_path)" -v "p_client=$(r .p_client_protocol)"
    -v "m_client=$(r .m_client_protocol)" -v "x_client=$(r .x_client_protocol)")
  echo "    expected: /p/ protocol_path=$(r .p_protocol_path) client_protocol=$(r .p_client_protocol);" \
    "/m/ client_protocol=$(r .m_client_protocol) (native), $(r .x_client_protocol) (cross-protocol); route group protocol $(r .route_protocol)"
  psql_e2e "${vars[@]}" <<'SQL'
\pset footer off
SELECT CASE instance_id WHEN :'pi' THEN 'p' WHEN :'mi' THEN 'm' ELSE 'x' END AS turn, protocol_path, client_protocol,
       usage_status, status, status_code,
       count(*) AS n, bool_and(input_tokens > 0 AND output_tokens > 0) AS tokens,
       bool_and(route_group_id IS NOT DISTINCT FROM :'rg') AS rg_is_published,
       bool_and(route_group_id IS NULL) AS rg_null,
       bool_and(provider_id IS NOT DISTINCT FROM :'gp') AS gw_provider,
       bool_and(tenant_id = :'tenant' AND project_id = :'project' AND user_id = :'member' AND target_scope = 'tenant'
                AND caller_kind = 'instance') AS owner_ok,
       string_agg(DISTINCT requested_model, ',') IS NOT NULL AS has_model
  FROM llm_usage_events WHERE instance_id IN (:'pi', :'mi', :'xi')
 GROUP BY 1, 2, 3, 4, 5, 6 ORDER BY 1, 2, 3, 4, 5, 6;
SQL
  checks=$(psql_e2e "${vars[@]}" <<'SQL'
SELECT
  (SELECT count(*) FROM llm_usage_events WHERE instance_id = :'pi' AND protocol_path = :'p_path'
      AND client_protocol = :'p_client' AND usage_status = 'unknown'
      AND status = 'succeeded' AND route_group_id IS NULL AND input_tokens IS NULL
      AND tenant_id = :'tenant' AND project_id = :'project' AND user_id = :'member' AND target_scope = 'tenant') > 0,
  (SELECT count(*) FROM llm_usage_events WHERE instance_id = :'mi' AND protocol_path = 'model_gateway'
      AND client_protocol = :'m_client'
      AND usage_status = 'complete' AND status = 'succeeded' AND route_group_id = :'rg' AND revision_id IS NOT NULL
      AND provider_id = :'gp' AND account_id IS NOT NULL AND input_tokens > 0 AND output_tokens > 0
      AND tenant_id = :'tenant' AND project_id = :'project' AND user_id = :'member' AND target_scope = 'tenant') > 0,
  (SELECT count(*) FROM llm_usage_events WHERE instance_id = :'xi' AND protocol_path = 'model_gateway'
      AND client_protocol = :'x_client'
      AND usage_status = 'complete' AND status = 'succeeded' AND route_group_id = :'rg' AND revision_id IS NOT NULL
      AND provider_id = :'gp' AND account_id IS NOT NULL AND input_tokens > 0 AND output_tokens > 0
      AND tenant_id = :'tenant' AND project_id = :'project' AND user_id = :'member' AND target_scope = 'tenant') > 0,
  (SELECT count(*) FROM llm_usage_events WHERE instance_id IN (:'mi', :'xi') AND protocol_path <> 'model_gateway') = 0;
SQL
)
  echo "    /p/ row ok | /m/ native row ok | /m/ cross-protocol row ok | no /p/ rows on the gateway instances: $checks"
  [ "$checks" = "t|t|t|t" ] || { echo "ledger checks failed" >&2; exit 1; }
  # 校验提示词与回答标记未落库或写入日志。
  compose exec -T postgres pg_dump -U opengent -d opengent --data-only > "$WORK/db.sql"
  compose exec -T postgres pg_dump -U opengent -d opengent --data-only -t 'llm_usage_*' > "$WORK/llm.sql"
  compose logs --no-color server gateway > "$WORK/logs.txt" 2>&1
  leaks=0
  for tag in $(jq -r '(.p_tags + .m_tags + .x_tags)[]' "$RESULT"); do
    half=${tag:0:$(( ${#tag} / 2 ))}; rest=${tag:$(( ${#tag} / 2 ))}
    for f in llm.sql db.sql logs.txt; do
      n=$(grep -c -F -e "$tag" -e "$half" -e "$rest" "$WORK/$f" || true)
      leaks=$((leaks + n))
    done
  done
  echo "    prompt / reply markers in llm_usage_* tables, the whole database dump and server / gateway logs: $leaks"
  [ "$leaks" = 0 ] || { echo "prompt or reply text reached the database or logs" >&2; exit 1; }
  rm -f "$WORK/db.sql" "$WORK/llm.sql" "$WORK/logs.txt"
fi

if [ "${E2E_M2:-}" = 1 ] && [ "$TARGET" = ssh ]; then
  echo "==> M2: egress negative cases, snapshot / rebuild round trip, hibernate and wake on an SSH instance"
  "$WORK/ogctl" e2e-m1a m2 --state "$STATE" --exec systemd --exec-host "$E2E_SSH_HOST"
elif [ "${E2E_M2:-}" = 1 ] && [ "$TARGET" = opensandbox ]; then
  echo "==> M2: egress negative cases, snapshot / rebuild round trip, hibernate and wake on an OpenSandbox instance"
  "$WORK/ogctl" e2e-m1a m2 --state "$STATE" --exec "${E2E_OPENSANDBOX_EXEC:-opensandbox}" ${E2E_KUBECONTEXT:+--kube-context "$E2E_KUBECONTEXT"}
elif [ "${E2E_M2:-}" = 1 ]; then
  echo "==> M2: egress negative cases, snapshot / rebuild round trip, hibernate and wake on a K8s instance"
  "$WORK/ogctl" e2e-m1a m2 --state "$STATE" --exec k8s --kube-context "$E2E_KUBECONTEXT"
  echo "==> M2: tunnel outage under 5 minutes realigns without duplicates (mode A)"
  "$WORK/ogctl" e2e-m1a k8s-tunnel-outage --state "$STATE" --kube-context "$E2E_KUBECONTEXT" --deployment opengent-operator

  echo "==> M2 mode B: removing the Operator and connecting the same cluster through the API"
  helm --kube-context "$E2E_KUBECONTEXT" uninstall opengent-operator -n opengent-system --wait >/dev/null
  kube delete ns opengent-system --timeout=300s >/dev/null
  TARGET_B=$("$WORK/ogctl" e2e-m1a k8s-api-target --state "$STATE" --rbac-out "$WORK/rbac.yaml")
  kube apply -f "$WORK/rbac.yaml" >/dev/null
  for _ in $(seq 60); do
    [ -n "$(kube -n opengent-system get secret opengent-platform-token -o jsonpath='{.data.token}' 2>/dev/null)" ] && break
    sleep 2
  done
  (umask 077
   kube -n opengent-system get secret opengent-platform-token -o jsonpath='{.data.token}' | base64 -d > "$WORK/k8s-token"
   kube -n opengent-system get secret opengent-platform-token -o jsonpath='{.data.ca\.crt}' | base64 -d > "$WORK/k8s-ca")
  "$WORK/ogctl" e2e-m1a k8s-api-credential --state "$STATE" --target "$TARGET_B" --token-file "$WORK/k8s-token" --ca-file "$WORK/k8s-ca" \
    --api-server "${E2E_K8S_API_SERVER:-$(kube config view --minify -o jsonpath='{.clusters[0].cluster.server}')}"
  rm -f "$WORK/k8s-token"
  "$WORK/ogctl" e2e-m1a m2 --state "$STATE" --exec k8s --kube-context "$E2E_KUBECONTEXT" --target "$TARGET_B"
  echo "==> M2: tunnel outage (mode B) and token revocation"
  "$WORK/ogctl" e2e-m1a k8s-tunnel-outage --state "$STATE" --kube-context "$E2E_KUBECONTEXT" --deployment opengent-tunnel --target "$TARGET_B"
  "$WORK/ogctl" e2e-m1a k8s-api-revoke --state "$STATE" --kube-context "$E2E_KUBECONTEXT" --target "$TARGET_B" --rbac-out "$WORK/rbac.yaml" \
    --api-server "${E2E_K8S_API_SERVER:-$(kube config view --minify -o jsonpath='{.clusters[0].cluster.server}')}"
fi

if [ -n "${E2E_ACCEPT:-}" ]; then
  echo "==> accept: egress from an instance on the real Runtime image"
  "$WORK/ogctl" e2e-m1a accept --state "$STATE"
fi

if [ -n "${E2E_BENCH:-}" ]; then
  echo "==> bench: hibernate / wake latency ($E2E_BENCH samples per trigger)"
  "$WORK/ogctl" e2e-m1a bench --state "$STATE" --samples "$E2E_BENCH" --path "${E2E_BENCH_PATH:-/api/ping}" \
    ${E2E_BENCH_JSON:+--json "$E2E_BENCH_JSON"}
fi

if [ "${SDK_CONTRACTS_RAN:-0}" != 1 ] && { [ "${CI:-}" = true ] || [ "${E2E_SDK:-}" = 1 ]; }; then
  sdk_contracts
fi
