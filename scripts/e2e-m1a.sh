#!/usr/bin/env bash
# M1a 端到端流程（任务 E2）：以 Compose 启动平台，把本机注册为 Docker 机器，按完成标准执行
# "超级管理员建租户 → 租户管理员建项目、接入机器、邀请成员 → 成员创建实例并经 Gateway 访问"，并检查安全矩阵。
# Runtime 使用 deploy/e2e/runtime-test.Dockerfile（T3 替身）；真实 T3 与模型的验收见 docs/runtime/ops-deploy-compose.md。
#
# 用法：make e2e-m1a            （E2E_KEEP=1 保留环境）
#       make e2e-m1b            （E2E_M1B=1：增加 M1b 检查——Admin Web、作用域、出站规则与审批、伪造 SNI / Host、休眠唤醒，
#                                 以及对真实环境运行的 Admin Web Playwright 用例 admin-web/e2e-live）
#       make e2e-m3             （E2E_M3=1：真实 Runtime + T3_ARTIFACT 的成员 Web 用例）
# 默认使用独立的 Compose 项目 opengent-e2e 与临时 .env，不影响 make dev 的数据。
# 可选：
#   E2E_HTTP_PORT=18080           Gateway 端口（本机 8080 被占用时）
#   E2E_REGISTRY_PORT=15000       本地镜像仓库端口（macOS 的 AirPlay 接收器占用 5000 时）
#   E2E_RUNTIME_IMAGE=REF         使用已构建的 Runtime 镜像（例如 make runtime-image 的真实 T3 镜像）代替 T3 替身；
#                                 此时跳过依赖替身的 verify，可运行 M3、E2E_ACCEPT 或 E2E_BENCH
#   E2E_M5=1                      需要真实 E2E_RUNTIME_IMAGE：成员与受控访问的连接凭据在 T3 上兑换、受控访问只读与吊销断开（M5 B4 / R9）
#   E2E_MODEL_GATEWAY=1           需要真实 E2E_RUNTIME_IMAGE 与 E2E_MODEL_PROVIDERS：部署开启 model_gateway.enabled，成员 Web 中先经凭据代换
#                                 （/p/）完成一个真实回合，再由租户管理员用同一供应商配置建自有连接、API Key 账户、模型目录与路由组并发布、
#                                 开启租户策略 instance_model_gateway，新实例中原生协议的 Agent 与经协议转换的另一个 Agent 各一个回合经模型网关
#                                 （/m/，在模型选择器中按 Provider 实例显式选择）；随后在 PostgreSQL 中检查
#                                 llm_usage_events 两条路径的记录，并确认提示词与回答的标记不出现在数据库与 server / gateway 日志中（M6 L）
#                                 Docker 目标的注册服务与凭据代换端点发布在宿主机默认网桥的网关地址上（设置 E2E_RUNTIME_IMAGE 时总是如此）；
#                                 与 E2E_NODE_EXTERNAL 一起使用时必须设置 E2E_K8S_PLATFORM_HOST
#   E2E_RUNTIME_FEATURES=LIST     登记 Runtime 时声明的能力（逗号分隔），例如 trusted_issuer（M5 R9）
#   E2E_OGCTL=PATH                使用预先编译的 ogctl（主机上没有 Go 时）
#   E2E_ACCEPT=1                  与 E2E_RUNTIME_IMAGE 一起使用：测试主机验收（M1b E2），在真实镜像的实例中检查出站
#   E2E_DESKTOP_ROOT=PATH         与 E2E_M3 一起使用：t3code 检出目录（已以 OPENGENT_REMOTE=1 构建 apps/server 与 apps/desktop），
#                                 增加桌面端（Electron）用例 member-desktop.spec.ts，并让平台放行 t3code-dev://app
#   E2E_DESKTOP_LOCAL_MODELS=1    桌面端本地模式使用平台模型（D-098）的验收：把虚拟 Key 的实例外推理入口
#                                 （model_gateway.public_url）发布在回环地址上，并以 development 模式启动平台——入口是明文 HTTP
#                                 （生产模式要求 https，主机不能与平台主机相同；真实部署在入口前终止 TLS）。
#                                 E2E_MODEL_PUBLIC_URL 覆盖入口地址（默认 http://127.0.0.1:<Gateway 端口>）
#   E2E_STATE_FILE=PATH           状态文件（含测试账号密码，0600）写到这里并保留，供之后对同一环境运行 admin-web e2e:live
#   E2E_TARGET=k8s                机器改为 Kubernetes 集群（M2 K3）：在 E2E_KUBECONTEXT 指定的一次性集群中以本地构建的镜像安装
#                                 Operator Chart（模式 A），实例规格改为只允许 Kubernetes；集群需能直接访问 Compose 网络中的容器
#                                 地址（OrbStack Kubernetes 满足）。与 E2E_M3 一起运行成员 Web 用例
#   E2E_K8S_IMPORT=CMD            与 E2E_TARGET=k8s 一起使用：集群不共用本机 Docker 的镜像（如 K3s 的 containerd）时，
#                                 用该命令从标准输入导入 docker save 的镜像，例如 "k3s ctr images import -"
#   E2E_K8S_PLATFORM_HOST=ADDR    与 E2E_TARGET=k8s 一起使用：集群不能直接访问 Compose 容器地址时（Linux 上 Docker 拦截转发），
#                                 把隧道端口发布在该宿主机地址（例如 K3s 的 cni0 网关 10.42.0.1）并作为平台公开地址
#   E2E_M2=1                      与 E2E_TARGET=k8s、E2E_M3 一起使用（make e2e-m2）：启用对象存储，成员 Web 用例之后在 K8s 实例上
#                                 检查出站负向用例、快照 / 重建往返与休眠唤醒（ogctl e2e-m1a m2）；随后卸载 Operator，把同一集群
#                                 以 API 直连（模式 B）接入，对模式 B 的实例再检查一遍
#   E2E_TARGET=opensandbox        机器改为本机启动的 OpenSandbox（Docker 后端，M2 E1）：实例规格只允许 sandbox；与 E2E_M3 一起运行
#                                 成员 Web 用例，与 E2E_M2 一起在沙箱实例上检查出站负向用例、快照 / 重建往返与休眠唤醒；需要 Linux
#                                 （沙箱经默认网桥的网关访问平台）。E2E_OPENSANDBOX_ENDPOINT + E2E_OPENSANDBOX_KEY_FILE 改用已部署的
#                                 OpenSandbox（例如 K3s 上的 Kubernetes 后端，同时设置 E2E_K8S_PLATFORM_HOST 与 E2E_OPENSANDBOX_EXEC=opensandbox-k8s）
#   E2E_TARGET=ssh                机器改为 SSH 主机（M4，D-065）：E2E_SSH_HOST（user@host，免密 sudo）上用安装脚本以 ssh 模式接入，
#                                 平台地址用 E2E_K8S_PLATFORM_HOST（主机能访问的本机地址），本地镜像仓库经 ssh 反向转发给主机；
#                                 与 E2E_M3 一起运行成员 Web 用例，与 E2E_M2 一起运行 M2 检查（ogctl m2 --exec systemd）；
#                                 不保留环境时以 uninstall-node.sh --purge 清理主机
#   E2E_NODE_EXTERNAL=1           与 E2E_TARGET=docker 一起使用：不在本机注册 Node Agent，把注册参数与令牌留在状态文件旁边
#                                 （<state>.node-args / .node-token），由外部节点注册（例如虚拟机中的 ssh 模式）。同时设置
#                                 E2E_K8S_PLATFORM_HOST 时，本地镜像仓库也发布在该地址上（回环地址保留），Runtime 按
#                                 <该地址>:<仓库端口> 登记；Docker 模式的外部节点要把它配置为 insecure registry
#   E2E_OBJECTSTORE=1             启用本地对象存储（E2E_M2 自动启用）：快照与重建，例如 Docker 目标上的重建用例
#   E2E_IMAGE_BUILDS=1            Docker 目标（本机节点）：启用平台内置镜像仓库（profile images，镜像引用中的仓库地址为
#                                 localhost:<Gateway 端口>，Docker 把回环地址上的仓库视为 insecure，守护进程不需要额外配置）与
#                                 自定义镜像构建服务；接入后超级管理员把机器设为 build_enabled，本机 Node Agent 兼作本租户的构建机
#                                 （allow_tenant_builders，同一主机只能运行一套 Node Agent）。构建容器默认要求 gVisor（主机 Docker
#                                 注册了 runsc）；E2E_IMAGE_BUILDS=runc 关闭 require_sandboxed_builders，构建以 runc 运行
#                                 E2E_IMAGE_BUILDS=pool 与 E2E_TARGET=ssh 一起使用：本机 Docker 接入平台资源池并设为构建机（role=builder，
#                                 不参与实例调度），实例在 SSH 主机上，平台仓库经 ssh 反向转发给主机（独立构建机的验收）
#   E2E_K8S_API_SERVER=URL        与 E2E_M2 一起使用：控制面（Compose 容器中）访问集群 API Server 的 https 地址，默认取 kubeconfig
#   E2E_POOL=1                    机器接入平台资源池（超级管理员）并分配给 e2e 租户；实例强制 gVisor，Docker 需要主机上的 runsc（M6 R）
#   E2E_SANDBOX_LEVEL=gvisor      实例规格的沙箱等级：K8s 需要 handler 为 runsc 的 RuntimeClass（M2 N2）；Docker 需要主机上的 runsc（M5 G）
#   E2E_NO_BUILD=1                不构建平台镜像，使用已存在的 opengent/{server,gateway}:<E2E_IMAGE_TAG> 与
#                                 opengent-e2e/{operator,egress}:<E2E_IMAGE_TAG>（例如在别处构建后 docker load 到测试机）
#   E2E_ENROLL_PORT / E2E_HUB_PORT / E2E_CREDENTIAL_PORT / E2E_MAILPIT_PORT / E2E_SUBNET_PREFIX / E2E_IMAGE_TAG
#                                 与本机另一套平台（make dev）同时运行时改用的端口、Compose 网段前三段与本地镜像标签
#   E2E_KEEP_INSTANCES=1          Docker 目标：结束时保留本次运行（Node Agent 作用域标签 opengent.scope=<Compose 项目>）的实例容器、卷、
#                                 网络、opengent-egress 代理与策略卷以及宿主机 nftables 表 inet opengent，供排障（默认删除；E2E_KEEP=1 时也保留）。
#                                 没有作用域标签的共用资源（opengent-egress-out 网络、非本项目的策略卷）开始时已存在就不删除
#   E2E_SDK=1                     最后运行三种 SDK 的契约测试（sdk/testdata/contract.json，需要 Go、pnpm 与 uv；CI 中总是运行）
#   E2E_SDK_ONLY=1                只准备租户与账号后运行 SDK 契约测试，不接入机器、不创建实例（make sdk-contract）
#   E2E_BENCH=N                   验证后测量休眠 / 唤醒耗时，每种触发方式 N 次（M1b L5）；
#                                 E2E_BENCH_PATH 为经 Gateway 探测的路径，E2E_BENCH_JSON 保存结果
set -euo pipefail
cd "$(dirname "$0")/.."

