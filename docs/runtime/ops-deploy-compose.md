# 单机 Compose 部署

> 状态：有效
> 最后核对：2026-12-10（补齐 Compose `OPENGENT_RUNTIME__*` 启动引导透传、OrbStack 原生 containerd 多架构构建支持及 `UPDATE_BOOTSTRAP=1` / `REGISTER=1` 推送后自动回填与登记，D-131）。此前 2026-12-03（基线提交 13de2009；自带 PostgreSQL 默认升级为 `postgres:18-alpine` 与 `/var/lib/postgresql` 卷布局，D-119；补充生产模式 `OPENGENT_DATABASE__APP_ROLE`、自定义镜像构建机沙箱开关与 `rollout environment-id` 运维边界）。此前 2026-11-27（D-115：没有容量时先等待 `lifecycle.schedule_timeout`；Docker 节点扣除非 OpenGent 容器的资源上限）。此前 2026-11-19（Admin Web 构建镜像与端到端检查改用 Node.js 26）。此前 2026-11-17（链接到生成的配置参考 `server/internal/config/REFERENCE.md`）。此前 2026-11-06（`GO_BINARIES=go-prebuilt` 与 `make image-binaries`；同日 `E2E_IMAGE_BUILDS=pool`：资源池中的独立构建机 + SSH 主机上的实例；保留环境时 SSH 反向转发不随脚本退出关闭）。此前 2026-10-29（新增"对外部署：端口、域名与反向代理"）。此前 2026-10-26（`E2E_IMAGE_BUILDS`：本机 Docker 机器兼作构建机，平台内置仓库用回环地址，Docker 节点不需要 insecure-registries）。此前 2026-10-25（Agent 制品的部署 / 节点配置 `OPENGENT_AGENTS__ARTIFACT_PRESIGN_TTL`、`OPENGENT_AGENTS__NPM_TARBALL_HOSTS`、`OPENGENT_NODE_AGENT_PACKAGE_REVERIFY`，确认事项 263、264、266）。此前同日（容器型主机的安装参数 `--allow-container-host` 与探测；`make runtime-image-multiarch` 多架构 Runtime 镜像；`E2E_NODE_EXTERNAL` 与 `E2E_K8S_PLATFORM_HOST` 时本地镜像仓库也发布在平台地址上）。此前同日（打包桌面端用例 `member-desktop-gateway.spec.ts`：`E2E_DESKTOP_APP`，平台模式 + 模型网关，Linux 经 `gio open` 交回 `opengent://` 回调）。此前同日（Agent 制品的节点缓存卷 `OPENGENT_AGENT_PACKAGE_VOLUME`；同日`OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS`：平台自带的 Sub2API 不能用于租户连接的专属后端级别）。此前 2026-10-24（E2E_MODEL_GATEWAY：用例在模型选择器中按 Provider 实例显式选择 Agent，`/m/` 增加经协议转换的另一个 Agent 的回合，账本分别检查 `protocol_path`（路径类别）与 `client_protocol`；e2e 清理不再删除开始时已存在的 `opengent-egress-out` 与非本项目的策略卷，nftables 表的去留写明原因。同日 Docker 目标真实 Runtime 的注册服务也发布在默认网桥网关上，`OPENGENT_ENROLL_BIND`；Node Agent 作用域标签 `OPENGENT_NODE_SCOPE`，e2e 结束时默认按标签清理实例、出站代理、策略卷与 nftables 表（`E2E_KEEP_INSTANCES=1` 保留）；OrbStack 上 `kubectl exec` 需去掉代理环境变量。同日 `E2E_MODEL_GATEWAY` 在 Docker 目标上可用：凭据代换端点发布在默认网桥网关上，`OPENGENT_CREDENTIAL_BIND`；`make runtime-image` 的 `RUNTIME_BUILD_ARGS` 与本机代理）。此前 2026-10-23（平台内置镜像仓库：profile `images` 的 `image-registry`、`OPENGENT_REGISTRY_*`，自定义镜像 CI2；同日公网中继：连接器 `OPENGENT_RELAY__*` 与控制面 `OPENGENT_RELAY_ENTRY_*`，D-080）。此前 2026-10-22（可选的 Sub2API：profile `sub2api` 与真实冒烟；同日M6 L：模型网关配置项与 E2E_MODEL_GATEWAY 真实模型验收）
> 关联代码：deploy/compose/、deploy/docker/Dockerfile、scripts/build-image-binaries.sh、deploy/scripts/install-node.sh、scripts/build-runtime-multiarch.sh、server/internal/provider/docker/docker.go、server/internal/registry/、server/internal/service/registry.go、deploy/helm/opengent-operator/、deploy/docker/Dockerfile、deploy/e2e/、.dockerignore、Makefile、runtime/Dockerfile、scripts/e2e-m1a.sh、server/cmd/ogctl/、admin-web/e2e-live/、deploy/helm/opengent/files/sub2api-init-db.sh、server/internal/modelgateway/connector/sub2api/smoke_integration_test.go、server/internal/config/relay.go

全部配置项、对应的环境变量与默认值见 [`server/internal/config/REFERENCE.md`](../../server/internal/config/REFERENCE.md)（由代码生成）；本文只说明部署相关的取值。

单机部署包含 PostgreSQL（默认 `postgres:18-alpine`，数据卷挂载 `/var/lib/postgresql`，由镜像默认 `PGDATA=/var/lib/postgresql/18/docker` 初始化；已有 PostgreSQL 16 数据卷升级前需先逻辑导出 `pg_dumpall`，清空或新建卷后再导入恢复）、Mailpit、本地镜像仓库、控制面、Gateway，以及可选的同机 Docker 机器（Node Agent）。适用于本地体验、演示与小规模试用；多副本部署使用 Helm（后续阶段）。

## 前置条件

- Docker ≥ 28（Engine API ≥ 1.48，含 Compose v2）。默认路由出站模式需要固定代理的默认网关，低版本会在节点启动检查时被拒绝。Linux 主机，或 macOS 上的 OrbStack / Docker Desktop。
- 同机 Docker 机器需要 cgroup v2；Node Agent 容器使用宿主机网络与 Docker 套接字，直接访问租户网络中的实例。
- 端口：`8080`（Gateway）默认只在回环上发布（`OPENGENT_HTTP_BIND`）；`8443`（节点注册）与 `8444`（Tunnel Hub）默认由 `OPENGENT_TUNNEL_BIND=127.0.0.1` 限制在回环；`5000`（镜像仓库）、`8025`（Mailpit 网页）、`1025`（Mailpit SMTP，`OPENGENT_SMTP_PORT`）、`5432`（PostgreSQL）固定只在回环上发布。控制面在 Compose 网络内经 `mailpit:1025` 发信，宿主机上的 `1025` 供 `go run` 调试的控制面使用（`ops-local-dev.md`）。

## 首次启动

```bash
cp deploy/compose/.env.example deploy/compose/.env
# 填写 OPENGENT_AUTH__SIGNING_KEY 与 OPENGENT_SECRETS__MASTER_KEY（openssl rand -base64 32），修改数据库密码
make dev               # 构建镜像并启动；国内网络可在 .env 中设置 GOPROXY=https://goproxy.cn,direct 与 NPM_CONFIG_REGISTRY
make admin-password    # 超级管理员 admin@opengent.local 的初始密码（文件 0600，在数据卷中）
```

首次启动时控制面执行数据库迁移，生成平台内部 CA（`tunnel.ca_generate`，保存在 `platform` 数据卷中，Gateway 只读共用），并把超级管理员的初始密码写入数据卷中的 0600 文件。首次登录后必须修改密码，之后才能调用其他接口。

打开 `http://localhost:8080/admin/`，用 `admin@opengent.local` 与初始密码登录并按提示改密。`http://localhost:8080/` 是成员使用的用户 Web（T3 改造版客户端），取自按子模块提交发布的 t3code 制品镜像（`make dev` 设置 `T3_ARTIFACT`；`T3_ARTIFACT=no-t3-artifact make dev` 不带用户 Web，此时首页跳转到 `/admin/`）。Admin Web 由 Gateway 镜像提供（构建时编译 `admin-web/`，镜像中不含 source map）。使用方法见 `guide-admin-platform.md` 与 `guide-admin-tenant.md`。

也可以用平台 API 或 `ogctl` 管理：

```bash
(cd server && go build -o ../bin/ogctl ./cmd/ogctl)
export OPENGENT_BASE_URL=http://localhost:8080
echo '<密码>' | bin/ogctl login --email admin@opengent.local      # 打印 Access Token
OPENGENT_API_KEY=<token> bin/ogctl api PUT /me/password '{"current_password":"…","new_password":"…"}'
```

## 接入同机 Docker 机器

1. 租户管理员 `POST /targets` 新建 `docker` 类型的机器，`POST /targets/{id}/registration-tokens` 取得安装命令。
2. 注册令牌通过文件传给标准输入；安装脚本使用 HTTPS 下载并校验 SHA-256，仅显式 `--development` 的回环地址允许 HTTP。把安装命令中 `opengent-node register` 需要的参数传给 `make node-up`：

```bash
# 将一次性注册令牌写入仅当前用户可读的 0600 文件，不把令牌放进 ARGS。
make node-up TOKEN_FILE=/安全路径/node.token ARGS='--enroll 127.0.0.1:8443 --hub 127.0.0.1:8444 --server-name localhost --ca-fingerprint <HEX>'
rm /安全路径/node.token
```

