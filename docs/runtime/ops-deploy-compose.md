# 单机 Compose 部署

> 状态：有效
> 最后核对：2026-10-15（基线 fc89ce6；M3 E1）
> 关联代码：deploy/compose/、deploy/docker/Dockerfile、deploy/e2e/、.dockerignore、Makefile、scripts/e2e-m1a.sh、server/cmd/ogctl/、admin-web/e2e-live/

单机部署包含 PostgreSQL、Mailpit、本地镜像仓库、控制面、Gateway，以及可选的同机 Docker 机器（Node Agent）。适用于本地体验、演示与小规模试用；多副本部署使用 Helm（后续阶段）。

## 前置条件

- Docker ≥ 24（含 Compose v2）。Linux 主机，或 macOS 上的 OrbStack / Docker Desktop。
- 同机 Docker 机器需要 cgroup v2；Node Agent 容器使用宿主机网络与 Docker 套接字，直接访问租户网络中的实例。
- 端口：`8080`（Gateway）默认只在回环上发布（`OPENGENT_HTTP_BIND`）；`8443`（节点注册）与 `8444`（Tunnel Hub）默认由 `OPENGENT_TUNNEL_BIND=127.0.0.1` 限制在回环；`5000`（镜像仓库）、`8025`（Mailpit）、`5432`（PostgreSQL）固定只在回环上发布。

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
2. 把安装命令中 `opengent-node register` 需要的参数传给 `make node-up`：

```bash
make node-up ARGS='--enroll 127.0.0.1:8443 --hub 127.0.0.1:8444 --server-name localhost --ca-fingerprint <HEX> --token <TOKEN>'
```

Node Agent 默认以出站代理模式运行（`.env` 中 `OPENGENT_NODE_EGRESS=proxy`）：`make node-up` 同时构建出站代理镜像 `opengent/egress:local`，Node Agent 在本机创建 `opengent-egress` 容器，实例只能访问内置预设与出站规则中的地址（`/egress-presets`、`/egress-rules`）。本地开发需要实例直接出站时设置 `OPENGENT_NODE_EGRESS=open` 与 `OPENGENT_NODE_DEV=1`。其他主机上的 Node Agent 默认拉取与自身同版本的 `registry.cn-hangzhou.aliyuncs.com/opengent/egress:{版本}`（CI 工作流 `images` 在 main 与 `v*` 标签上发布 `registry.cn-hangzhou.aliyuncs.com/opengent/{server,gateway,node,egress}` 四个镜像，需要仓库 Secrets `ALIYUN_REGISTRY_USERNAME` / `ALIYUN_REGISTRY_PASSWORD`）；内网环境用 `--egress-image` 指定可拉取的镜像。

节点身份与证书保存在 `node` 数据卷中，之后 `make dev` / `docker compose --profile node up -d node` 直接复用。Gateway 镜像内置安装脚本以及 Linux amd64 / arm64 的 Node Agent 二进制，其他 Linux 主机可直接执行 API 返回的 `curl https://<平台>/install/node.sh | sudo bash -s -- …` 安装命令。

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

超级管理员 `POST /runtimes`（`image` 用 `127.0.0.1:5000/opengent/runtime@sha256:…`，Node Agent 在宿主机网络中拉取），再 `:publish` 与 `:set-default`。租户管理员 `POST /model-providers` 配置 Anthropic 兼容（Claude Code）与 OpenAI Responses 兼容（Codex）的供应商，Key 只写不读；修改后需重启实例生效。

## 使用实例

成员打开 `http://localhost:8080/`（用户 Web）登录后，在"我的实例"中创建并进入实例：客户端按需唤醒或启动实例，经 `:connect` 取得 `environment_url` 与配对链接，之后对实例的 HTTP 请求带 `X-OpenGent-Authorization`，WebSocket 升级带一次性 `og_ticket`（`arch-gateway-auth.md`）。

脚本访问实例时同样使用这两种凭据。`GET {environment_url}/_og/session?og_ticket=…` 建立的 `og_gw` Cookie 只能读取资源（GET / HEAD）；只有 Cookie 的写请求与 WebSocket 升级会被拒绝（D-038），因此不能再直接打开 `{environment_url}` 使用实例自带的 T3 Web。

浏览器把 `*.localhost` 解析到本机，不需要配置 DNS。

## 端到端检查

```bash
make e2e-m1a      # 独立的 Compose 项目 opengent-e2e 与临时 .env，结束后清理（E2E_KEEP=1 保留）
E2E_RUNTIME_IMAGE=opengent/runtime:<版本> make e2e-m3 # M3 成员 Web（真实 Runtime）
make e2e-m1b      # 在 e2e-m1a 之上增加 M1b 检查（CI 运行这一项）
```

`e2e-m1a` 按 M1a 完成标准走完整流程并检查安全矩阵，另检查成员密钥写入实例 tmpfs、Skill 与 MCP 下发、出站代理（白名单内外、直连 IP、元数据地址、宿主机端口）；Runtime 使用 `deploy/e2e/runtime-test.Dockerfile`（真实 og-init 与 runtime-agent，T3 为替身），不调用模型。