# M3 不允许静默退回 T3 替身或不带用户 Web 的 Gateway。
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
# 实例访问平台（注册服务、Tunnel Hub、凭据代换端点）用的宿主机地址：K8s 集群访问不到 Compose 容器地址时由
# E2E_K8S_PLATFORM_HOST 指定；OpenSandbox 的沙箱在默认网桥上，用该网桥的网关地址。
PLATFORM_HOST=${E2E_K8S_PLATFORM_HOST:-}
if [ "$TARGET" = opensandbox ] && [ -z "$PLATFORM_HOST" ]; then
  PLATFORM_HOST=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
fi
if [ "${E2E_M2:-}" = 1 ] && [ "$TARGET" = docker ]; then
  echo "E2E_M2 requires E2E_TARGET=k8s, ssh or opensandbox." >&2
  exit 1
fi
# 真实 Runtime 的实例经出站代理访问平台：先在注册服务（server 8443）兑换实例证书，再经凭据代换端点（Gateway 8446，D-057）
# 调用模型（/p/ 与 /m/ 都经它）。Docker 机器的出站代理在自己的网桥上，访问不到 Compose 网络与宿主机回环（回环会被代理以
# 403 拒绝 CONNECT），两个端口都发布在宿主机默认网桥的网关地址上（同对象存储），平台对实例隐式放行这两个公开地址；Node Agent
# 在宿主机网络中，同样经这个地址注册。外部节点（E2E_NODE_EXTERNAL）访问不到这个地址。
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
# 节点拉取 Runtime 镜像用的仓库地址：默认是回环地址（Node Agent 在本机宿主机网络中，SSH 目标经 ssh 反向转发）。外部节点
# （E2E_NODE_EXTERNAL）访问不到本机回环，有平台地址时仓库另外发布在该地址上，并按它登记 Runtime；推送仍经 localhost。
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
# SSH 目标的控制连接（含反向转发）：保留环境时放在状态文件旁边，脚本退出后仍可用。
SSH_CTL=$WORK/ssh-ctl
if [ "${E2E_KEEP:-}" = 1 ]; then SSH_CTL="${STATE}.ssh-ctl"; fi
COMPOSE_FILES=(-f deploy/compose/docker-compose.yml)
if [ "$REGISTRY_PULL_HOST" != 127.0.0.1 ]; then
  # 叠加的 Compose 文件只增加一个端口发布（Compose 合并 ports 列表），不改主文件的默认值。
  printf 'services:\n  registry:\n    ports:\n      - "%s:%s:5000"\n' "$REGISTRY_PULL_HOST" "${E2E_REGISTRY_PORT:-5000}" > "$WORK/registry-external.yml"
  COMPOSE_FILES+=(-f "$WORK/registry-external.yml")
