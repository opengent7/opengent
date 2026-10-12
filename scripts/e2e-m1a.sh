#!/usr/bin/env bash
# M1a 端到端流程（任务 E2）：以 Compose 启动平台，把本机注册为 Docker 机器，按完成标准执行
# "超级管理员建租户 → 租户管理员建项目、接入机器、邀请成员 → 成员创建实例并经 Gateway 访问"，并检查安全矩阵。
# Runtime 使用 deploy/e2e/runtime-test.Dockerfile（T3 替身）；真实 T3 与模型的验收见 docs/runtime/ops-deploy-compose.md。
#
# 用法：make e2e-m1a            （E2E_KEEP=1 保留环境）
# 默认使用独立的 Compose 项目 opengent-e2e 与临时 .env，不影响 make dev 的数据。
# 可选：
#   E2E_HTTP_PORT=18080           Gateway 端口（本机 8080 被占用时）
#   E2E_RUNTIME_IMAGE=REF         使用已构建的 Runtime 镜像（例如 make runtime-image 的真实 T3 镜像）代替 T3 替身；
#                                 此时跳过依赖替身的 verify，只做 E2E_BENCH
#   E2E_OGCTL=PATH                使用预先编译的 ogctl（主机上没有 Go 时）
#   E2E_BENCH=N                   验证后测量休眠 / 唤醒耗时，每种触发方式 N 次（M1b L5）；
#                                 E2E_BENCH_PATH 为经 Gateway 探测的路径，E2E_BENCH_JSON 保存结果
set -euo pipefail
cd "$(dirname "$0")/.."

PROJECT=${E2E_PROJECT:-opengent-e2e}
WORK=$(mktemp -d)
ENV_FILE=$WORK/e2e.env
STATE=$WORK/state.json
compose() { docker compose -p "$PROJECT" -f deploy/compose/docker-compose.yml --env-file "$ENV_FILE" "$@"; }

# egress_diagnostics 输出出站隔离的排障信息：Docker 版本、代理容器状态与日志，以及实例绕过内嵌 DNS 直接查询代理的结果。
egress_diagnostics() {
  echo "--- docker $(docker version --format '{{.Server.Version}}')"
  docker ps -a --format '{{.Names}} {{.Status}}' | grep -E '^og-' || true
  docker logs --tail 40 opengent-egress 2>&1 || true
  docker run --rm --network host --cap-add NET_ADMIN --entrypoint nft opengent/node:local list table inet opengent 2>&1 || true
  docker inspect opengent-egress --format '{{json .NetworkSettings.Networks}}' 2>&1 || true
  for c in $(docker ps -q --filter label=opengent.managed=true); do
    echo "--- instance $c: $(docker inspect "$c" --format '{{json .HostConfig.DNS}}')"
    docker exec "$c" sh -c 'p=${OPENGENT_EGRESS_PROXY#http://}; nslookup github.com "${p%:*}"' 2>&1 || true
  done
}

cleanup() {
  status=$?
  if [ $status -ne 0 ]; then
    echo "e2e failed; recent logs:" >&2
    compose --profile node logs --tail 80 server gateway node >&2 || true
    egress_diagnostics >&2 || true
  fi
  if [ "${E2E_KEEP:-}" != 1 ]; then
    compose --profile node down -v >/dev/null 2>&1 || true
    # 失败时实例可能残留。只在 CI 或显式同意时清理本机全部 OpenGent 实例，避免误删 make dev 环境中的实例。
    if [ "${CI:-}" = true ] || [ "${E2E_CLEAN_INSTANCES:-}" = 1 ]; then
      docker ps -aq --filter label=opengent.managed=true | xargs -r docker rm -f >/dev/null 2>&1 || true
      docker volume ls -q | grep '^og-ins_' | xargs -r docker volume rm >/dev/null 2>&1 || true
      docker rm -f opengent-egress >/dev/null 2>&1 || true
      docker network ls --format '{{.Name}}' | grep -E '^(og-(tnt_|ins_.*-net$)|opengent-egress-out$)' | xargs -r docker network rm >/dev/null 2>&1 || true
      docker volume rm "${PROJECT}-egress" >/dev/null 2>&1 || true
      # Node Agent 安装的宿主机侧防火墙表。
      docker run --rm --network host --cap-add NET_ADMIN --entrypoint nft opengent/node:local delete table inet opengent >/dev/null 2>&1 || true
    fi
  fi
  rm -rf "$WORK"
  exit $status
}
trap cleanup EXIT