Node Agent 默认以出站代理模式运行（`.env` 中 `OPENGENT_NODE_EGRESS=proxy`）：`make node-up` 同时构建出站代理镜像 `opengent/egress:local`，Node Agent 在本机创建 `opengent-egress` 容器，实例只能访问内置预设与出站规则中的地址（`/egress-presets`、`/egress-rules`）。本地开发需要实例直接出站时设置 `OPENGENT_NODE_EGRESS=open` 与 `OPENGENT_NODE_DEV=1`。其他主机上的 Node Agent 默认拉取与自身同版本的 `registry.cn-hangzhou.aliyuncs.com/opengent/egress:{版本}`（CI 工作流 `images` 在 main 与 `v*` 标签上发布 `registry.cn-hangzhou.aliyuncs.com/opengent/{server,gateway,node,egress,operator}` 五个镜像，需要仓库 Secrets `ALIYUN_REGISTRY_USERNAME` / `ALIYUN_REGISTRY_PASSWORD`；Operator Chart 随 Gateway 镜像提供，见 `ops-deploy-helm.md`"发布"）；内网环境用 `--egress-image` 指定可拉取的镜像。

默认的 `OPENGENT_NODE_HOST_FIREWALL=nftables` 会先只读枚举已有托管路由网络，一次性安装覆盖当前地址池与全部旧子网的默认拒绝，再创建或启动网络与实例；这样修改 `OPENGENT_SUBNET_POOL` 后，旧实例也不会在策略重发前裸露。直连公网 IP 会被 nftables 拦截并以目标地址、端口写入 `/egress-blocks`。新路由网络关闭地址伪装与 IPv6；代理外网网络的网关优先级固定为 1，实例网络保持 0，防止接入实例后改变代理出口。这些实例容器使用 `restart=no`，Node Agent 在启动、重连及每个心跳周期对账，覆盖异常退出、OOM 和 Docker 重启；恢复前先验证防火墙，控制面只恢复期望状态仍为 running 的实例。把旧版 internal 网络或仍启用地址伪装的路由网络升级为该模式时，运行中实例不会自动重建：在平台中先停止再启动即可完成迁移，持久卷不受影响。不要在已有路由实例网络时把防火墙改成 `off`；Node Agent 会先维持默认拒绝再拒绝启动。网络枚举失败时拒绝启动，不猜测操作其他资源。nftables 恢复失败时记录 Error，并立即尝试停止已识别的托管路由实例，保留容器、网络和卷；此保护会中断实例中的进程。心跳把故障通知租户管理员，控制面暂停新调度与恢复任务，健康恢复后继续。规则丢失后仍有检测窗口（默认检查周期 10 秒，另加检查与执行耗时），且停止依赖 Docker API；维护前须先排空节点，不要直接 flush OpenGent 规则。完整故障边界见 `arch-egress.md`。

Agent 制品（平台开关"Agent CLI 来源"为"制品"时，`arch-platform.md`"Agent 制品"）的节点缓存是命名卷 `OPENGENT_AGENT_PACKAGE_VOLUME`（默认 `opengent-agent-packages`）：Node Agent 写入，实例按子路径只读挂载，需要 Docker 26+。直接安装在主机上的 Node Agent 默认用 `/var/lib/opengent-node/agent-packages`（`--agent-package-dir`），不需要卷。Node Agent 的 `OPENGENT_NODE_AGENT_PACKAGE_REVERIFY=1`（`--agent-package-reverify`，默认关，确认事项 266）让每次复用缓存前按下载时记录的目录摘要重新校验，不一致时重新下载。控制面的 `OPENGENT_AGENTS__ARTIFACT_PRESIGN_TTL`（制品下载地址的有效期，默认沿用 `OPENGENT_OBJECTSTORE__PRESIGN_TTL`，1 分钟到 12 小时，确认事项 263）与 `OPENGENT_AGENTS__NPM_TARBALL_HOSTS`（"拉取制品"时允许的 tarball 主机，逗号分隔、可带端口，默认空即不限制；设置后只允许这些主机与 npm 源的主机，确认事项 264）是部署配置，不在界面中。

节点身份与证书保存在 `node` 数据卷中，之后 `make dev` / `docker compose --profile node up -d node` 直接复用。Gateway 镜像内置安装脚本以及 Linux amd64 / arm64 的 Node Agent 二进制，其他 Linux 主机可直接执行 API 返回的 `curl https://<平台>/install/node.sh | sudo bash -s -- …` 安装命令。

容器型主机：`systemd-detect-virt` 报告 `lxc`、`openvz`、`systemd-nspawn` 等时，安装脚本默认拒绝 Docker 模式并建议 SSH 模式，因为这类 VPS 上的嵌套 Docker 通常不可靠。确认嵌套 Docker 可用时（例如 OrbStack 的 Linux 机器，它是虚拟机中的系统容器，同样报告 `lxc`），在安装命令末尾加 `--allow-container-host`：脚本改为警告，完成其余检查并安装二进制后，把 `opengent-node` 导入为临时镜像，在新建的网桥网络上带内存、CPU 与进程数限制运行一次，再创建并删除一张 nftables 表；任何一步失败都仍然拒绝，不注册节点。探测不拉取镜像，结束后删除临时镜像与网络。SSH 模式不做这项检查。

接入其他主机前，在 `.env` 中把隧道端口发布到宿主机网络，并配置 Node Agent 实际可达的公开地址：

```dotenv
OPENGENT_TUNNEL_BIND=0.0.0.0
OPENGENT_ENROLL_PUBLIC_ADDR=opengent.example.com:8443
OPENGENT_HUB_PUBLIC_ADDR=opengent.example.com:8444
```

重新构建并启动 `server` 与 `gateway` 后，安装命令会使用这两个公开地址。防火墙或安全组必须允许远程 Node Agent 访问 TCP `8443` / `8444`，并应把来源限制为受管节点网段；平台 HTTP 入口仍按“对外部署注意事项”放在 TLS 终止之后。

## Runtime 镜像与模型供应商

Runtime 版本必须是固定 digest 的镜像引用。本机构建并推送到 Compose 中的镜像仓库：

```bash
make runtime-image-push       # 输出 localhost:5000/opengent/runtime@sha256:…
```

镜像构建要从 GitHub 发布页下载 code-server、从 npm 源安装 Codex 与 Claude Code（`make t3-fetch` / `make t3-runtime` 先准备 T3 归档）。本机需要代理才能访问它们时，用 `RUNTIME_BUILD_ARGS` 把 Docker 预定义的代理构建参数传给 `docker build`，地址必须是构建容器能访问的宿主机地址，不能写 `127.0.0.1`：

```bash
# macOS 上的 OrbStack / Docker Desktop：宿主机代理（例如 127.0.0.1:6152）在构建容器中是 host.docker.internal:6152
make runtime-image RUNTIME_IMAGE=opengent/runtime:<标签> \
  RUNTIME_BUILD_ARGS='--build-arg HTTPS_PROXY=http://host.docker.internal:6152'
# Linux：再加 --add-host host.docker.internal:host-gateway，并让代理监听 docker0 可达的地址
```

只设置 `HTTPS_PROXY`：code-server 与 npm 都走 HTTPS；apt 使用 Debian 的 HTTP 源，经本机代理往往更慢，保持直连（确需代理时再加 `HTTP_PROXY`）。`HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` 是 Docker 预定义的构建参数，不需要在 Dockerfile 中声明，也不会写入镜像的历史与环境。code-server 的下载仍校验 sha256，代理不影响产物。

`make runtime-image` 一次只构建一种架构（`RUNTIME_ARCH`，默认本机 Docker 的架构）。同一平台既有 amd64 又有 arm64 机器时，Runtime 版本必须登记多架构 index 的 digest，否则其中一种机器会拉到另一种架构的镜像。`make runtime-image-multiarch` 用 buildx 一次构建 `linux/amd64` 与 `linux/arm64`（`RUNTIME_PLATFORMS`），og-init 与 runtime-agent 按架构交叉编译到 `runtime/.build/linux-<arch>/`。前提：

- 两种架构的 T3 归档都是当前 t3code 提交的（`make t3-fetch`）；缺少或混有其他提交的归档时拒绝构建，不会退回 npm 上的上游 t3。
- buildx builder 使用 `docker-container` 驱动，或启用了 containerd 镜像存储（`io.containerd.snapshotter.v1`，如 OrbStack 默认驱动，无需额外创建 builder）；经典 `docker` 驱动无法输出多架构 index 时需用 `RUNTIME_BUILDER` 指定 `docker-container` builder。另一种架构由 QEMU / Rosetta 模拟，耗时明显长于本机架构。