fi
PROFILES=(--profile node --profile objectstore)
if [ -n "$IMAGE_BUILDS" ]; then
  # 构建服务的部署开关不在 Compose 文件的环境变量中（单租户部署才需要），叠加文件只给控制面加上这两项。
  # 资源池构建机（pool）不需要 allow_tenant_builders。
  printf 'services:\n  server:\n    environment:\n      OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS: "%s"\n      OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS: "%s"\n' \
    "$([ "$IMAGE_BUILDS" = pool ] && echo false || echo true)" "$([ "$IMAGE_BUILDS" = runc ] && echo false || echo true)" > "$WORK/image-builds.yml"
  COMPOSE_FILES+=(-f "$WORK/image-builds.yml")
  PROFILES+=(--profile images)
fi
compose() { docker compose -p "$PROJECT" "${COMPOSE_FILES[@]}" --env-file "$ENV_FILE" "$@"; }

# egress_diagnostics 输出出站隔离的排障信息：Docker 版本、代理容器状态与日志，以及实例绕过内嵌 DNS 直接查询代理的结果。
egress_diagnostics() {
  echo "--- docker $(docker version --format '{{.Server.Version}}')"
  docker ps -a --format '{{.Names}} {{.Status}}' | grep -E '^og-' || true
  docker logs --tail 40 opengent-egress 2>&1 || true
  docker run --rm --network host --cap-add NET_ADMIN --entrypoint nft "opengent/node:$IMAGE_TAG" list table inet opengent 2>&1 || true
  docker inspect opengent-egress --format '{{json .NetworkSettings.Networks}}' 2>&1 || true
  for c in $(docker ps -q --filter label=opengent.managed=true); do
    echo "--- instance $c: $(docker inspect "$c" --format '{{json .HostConfig.DNS}}')"
    docker exec "$c" sh -c 'p=${OPENGENT_EGRESS_PROXY#http://}; nslookup github.com "${p%:*}"' 2>&1 || true
  done
}