cp deploy/compose/.env.example "$ENV_FILE"
{
  echo "OPENGENT_AUTH__SIGNING_KEY=$(openssl rand -base64 32)"
  echo "OPENGENT_SECRETS__MASTER_KEY=$(openssl rand -base64 32)"
  echo "OPENGENT_DB_PASSWORD=$(openssl rand -hex 16)"
  echo "OPENGENT_DB_PORT=${E2E_DB_PORT:-55432}"
  echo "OPENGENT_EGRESS_VOLUME=${PROJECT}-egress"
  echo "GOPROXY=${GOPROXY:-https://proxy.golang.org,direct}"
  if [ -n "${E2E_HTTP_PORT:-}" ]; then
    echo "OPENGENT_HTTP_PORT=$E2E_HTTP_PORT"
    echo "OPENGENT_ENV_PORT=$E2E_HTTP_PORT"
    echo "OPENGENT_PUBLIC_URL=http://localhost:$E2E_HTTP_PORT"
  fi
} >> "$ENV_FILE"
chmod 600 "$ENV_FILE"

echo "==> starting the platform (Compose project $PROJECT)"
compose up -d --build --wait postgres mailpit registry server gateway

if [ -n "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> pushing the Runtime image $E2E_RUNTIME_IMAGE to the local registry"
  docker tag "$E2E_RUNTIME_IMAGE" localhost:5000/opengent/runtime-e2e:latest
else
  echo "==> building the e2e Runtime image and pushing it to the local registry"
  docker build -q -f deploy/e2e/runtime-test.Dockerfile --build-arg GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" -t opengent/runtime-e2e:local . >/dev/null
  docker tag opengent/runtime-e2e:local localhost:5000/opengent/runtime-e2e:latest
fi
docker push -q localhost:5000/opengent/runtime-e2e:latest >/dev/null
IMAGE=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' localhost:5000/opengent/runtime-e2e:latest | grep '^localhost:5000/' | head -1)
# Node Agent 在宿主机网络中拉取镜像，仓库地址使用回环地址。
IMAGE=${IMAGE/localhost:5000/127.0.0.1:5000}

if [ -n "${E2E_OGCTL:-}" ]; then
  cp "$E2E_OGCTL" "$WORK/ogctl"
else
  (cd server && go build -o "$WORK/ogctl" ./cmd/ogctl)
fi
export OPENGENT_BASE_URL=http://localhost:${E2E_HTTP_PORT:-8080}

echo "==> prepare: tenants, project, member invitation, Runtime version, model provider, machine"
ARGS=$(compose cp server:/var/lib/opengent/initial-admin-password - 2>/dev/null | tar -xO | \
  "$WORK/ogctl" e2e-m1a prepare --state "$STATE" --runtime-image "$IMAGE" --mailpit "http://localhost:${OPENGENT_MAILPIT_PORT:-8025}")

echo "==> registering this host as a Docker machine"
compose --profile node build -q node egress
# shellcheck disable=SC2086 # ARGS 是多个参数
compose --profile node run --rm --no-deps node register --state-dir /var/lib/opengent-node $ARGS
compose --profile node up -d node

# verify 依赖 T3 替身的响应与 busybox 工具；使用真实 Runtime 镜像时只做性能测量。
if [ -z "${E2E_RUNTIME_IMAGE:-}" ]; then
  echo "==> verify: instance lifecycle, connect, gateway access, security matrix"
  "$WORK/ogctl" e2e-m1a verify --state "$STATE" --check-egress
fi

if [ -n "${E2E_BENCH:-}" ]; then
  echo "==> bench: hibernate / wake latency ($E2E_BENCH samples per trigger)"
  "$WORK/ogctl" e2e-m1a bench --state "$STATE" --samples "$E2E_BENCH" --path "${E2E_BENCH_PATH:-/api/ping}" \
    ${E2E_BENCH_JSON:+--json "$E2E_BENCH_JSON"}
fi

# TypeScript SDK 契约测试（sdk/testdata/contract.json）：CI 中或 E2E_SDK=1 时运行，需要 Node.js 24 与 pnpm。
if [ "${CI:-}" = true ] || [ "${E2E_SDK:-}" = 1 ]; then
  echo "==> SDK contract tests (TypeScript)"
  OPENGENT_CONTRACT_STATE="$STATE" pnpm -C sdk/typescript contract
fi