```bash
# 仅在未启用 containerd 镜像存储的 Docker 环境中需要创建 docker-container builder：
# docker buildx create --name og-multiarch --driver docker-container \
#   --driver-opt env.https_proxy=http://proxy.orb.internal:8305
make runtime-image-multiarch VERSION=<版本> DRY_RUN=1                                        # 只检查前提并打印 buildx 命令
make runtime-image-multiarch VERSION=<版本> \
  RUNTIME_BUILD_ARGS='--build-arg HTTPS_PROXY=http://host.docker.internal:6152'              # 构建两种架构，不推送
docker login registry.cn-hangzhou.aliyuncs.com                                               # 交互输入，不把密码写进文件
make runtime-image-multiarch VERSION=<版本> PUSH=1 UPDATE_BOOTSTRAP=1 REGISTER=1 \
  RUNTIME_BUILD_ARGS='--build-arg HTTPS_PROXY=http://host.docker.internal:6152'
# 输出 registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:<index digest>
# UPDATE_BOOTSTRAP=1 同步回填 deploy/helm/opengent/values.yaml 与 deploy/compose/.env.example；
# REGISTER=1 推送后立即调用 ogctl platform runtime register --from-image 幂等登记（需设置 OPENGENT_BASE_URL 与 OPENGENT_PLATFORM_TOKEN 或 OGCTL_TOKEN_FILE）。
```

默认推送到 `RUNTIME_PUBLISH_IMAGE=registry.cn-hangzhou.aliyuncs.com/opengent/runtime:$(VERSION)`（与平台镜像相同的阿里云命名空间，每个组件一个仓库；仓库不存在时按命名空间的设置自动创建，节点需要匿名拉取时确认仓库为公开），也可以指向自己的仓库。构建关闭 provenance 与 SBOM（阿里云容器镜像服务不接受 OCI attestation manifest），index 中只有两个镜像 manifest。不带 `PUSH=1` 时结果只留在 buildx 缓存中。`.github/workflows/images.yml` 的 `runtime` 任务在标签 `v*`、手动触发或改动 Runtime 相关文件时同样会执行多架构构建与推送（并在配置了 `OPENGENT_BASE_URL` / `OPENGENT_PLATFORM_TOKEN` Secrets 时自动登记）。

Compose 部署可在 `deploy/compose/.env` 中设置 `OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF=<repo@sha256:…>`（见 `.env.example`），控制面启动时自动读取镜像 OCI Labels 幂等登记该版本（支持瞬时网络故障后台退避重试）；也可在 Admin Web「平台管理 → Runtime 版本 → 添加版本」粘贴镜像摘要或通过 `ogctl platform runtime register --from-image <ref@sha256:…>` 登记（默认验证通过后需人工发布并设为默认，可在「注册与校验策略」切为 `on_verified` 实现验证通过自动发布并设为默认）。使用本机回环仓库（`127.0.0.1:5000`）做 OCI Labels 读取时，按需设置 `OPENGENT_RUNTIME__INSECURE_REGISTRIES=127.0.0.1:5000`。租户管理员 `POST /model-providers` 配置 Anthropic 兼容（Claude Code）与 OpenAI Responses 兼容（Codex）的供应商，Key 只写不读；修改后需重启实例生效。

## 对象存储（可选）

快照与桌面安装包使用 S3 协议的对象存储（M2，D-047）。平台只使用通用 S3 操作，可以接任意 S3 兼容服务；Compose 自带一个可选的本地服务 `objectstore`（PGSTY Silo，MinIO 社区分支，AGPL-3.0，作为独立服务运行，D-049），以 profile 启动：

```bash
docker compose --profile objectstore up -d objectstore   # S3 API 127.0.0.1:9100，控制台 127.0.0.1:9101
```

凭据取 `OPENGENT_OBJECTSTORE__ACCESS_KEY` / `OPENGENT_OBJECTSTORE__SECRET_KEY`（未设置时为开发默认值，生产必须改掉）。实例按预签名 URL 直接上传 / 下载快照，URL 的主机就是 `ENDPOINT`，所以它必须在实例中也能访问：本地服务在 Compose 网络中的固定地址为 `<网段>.12:9000`（K8s 集群能直接访问 Compose 网络时使用它）。同机的 Docker 机器上，实例经节点出站代理访问对象存储，而出站代理在自己的网桥上、访问不到 Compose 网络（也解析不到 `objectstore`）：把对象存储发布在宿主机默认网桥的网关地址上（`OPENGENT_OBJECTSTORE_BIND=172.17.0.1`），`ENDPOINT` 填 `172.17.0.1:<端口>`。控制面从 S2 起读取 `OPENGENT_OBJECTSTORE__*`（`ENDPOINT` 为空表示未启用，示例见 `.env.example`）；改用外部服务时不启用本 profile，把 `ENDPOINT`、`SECURE`、`BUCKET`、`ADDRESSING_STYLE`（自建服务常用 `path`，云服务常用 `virtual`）指向它即可，桶需预先创建。

## 平台内置镜像仓库（可选，自定义镜像）

自定义镜像（PRD §9.6，D-081）的构建产物存放在平台内置仓库 `image-registry`（CNCF Distribution v3，digest 固定，profile
`images`）。它与上一节的 `registry` 是两个服务：`registry` 只给本机 Runtime 镜像使用（匿名、只在回环发布）；
`image-registry` 开启 token 鉴权，控制面是唯一的令牌签发方，租户镜像按租户隔离。

```bash
# deploy/compose/.env
COMPOSE_PROFILES=images
OPENGENT_REGISTRY_ENABLED=true
OPENGENT_REGISTRY_HOST=localhost:8080          # 镜像引用中的仓库地址：对外部署填平台域名（与 OPENGENT_PUBLIC_URL 同主机）
OPENGENT_IMAGE_BUILD_ENABLED=false             # 构建服务（CI3 起）；开启后才运行构建产物回收任务
```

- 访问：仓库不发布端口，经 Gateway 的 `/v2/` 对外提供（`OPENGENT_HTTP__REGISTRY_URL=http://image-registry:5000`），与
  token 接口 `GET /api/v1/registry/token`（realm）在同一主机上。go-containerregistry（SSH 节点）拒绝私有 IP 字面量上的
  realm，除非 realm 与仓库同主机，所以不要把仓库单独发布到另一个地址。
- 签名材料：控制面首次启动时在 `registry-auth` 卷中生成 ECDSA P-256 私钥与自签名证书（`token.key` / `token.crt`），
  仓库只读挂载证书作为 `rootcertbundle`。它与平台内部 CA 无关，节点或实例的证书不能用来伪造仓库令牌。控制面生成证书
  之前仓库会重启几次，属正常现象。更换签名材料：停止两个服务、删除卷中的两个文件后重启（已签发的令牌随之失效）。
- 仓库命名：`<仓库地址>/opengent/t-<租户 ULID>/<镜像 key>@sha256:…`；`opengent/platform/…` 为平台镜像，任何已认证主体只读。
- 拉取凭据：Docker / SSH 节点每次拉取得到单仓库、10 分钟的令牌（随 Ensure 下发，Node Agent 不落盘）；K8s 目标的
  实例命名空间中写入 `og-registry`（`kubernetes.io/dockerconfigjson`，按"目标 × 租户"签发的机器人凭据，60 天有效、
  剩余 30 天时轮换；数据库只保存哈希与 Secret Box 密文）。沙箱平台在 CI7 核对私有仓库拉取之前不调度使用自定义镜像的实例。
- 回收：构建产物不再被引用 7 天后，回收任务（`image_build.enabled` 时每小时）把构建标记为 `pruned` 并经仓库 API 删除
  manifest；blob 由仓库自己的垃圾回收释放，定期在维护窗口执行（只读模式下运行，避免与推送并发）：

```bash
docker compose stop image-registry
docker compose run --rm --entrypoint registry image-registry garbage-collect --delete-untagged /etc/distribution/config.yml
docker compose start image-registry
```

## Sub2API（可选）