# 清理只删除本次运行拥有的资源：带本次作用域标签（opengent.scope=<Compose 项目>、Compose 的 com.docker.compose.project）的，
# 或开始时不存在、由本次运行创建的。没有作用域标签的共用名称（代理外网网络 opengent-egress-out、nftables 表 inet opengent）
# 在开始时已存在就不删除——它们可能属于主机上的其他部署或用户自己。开始时的状态在设置 trap 之前记录（见下）。
EGRESS_OUT_NET=opengent-egress-out
EGRESS_VOLUME=${PROJECT}-egress

# nft_table_state 输出宿主机上 nftables 表 inet opengent 的状态：present / absent；本地没有 Node Agent 镜像（尚未构建）或
# 无法查询时为 unknown（不为查询而拉取或构建镜像）。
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

# clean_scoped_docker 删除本次运行的 Node Agent 创建的 Docker 资源：Node Agent 以 OPENGENT_NODE_SCOPE=<Compose 项目> 运行，
# 实例容器、卷、实例网络与 opengent-egress 代理都带 opengent.scope 标签，其他项目（例如 make dev）的资源不受影响。
clean_scoped_docker() {
  local scope="label=opengent.scope=$PROJECT"
  docker ps -aq --filter label=opengent.managed=true --filter "$scope" | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker network ls -q --filter label=opengent.managed=true --filter "$scope" | xargs -r docker network rm >/dev/null 2>&1 || true
  docker volume ls -q --filter label=opengent.managed=true --filter "$scope" | xargs -r docker volume rm >/dev/null 2>&1 || true
  clean_egress_out_network
}

# clean_egress_out_network 删除代理的外网网络 opengent-egress-out。Node Agent 创建它时不带作用域标签（同一主机上的部署共用
# 这个名称），所以只在它是本次运行创建的（开始时不存在）、带 OpenGent 出站标签、且没有任何容器（包括已停止的）接入时删除；
# 开始时已存在的一律保留（例如用户自己的网络或另一个部署的代理网络）。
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

# clean_egress_volume 删除出站策略卷 <项目>-egress：只在它带本 Compose 项目的标签，或开始时不存在（本次创建）时删除。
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

# clean_host_firewall 删除 Node Agent 安装的宿主机 nftables 表 inet opengent。表不带作用域，默认拒绝覆盖主机上全部托管网络：
# 与 Node Agent 自己的规则相同，只在主机上已经没有任何托管的路由实例网络（og-ins_*-net，任何作用域）时删除，否则保留，
# 即使表是本次运行创建的（删除会撤掉其他部署实例的默认拒绝）。日志说明表在开始时是否已存在以及保留 / 删除的原因。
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

# clean_scan_db_volumes 删除本次运行中构建机创建的漏洞库卷（opengent-trivy-*，带 opengent.trivy_db 标签，但不带作用域标签）：
# 只删除开始时不存在的（E2E_IMAGE_BUILDS）。
clean_scan_db_volumes() {
  local v
  for v in $(docker volume ls -q --filter label=opengent.trivy_db); do
    case " $SCAN_DB_VOLUMES_PREEXISTING " in *" $v "*) continue ;; esac
    docker volume rm "$v" >/dev/null 2>&1 || echo "could not remove volume $v (still in use?)" >&2
  done
}