`e2e-m1b`（`E2E_M1B=1`）再检查：Gateway 提供的 Admin Web 与 CSP；项目管理员不能管理其他项目；其他项目的密钥不可见、不可绑定，成员密钥对管理员不可见；进入租户视图写审计；租户规则 60 秒内生效、删除后撤回，元数据地址的规则被拒绝；项目管理员的放行申请审批前不生效、批准后生效；伪造 SNI 与 Host 被拦截并记录；休眠、匿名访问不唤醒、并发访问只唤醒一次、`:wake`。最后用 Playwright 在同一环境中以租户管理员与超级管理员走查 Admin Web 的全部页面（`admin-web/e2e-live`，需要 Node.js 24、pnpm 与 `pnpm -C admin-web exec playwright install chromium`）。进行中的回合不被空闲休眠打断由集成测试覆盖（存活时间最短 10 分钟，端到端不等待）；Agent 插件安装由适配器的命令行测试覆盖（e2e 镜像没有 Agent 命令行）。

`e2e-m3`（`E2E_M3=1`）复用平台准备与 Docker 机器注册，只运行 `member-web.spec.ts`：成员登录、创建与进入实例、平台请求头与 WebSocket 票据、只读智能体设置、上传与工作区、个人密钥、实例能力、Cookie-only 写请求拒绝、登出和 CSP。必须先用 `make runtime-image` 从 t3code 制品构建真实 Runtime，并设置 `E2E_RUNTIME_IMAGE`；Gateway 的 `T3_ARTIFACT` 默认与 `make dev` 相同，必须包含改造版用户 Web，不能设置为 `no-t3-artifact`。需要 Node.js 24、pnpm 和 `pnpm -C admin-web exec playwright install chromium`。复用保留的环境可运行 `E2E_M3=1 E2E_BASE_URL=… E2E_STATE_FILE=… pnpm -C admin-web e2e:live`；状态文件包含密码，保持 0600。此用例不代表桌面端、真实模型对话或 E1 的全部验收已经完成。

休眠 / 唤醒耗时（G5）：`E2E_BENCH=20` 在验证之后测量每种触发方式（经 Gateway 访问唤醒、`:wake`）各 20 次，并输出 P50 / P95 与阶段拆分（排队、启动到就绪、Runtime 首个响应）。用真实 Runtime 镜像测量时加上 `E2E_RUNTIME_IMAGE=opengent/runtime:<版本>`（`make runtime-image` 构建）与 `E2E_BENCH_PATH=/`，此时跳过依赖替身的验证。测试主机验收（M1b E2）：同时设置 `E2E_RUNTIME_IMAGE` 与 `E2E_ACCEPT=1`，在真实镜像的实例中检查 git、npm、PyPI、Go 模块代理、Debian 源与模型供应商可达，白名单外域名、直连 IP 与元数据地址不可达；`E2E_STATE_FILE`（与 `E2E_KEEP=1` 一起）保留状态文件，之后可对同一环境运行 `E2E_BASE_URL=… OPENGENT_E2E_STATE=… pnpm -C admin-web e2e:live`。其他选项：`E2E_HTTP_PORT`（8080 被占用时）、`E2E_REGISTRY_PORT`（5000 被占用时，例如 macOS 的 AirPlay 接收器）、`E2E_OGCTL`（主机上没有 Go 时使用预先编译的 ogctl），见脚本头部。

## 对外部署注意事项

- 在 Gateway 前放置 TLS 终止，`OPENGENT_PUBLIC_SCHEME=https`，`OPENGENT_ENV_PORT=0`；实例域名使用与平台不同的可注册域名并配置泛域名 DNS 与证书（PRD §7.7），`http` 只用于本机。
- `OPENGENT_SECRETS__MASTER_KEY` 丢失后已保存的模型供应商 Key 与 SSO Client Secret 无法解密；与 `platform` 卷（CA 私钥）一起备份。
- 数据卷：`pgdata`（数据库）、`platform`（CA、初始密码文件）、`registry`、`node`。`make down` 保留数据卷；`docker compose -p opengent … down -v` 删除全部数据。
- 实例出站默认使用内部网络 + 出站代理（`OPENGENT_NODE_EGRESS=proxy`，`arch-egress.md`）；开放模式只用于本地开发，不能用于对外部署。

## 排障

| 现象 | 处理 |
| --- | --- |
| `make dev` 构建失败，`proxy.golang.org` 不可达 | `.env` 中设置 `GOPROXY` |
| `make dev` 构建 Gateway 时 npm 源不可达 | `.env` 中设置 `NPM_CONFIG_REGISTRY` |
| Gateway 反复重启 | 首次启动时 CA 尚未生成，等待控制面就绪；`docker compose logs gateway` |
| 实例 `failed`，`NO_CAPACITY` | 节点未 Ready、已封锁，或剩余 CPU / 内存不足；`GET /targets/{id}/nodes` |
| 实例 `failed`，`NODE_OPERATION_FAILED` | `status_message` 中是节点的错误（常见：镜像拉取失败，检查 Runtime 版本的镜像地址是否为 `127.0.0.1:5000/…`） |
| 实例 `failed`，`RUNTIME_NOT_READY` | `docker logs og-<实例 ID>` 查看 og-init / Runtime Agent 日志 |
| Node Agent 启动失败：`apply nftables rules` | 宿主机侧补充防线需要 `nft` 与 `CAP_NET_ADMIN`（Compose 已配置 `cap_add: NET_ADMIN`）；内核不支持 nftables 时设置 `OPENGENT_NODE_HOST_FIREWALL=off`（只剩 Docker 内部网络隔离） |
| 实例内访问某个域名失败（DNS 解析不到） | 出站默认拒绝：在 `/egress-rules` 放行或启用对应预设；`docker logs opengent-egress` 中的 `egress blocked` 记录给出实例与目标 |
| 浏览器访问实例返回 `UNAUTHENTICATED` | 票据 60 秒有效、只能用一次；重新签发 |