模型网关的外部后端 Sub2API（`plugin_key=sub2api`，LGPL-3.0，作为独立服务运行、不修改，[arch-model-gateway.md](arch-model-gateway.md#外部-connector-与发布状态)）默认不启动；运维方选择接入时在 `.env` 中设置 `OPENGENT_SUB2API_DB_PASSWORD`、`OPENGENT_SUB2API_REDIS_PASSWORD`、`OPENGENT_SUB2API_ADMIN_PASSWORD`、`OPENGENT_SUB2API_JWT_SECRET`（可选 `OPENGENT_SUB2API_ADMIN_EMAIL`、`OPENGENT_SUB2API_PORT`，见 `.env.example`），再以 profile 启动：

```bash
docker compose --profile sub2api up -d sub2api   # 控制台与推理 API 127.0.0.1:18080；Gateway 经 http://sub2api:8080 访问
```

- **数据库**：一次性服务 `sub2api-db-init` 以平台库所有者（`OPENGENT_DB_USER`）连接平台 PostgreSQL，执行 `deploy/helm/opengent/files/sub2api-init-db.sh`（与 Helm 同一脚本，幂等）：建立专用登录角色 `sub2api`（不是超级用户，不能建库、建角色，不继承其他角色、不能 `SET ROLE opengent_app`）与它拥有的独立数据库 `sub2api`，Sub2API 的迁移只在这个库里建表。不放进平台库的独立 schema，是因为 Sub2API 0.2.16 的迁移写死 `public`（`table_schema = 'public'`、`to_regclass('public.…')`、`CREATE FUNCTION public.…`）。平台库、RLS 与 `opengent_app` 不变；`sub2api` 角色连上平台库也读不到任何表（`permission denied`），不能建表。上面四个变量缺任何一个时 `sub2api-db-init` 失败，`sub2api` 不启动。
- **Redis**：专用的 `sub2api-redis`（Valkey，AOF 持久化到卷 `sub2api-redis`）。
- **部署条件**：Compose 设置 `GATEWAY_LOG_UPSTREAM_ERROR_BODY=false`、`OPS_ENABLED=false`、`LOG_OUTPUT_TO_FILE=false`、`GATEWAY_MAX_ACCOUNT_SWITCHES=1`；Prompt Audit 在 Sub2API 控制台中，默认关闭，保持关闭。已知情况：上游出错时 Sub2API 仍把上游错误文本写到标准输出与其 `ops_system_logs` 表（无配置可关），产品负责人 2026-10-22 接受，不阻塞成员流量。
- **接入**：打开 `http://127.0.0.1:18080`，以 `OPENGENT_SUB2API_ADMIN_EMAIL` / `OPENGENT_SUB2API_ADMIN_PASSWORD` 登录，先完成"部署与运营合规承诺"的确认（运营方自己的确认；也可以管理员令牌 `POST /api/v1/admin/compliance/accept`，正文为确认语句与语言），再建 group、上游账户与推理 Key；推理 Key 按所属用户的余额计费，余额为 0 时返回 403 `INSUFFICIENT_BALANCE`。在 Admin Web 新建 Sub2API 连接，地址填 `http://sub2api:8080`，推理凭据填该 Key。
- **冒烟**：`TestRealSub2APISmoke`（`server/internal/modelgateway/connector/sub2api/smoke_integration_test.go`，`OPENGENT_SUB2API_SMOKE_URL=http://127.0.0.1:18080` 与管理员账号，完成合规确认后运行）经管理接口建 group / 假上游账户 / 推理 Key，再跑三种协议 × 流式 / 非流式与上游 400 / 429。2026-10-22 在本 profile 上通过，正文日志核对见 arch-model-gateway.md。
- **专属后端级别**：Compose 为控制面设置 `OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS`（默认 `http://sub2api:8080`，逗号分隔可加其他写法）：推理或管理地址指向本 profile 的 Sub2API 的租户连接不能使用 dedicated 管理级别，Admin API Key 不交给租户（产品决定 165，arch-model-gateway.md“专属后端级别”）。不需要时可设为空。
- **停用**：`docker compose --profile sub2api rm -sf sub2api sub2api-redis sub2api-db-init`；需要连数据一起删除时再删卷 `sub2api`、`sub2api-redis`，并在平台 PostgreSQL 中 `DROP DATABASE sub2api; DROP ROLE sub2api;`。

## 公网中继连接器（可选）

平台不能对公网开放、又要接入 E2B 时，Gateway 向外连接公网中继（D-080；中继的部署、签发与排障见 [ops-sandbox-target.md](ops-sandbox-target.md)"公网中继"）。默认不启用。

1. 中继主机上 `opengent-relay init --name hk-1 --csr-file hk-1.csr`，把 CSR 拷到平台主机。
2. 签发：`docker compose exec -T server opengent-server relay sign --name hk-1 --ca-out /tmp/platform-ca.pem < hk-1.csr > hk-1.pem`（再用 `docker compose cp server:/tmp/platform-ca.pem .` 取出 CA 证书），把证书与 CA 证书拷回中继。
3. 在 `deploy/compose/.env` 中设置 `OPENGENT_RELAY__PEERS=hk-1@relay.example.com:7443#<spki_sha256>`（多个中继用逗号分隔），可选 `OPENGENT_RELAY__CONNECTIONS_PER_PEER`（默认 2）、`OPENGENT_RELAY__MAX_STREAMS`（默认 2048），然后 `docker compose up -d gateway`。注册流量透传到 `server:8443`（`OPENGENT_RELAY__ENROLL_UPSTREAM`，Compose 已设置）。

4. 在 `.env` 中设置中继公布给沙箱的地址 `OPENGENT_RELAY_ENTRY_ENROLL_ADDR` / `OPENGENT_RELAY_ENTRY_HUB_ADDR`（必须同时填写），设置了 `OPENGENT_CREDENTIAL_PUBLIC_ADDR` 时还要填 `OPENGENT_RELAY_ENTRY_CREDENTIAL_ADDR`，然后 `docker compose up -d server`。租户管理员随后在机器详情中把沙箱目标的平台入口改为"公网中继"（ops-sandbox-target.md"按目标启用"）。

Gateway 只需要出站访问中继的 7443 端口，不新增对外端口。

## 使用实例

成员打开 `http://localhost:8080/`（用户 Web）登录后，在"我的实例"中创建并进入实例：客户端按需唤醒或启动实例，经 `:connect` 取得 `environment_url` 与配对链接，之后对实例的 HTTP 请求带 `X-OpenGent-Authorization`，WebSocket 升级带一次性 `og_ticket`（`arch-gateway-auth.md`）。

脚本访问实例时同样使用这两种凭据。`GET {environment_url}/_og/session?og_ticket=…` 建立的 `og_gw` Cookie 只能读取资源（GET / HEAD）；只有 Cookie 的写请求与 WebSocket 升级会被拒绝（D-038），因此不能再直接打开 `{environment_url}` 使用实例自带的 T3 Web。

浏览器把 `*.localhost` 解析到本机，不需要配置 DNS。

## 端到端检查

```bash
make e2e-m1a      # 独立的 Compose 项目 opengent-e2e 与临时 .env，结束后清理（E2E_KEEP=1 保留）
E2E_RUNTIME_IMAGE=opengent/runtime:<版本> make e2e-m3 # M3 成员 Web（真实 Runtime）
E2E_KUBECONTEXT=<一次性集群> E2E_RUNTIME_IMAGE=opengent/runtime:<版本> make e2e-m2 # M2：K8s 集群上的成员 Web 与 M2 检查
make e2e-m1b      # 在 e2e-m1a 之上增加 M1b 检查（CI 运行这一项）
```

平台镜像默认在镜像内编译 Go（`GO_BINARIES=go-build`）。先 `make image-binaries`（`IMAGE_ARCHS=amd64` 只编本机架构）再设置 `GO_BINARIES=go-prebuilt` 时，Compose 与 E2E 脚本只打包 `.build/images/` 中预先编译的可执行文件，复用本机 Go 构建缓存；CI 的 `e2e-m1b` 这样运行。

`e2e-m1a` 按 M1a 完成标准走完整流程并检查安全矩阵，另检查成员密钥写入实例 tmpfs、Skill 与 MCP 下发、出站代理（白名单内外、直连 IP、元数据地址、宿主机端口）；Runtime 使用 `deploy/e2e/runtime-test.Dockerfile`（真实 og-init 与 runtime-agent，T3 为替身），不调用模型。

`e2e-m1b`（`E2E_M1B=1`）再检查：Gateway 提供的 Admin Web 与 CSP；项目管理员不能管理其他项目；其他项目的密钥不可见、不可绑定，成员密钥对管理员不可见；进入租户视图写审计；租户规则 60 秒内生效、删除后撤回，元数据地址的规则被拒绝；项目管理员的放行申请审批前不生效、批准后生效；伪造 SNI 与 Host 被拦截并记录；休眠、匿名访问不唤醒、并发访问只唤醒一次、`:wake`。最后用 Playwright 在同一环境中以租户管理员与超级管理员走查 Admin Web 的全部页面（`admin-web/e2e-live`，需要 Node.js 26、pnpm 与 `pnpm -C admin-web exec playwright install chromium`）。进行中的回合不被空闲休眠打断由集成测试覆盖（存活时间最短 10 分钟，端到端不等待）；Agent 插件安装由适配器的命令行测试覆盖（e2e 镜像没有 Agent 命令行）。

`e2e-m3`（`E2E_M3=1`）复用平台准备与 Docker 机器注册，运行成员 Web 用例与（设置 `E2E_DESKTOP_ROOT` 时）桌面端用例：`member-web.spec.ts` 覆盖登录、创建与进入实例、平台请求头与 WebSocket 票据、只读智能体设置、上传与工作区、个人密钥、实例能力、Cookie-only 写请求拒绝、登出、CSP，以及不请求 T3 自己的服务（PostHog、Clerk、T3 Connect / relay，访问过的外部域名记为 annotation，C12）；`member-runtime-sync.spec.ts`（需要真实模型）覆盖回合进行中休眠：唤醒后回到同一线程、休眠前已显示的内容不丢失、同一线程可继续新回合（R6），以及线程打开期间租户管理员推送新 Skill：不重启实例，og-init 写入重载信号，同一线程的下一回合使用该 Skill（R13，Provider 进程是否被替换记为 annotation）；`member-desktop.spec.ts`（`E2E_DESKTOP_ROOT` 指向已以 `OPENGENT_REMOTE=1` 构建 `apps/server`（`vp run --filter t3 build`）与 `apps/desktop` 的 t3code 检出目录）由 Playwright 的 Electron 支持驱动开发模式的桌面端（来源 `t3code-dev://app`，`e2e-m1a.sh` 在设置该变量时让平台放行）：首次启动选择平台模式、经系统浏览器原生登录（拦截 `shell.openExternal`，在 Chromium 中完成登录，以 `open-url` 交回 `opengent://` 回调）、进入实例并完成一个回合、本地 / 平台模式往返不重启不重载（C20，首次进入本地模式时走完 T3 的本地向导）、关闭后重开仍登录并回到上次线程、退出登录。桌面端使用开发版的 Electron 用户数据目录（macOS 为 `~/Library/Application Support/opengent-dev`）与登录钥匙串，`T3CODE_HOME` 为临时目录；首次启动检查要求该用户数据目录中没有之前的开发状态，运行前请自行备份或移走。不要覆盖 `HOME`：macOS 据此查找登录钥匙串，覆盖后 safeStorage 会弹出阻塞的“找不到钥匙串”对话框。`E2E_DESKTOP_DEBUG_SCREENSHOT=<仓库外路径>` 在失败时保存桌面端截图（可能包含账号信息，默认关闭）；`member-recovery.spec.ts` 覆盖运行中回合的短时断网恢复与双客户端同步、关闭后重开、休眠后唤醒并返回最后线程、打开期间重启、审批保留、会话撤销后保留未发送草稿，以及终端回显和浏览器预览首帧，并把终端回显与浏览器按键到帧的 P50 / P95 记为 Playwright annotation（不设硬阈值）。没有真实模型供应商时，休眠和会话撤销场景验证最后草稿的路由与输入框内容；配置真实供应商后，先创建持久化线程，再严格验证恢复到同一线程。基础和恢复用例均记录本次创建的实例 ID，并在结束或失败时强制删除这些实例。配额检查只读，不按名称回收已有实例；成员默认的 2 个运行中 / 3 个总实例配额不足时明确报错。

必须先用 `make runtime-image` 从 t3code 制品构建真实 Runtime，并设置 `E2E_RUNTIME_IMAGE`；Gateway 的 `T3_ARTIFACT` 默认与 `make dev` 相同，必须包含改造版用户 Web，不能设置为 `no-t3-artifact`。需要 Node.js 26、pnpm 和 `pnpm -C admin-web exec playwright install chromium`。准备脚本默认只有假模型供应商；需要智能体回合的恢复场景必须用 `E2E_MODEL_PROVIDERS` 指向一个未提交的 JSON 文件。文件是供应商数组，例如：

```json
[
  {
    "type": "openai",
    "name": "e2e-codex",
    "base_url": "https://provider.example/v1",
    "api_key": "<secret>",
    "models": ["gpt-6-luna"]
  }
]
```

用例由租户管理员登录一次，按供应商类型（如 `openai`、`anthropic`）配置：同一租户中同类型供应商唯一，已有同类型配置会原位更新，其余未使用的准备期假供应商会被删除。随后用例按配置中的模型 slug 选择模型，并在供应商生效后才创建专用实例，因为供应商配置在实例启动时下发；应只在专用 E2E 租户使用这项替换。测试输出、截图和 trace 不记录供应商 Key。没有设置 `E2E_MODEL_PROVIDERS` 时，依赖真实智能体回合的场景会给出明确原因后跳过，休眠 / 唤醒、打开期间重启、会话撤销、终端与浏览器等不依赖模型的部分仍运行；重启后的新回合验证单独跳过。`E2E_M3_LONG=1` 额外验证静默刷新：从平台配置读取 Access Token TTL，真实空闲 `TTL + 2 分钟`（默认 TTL 为 15 分钟，因此默认等待 17 分钟）；只接受不超过 1 小时的有界 TTL。默认不运行这个长用例。实例第一次打开浏览器标签页时，T3 会下载约 100 MB 的 headless Chrome，下载完成前预览流返回 503；浏览器用例最多等待 15 分钟（`E2E_PREVIEW_START_TIMEOUT_MS` 可调整），并像用户一样在客户端放弃后点击"Reconnect"。

复用保留的环境可运行 `E2E_M3=1 E2E_BASE_URL=… E2E_STATE_FILE=… E2E_MODEL_PROVIDERS=/安全路径/providers.json pnpm -C admin-web e2e:live`；状态文件包含密码，供应商文件包含 Key，两者都应保持 0600。同一状态文件不要并发运行多个 E2E；运行前应预留一个实例的配额，用例不会删除已有实例。 API 辅助请求复用角色会话，过期仅刷新，不在每次轮询或每个场景重新登录；会话撤销用例只吊销本次创建的浏览器会话。恢复测试中的正常关闭会触发草稿持久化，审批完成以实际文件副作用验证；预览通过右侧 Browser B 打开，观测真实 `/api/preview-stream/ws` 控制消息和 JPEG 帧，失败只记录脱敏状态码与计数。`e2e-m3` 只在开发机或测试主机按需运行，**不在 GitHub Actions / CI 中运行**。

打包桌面端（平台模式 + 模型网关）：`member-desktop-gateway.spec.ts` 驱动 `OPENGENT_REMOTE=1` 打包出的桌面端（`E2E_DESKTOP_APP` 指向可执行文件，例如 Linux 的 AppImage——没有 FUSE 时加 `APPIMAGE_EXTRACT_AND_RUN=1`——或 `linux-unpacked/opengent`；设置该变量时 `e2e:live` 只选这个用例），需要部署开启 `model_gateway.enabled`（`e2e-m1a.sh` 运行时在 shell 中设置 `OPENGENT_MODEL_GATEWAY__ENABLED=true` 即可）与 `E2E_MODEL_PROVIDERS`。用例用供应商配置（优先 OpenAI 类型）建自有连接、API Key 账户、模型目录与路由组并发布，开启租户策略 `instance_model_gateway`，然后：首次启动选择平台模式，在 Chromium 中完成系统浏览器登录，`opengent://` 回调按操作系统的方式交回（Linux：检查应用登记的 URL 处理项是该协议的默认处理程序，用 `gio open` 启动第二个实例转交给已运行的应用；其他系统用 `open-url`）；实例列表；进入实例时描述符的 `capabilities.opengent` 为 `ready` / `modelsManaged`，两个 Agent 的模型选择器都列出路由组并完成一个经 `/m/` 的真实回合；保持连接时发布第二个路由组，模型选择器无需重启或重载即出现新模型（进程与渲染进程不变，耗时记为 annotation），并在同一线程用它完成回合；休眠后点击实例唤醒并回到同一线程、历史回复仍在。应用以临时的 `XDG_CONFIG_HOME` / `XDG_DATA_HOME` / `XDG_CACHE_HOME` 与 `T3CODE_HOME` 运行，不触及本机用户的配置与 URL 处理程序；仍应只在一次性容器或测试主机上运行（Xvfb + D-Bus 会话，Secret Service 可选），不要在开发者的桌面会话中运行。用例结束时删除本次实例、关闭策略并删除名称以 `e2e-dgw-` 开头的路由组与连接（开始时也清理上次中断的残留）。

M5 检查（B4、R9）：与 `E2E_M3=1` 一起设置 `E2E_M5=1` 时，在成员 Web 用例之后运行 `ogctl e2e-m1a m5`：

1. 成员新建一个实例并 `:connect`，在实例内的 T3 上用 Token Exchange 兑换凭据，检查得到成员权限、凭据只能兑换一次；
2. 租户管理员发起"仅通知"的受控访问并连接，兑换得到的会话只有 `orchestration:read`；
3. 吊销授权后，Gateway 拒绝管理员，带授权标签的 T3 会话在 2 分钟内失效，成员自己的会话不受影响。

`E2E_RUNTIME_FEATURES=trusted_issuer` 登记 Runtime 时声明受信签发方（镜像中的 t3 须包含该能力），此时检查要求两次连接得到的都是平台签发的连接断言，否则要求是 og-init 的配对凭据。准备阶段以带原因的强制方式把本次 Runtime 设为默认（验证门禁，M5 V3）。用例实现和本地静态检查不代表真实 Runtime、真实模型、桌面端或 E1 的完整验收已经完成。

模型网关验收（M6 L）：`E2E_MODEL_GATEWAY=1` 需要真实 `E2E_RUNTIME_IMAGE` 与 `E2E_MODEL_PROVIDERS`，Compose 的 `OPENGENT_MODEL_GATEWAY__ENABLED=true` 同时打开控制面与 Gateway 的 `model_gateway.enabled`；`OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER` 控制面默认为 `1h`，必须至少为 `5m`。`/p/` 与 `/m/` 都经凭据代换端点（Gateway 8446），没有 `OPENGENT_CREDENTIAL_PUBLIC_ADDR` 时实例直接拿到真实 Key、两条路径都不会经过它，所以脚本按目标设置可达的地址：K8s 用 Compose 网络中 gateway 的容器地址，设了 `E2E_K8S_PLATFORM_HOST`（SSH、OpenSandbox 或 Linux 上的 K8s）时用该地址；Docker 目标（使用 `E2E_RUNTIME_IMAGE` 时）的实例经节点出站代理访问端点，而代理在自己的网桥上、访问不到 Compose 网络与宿主机回环，脚本把代换端口单独发布在宿主机默认网桥的网关地址上（`OPENGENT_CREDENTIAL_BIND`，与对象存储相同），公开地址为 `<网关>:<E2E_CREDENTIAL_PORT>`，平台为所有实例隐式放行它。实例使用代换端点之前要先在注册服务（server 8443）兑换实例证书，注册地址同样不能是回环（代理会以 403 拒绝 `CONNECT 127.0.0.1:<E2E_ENROLL_PORT>`，实例随后以 `RUNTIME_NOT_READY`“model credential substitution did not become ready in time”失败），所以同样条件下注册端口也发布在该网关地址上（`OPENGENT_ENROLL_BIND`），`OPENGENT_ENROLL_PUBLIC_ADDR` 为 `<网关>:<E2E_ENROLL_PORT>`，平台同样隐式放行；宿主机网络中的 Node Agent 也经这个地址注册。实例在 Docker 目标上需要的平台地址只有这两个（Tunnel Hub 只用于沙箱目标的实例主动隧道）。`E2E_NODE_EXTERNAL=1`（节点在别处）时这个地址对外部节点不可达，必须同时设置 `E2E_K8S_PLATFORM_HOST`，否则脚本在启动平台前报错退出。用例 `member-model-gateway.spec.ts` 只单独运行，不需要 `E2E_M3`，步骤如下：

1. 租户策略 `instance_model_gateway` 关闭时，新实例用 OpenAI 类型的供应商（没有时用第一个供应商）完成一个回合，请求经 `/p/`。回合使用说这个供应商协议的 Agent（下称原生 Agent）：Anthropic 类型用 Claude Code，OpenAI 类型用 Codex。
2. 租户管理员用同一供应商配置建立自有连接。上游地址就是供应商的 `base_url`，以 `/v1` 结尾也可以。随后依次建立 API Key 账户、模型目录条目，以及只允许本项目的路由组，并发布路由组。目录条目与路由组成员的协议是原生 Agent 的客户端协议（`anthropic` 或 `responses`）。
3. 打开租户策略，再新建一个实例，用原生 Agent 以路由组的模型名完成一个回合，请求经 `/m/`。删除该实例后再新建一个实例，用另一个 Agent（Anthropic 供应商时为 Codex，OpenAI 供应商时为 Claude Code）以同一模型名完成一个回合：路由组对所有内置 Agent 都可用（D-078 协议转换），这一回合有意走跨协议路径。
4. 结束时（成功或失败）删除这些实例（`/p/` 回合失败时它的实例同样删除），先关闭策略，再停用路由组（已发布的路由组不能直接删除，返回 409 `INVALID_STATE`）后删除，最后删除连接；任一清理步骤失败时用例失败。本用例创建的路由组与连接都以 `e2e-mgw-` 开头，开始时先清理上次中断留下的同名前缀条目，避免它们在策略打开时进入新实例的模型列表、成为默认模型。

模型选择：平台把供应商的模型写成 T3 的自定义模型（显示名就是 slug），写在 `providerInstances` 中以驱动名为键的实例下（Claude Code 为 `claudeAgent`，Codex 为 `codex`）。同一个 slug 可以同时出现在多个实例下：已发布的路由组对 Claude Code 与 Codex 都列出，所以按 slug 搜索并点第一个匹配项会选到哪个 Agent 取决于排序（此前只配置 Anthropic 供应商时 `/m/` 回合实际选到的是 Codex，Claude Code 的 `/m/anthropic` 路径没有被验收）。用例辅助函数 `pickModel(page, provider, instance)` 因此按实例选择：打开选择器，点击侧栏中 `data-model-picker-provider=<实例 ID>` 的条目（搜索框为空时列表只含该实例的模型），点击 slug 对应的选项，再重新打开确认该实例下的选项带 `data-selected`（选中值是"实例 + 模型"）。实例默认取供应商类型对应的原生 Agent，其他用例同样按这个规则选择。

之后脚本在 PostgreSQL 中检查 `llm_usage_events`：

- `/p/` 实例至少有一条记录：成功，`protocol_path` 为原生 Agent 推理请求的路径类别（Claude Code 为 `messages`，Codex 为 `responses`；OpenAI Chat 的 `chat_completions` 只有 ACP Agent 使用，本用例不涉及），`client_protocol` 为对应的客户端协议（`anthropic` / `responses`），`usage_status=unknown`，没有路由组与 Token。`protocol_path` 存的是路径类别（CHECK 允许 `messages`、`chat_completions`、`responses`、`models`、`embeddings`、`other`、`model_gateway`），不是路由组协议名。
- 两个 `/m/` 实例各至少有一条记录：成功，`protocol_path=model_gateway`，`client_protocol` 分别为原生 Agent 与另一个 Agent 的客户端协议（取自 `/m/{protocol}`，例如 Anthropic 供应商时为 `anthropic` 与 `responses`），`usage_status=complete`，Token 大于 0，路由组、发布版本、连接、账户都与本次发布的一致。
- `/m/` 实例没有 `/p/` 记录。
- 两条路径的租户、项目、成员与 `target_scope=tenant` 都正确。

最后在 `llm_usage_*` 表的导出、全库数据导出和 server / gateway 日志中查找提示词与回答里的随机标记，要求出现 0 次。输出只有计数与布尔值。

Docker 目标的清理：脚本让 Node Agent 以 `OPENGENT_NODE_SCOPE=<Compose 项目>` 运行，它创建的实例容器、卷、实例网络与 `opengent-egress` 代理都带 `opengent.scope` 标签；出站代理只接入同一标签的实例网络，主机上其他项目（例如 `make dev` 或此前的运行）遗留的 `og-ins_*-net` 不会被接入，读另一个策略卷的旧代理会被替换（宿主机防火墙的默认拒绝与应急停止仍覆盖全部托管网络）。结束时（不设 `E2E_KEEP=1`）默认先停 Node Agent，再删除带本项目标签的容器、网络与卷，`compose down -v` 之后删除策略卷 `<项目>-egress`；主机上已经没有任何托管实例网络时再删除 nftables 表 `inet opengent`（与 Node Agent 自己的规则相同，否则保留并提示）。排障时设 `E2E_KEEP_INSTANCES=1` 保留这些资源。没有作用域标签的共用资源只删除本次运行创建的：脚本在启动 Compose 之前记录 `opengent-egress-out` 网络、策略卷与 nftables 表是否已存在。代理外网网络 `opengent-egress-out` 由 Node Agent 创建，不带作用域标签（同一主机上的部署共用这个名称），只有开始时不存在、带 `opengent.managed` / `opengent.egress` 标签且没有任何容器（包括已停止的）接入时才删除，开始时已存在的一律保留并提示（此前无条件删除，会删掉用户已有的同名网络）。策略卷只在带本 Compose 项目标签（`com.docker.compose.project`）或开始时不存在时删除。nftables 表即使是本次运行创建的，主机上仍有其他部署的托管实例网络时也保留，因为删除会撤掉它们的默认拒绝；日志写明表在开始时的状态（`present` / `absent`，本地还没有 Node Agent 镜像时为 `unknown`）以及删除或保留的原因。`CI=true` 或 `E2E_CLEAN_INSTANCES=1` 仍会删除主机上全部 OpenGent 实例（不分项目），但只删除带 `opengent.managed` 标签的容器、网络与卷，不按名称删除。

本机验收备注：OrbStack 的 Kubernetes 上 `kubectl exec` / `kubectl port-forward` 在 shell 设置了代理环境变量（`HTTP_PROXY` / `HTTPS_PROXY` / `ALL_PROXY` 及小写形式，例如指向本机 6152 的代理）时返回 502，去掉这些变量再执行，例如 `env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY -u http_proxy -u https_proxy -u all_proxy kubectl --context orbstack exec …`；`kubectl get` 等普通 API 请求不受影响。

休眠 / 唤醒耗时（G5）：`E2E_BENCH=20` 在验证之后测量每种触发方式（经 Gateway 访问唤醒、`:wake`）各 20 次，并输出 P50 / P95 与阶段拆分（排队、启动到就绪、Runtime 首个响应）。用真实 Runtime 镜像测量时加上 `E2E_RUNTIME_IMAGE=opengent/runtime:<版本>`（`make runtime-image` 构建）与 `E2E_BENCH_PATH=/`，此时跳过依赖替身的验证。测试主机验收（M1b E2）：同时设置 `E2E_RUNTIME_IMAGE` 与 `E2E_ACCEPT=1`，在真实镜像的实例中检查 git、npm、PyPI、Go 模块代理、Debian 源与模型供应商可达，白名单外域名、直连 IP 与元数据地址不可达；`E2E_STATE_FILE`（与 `E2E_KEEP=1` 一起）保留状态文件，之后可对同一环境运行 `E2E_BASE_URL=… OPENGENT_E2E_STATE=… pnpm -C admin-web e2e:live`。其他选项：`E2E_HTTP_PORT`（8080 被占用时）、`E2E_REGISTRY_PORT`（5000 被占用时，例如 macOS 的 AirPlay 接收器）、`E2E_OGCTL`（主机上没有 Go 时使用预先编译的 ogctl），见脚本头部。

外部节点（`E2E_NODE_EXTERNAL=1`，Docker 目标）：脚本不在本机注册 Node Agent，把注册参数与一次性令牌留在状态文件旁边（`<state>.node-args` / `.node-token`，0600），由另一台主机或虚拟机中的节点注册。节点在 NAT 后面时只需要主动连出：设 `E2E_K8S_PLATFORM_HOST=<平台主机的局域网地址>`，注册服务、Tunnel Hub、凭据代换端点与对象存储都发布在该地址上；本地镜像仓库也另外发布在该地址上（叠加的 Compose 文件只增加一个端口发布，回环地址保留，脚本仍经 `localhost` 推送），Runtime 按 `<该地址>:<E2E_REGISTRY_PORT>/opengent/runtime-e2e@sha256:…` 登记。仓库是明文 HTTP：Docker 模式的节点要在 `/etc/docker/daemon.json` 的 `insecure-registries` 中加入这个地址并重启 Docker（脚本会提示）；SSH 模式的节点对私有地址自动使用 HTTP。不设 `E2E_K8S_PLATFORM_HOST` 时仓库仍只在回环地址上，Runtime 按 `127.0.0.1` 登记，外部节点需要自己转发。

自定义镜像构建（`E2E_IMAGE_BUILDS=1`，本机 Docker 目标）：启用平台内置仓库（profile `images`，`OPENGENT_REGISTRY_HOST=localhost:<Gateway 端口>`）与构建服务，叠加的 Compose 文件给控制面加上 `OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS=true`；准备阶段由超级管理员把接入的机器设为 `build_enabled`（`ogctl e2e-m1a prepare --tenant-builder`），本机 Node Agent 兼作本租户的构建机。构建容器默认要求 gVisor（主机 Docker 注册了 `runsc`）；`E2E_IMAGE_BUILDS=runc` 关闭 `require_sandboxed_builders`。仓库地址是回环地址，Node Agent（宿主机网络）推送、Docker 拉取都走明文 HTTP，Docker 默认把 `127.0.0.0/8` 上的仓库视为 insecure，不需要改守护进程配置；改用非回环的明文地址（例如让 K3s 也能访问）时，Docker 节点要在 `/etc/docker/daemon.json` 的 `insecure-registries` 中加入该地址并重启 Docker。脚本只准备平台，镜像的创建、构建、发布与实例检查按 `ops-image-build.md` 手动进行（与 `E2E_KEEP=1`、`E2E_STATE_FILE` 一起使用）；结束时另外删除本次运行中构建机创建的漏洞库卷（`opengent-trivy-*`）。不能与 `E2E_NODE_EXTERNAL`、`E2E_POOL` 一起使用。

独立构建机（`E2E_IMAGE_BUILDS=pool`，与 `E2E_TARGET=ssh` 一起使用）：本机 Docker 以普通 Node Agent 接入平台资源池（超级管理员，`ogctl e2e-m1a pool-builder`），就绪后设为 `role=builder`（`ogctl e2e-m1a builder-ready`），不参与实例调度，控制面不打开 `allow_tenant_builders`；实例在 SSH 主机上。平台仓库同样是 `localhost:<Gateway 端口>`，经控制连接反向转发给 SSH 主机（与本地镜像仓库一起）。`E2E_KEEP=1` 时控制连接放在状态文件旁边（`<state>.ssh-ctl`），脚本退出后转发仍在，结束时用 `ssh -S <state>.ssh-ctl -O exit <主机>` 关闭。

Kubernetes 目标（M2 K3）：`E2E_TARGET=k8s E2E_KUBECONTEXT=<一次性集群上下文>` 与 `E2E_M3=1`、`E2E_RUNTIME_IMAGE` 一起使用时，准备阶段创建 Kubernetes 机器并让全部实例规格只允许 Kubernetes，然后以本地构建的 `opengent-e2e/{operator,egress}:<标签>` 镜像（`pullPolicy=Never`）在该集群中 Helm 安装 Operator Chart（模式 A，单副本），代替 Docker 机器注册；平台的注册、Tunnel Hub 与凭据代换地址改为 Compose 网络中 server / gateway 的容器地址（集群需能直接访问，OrbStack Kubernetes 满足），模型凭据走代换。结束时卸载 Chart，删除 `opengent-system` 与本次新建的实例命名空间。与本机另一套平台（如 `make dev`）同时运行时，用 `E2E_PROJECT`、`E2E_HTTP_PORT`、`E2E_REGISTRY_PORT`、`E2E_DB_PORT`、`E2E_MAILPIT_PORT`、`E2E_ENROLL_PORT`、`E2E_HUB_PORT`、`E2E_CREDENTIAL_PORT`、`E2E_SUBNET_PREFIX`（Compose 网段前三段）与 `E2E_IMAGE_TAG`（本地平台镜像标签）避开冲突；Docker 目标的 Node Agent 维护宿主机 nftables 表与 `opengent-egress` 容器，不能与另一套 Docker 机器同机运行。集群不能直接访问 Compose 容器地址时（Linux 主机上 Docker 拦截来自 Pod 网段的转发），设 `E2E_K8S_PLATFORM_HOST`（例如 K3s 的 cni0 网关 `10.42.0.1`），隧道端口发布在该地址并作为平台公开地址；集群不共用本机 Docker 的镜像时（K3s 的 containerd），用 `E2E_K8S_IMPORT="k3s ctr -n k8s.io images import -"` 导入 Operator 与出站代理镜像，Runtime 镜像经本地仓库拉取（K3s 需在 registries.yaml 中把 `127.0.0.1:<E2E_REGISTRY_PORT>` 配为 http 镜像源）。`make e2e-m2`（`E2E_M2=1`，需要 `E2E_TARGET=k8s` 与 `E2E_M3=1`）另启用本地对象存储（`<网段>.12:9000`，自动建桶），在成员 Web 用例之后用 `ogctl e2e-m1a m2` 在 K8s 实例上检查：租户放行规则生效（国内镜像站，与测试环境到境外站点的连通性无关），白名单外域名、直连 IP 与元数据地址被拦截；写入家目录与 Workspace 后重建（重建前快照 → 删除并重新创建 → 恢复），数据完整；休眠、唤醒后数据仍在。随后卸载 Operator，把同一集群以 API 直连（模式 B）接入：执行平台给出的 RBAC 清单，用 ServiceAccount Token 与 CA 提交凭据（API Server 默认取 kubeconfig 中的地址，控制面在容器中访问它的地址不同时用 `E2E_K8S_API_SERVER` 指定），平台部署本地构建的隧道组件与出站代理（`OPENGENT_K8S_OPERATOR_IMAGE` / `OPENGENT_K8S_EGRESS_IMAGE`），就绪后对模式 B 的实例再做同样的检查。同时按 §8.3.3 检查：Operator 安装与模式 B 凭据提交后 2 分钟内就绪；实例的 PVC / StatefulSet / Service / NetworkPolicy 齐全，休眠时 Pod 删除、PVC 保留，删除后全部清理；把隧道组件缩容 3 分钟模拟断开，恢复后对齐且没有重复资源（模式 B 的组件由平台每 30 秒重新部署，缩容会被自动恢复）；删除模式 B 的 Token Secret 后 5 分钟内未就绪、租户管理员收到通知、运行中的实例不受影响，重新执行清单后恢复。设了 `E2E_K8S_PLATFORM_HOST` 时对象存储也发布在该地址上（`OPENGENT_OBJECTSTORE_BIND`）。`E2E_SANDBOX_LEVEL=gvisor` 让规格使用 gVisor（集群配置见 `ops-k8s-target.md`）；`E2E_NO_BUILD=1` 使用已加载的平台镜像（在别处构建后 `docker load`）。对应的 Compose 变量（`OPENGENT_ENROLL_PORT`、`OPENGENT_HUB_PORT`、`OPENGENT_CREDENTIAL_PORT`、`OPENGENT_COMPOSE_SUBNET_PREFIX`、`OPENGENT_IMAGE_TAG`）见 `.env.example`。

## 对外部署：端口、域名与反向代理（OpenResty / Nginx）

平台对外只有四个 TCP 端口，处理方式不同：

| 端口 | 服务 | 协议 | 反向代理做法 |
| --- | --- | --- | --- |
| `8080`（`OPENGENT_HTTP_PORT`，默认只绑回环，`OPENGENT_HTTP_BIND` 改绑） | Gateway：平台 Web、Admin Web（`/admin/`）、API（`/api/v1`）、事件流（SSE）、实例入口（按 Host：`<实例 ID>.<env 域名>`，含 WebSocket）、端口预览域名、内置镜像仓库（`/v2/`、令牌接口 `/api/v1/registry/token`）、节点安装脚本（`/install/`） | HTTP / WebSocket | **HTTP 反向代理**（`proxy_pass http://<平台主机>:8080`），终止 TLS |
| `8443`（`OPENGENT_ENROLL_PORT`） | 节点与实例注册服务 | TLS（平台自签 CA） | **TCP 透传**（OpenResty / Nginx 的 `stream`），不要终止 TLS、不要当 HTTP 代理 |
| `8444`（`OPENGENT_HUB_PORT`） | Tunnel Hub（节点与实例的主动隧道） | mTLS | **TCP 透传**，同上 |
| `8446`（`OPENGENT_CREDENTIAL_PORT`） | 凭据代换端点（模型 Key 不进实例） | TLS | **TCP 透传**，同上 |

`5000`（仓库）、`8025`（Mailpit）、`1025`、`5432` 只在回环上发布，不要对外。`8443`、`8444`、`8446` 默认由 `OPENGENT_TUNNEL_BIND=127.0.0.1` 限制在回环；反向代理与平台不在同一台主机时，把 `OPENGENT_HTTP_BIND` 与 `OPENGENT_TUNNEL_BIND` 改为内网地址（或 `0.0.0.0` 并用防火墙限制来源为反向代理）。

域名与 `.env`（示例域名 `opengent.example.com`、`env.example.net`）：

- 平台域名 `opengent.example.com`：A 记录指向反向代理；证书用普通证书。
- 实例域名必须是**另一个可注册域名**（PRD §7.7，如 `env.example.net`），并配置泛域名 `*.env.example.net` 的 DNS 与**泛域名证书**（只能用 DNS-01 签发；nip.io、sslip.io 这类公共解析域名签不了泛域名证书，也不能解析带下划线的主机名，实例 ID 形如 `ins_01…`，会出现在主机名里）。端口预览域名 `OPENGENT_PREVIEW_DOMAIN` 同理（不能与实例域名互相包含）。
- `.env`：`OPENGENT_PUBLIC_URL=https://opengent.example.com`、`OPENGENT_PUBLIC_SCHEME=https`、`OPENGENT_ENV_DOMAIN=env.example.net`、`OPENGENT_ENV_PORT=0`（反向代理在 443 上）、`OPENGENT_ALLOWED_ORIGINS` 默认就是平台地址与 `t3code://app`；注册、Hub、凭据代换的对外地址 `OPENGENT_ENROLL_PUBLIC_ADDR` / `OPENGENT_HUB_PUBLIC_ADDR` / `OPENGENT_CREDENTIAL_PUBLIC_ADDR` 写成节点与沙箱实际能访问的 `<主机名>:8443` / `:8444` / `:8446`，`OPENGENT_TUNNEL_SERVER_NAME` 是这三个端点证书里的主机名（节点与实例连接时的 SNI，与对外地址的主机名一致）。启用内置镜像仓库时，`OPENGENT_REGISTRY_HOST` 填平台域名（令牌接口 realm 取 `OPENGENT_PUBLIC_URL`，仓库与它必须同主机）。
- OpenResty 的 HTTP 部分要点：`server_name opengent.example.com *.env.example.net;`（两个域名用同一个 upstream，或分两个 `server` 各配证书）；`proxy_set_header Host $host;`；`proxy_http_version 1.1;` 加 `Upgrade` / `Connection` 头支持 WebSocket；`proxy_read_timeout` 与 `proxy_send_timeout` 设为小时级（隧道、WebSocket 与事件流是长连接）；`proxy_buffering off;`（SSE）；`client_max_body_size 0;`（镜像仓库推送大层、文件上传）。`stream` 部分把 8443 / 8444 / 8446 各监听并 `proxy_pass <平台主机>:<同端口>`。
- 示例（1Panel 站点的 `proxy/root.conf`，`opengent.example.com` 的 `server` 已由站点生成，`/` 整个转发到平台的 Gateway；已在真实部署上验证：经 Cloudflare 橙云与 Full（strict）证书到 OpenResty 的公网 HTTPS 下，Admin Web 登录改密、各租户页面、会话保持与退出，API、SSE 事件流（`: connected` 立即送达）都正常；20 MB 的请求体在代理层不被拦截）：

  ```nginx
  location ^~ / {
      proxy_pass http://10.0.0.10:8080;
      proxy_http_version 1.1;
      proxy_set_header Host $host;
      proxy_set_header X-Real-IP $remote_addr;
      proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
      proxy_set_header X-Forwarded-Proto $scheme;
      proxy_set_header Upgrade $http_upgrade;
      proxy_set_header Connection $http_connection;
      proxy_buffering off;
      proxy_request_buffering off;
      client_max_body_size 0;
      proxy_read_timeout 3600s;
      proxy_send_timeout 3600s;
  }
  ```

  平台主机的 `8080` 只允许反向代理主机访问（防火墙或 `OPENGENT_HTTP_BIND` 绑内网地址）。
- 域名在 Cloudflare 上时：橙云（代理）只转发 HTTP(S)，`8443` / `8444` / `8446` 这三个 TCP 端口不能走它，需要灰云（仅 DNS）的主机名或直接用平台主机地址；SSL 模式为 Full（strict）时源站必须在 443 上提供有效证书，否则返回 526；免费套餐单个请求正文限制 100 MB，镜像仓库推送大层会失败，镜像仓库建议用不经代理的域名；泛域名的实例域名需要 DNS 记录与泛域名证书（Universal SSL 只覆盖一级子域名，`*.env.example.net` 这类二级泛域名要另行签发）。
- 客户端真实 IP：Gateway 丢弃客户端带来的 `X-Forwarded-*` 并按直连对端重新设置，反向代理后控制面看到的客户端地址是反向代理的地址（审计与登录限流按它计算）；需要真实客户端 IP 时目前只有推理入口（`OPENGENT_MODEL_GATEWAY__TRUSTED_PROXIES`）支持可信代理，平台 HTTP 入口尚不支持。

## 对外部署注意事项

- 对外部署的端口、域名与反向代理见上一节；`http` 只用于本机。
- `OPENGENT_SECRETS__MASTER_KEY` 丢失后已保存的模型供应商 Key 与 SSO Client Secret 无法解密；与 `platform` 卷（CA 私钥）一起备份。
- 控制面的邮件固定发往 Mailpit（`OPENGENT_MAIL__SMTP_ADDR=mailpit:1025`，不要求 TLS），邮件只能在 `8025` 的 Mailpit 网页中查看，不会送达真实邮箱。对外部署时在 `docker-compose.yml` 中把 `OPENGENT_MAIL__*` 改为真实 SMTP 服务；SSO 用户首次登录需要邮件验证，邮件未配置或发送失败时登录页提示无法发送验证邮件。
- 数据卷：`pgdata`（数据库）、`platform`（CA、初始密码文件）、`registry`、`node`。`make down` 保留数据卷；`docker compose -p opengent … down -v` 删除全部数据。
- 实例出站默认使用隔离网络 + 出站代理 + 宿主机 nftables 默认拒绝（`OPENGENT_NODE_EGRESS=proxy`，`arch-egress.md`）；开放模式只用于本地开发，不能用于对外部署。
- 升级顺序：控制面迁移后，心跳不带防火墙健康字段的旧版 Node Agent 所在节点会显示防火墙状态 `unknown`，暂停新调度与自动恢复，直到 Agent 升级。先升级 Node Agent 再升级控制面，或在维护窗口内一并升级。回滚该迁移会把 `unknown` 节点恢复为旧版的健康默认值，带序号的 Agent 在下一次心跳重新上报真实状态。
- 生产模式启动约束：`server` 与 `gateway` 均要求 `OPENGENT_DATABASE__APP_ROLE` 非空（默认 `opengent_app`），避免绕过 PostgreSQL RLS。启用自定义镜像构建（`OPENGENT_IMAGE_BUILD_ENABLED=true`）时默认要求沙箱构建机（`OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS=true`）、禁止租户构建机（`OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS=false`）；生产模式下若关闭沙箱要求而未显式开启单租户自建的 `ALLOW_TENANT_BUILDERS=true`，控制面拒绝启动（资源池 `role=builder` 始终独立强制沙箱）。
- 实例环境 ID 发布闸门（D-118）：默认保持 `pending`，**常规升级不要执行 `complete`**。仅在后续步骤 6（worker、Gateway 与配对 API 支持被动访问不唤醒）全部部署并排空旧流量与作业、且 `server` 已完成迁移后，才通过 `docker compose exec -T server opengent-server rollout environment-id complete` 开启（命令本身不代跑迁移，切回 `pending` 也不使旧版成为安全回滚目标）。

## 排障

| 现象 | 处理 |
| --- | --- |
| `make dev` 构建失败，`proxy.golang.org` 不可达 | `.env` 中设置 `GOPROXY` |
| `make dev` 构建 Gateway 时 npm 源不可达 | `.env` 中设置 `NPM_CONFIG_REGISTRY` |
| Gateway 反复重启 | 首次启动时 CA 尚未生成，等待控制面就绪；`docker compose logs gateway` |
| 实例 `failed`，`NO_CAPACITY` | 等待 `lifecycle.schedule_timeout`（默认 10 分钟）后仍没有节点可用：节点未 Ready、已封锁、防火墙状态不是 `healthy`，或剩余 CPU / 内存不足。剩余量还扣除节点上不由 OpenGent 管理的容器的资源上限（`GET /targets/{id}/nodes` 的 `external`；没有设置上限的容器不计入）。等待期间可以在操作详情中取消 |
| 实例 `failed`，`NODE_OPERATION_FAILED` | `status_message` 中是节点的错误（常见：镜像拉取失败，检查 Runtime 版本的镜像地址是否为 `127.0.0.1:5000/…`） |
| 实例 `failed`，`RUNTIME_NOT_READY` | `docker logs og-<实例 ID>` 查看 og-init / Runtime Agent 日志 |
| Node Agent 启动失败：`apply nftables rules` | 路由实例的主隔离边界需要 `nft` 与 `CAP_NET_ADMIN`（Compose 已配置 `cap_add: NET_ADMIN`）。只有节点上不存在路由实例网络时才能设置 `OPENGENT_NODE_HOST_FIREWALL=off`，此模式使用 Docker internal 网络隔离 |
| 实例启动提示必须先停止才能迁移网络 | 这是从旧版 internal 网络迁移的保护；在平台中停止该实例，等待状态稳定后再启动，持久卷会保留 |
| 实例内访问某个域名失败（DNS 解析不到） | 出站默认拒绝：在 `/egress-rules` 放行或启用对应预设；`docker logs opengent-egress` 中的 `egress blocked` 记录给出实例与目标 |
| 浏览器访问实例返回 `UNAUTHENTICATED` | 票据 60 秒有效、只能用一次；重新签发 |