cleanup() {
  status=$?
  # 外部节点（E2E_NODE_EXTERNAL）还要用这个令牌注册：保留环境时不删除。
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
    # 只删除本次运行新建的实例命名空间。
    kube get ns -l app.kubernetes.io/managed-by=opengent -o name 2>/dev/null | sort > "$WORK/ns-after" || true
    comm -13 "$WORK/ns-before" "$WORK/ns-after" 2>/dev/null | xargs -r kubectl --context "$E2E_KUBECONTEXT" delete --wait=false >/dev/null 2>&1 || true
    helm --kube-context "$E2E_KUBECONTEXT" uninstall opengent-operator -n opengent-system >/dev/null 2>&1 || true
    # 模式 B（E2E_M2）：管理员执行过的 RBAC 清单含集群级对象。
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
      # 平台删除实例时已删除沙箱；残留的沙箱容器由 OpenSandbox 创建，名称以 sandbox- 开头。
      docker rm -f "${PROJECT}-opensandbox" >/dev/null 2>&1 || true
    fi
    if { [ "$TARGET" = docker ] || [ "$IMAGE_BUILDS" = pool ]; } && [ "${E2E_KEEP_INSTANCES:-}" != 1 ]; then
      # 先停 Node Agent，避免它在清理过程中重建代理或实例。
      compose --profile node stop node >/dev/null 2>&1 || true
      clean_scoped_docker
    fi
    compose "${PROFILES[@]}" down -v >/dev/null 2>&1 || true
    if { [ "$TARGET" = docker ] || [ "$IMAGE_BUILDS" = pool ]; } && [ "${E2E_KEEP_INSTANCES:-}" != 1 ]; then
      # 策略卷在代理删除之后才能删除（compose down -v 时可能仍被占用）。
      clean_egress_volume
      clean_host_firewall
      [ -z "$IMAGE_BUILDS" ] || clean_scan_db_volumes
    fi
    # 失败时实例可能残留。只在 CI 或显式同意时清理本机全部 OpenGent 实例（不分作用域），避免误删 make dev 环境中的实例；
    # 即使这样也只删除带 opengent.managed 标签的资源，不按名称删除用户自己的容器、网络与卷。
    if [ "${CI:-}" = true ] || [ "${E2E_CLEAN_INSTANCES:-}" = 1 ]; then
      docker ps -aq --filter label=opengent.managed=true | xargs -r docker rm -f >/dev/null 2>&1 || true
      docker volume ls -q --filter label=opengent.managed=true | grep '^og-ins_' | xargs -r docker volume rm >/dev/null 2>&1 || true
      docker network ls --filter label=opengent.managed=true --format '{{.Name}}' | grep -E '^(og-(tnt_|ins_.*-net$)|opengent-egress-out$)' | xargs -r docker network rm >/dev/null 2>&1 || true
      clean_egress_volume
      # Node Agent 安装的宿主机侧防火墙表（此时主机上已没有托管实例网络）。
      clean_host_firewall
    fi
  fi
  rm -rf "$WORK"
  exit $status
}
# 开始时的共用资源状态（清理只删除本次运行创建的，见 clean_egress_out_network 等）。必须在启动 Compose 与 Node Agent 之前记录。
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
    # 集群内的 Operator 与出站代理直接访问 Compose 网络中的 server / gateway（容器端口）。
    echo "OPENGENT_ENROLL_PUBLIC_ADDR=$SUBNET_PREFIX.10:8443"
    echo "OPENGENT_HUB_PUBLIC_ADDR=$SUBNET_PREFIX.11:8444"
    # 模型凭据默认经 Gateway 代换（D-057），实例经出站代理访问代换端点。
    echo "OPENGENT_CREDENTIAL_PUBLIC_ADDR=$SUBNET_PREFIX.11:8446"
  else
    echo "OPENGENT_HUB_PUBLIC_ADDR=127.0.0.1:${E2E_HUB_PORT:-8444}"
    if [ -n "$CREDENTIAL_HOST" ]; then
      # 真实 Runtime 的实例经出站代理兑换实例证书、经代换端点调用模型（见上）；T3 替身的检查不调用模型，保持直接注入。
      echo "OPENGENT_ENROLL_PUBLIC_ADDR=$CREDENTIAL_HOST:${E2E_ENROLL_PORT:-8443}"
      echo "OPENGENT_ENROLL_BIND=$CREDENTIAL_HOST"
      echo "OPENGENT_CREDENTIAL_PUBLIC_ADDR=$CREDENTIAL_HOST:${E2E_CREDENTIAL_PORT:-8446}"
      echo "OPENGENT_CREDENTIAL_BIND=$CREDENTIAL_HOST"
    else
      echo "OPENGENT_ENROLL_PUBLIC_ADDR=127.0.0.1:${E2E_ENROLL_PORT:-8443}"
    fi
  fi
  # Docker 目标的 Node Agent 只接管本项目的实例网络与出站代理（opengent.scope），结束时按这个标签清理（clean_scoped_docker）。
  echo "OPENGENT_NODE_SCOPE=$PROJECT"
  if [ "${E2E_M2:-}" = 1 ] || [ "${E2E_OBJECTSTORE:-}" = 1 ]; then
    # 快照经预签名 URL 在实例中直接上传 / 下载：对象存储使用 Compose 网络中的固定地址（K8s 集群可直接访问）。
    if [ -n "$PLATFORM_HOST" ]; then
      # 实例访问不到 Compose 容器地址时（同上），对象存储也发布在该宿主机地址上。
      echo "OPENGENT_OBJECTSTORE__ENDPOINT=$PLATFORM_HOST:${E2E_OBJECTSTORE_PORT:-9100}"
      echo "OPENGENT_OBJECTSTORE_BIND=$PLATFORM_HOST"
    elif [ "$TARGET" = docker ]; then
      # Docker 机器的出站代理在自己的网桥上，访问不到 Compose 网络；对象存储发布在宿主机默认网桥的网关地址上。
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
    # 模式 B 的集群内组件使用本地构建的镜像（集群共用本机 Docker 的镜像，或经 E2E_K8S_IMPORT 导入）。
    echo "OPENGENT_K8S_OPERATOR_IMAGE=opengent-e2e/operator:$IMAGE_TAG"
    echo "OPENGENT_K8S_EGRESS_IMAGE=opengent-e2e/egress:$IMAGE_TAG"
  fi
  if [ -n "$IMAGE_BUILDS" ]; then
    # 平台内置仓库经 Gateway 的 /v2/ 提供；镜像引用用回环地址，Node Agent（宿主机网络）推送、Docker 拉取都走 HTTP，
    # Docker 默认把 127.0.0.0/8 上的仓库视为 insecure，不需要改守护进程配置。令牌 realm 是 OPENGENT_PUBLIC_URL（同一主机）。
    echo "OPENGENT_REGISTRY_ENABLED=true"
    echo "OPENGENT_REGISTRY_HOST=localhost:${E2E_HTTP_PORT:-8080}"
    echo "OPENGENT_IMAGE_BUILD_ENABLED=true"
  fi
  echo "GOPROXY=${GOPROXY:-https://proxy.golang.org,direct}"
  if [ "${E2E_MODEL_GATEWAY:-}" = 1 ]; then
    echo "OPENGENT_MODEL_GATEWAY__ENABLED=true"
  fi
  # 成员在本地模式中"使用 OpenGent 模型"（D-098）时，客户端经 model_gateway.public_url 调用模型：e2e 环境把这个
  # 入口发布在回环地址（明文 HTTP）上，因此改用 development 模式启动平台（见文件头的 E2E_DESKTOP_LOCAL_MODELS）。
  # 两行都追加在 .env.example 之后：compose 的 env 文件同名的取值以最后一个为准（OPENGENT_MODE 也因此在里面改成 development）。
  if [ "${E2E_DESKTOP_LOCAL_MODELS:-}" = 1 ]; then
    echo "OPENGENT_MODE=development"
    echo "OPENGENT_MODEL_GATEWAY__PUBLIC_URL=${E2E_MODEL_PUBLIC_URL:-http://127.0.0.1:${E2E_HTTP_PORT:-8080}}"
  fi
  if [ -n "${E2E_HTTP_PORT:-}" ]; then
    echo "OPENGENT_HTTP_PORT=$E2E_HTTP_PORT"
    echo "OPENGENT_ENV_PORT=$E2E_HTTP_PORT"
    echo "OPENGENT_PUBLIC_URL=http://localhost:$E2E_HTTP_PORT"
  fi
  # M3 桌面端用例以开发模式运行桌面端（来源 t3code-dev://app），平台需要放行该来源。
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
compose up -d "$BUILD_FLAG" --wait postgres mailpit registry server gateway
if [ -n "$IMAGE_BUILDS" ]; then
  echo "==> starting the platform registry (custom image builds)"
  # 控制面首次启动时才生成令牌签名证书，仓库在此之前会重启几次。
  compose --profile images up -d --wait image-registry
fi

if [ -n "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> pushing the Runtime image $E2E_RUNTIME_IMAGE to the local registry"
  docker tag "$E2E_RUNTIME_IMAGE" $REGISTRY/opengent/runtime-e2e:latest
else
  echo "==> building the e2e Runtime image and pushing it to the local registry"
  if [ "${GO_BINARIES:-}" = go-prebuilt ]; then
    # 与平台镜像相同：在本机按 Docker 的架构编译后打包，复用本机 Go 构建缓存（deploy/e2e/runtime-test.Dockerfile）。
    rt_arch=$(docker version -f '{{.Server.Arch}}')
    (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$rt_arch go build -o ../.build/images/runtime-test/ ./cmd/og-init ./cmd/runtime-agent \
      && CGO_ENABLED=0 GOOS=linux GOARCH=$rt_arch go build -o ../.build/images/runtime-test/t3 ./test/testdata/faket3)
  fi
  docker build -q -f deploy/e2e/runtime-test.Dockerfile --build-arg GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" \
    --build-arg GO_BINARIES="${GO_BINARIES:-go-build}" -t opengent/runtime-e2e:local . >/dev/null
  docker tag opengent/runtime-e2e:local $REGISTRY/opengent/runtime-e2e:latest
fi
docker push -q $REGISTRY/opengent/runtime-e2e:latest >/dev/null
IMAGE=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' $REGISTRY/opengent/runtime-e2e:latest | grep "^$REGISTRY/" | head -1)
# Node Agent 在宿主机网络中拉取镜像：本机节点用回环地址，外部节点用平台地址（REGISTRY_PULL_HOST）。
IMAGE=${IMAGE/localhost:/$REGISTRY_PULL_HOST:}

if [ "$TARGET" = opensandbox ] && [ -n "${E2E_OPENSANDBOX_ENDPOINT:-}" ]; then
  # 已部署的 OpenSandbox（例如 K3s 上的 Kubernetes 后端）：密钥从文件读取，不出现在命令行。
  OPENGENT_E2E_SANDBOX_KEY=$(cat "${E2E_OPENSANDBOX_KEY_FILE:?E2E_OPENSANDBOX_ENDPOINT requires E2E_OPENSANDBOX_KEY_FILE}")
  export OPENGENT_E2E_SANDBOX_ENDPOINT="$E2E_OPENSANDBOX_ENDPOINT" OPENGENT_E2E_SANDBOX_KEY
  # gVisor 运行时的 OpenSandbox 拒绝网络策略：E2E_OPENSANDBOX_EGRESS_POLICY=cluster，由集群的 NetworkPolicy 限制出站。
  export OPENGENT_E2E_SANDBOX_EGRESS_POLICY="${E2E_OPENSANDBOX_EGRESS_POLICY:-sandbox}"
elif [ "$TARGET" = opensandbox ]; then
  # 本机 Docker 后端的 OpenSandbox（M2 完成标准第 5 项）：服务端经宿主机在默认网桥上的地址访问沙箱发布的端口。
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
# 默认 dns 只按 DNS 过滤、不拦截直连 IP（M7-1 出站负向检查发现），必须 dns+nft。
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

if [ -n "${E2E_OGCTL:-}" ]; then
  cp "$E2E_OGCTL" "$WORK/ogctl"
else
  (cd server && go build -o "$WORK/ogctl" ./cmd/ogctl)
fi
export OPENGENT_BASE_URL=http://localhost:${E2E_HTTP_PORT:-8080}

echo "==> prepare: tenants, project, member invitation, Runtime version, model provider, machine"
# docker compose cp 在较新版本中把进度写到标准输出、破坏 tar 流，改用 docker cp。
ARGS=$(docker cp "$(compose ps -q server)":/var/lib/opengent/initial-admin-password - 2>/dev/null | tar -xO | \
  "$WORK/ogctl" e2e-m1a prepare --state "$STATE" --runtime-image "$IMAGE" ${E2E_RUNTIME_FEATURES:+--runtime-features "$E2E_RUNTIME_FEATURES"} --mailpit "http://localhost:${E2E_MAILPIT_PORT:-8025}" \
    --target-type "$(case "$TARGET" in (k8s) echo kubernetes ;; (opensandbox) echo sandbox ;; (ssh) echo ssh ;; (*) echo docker ;; esac)" \
    --sandbox-level "${E2E_SANDBOX_LEVEL:-standard}" ${E2E_POOL:+--pool} $([ -n "$IMAGE_BUILDS" ] && [ "$IMAGE_BUILDS" != pool ] && echo --tenant-builder))

# 三种 SDK 的契约测试（M5 K4）：同一份用例、同一个环境。
sdk_contracts() {
  echo "==> SDK contract tests (TypeScript)"
  OPENGENT_CONTRACT_STATE="$STATE" pnpm -C sdk/typescript contract
  echo "==> SDK contract tests (Go)"
  (cd sdk/go && OPENGENT_CONTRACT_STATE="$STATE" go test -count=1 -run TestContract -v ./... | grep -E '^(=== RUN|--- |ok|FAIL|PASS)')
  echo "==> SDK contract tests (Python)"
  (cd sdk/python && OPENGENT_CONTRACT_STATE="$STATE" uv run --frozen --python 3.10 pytest -q tests/test_contract.py)
}

if [ "${E2E_SDK_ONLY:-}" = 1 ]; then
  sdk_contracts
  exit 0
fi

if [ "$TARGET" = k8s ]; then
  echo "==> installing the Operator (mode A) into $E2E_KUBECONTEXT"
  kube get ns -l app.kubernetes.io/managed-by=opengent -o name | sort > "$WORK/ns-before"
  # 上一次运行的清理不等待命名空间删除完成；仍在终止时 helm --create-namespace 会失败。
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
    # §8.3.3：安装 Operator 后 2 分钟内 Ready。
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
  # 控制连接：之后的命令复用它；同时把本地镜像仓库反向转发给主机（Runtime 镜像按 127.0.0.1 上的仓库地址登记）。
  # 主机就是运行平台的这台机器时仓库已经可以访问，不再转发。
  if ssh "$E2E_SSH_HOST" "curl -fsS -m 5 http://127.0.0.1:${E2E_REGISTRY_PORT:-5000}/v2/ >/dev/null" 2>/dev/null; then
    ssh -M -S "$SSH_CTL" -fN "$E2E_SSH_HOST"
  else
    # 自定义镜像在平台仓库（Gateway 的 /v2/，镜像引用为 localhost:<Gateway 端口>），同样转发给主机。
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
    # 独立构建机：本机 Docker 以普通 Node Agent 接入平台资源池，超级管理员设为 role=builder（不参与实例调度）。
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
  # 节点在别处注册（例如虚拟机中的 ssh 模式 Node Agent，M4 S2）：保留一次性令牌与注册参数（0600）。
  (umask 077; echo "$ARGS" > "${STATE}.node-args")
  echo "==> register the external node with: opengent-node register $ARGS --token-file ${STATE}.node-token"
  if [ "$REGISTRY_PULL_HOST" != 127.0.0.1 ]; then
    echo "==> the Runtime image is $IMAGE; a Docker-mode node needs \"insecure-registries\": [\"$REGISTRY_PULL_HOST:${E2E_REGISTRY_PORT:-5000}\"] in /etc/docker/daemon.json"
  fi
elif [ "$TARGET" = docker ]; then
  echo "==> registering this host as a Docker machine"
  [ -n "${E2E_NO_BUILD:-}" ] || compose --profile node build -q node egress
  # shellcheck disable=SC2086 # ARGS 是多个参数
  cat "${STATE}.node-token" | compose --profile node run -T --rm --no-deps node register --state-dir /var/lib/opengent-node $ARGS
  rm -f "${STATE}.node-token"
  compose --profile node up -d node
fi

# verify 依赖 T3 替身的响应与 busybox 工具；使用真实 Runtime 镜像时只做性能测量。
if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> verify: instance lifecycle, connect, gateway access, security matrix"
  "$WORK/ogctl" e2e-m1a verify --state "$STATE" --check-egress ${E2E_M1B:+--m1b}
fi

# Admin Web 走查（真实控制面 + Gateway 提供的构建产物）：需要 Node.js 24、pnpm 与 Playwright 的 Chromium。
if [ -n "${E2E_M1B:-}" ] && [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> Admin Web against the live platform (Playwright)"
  E2E_BASE_URL="$OPENGENT_BASE_URL" OPENGENT_E2E_STATE="$STATE" pnpm -C admin-web e2e:live
fi

if [ "${E2E_M3:-}" = 1 ]; then
  echo "==> member Web against the real Runtime (Playwright)"
  # E2E_MODEL_GATEWAY 只用于下方的 M6 网关用例（它在自己的块里清掉 E2E_M3）。这里必须清掉 E2E_MODEL_GATEWAY，
  # 否则 playwright.live.config.ts 的 testMatch 会改选 member-model-gateway.spec.ts，而该用例需要块里才设置的
  # E2E_MODEL_GATEWAY_RESULT，M3 成员 Web 用例反而一个都不跑、整次运行以失败结束。
  E2E_BASE_URL="$OPENGENT_BASE_URL" E2E_STATE_FILE="$STATE" E2E_MODEL_GATEWAY= pnpm -C admin-web e2e:live
fi

# M5（B4、R9）：成员与受控访问的连接凭据在真实 T3 上兑换，受控访问只读、吊销后断开。
if [ "${E2E_M5:-}" = 1 ]; then
  echo "==> M5 break-glass and connect credentials against the real Runtime"
  case ",${E2E_RUNTIME_FEATURES:-}," in *,trusted_issuer,*) M5_ASSERT=--expect-assertion ;; *) M5_ASSERT= ;; esac
  "$WORK/ogctl" e2e-m1a m5 --state "$STATE" $M5_ASSERT
fi

# M6 L：/p/ 一个真实回合、/m/ 两个（原生协议的 Agent 与经协议转换的另一个 Agent，各自在新实例中、在模型选择器中显式选择
# Agent），然后检查请求账本（只输出计数与元数据，不输出正文或密钥）。期望值由用例写入结果文件：protocol_path 是路径类别
# （/p/ 上 Claude Code 为 messages、Codex 为 responses；/m/ 一律 model_gateway），client_protocol 是客户端协议
# （anthropic / responses）。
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
  # 行（不含 ID 以外的值）：回合、路径类别、客户端协议、用量状态、结果、Token 是否填写、路由组是否为本次发布的、归属是否正确。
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
  # 提示词与回答只在 Gateway 内存中：标记不出现在任何表（全库数据导出）与 server / gateway 日志中。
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

# 三种 SDK 的契约测试（sdk/testdata/contract.json）：CI 中或 E2E_SDK=1 时运行。
if [ "${CI:-}" = true ] || [ "${E2E_SDK:-}" = 1 ]; then
  sdk_contracts
fi
