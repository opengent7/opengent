# 平台组件与通信

> 状态：有效
> 最后核对：2026-12-02（基线提交 13de2009；补充实例环境 ID 描述符探测与 `rollout environment-id` 闸门、节点外部占用与集群成员请求量上报）。此前 2026-11-17（新增"新增 Agent 适配"清单）。此前 2026-11-07（M6 方案归档后改为指向 D-100）。此前 2026-11-05（M3 计划归档后更新引用）。此前 2026-11-05（Runtime Agent 就绪判断不把 T3 启动期间的 503 当作就绪，D-094）。此前 2026-10-29（ACP 安装失败的原因带 npm 错误码；Qwen Code 的 `customModels` 改为 Qwen Code 的 ACP 模型 ID，`/etc/qwen-code` 目录权限，A4 真实回合验收）。此前 2026-10-26（控制通道增加连接期间的 NodeInfo 能力更新）。此前同日（基线 6512cc6e；节点证书与私钥单文件原子替换，兼容旧双文件）。此前同日（成员选择 Agent 版本的界面数据 `getInstanceAgentVersions`，确认事项 321–326）。此前 2026-10-25（Agent 制品的管理员开关，确认事项 243、248–252、262–264、266：租户覆盖 CLI 来源、启动等待方式、成员选版本、兼容回退、对象回收、只拉取已验证版本、镜像结构不合规时启动失败、制品地址有效期、tarball 主机白名单、节点缓存复用时重新校验）。此前同日（Agent 制品在 arm64 的 Docker 与 SSH 节点上的真实验收通过）。此前同日（Agent 制品验收后续（确认事项 271、272、275、276）：没有发布版本的 Agent 静默使用镜像 CLI，节点下载的连接 / 响应头超时，IDE 终端带上制品目录，没有对象存储时不能改为 package 并标明不生效）。此前同日（Agent 制品的真实测试机验收：amd64 的 Docker 与 SSH 节点通过，拉取使用的受检 HTTP 客户端保留 HTTP/2（#311），对象存储丢包时节点下载受 TCP 连接超时约束；同日 Agent 制品的链接逐段解析与 SSH 挂载点经 os.Root 创建；同日 Agent 制品的拉取、上传与按版本挂载（平台开关默认 image）；同日 og-init 的系统日志缓冲与 `GET /instances/{id}/logs`；同日运行中实例的模型列表热更新：og-init `sync_models`、Runtime Agent `PUT /v1/models`、经 `capability_sync` 推送；网关专用模式下没有网关条目时 `T3CODE_OPENGENT_MODEL_GATEWAY=pending`）。此前同日（执行目标补充 Daytona、Vercel 驱动；同日 Idempotency-Key 请求指纹改为主密钥派生密钥的 HMAC-SHA256（确认事项 200）；同日基线提交 03bd57ec；M4 / M5 计划收尾："当前范围与限制"中的生命周期、用量、审计、SDK 与执行目标按已实现的能力更新）。此前 2026-10-24（实例条目列表 `GET /instances/{id}/capabilities` 返回 `managed_only`，与同步计划同一规则；同日 已确认默认做法的管理员开关：只走模型网关时 `model_gateway_unrouted_keys=block_all`；平台放行的 `T3CODE_` 密钥变量名）。此前 2026-10-23（CI6c：平台跨租户构建队列 `GET /platform/image-builds`；同日 D-080：通信路径补充沙箱经公网中继接入；同日 Codex：只拦截平台下发的 `ACCESS_TOKEN` / `T3CODE_CODEX_LAUNCH_ARGS`，成员 / 项目的同名 env 密钥照常注入）。此前 2026-10-22（M6 L：租户策略开启时只走模型网关，无路由组的协议不下发模型、ACP Agent 按网关协议判断；同日有网关条目时注入 `T3CODE_OPENGENT_MODEL_GATEWAY=1`、缺省标题生成选择按下发模型归一化；同日模型网关的启用条件与下发规则移到 arch-model-gateway.md；同日 M6 L 阶段 4：Codex `setupMode=existing` 与 managed 状态迁移、路由与策略变更的生效时机；同日 M6 L：实例经模型网关使用路由组、按 Provider 实例展开、模型变量保护与默认 / 辅助模型选择归一化；M6 A2：经审核的 ACP Agent 下发）
> 关联代码：server/internal/service/auth_native.go、admin-web/src/routes/native-login.tsx、server/cmd/、server/internal/app/、server/internal/pkg/envid/、server/internal/service/environment_id_rollout.go、server/internal/service/tenant_settings.go、server/internal/service/capability_delivery.go、server/internal/tunnel/、server/internal/cache/、server/internal/lifecycle/、server/internal/nodeagent/、server/internal/provider/、server/internal/oginit/、server/internal/snapshot/、server/internal/runtimeagent/、server/internal/service/acp_delivery.go、server/internal/service/model_provider.go、server/internal/service/model_gateway_instance.go、server/internal/service/secret.go、server/internal/domain/secret.go、server/internal/secret/secret.go、server/internal/http/idempotency.go、runtime/bin/、server/proto/tunnel/v1/、server/internal/operator/、server/internal/provider/k8s/、deploy/helm/opengent-operator/、t3code/apps/server/src/opengent/providerConfigReload.ts

本文描述已实现的平台结构（截至 M2，2026-10-18）。执行目标的统一接口见 `arch-provider.md`，K8s / K3s 见 `arch-k8s.md`。需求来源为 PRD §4、§7、§8；实现决策见 `design/decisions.md`（M1a 为 D-014 至 D-023，M1b 起见各节引用）。接口以 `server/api/openapi.yaml` 为准，协议以 `server/proto/tunnel/v1/tunnel.proto` 为准。

## 组件

| 组件 | 命令 | 职责 |
| --- | --- | --- |
| 控制面 | `server/cmd/server` | 平台 API（`/api/v1`）、认证与授权、租户 / 项目 / 成员、机器与节点、Agent 目录与 Runtime 版本、模型供应商、实例生命周期控制器（River 任务队列）、节点注册服务，以及运维子命令 `opengent-server rollout environment-id pending\|complete`（D-118） |
| Gateway | `server/cmd/gateway` | 统一入口：`/api/v1` 反向代理、Admin Web（`/admin/`，`http.admin_root`；M3 前 `/` 跳转到 `/admin/`）、节点安装文件下载、实例域名代理与平台层鉴权；承载 Tunnel Hub 与 NodeControlService（D-019、D-021） |
| Node Agent | `server/cmd/node` | `opengent-node register / run`：经隧道接收指令，用 Docker Provider 管理实例容器、卷与网络，上报心跳、实例状态与对账结果 |
| Operator | `server/cmd/operator` | K8s / K3s 目标（模式 A）：在目标集群中以 Deployment 运行（`opengent-system`，Lease 选主），以整个集群为一个节点接入 Tunnel Hub，把指令写成 `AgentInstance` 并调和为集群资源（`arch-k8s.md`） |
| og-init | `server/cmd/og-init` | 实例容器的 PID 1 之后的极小 root 进程：以对应用户启动 Runtime Agent 与 T3，代签配对凭据（D-010、D-020） |
| Runtime Agent | `server/cmd/runtime-agent` | 实例内伴随进程：转发端口与控制 API，把平台配置交给 og-init 启动 T3 |
| 出站代理 | `server/cmd/egress` | 每个 Docker 节点一个 `opengent-egress`：DNS 引流与 SNI / Host 判定的白名单代理（`arch-egress.md`） |
| Admin Web | `admin-web/` | 租户管理员与超级管理员的管理界面，构建产物打包进 Gateway 镜像（`guide-admin-tenant.md`、`guide-admin-platform.md`） |
| ogctl | `server/cmd/ogctl` | 命令行工具：登录、调用 API、端到端检查（`make e2e-m1a` / `make e2e-m1b`）与唤醒耗时测量 |

所有组件共用一个 Go module；PostgreSQL 是唯一必需的有状态依赖（River 也在 PostgreSQL 中）。

## 通信路径

```text
浏览器 / 客户端 ──HTTPS──► Gateway ──HTTP──► 控制面（/api/v1，Gateway 重设 X-Forwarded-*）
                             │
                             ├─ 实例域名 {id}.{env_domain} ──► Tunnel Hub ──OpenData 流──► Node Agent ──► 实例 7443（mTLS）──► 回环 3773 T3
                             │
控制面 ──mTLS gRPC──► Gateway NodeControlService（SendControl / Dial）──► Tunnel Hub ──► Node Agent
                                                         └─ Dial ──► 实例 7444（Runtime Agent 控制 API）
Node Agent ──mTLS gRPC（出站）──► Tunnel Hub（Connect 控制流 + 每条数据流一个 OpenData 流）
Node Agent ──TLS（固定 CA 指纹）──► 控制面注册服务（一次性注册令牌换节点证书）
沙箱实例（platform_entry=relay）──TCP──► 公网中继 :8443/:8444/:8446 ◄──mTLS gRPC（出站）── Gateway 中继连接器
                                          （只透传，TLS 仍在实例与注册服务 / Hub / 代换端点之间，D-080）
```

### 节点隧道（D-015）

- 首次接入：安装命令带注册服务地址、Hub 地址、服务名与平台 CA 指纹；`opengent-node register` 用一次性注册令牌（24 小时有效）提交 CSR，换取平台内部 CA 签发的节点证书（URI SAN `opengent://node/<节点 ID>`，30 天有效，剩余不足三分之一时经 Hub 自动续期）。私钥不离开节点。
- 节点身份落盘：`node.pem` 同时保存证书链与私钥（0600），先写同目录临时文件并同步，再通过一次 rename 替换，避免中途退出留下不匹配的证书和私钥。读取兼容旧版 `node.pem` + `node-key.pem`；首次成功轮换后使用单文件格式。旧私钥文件保留供升级期间已开始的读取使用，新格式不再依赖它。
- 控制通道：节点先发 Hello（主机、版本、部署形态、沙箱运行时、cgroup 版本、容量），Hub 回 HelloAck（心跳间隔默认 15 秒）。之后节点发心跳、实例状态、指令结果与全量对账，连接期间每分钟重新读取节点信息，与上次上报的不同时发 NodeInfo（沙箱运行时、容量、外部占用 `external`、K8s 集群信息，控制面只更新能力列，不重连）；Hub 发 EnsureInstance、StopInstance、DeleteInstance、OpenStream。容量口径区分两项（D-115）：`NodeInfo.external` 是不由 OpenGent 管理的负载占用（Docker 节点为非平台容器设置的 CPU/内存上限之和，无上限容器不计；systemd 节点为 0；K8s / K3s 为就绪节点上非实例 Pod 的有效请求量之和，含边车 init、普通 init 峰值、`Spec.Resources.Requests` 与 RuntimeClass overhead），计入节点总已分配量；`ClusterNode.requested` 是集群每个成员节点上**全部**非终态 Pod 的有效请求量之和，供调度器核对至少一个就绪成员能放下规格（控制面保存前 500 个成员节点，并在截断前汇总真实节点总数、就绪节点数与全部就绪架构 `node_count` / `ready_node_count` / `ready_arches`；超过 500 个时标记 `nodes_truncated=true`——或旧记录未带该标记但成员列表已满 500 个时——退回按集群总量判断并交由 Kubernetes 调度器作最终决定；旧版 Agent 未上报 `external` 或 `requested` 时解码为 0，仍按各就绪成员的 `allocatable` 做单节点适配检查）。
- 断线重连：指数退避，1 秒起、上限 30 秒；节点状态按最后心跳计算，超过 2 分钟为 NotReady，期间实例保持原状态。连上隧道及每个心跳周期均发送全量对账。控制面只在实际状态、详情或恢复退避记录变化时更新实例；稳定的重复上报不写实例行，连续未上报的实例只在首次转为 `missing` 时写入。节点心跳时间仍持续更新。
- 宿主机重启：Node Agent 安装默认拒绝防火墙后才连接 Hub。全量对账中，仅对控制面状态和期望状态均为 `running`、节点连续报告 `stopped`、达到恢复等待时间且无进行中操作的实例排入系统重启操作，重新下发配置。首次停止至少等 15 秒再次确认，重复故障按 15 秒起指数退避、最长 15 分钟；持续运行 5 分钟后重置退避。等待期间重新检查期望状态与节点防护健康；已停止、休眠、待删除、失败或缺失的实例不自动启动（D-041）。
- 被移除的节点即使证书有效也被拒绝连接；已在线的会话在下一次心跳时断开。
- 数据流：Hub 发 OpenStream，节点连到实例端口后回连一条 OpenData 流（HTTP/2 多路复用），两端适配为 `net.Conn`；关闭有界（发送 fin 后最多等待 2 秒）。

### 沙箱平台目标与实例主动隧道

沙箱平台目标（PRD §8.8）、实例证书与实例主动隧道、Provider 接口与一致性测试见 `arch-provider.md`。目标的平台入口（`platform_entry`：直连平台公布的地址，或经公网中继 `tunnel.relay_entry`）决定实例拿到的三个地址与沙箱的出站放行，见 `ops-sandbox-target.md`"公网中继"。

### K8s / K3s

模式 A（Operator）与模式 B（API 直连，D-060）的调和、资源映射与凭据健康检查见 `arch-k8s.md`。

### 控制面访问节点（D-021）

Tunnel Hub 在 Gateway 中，控制面经 Gateway 的 NodeControlService 访问节点：`SendControl` 转发控制消息，`Dial` 打开到实例端口的数据流。该服务要求 mTLS，只接受平台组件证书（URI SAN `opengent://platform/<名称>`），节点证书即使由同一 CA 签发也被拒绝。多副本时（D-053）每个副本的 Hub 把连在本副本上的节点写入隧道归属表（Redis，`节点 → 本副本 NodeControlService 地址`，45 秒有效、每 15 秒续期，会话结束时比较后删除）；`tunnel.Router` 让任一副本都能到达任意节点：节点在本副本时直接经 Hub，否则以平台组件证书转发到持有隧道的副本，转发请求带 `x-opengent-forwarded` 元数据，接收方只在本地处理。控制面的 NodeControlService 请求与 Gateway 的实例代理都经 Router。单副本时没有归属表，Router 等同于 Hub。

生命周期控制器不直接发送控制消息，而是经 `lifecycle.Provider` 驱动实例所在的执行目标（PRD §8.1，D-046）：`Ensure` / `Stop` / `Delete` 只下发这一次尝试（`<操作 ID>.<命令序号>`，同一操作内单调递增，与各阶段重试预算分离），结果由节点经 NodeService 回报到操作记录，控制器在等待阶段读取；`Dial` 打开到实例端口的连接。Docker 节点由节点型实现 `provider/node` 承担，它把这些调用转为上面的 EnsureInstance / StopInstance / DeleteInstance 与 `Dial`。出站策略等节点级消息仍直接经 NodeControlService 下发。

### 实例内控制：平台推送（D-020）

Runtime Agent 监听两个 mTLS 端口，只接受平台 CA 签发的客户端证书：

| 端口 | 用途 |
| --- | --- |
| 7443 | 转发到回环 `127.0.0.1:3773` 上的 T3 Runtime（Gateway 经此访问 T3） |
| 7444 | 控制 API：`PUT /v1/config`（下发配置并启动 T3）、`POST /v1/pairing`（签发配对凭据）、`POST /v1/sessions:revoke`、`GET /v1/status`（就绪：T3 已能响应 HTTP 请求；T3 启动期间先监听端口、对请求回 503，这段时间不算就绪）、`GET /v1/activity`（活跃度，D-030）、`POST /v1/drain`（停止前排空 T3，D-044）、`POST` / `GET /v1/snapshot` 与 `/v1/restore`（快照与恢复的异步任务，M2 S3，`spec-snapshots.md`）。除 `/v1/status` 外只允许平台组件证书 |

og-init 只向 Runtime Agent 开放固定操作：启动 / 停止 T3（写配置与环境变量）、以 agent 身份安装 ACP Agent 的固定制品（`install_acp`，见下文"经审核的 ACP Agent"）、以 agent 身份打包 / 恢复持久卷（快照，明文以分帧的流经 init.sock 交给 Runtime Agent 加密）、签发成员配对凭据、吊销 T3 会话、查询状态，热同步能力（`sync_capabilities`，成功后写入 Provider 重载信号，见下文"下发到实例"），运行中更新模型列表（`sync_models`：只接受合并写入 T3 设置文件、且只含 `providerInstances` 的补丁，不重启 T3，见下文"生效时机"），以及签发只读（`issue_reader_session`，`orchestration:read`）会话供读取编排状态、签发排空（`issue_drain_session`，`environment:maintain`，10 分钟）会话供调用 T3 的 `/api/opengent/drain`。另有 `logs`：og-init 把自己、Runtime Agent 与 T3 写到标准输出的行（容器日志的同一份内容，R12 约定只含系统日志；code-server 的输出不进入）同时保存在内存中最近 2000 行（每行至多 2 KiB，进程重启后清空），Runtime Agent 经平台专用端口 `GET /v1/logs?tail=` 返回，控制面以 `GET /instances/{id}/logs` 提供给项目管理员与租户管理员（审计 `getInstanceLogs`，平台不保存日志）。对所有执行目标相同，旧版镜像没有该接口时为 `INVALID_STATE`（`runtime_unsupported`）。

Runtime Agent 的服务端证书为启动时自签，客户端不校验；安全边界是客户端证书校验与租户网络隔离。

- **实例环境 ID 与描述符确认（D-118）**：平台按固定命名空间 UUID 与实例 ID 计算稳定的 UUIDv5 `environment_id`（`internal/pkg/envid`）。每次启动 T3 前，`og-init` 的 `BeforeStart` 钩子以 agent 身份将该 UUID 原子写入 `~/.t3/userdata/environment-id`（旧镜像会忽略该文件并生成随机 ID）。实例进入 `running` 时，控制面在同一事务内把 `environment_id_status` 重置为 `confirming`、写入新的运行标识 `environment_id_run_op_id` 并入队 `environment_id_probe` 任务；任务经 `Provider.Dial` 连接实例 `7443`（mTLS）读取公开描述符 `GET /.well-known/t3/environment`，比对返回的 `environmentId` 后在运行标识仍一致且发布闸门为 `complete` 时写回 `applied` 或 `outdated`。发布闸门 `platform_settings.environment_id_rollout` 为 `pending`（默认）时，在途任务仍可能读取描述符但写回被丢弃，每 5 分钟的后台补采暂停，API 与事件流统一对外暴露 `confirming` / `environment_id_pending=true`；运维切到 `complete` 时先在锁内将所有非 `purged` 实例重置为 `confirming` 并更换运行标识、推进事件同步水位并广播 `resync`，此后周期补采分批扫描仍为 `confirming` 的运行实例。

## 实例容器（Docker）

- 出站代理模式（默认）下每个实例一个网络 `og-{instance}-net`（/28），网络中只有实例与本节点的出站代理。启用宿主机 nftables 时保留默认路由，由先行安装、覆盖当前地址池与既有托管路由子网的默认拒绝规则拦截并记录直接 IP 请求；显式关闭 nftables 时使用 Docker 内部网络，且拒绝复用已有路由网络（D-041、arch-egress.md）。开放模式（仅开发）下每个租户一个网络 `og-{tenant}`，`icc=false`，分配 /24。地址都来自 Node Agent `--subnet-pool` 指定的固定地址池。
- 两个持久卷：`og-{实例}-home`（`/home/agent`）与 `og-{实例}-workspace`（`/workspace`）。
- 加固：cap-drop ALL 只加 SETUID / SETGID、no-new-privileges、只读根文件系统 + tmpfs、pids / CPU / 内存限制、可选沙箱运行时（runsc）；不发布端口，不使用 `docker cp`；规格摘要变化时重建容器、保留卷。路由实例禁用 Docker 自动重启，由上述对账流程恢复；内部网络与开发开放模式保留 `unless-stopped`。旧内部网络只能在实例停止后迁移，保留 home / workspace 卷。
- 进程身份：og-init（root，只有 SETUID / SETGID）→ Runtime Agent（og-runtime，uid 10002）与 T3（agent，uid 10001）。init.sock 按对端 uid 只对 og-runtime 开放；家目录写入与发信号都以目标用户身份执行。密钥只经套接字进入 og-init 内存、T3 进程环境与 `/run/opengent/secrets`（归 agent 所有的 tmpfs，0700、noexec），不进入进程参数、持久卷与日志。
- Runtime 镜像（`runtime/Dockerfile`）：T3 nightly、Codex、Claude Code 预装；入口 tini → og-init。基础镜像 `node:24-trixie-slim` 按多架构 index digest 固定，升级时用 `docker buildx imagetools inspect` 取新 digest，标签与 digest 一起改，再跑 Runtime 冒烟检查（`ops-t3code-sync.md` 第 3 步）。Runtime 版本必须以固定 digest 登记，新实例使用唯一的默认版本。

## 密钥与模型供应商（D-022、D-032）

- 密钥分租户 / 项目 / 成员三个作用域（`/secrets`），类型 `env`、`file`、`api_key`，值信封加密（D-018），接口只返回元数据与末 4 位。实例所有者把可用的 `env` / `file` 密钥绑定到实例（`secret_ids` 或 `/instances/{id}/secret-bindings`）。每次下发配置时重新判定可用性：租户级密钥对实例所在项目开放、项目级密钥属于该项目、成员级密钥属于所有者，且所有者仍是项目成员。写一条 `useInstanceSecrets` 审计（含跳过的密钥）。Runtime Agent 把密钥交给 og-init，由它以 agent 身份写入 `/run/opengent/secrets`（整体替换），`env` 类型同时进入 T3 环境并设置 `OPENGENT_SECRETS_DIR`。

模型供应商为租户级，每种类型一条：`anthropic`（Claude Code）、`openai`（Codex，Responses API），可限定项目（`allowed_project_ids`），Key 保存为租户级 `api_key` 密钥并以 `secret_id` 引用。实例启动的配置阶段，控制面解密本项目可用的供应商并下发与 Agent 无关的条目（同一操作只解密一次并写一条 `useModelProviderKeys` 审计）；Runtime Agent 的适配层（`internal/runtimeagent/adapter/<agent>`）生成 Claude Code 的 `ANTHROPIC_*` 环境变量、Codex 的 `~/.codex/config.toml` 托管段（只引用 `OPENAI_API_KEY`，保留成员的其他设置）与 T3 `settings.json` 的 `customModels`（合并，保留其他设置）。修改供应商需要重启实例生效。

### 模型供应商与模型网关

实例经模型网关使用租户已发布的路由组（M6 L）的启用条件（租户策略 `instance_model_gateway`、部署开关、Runtime Agent 报告 `model_gateway`）、路由组过滤、每个客户端协议一条网关条目（Claude Code `anthropic`、Codex `responses`、Qwen Code 等 `chat`；写 `useModelGatewayRoutes` 审计）以及“策略开启时只走网关、无路由组不下发模型”的规则见 [arch-model-gateway.md](arch-model-gateway.md#实例接入)。供应商的 Key 在策略开启时不下发也不解密；策略关闭时保持原有模型供应商行为。下面是实例侧的处理：

- Runtime Agent 的 `Expand` 按 T3 Provider 实例展开（`resolveModelSources`）：策略开启时只接受网关条目，每个实例取所用协议的来源；没有条目的协议没有模型列表；同类型的供应商或同协议的网关条目重复时拒绝配置。
- Runtime Agent 写入 T3 设置时，若默认模型或标题生成、源码写入、评审指南等辅助模型选择不在该 Provider 实例下发的模型列表中，就改为列表中的第一个模型；仍在列表内的成员选择保持不变，空列表不改动。设置中没有标题生成选择时，T3 按内置默认（`codex` 的 `gpt-6-luna`）解码；该默认不在下发的 Codex 模型列表中时，og-init 显式写入列表中的第一个模型（保留默认的 `reasoningEffort=low`），新实例的标题生成不会向 `/m/` 请求未下发的模型。该规则同时适用于 `/p/` 代换与 `/m/` 模型网关。
- 模型变量保护：平台托管实例的模型时（凭据代换，或模型网关），`ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_API_KEY`、`ANTHROPIC_MODEL`、`OPENAI_BASE_URL`、`OPENAI_API_KEY` 中对应类型（`domain.ModelEnvType`）的 `env` 密钥不能绑定到实例（`domain.ValidBindingEnvName`，`INVALID_ARGUMENT`、`details.reason=managed_model_env`）。绑定时按项目可用的供应商（按能代换、能隔离估计下发方式；直接注入方式但租户不允许或实例在资源池上时也算托管）与路由组判断；直接注入或项目没有该类型的平台模型时允许（成员自带 Key）。迁移前已有的冲突绑定照常下发为密钥文件，启动时 `Expand` 不把它注入托管的变量。
- 没有路由组的协议（产品负责人 2026-10-24，待确认第 31 项）：租户安全策略 `model_gateway_unrouted_keys` 默认 `allow_member_keys`，只走模型网关时没有可用路由组的协议不算托管，成员可以绑定自带 Key；`block_all` 时（只在 `instance_model_gateway` 开启时生效）全部模型变量都视为托管：`managedModelTypes` 返回 anthropic 与 openai，绑定时拒绝（`managed_model_env`）；已有的绑定在生成实例配置时由控制面去掉变量名（`withholdModelEnv`，密钥文件照常写入，`useInstanceSecrets` 审计带 `withheld_env_names`），旧版 Runtime Agent 同样生效。成员在实例内仍能修改 Agent 的配置文件，真正限制模型访问要靠出站规则。
- `T3CODE_` 密钥变量名（产品负责人 2026-10-24，待确认第 46 项）：`T3CODE_` 前缀默认保留。超级管理员可以在平台设置 `platform_settings.secret_env`（`GET/PUT /platform/secret-env-settings`，写审计 `updateSecretEnvSettings`）中放行，但只能从 `domain.BindableT3EnvCandidates` 中选（目前只有 `T3CODE_CODEX_LAUNCH_ARGS`；T3 的鉴权、监听地址、遥测、平台模式与平台托管的 `T3CODE_` 变量不能放行），租户不能再放宽。放行后成员、项目与租户可以新建该变量名的 env 密钥并绑定；撤销后不能再新建与绑定（`reserved_env_name`），已绑定的在生成实例配置时跳过（`skipped_secret_ids`），变量名不变时仍可修改名称与描述。Runtime Agent 注入 `T3CODE_CODEX_LAUNCH_ARGS` 前丢弃启用 ChatGPT Token Sharing / 个人订阅的参数（`codex.TokenSharingLaunchArgs`，R8）。T3 平台模式目前仍会移除该变量，需要 t3code 配合改动后才生效。

- Codex 平台绑定（M6 L 阶段 4，plan-model-gateway-plugins §7.1）：平台写入的 `providerInstances.codex.config` 固定 `setupMode=existing`（代换、模型网关与直接注入都一样），T3 的 `CodexDriver` 走非 managed 分支，使用 `config.toml` 中的托管供应商（`model_provider` 与 `model_providers.<平台键>`，base_url 指向回环模型端点）与占位凭据；T3 平台策略也会把残留的 `managed` 改写为 `existing`。`providerInstances` 每次启动整体替换，旧 managed 实例的设置不会保留。T3 managed 分支使用的 `ACCESS_TOKEN`（Token Sharing 供应商的 `env_key`）与 `T3CODE_CODEX_LAUNCH_ARGS` 在平台配置 Codex 时只拦截平台下发的值：控制面下发的同名变量被移除（Runtime Agent 日志给出不含值的警告）；成员 / 项目绑定的同名 `env` 密钥照常注入，保留兼容（产品负责人 2026-10-23 决定；`T3CODE_` 仍是 env 密钥的保留前缀，因此实际可绑定的只有 `ACCESS_TOKEN`）。托管模型变量（`ANTHROPIC_*` / `OPENAI_*`）的保护不变。t3code#42 平台模式的纵深防御（删除这两个变量）需在 t3code 仓库相应调整为只移除平台写入的值。
- managed 状态迁移：og-init 处理 `start_runtime` 时，写入配置之前先以 agent 身份检查残留的个人订阅凭据（`scrub-subscriptions --dry-run`）：`~/.claude/.credentials.json`、含 ChatGPT tokens 的 `~/.codex/auth.json`、`~/.qwen/oauth_creds.json`，以及 T3 自有的 Codex ChatGPT 凭据（`~/.t3/userdata/secrets/provider-auth-<sha256("13:codex-chatgpt"+实例 ID)>.bin`，实例为 `codex` 与设置中仍在的其他 codex 驱动实例）和 shadow home 中含 ChatGPT tokens 的 `auth.json`（`~/.t3/userdata/providers/codex/*/shadow/auth.json`）。有残留时先停止 T3（运行中的 managed 会话不能在删除后写回凭据），删除这些文件后再写配置、启动 T3；删除失败时 `start_runtime` 失败、T3 保持停止，控制面按启动失败重试，平台 Provider 不会以旧的 managed 状态启动。没有残留时不停止 T3，重复应用、重启与唤醒都是空操作。只删除凭据文件：`CODEX_HOME` 中的会话、SQLite、worktree、Skill、插件与 `config.toml` 的非托管键，T3 的线程数据库与其他密钥都保留。og-init 每分钟的周期清理使用同一份列表。

生效时机（M6 L 阶段 4）：Gateway 对 `/p/` 与 `/m/` 的每个请求都查库校验（实例证书、实例状态、所有者的账号 / 租户成员 / 项目成员状态、项目状态、路由组、连接、账户、供应商的项目范围，见 [arch-gateway-auth.md](arch-gateway-auth.md#撤销与生效时机)），这些变更在提交后的下一个请求生效，不需要重启实例。实例配置中的内容只在下一次配置下发时生效：控制面在每个启动类操作（`start`、`wake`、`restart` = 排空 → 停止 → 启动、`rebuild`、`restore`）的 configure 阶段重新调用 `InstanceConfig`，同一操作的重试复用同一份快照。因此路由组发布 / 停用 / 改项目范围、租户策略 `instance_model_gateway`、模型供应商的模型列表与下发方式改变后，运行中实例的模型列表（T3 `customModels`）、协议走网关还是供应商、Codex 的 `config.toml` 托管供应商要等实例重启（或休眠后唤醒）才更新；在此之前，已撤销的路由组在 Gateway 上已经返回 `404`，模型选择器中仍会列出它。例外是网关专用模式下的模型列表：这些变更（以及租户安全策略的写入）放入租户的 `capability_sync` 任务，任务对每个运行中实例推送能力后再推送模型网关条目（`PUT /v1/models`，条目与启动配置相同，`ModelProviderService.InstanceGatewayModels`）。Runtime Agent 以最近一次启动配置替换网关条目后重新展开：只有 T3 设置的 `providerInstances` 不同时（进程环境、其余文件与 Codex 托管端点不变；`ANTHROPIC_MODEL` 等默认模型变量除外，T3 每个回合显式传模型）经 og-init `sync_models` 合并写入，T3 的设置监视把新列表推送给已连接的客户端，不重启、不中断回合，默认 / 辅助模型选择照常归一化；否则（协议增减、启动配置不是网关专用）返回 `restart_required`，仍等下一次启动类操作。旧版 Runtime Agent 没有该接口时跳过；漏掉的变更由 15 分钟的周期对账补上。

供应商存在 `secret_id` 时，下发的 Key 与接口返回的末 4 位均以引用的密钥为准；供应商表中的兼容副本只供没有密钥引用的旧记录读取。创建或切换密钥引用与轮换密钥共用行锁，避免并发操作写入过期副本。

## Skill、MCP 与 Agent 插件（D-033）

- 条目：Skill（租户公用 / 项目自用，版本为 zip 包）、MCP Server（同两级，stdio 或远程配置，值引用密钥）、Agent 插件（只有租户公用，`claude-code` / `codex`，版本经租户管理员确认后发布）。包存 PostgreSQL（≤ 10 MB），确定性重新打包并记录 SHA-256；Git 来源由控制面以 HTTPS 拉取（拒绝内网与元数据地址），可按插件市场名称选择插件。
- 插件版本登记时生成审查摘要（命令、子 Agent、钩子及命令、Skill、MCP Server、环境变量、域名）；摘要中的环境变量都在插件的 `secret_refs` 中选择了对全部项目开放的租户级密钥后才能 `:approve`，批准时重新校验引用。发布后修改引用仍须满足当前版本的必需变量；仍被插件引用的密钥不能收窄项目范围。下发时若必需密钥缺失或已不可用，跳过该插件，并在 `useCapabilitySecrets` 审计中记录 `skipped_plugin_ids`。
- 下发方式：租户层（`default` / `optional`，插件缺省 `optional`）与项目层覆盖（还可 `disabled`）；实例上可见的条目要求启用、有发布版本、项目中未停用；是否启用以成员的设置为准，否则跟随下发方式。拉黑只有租户管理员；被 MCP 或插件引用的密钥不能撤销。
- 普通成员查询租户公用条目时，按所选项目的下发方式过滤被停用的条目；未指定项目则只要所属任一项目仍启用即可见，详情与版本入口使用相同规则。项目管理员和租户管理员保留管理所需的停用条目视图。
- 下发到实例（D-034）：启动时随配置下发，变更后由 `capability_sync` 任务推送（`PUT /v1/capabilities`，不重启 T3；需要新的环境变量时返回 `restart_required`）。密钥只进入 T3 进程环境，配置中只引用变量名。og-init 以 agent 身份写入：

| | Claude Code | Codex |
| --- | --- | --- |
| Skill | `~/.claude/skills/<名称>` → 符号链接到 `~/.opengent/skills/<名称>` | `~/.codex/skills/<名称>` → 符号链接到同一份 |
| MCP | `~/.claude.json` 的 `mcpServers`（`${VAR}`） | `~/.codex/config.toml` 的 `mcp_servers`（`env_vars`、`env_http_headers`；不支持 SSE） |
| 插件 | 本地市场 `~/.opengent/marketplaces/claude` + `claude plugin marketplace add / install / update / uninstall` | 本地市场 `~/.opengent/marketplaces/codex` + `codex plugin marketplace add`、`codex plugin add / remove` |

  远程 MCP 与插件需要的域名由管理员确认后才加入出站白名单（S3，见 arch-egress.md）。托管的 Skill 只在 `~/.opengent/skills` 存一份（带 `.opengent-managed.json`、只读），各 Agent 的 Skill 目录中是指向它的符号链接；默认允许成员自行添加时，成员自己的同名目录或链接不覆盖；配置文件只替换平台上次写入的条目（状态在 `~/.opengent/state`），MCP 来源信息写入状态文件；共用配置文件保持可编辑，已托管条目修改后会在下一次同步恢复。成员的条目保留，首次遇到同名冲突时跳过并在 Runtime Agent 日志中警告。插件版本改写为 `<原版本>-og.<平台版本>`，版本未变化时不执行 Agent 命令。Codex 的平台模型供应商也以托管键写入 `config.toml`。

仅托管策略（M5 P2，PRD §9.8）：租户安全策略 `allow_member_capabilities=false` 时，控制面下发 `managed_only=true`。策略写入与租户级 `capability_sync` 任务在同一事务提交，运行中的实例立即安排同步，离线实例在下次启动时读取策略；每 15 分钟的补偿同步也执行检查。每次同步移除 Claude Code / Codex Skill 根目录下无平台来源标记的个人目录或链接（包括 Codex 的 `~/.agents/skills`，只移除链接本身），移除非托管 MCP 配置（包括 Claude Code 记录的项目级 MCP），并在 Agent 原生插件设置中禁用非平台市场的插件，保留缓存。平台托管条目继续同步，个人同名冲突会被清理后由托管条目替代；恢复允许策略后保留个人条目，但不会恢复已删除条目或自动重新启用已禁用插件。这是“策略 + 检测 + 审计”，不递归扫描工作区，也不阻止成员在两次同步之间重新添加。

成员客户端从实例条目列表（`GET` / `PATCH /instances/{id}/capabilities`，实例所有者）的 `managed_only` 读取该状态，不再单独读取租户策略。它与同步计划的 `managed_only` 由同一函数计算（`service.instanceManagedOnly` → `domain.SecurityPolicy.CapabilitiesManagedOnly`），目前只取决于租户策略，没有项目或实例级覆盖；以后增加覆盖时只改这一处，两边同时生效。

清理结果经 og-init 和 Runtime Agent 返回 `removed` 名称列表；控制面记录系统审计 `removeUnmanagedCapabilities`，资源为实例，参数仅含 `removed` 与 `count`，不含文件内容、密钥或配置值。启动同步与部分同步失败中已经完成的清理也返回并写审计。

热同步后让运行中的 Agent 加载新配置（R13，D-045）：og-init 在热同步成功（或适配器部分失败）且计划内容（不含版本号）与 T3 已加载的不同，或本次移除了个人条目时，以 agent 身份写入 `~/.t3/opengent/provider-config-reload`；平台模式的 T3 每 2 秒读取该文件，内容变化时把所有 Provider 会话标记为"空闲即重建"：没有进行中回合的立即释放，忙碌的在回合结束后立即释放，后台任务未结束时与空闲回收一样延后。下一个回合经恢复路径重新打开会话（Claude 续接原会话，Codex `thread/resume`），线程上下文保留，进行中的回合不受影响。启动时的同步不写信号（T3 随后启动即读取新配置）；补偿同步内容不变且没有清理个人条目时不写；写入失败只在同步结果中给出警告，下一次同步重试。需要新环境变量（`restart_required`）的条目仍要等 T3 重启后才可用。

控制面启动时和此后每 15 分钟还会向运行中的实例安排补偿同步。周期扫描仅对尚未结束的任务去重，已完成任务不阻止下一轮；普通变更任务独立入队，每个实例的同步失败由 River 重试。

启动时，能力计划已解析但适配器应用失败（例如插件命令不存在、安装失败或超时）会记录告警；只要 T3 成功启动且响应就绪探测，实例即可进入运行状态。适配器同步总预算为 5 分钟，短于配置请求的 8 分钟，为报告失败和启动 T3 留出时间。启动所需的基础配置或密钥文件写入失败、同步子进程执行或报告解码失败、T3 启动失败仍阻止就绪。后续能力热同步保留失败响应，由事件任务重试及周期补偿恢复，不反复重启 T3。

## Agent 制品（Agent Package，PRD §9.3、§9.7）

设计与待确认事项见 `design/plan-execution-runtime.md` 6.1（第 243–252 项；第 243–266 项的管理员开关见那里的表，默认值保持已确认的行为）。只针对内置 Agent；ACP Agent 见下一节。

- **制品：** 每个 Agent 版本 × 平台（`linux-x64`、`linux-arm64`）一个 tar.gz，记录在 `agent_artifacts`（平台级，无租户列，不启用 RLS），对象按 SHA-256 内容寻址存放在 `platform/agent-artifacts/sha256/<hex>.tar.gz`。格式（`internal/agentartifact`）：`node_modules/<包名>/…`、清单 `opengent-package.json`（`format`=1、`agent`、`version`、`platform`、`entry`、来源包）与指向入口的相对链接 `opengent-entry`；只允许目录、普通文件与相对链接：链接按内核的方式逐段解析（经过的目录本身也可能是链接），越出制品目录或成环时拒绝；文件与链接不能位于链接之下（否则实际写到别处）。拉取组装与上传、节点解压使用同一套检查。
- **拉取与上传：** `POST /agents/{agent}/versions/{version}:fetch` 把平台置为 `pending` 并放入 River 任务 `agent_artifact_sweep`（另有每分钟的周期任务；领取时加 30 分钟租约，`FOR UPDATE SKIP LOCKED`；失败按 1、2 分钟退避，3 次后 `failed`）。拉取在控制面进程内从 `agents.npm_registry` 组装：主包、按 os / cpu / glibc 匹配的可选依赖与扁平的普通依赖，逐个校验 `dist.integrity`（sha512），不执行安装脚本；入口取 Agent 定义 `source.entry` 模板（Claude Code、OpenCode 指向平台包中的原生二进制），否则取主包 `bin`。手动上传 `PUT …/artifacts/{platform}`（`application/gzip`，≤ 1 GiB）先校验格式与清单再保存。拉黑的版本、ACP Agent 不能有制品；平台开关 `fetch_verified_only`（默认关，确认事项 252）打开时拉取与上传只允许 `verified` / `published` / `deprecated` 的版本（`409 INVALID_STATE`，`details.reason=version_not_verified`）；没有对象存储时返回 `UNAVAILABLE`。部署配置 `agents.npm_tarball_hosts`（`OPENGENT_AGENTS__NPM_TARBALL_HOSTS`，逗号分隔，默认空：不限制，确认事项 264）非空时，`dist.tarball` 与它的重定向目标只能是这些主机（可带端口）或 npm 源的主机。审计：`fetchAgentArtifacts`、`uploadAgentArtifact`，任务结束的系统审计 `agentArtifactReady` / `agentArtifactFailed`。
- **平台开关**（`platform_settings.agent_packages`，`GET/PUT /platform/agent-package-settings`，修改写审计 `updateAgentPackageSettings`）：`cli_source` = `image`（默认，沿用镜像预装的 CLI）或 `package`；`auto_fetch_on_publish`（默认关）为真时发布版本在同一事务中为还没有就绪制品的平台请求拉取。部署没有配置对象存储时不能从 `image` 改为 `package`（`409 OBJECT_STORAGE_NOT_CONFIGURED`，确认事项 276）；已经是 `package` 而之后去掉了对象存储时设置照常保存，但响应的 `effective=false`、`ineffective_reason=object_storage_not_configured`（此时所有实例使用镜像 CLI 且没有实例警告），Admin Web 在开关上方提示。其余键（缺省取默认值，修改时省略的键保持当前值）：`allow_tenant_override`（默认关）、`start_wait` / `start_wait_seconds`（默认 `bounded` / 180，范围 10–1800）、`compatible_fallback`（默认关）、`gc_unreferenced_objects`（默认关）、`fetch_verified_only`（默认关）、`fail_on_noncompliant_image`（默认关），含义见下文各条。
- **租户策略**（`tenants.agent_package_policy`，`GET/PATCH /agent-package-policy`，租户管理员，修改写审计 `updateTenantAgentPackagePolicy`；确认事项 243、249、250）：`cli_source` = `inherit`（默认）/ `image` / `package`，只在平台 `allow_tenant_override` 打开时生效（否则改为 image / package 返回 `409 INVALID_STATE`，`details.reason=tenant_override_not_allowed`；平台之后收回时租户的值保留但不生效）；`member_version_choice`（默认关）；`compatible_fallback` = `inherit`（默认）/ `enabled` / `disabled`。响应带平台值与实际生效的值。
- **版本解析**（`service.AgentPackageDelivery`，规则在 `domain/agent_package.go`）：开关为 `package`、实例的 Runtime 版本声明 `agent-packages`、目标类型是 `docker` 或 `ssh` 时，对 Claude Code 与 Codex：租户固定的版本（`tenant_agents.pinned_version_id`，已发布或已弃用；被拉黑或不存在时退回通道）→ 租户通道 `tenant_agents.channel`（stable 默认；beta 没有发布版本时取 stable）上最新发布的版本 → 兼容性（版本的 `compatible_runtime` 约束 Runtime 版本，Runtime 的 `agent_constraints[<agent>]` 约束 Agent 版本；semver，忽略 `rt-` 前缀；无法解析视为不兼容）→ 有就绪制品。否则这个 Agent 使用镜像 CLI，配置阶段发出 `instance.warning`（`code=agent_package_unavailable`，`reason` 为 `no_version` / `incompatible` / `not_fetched`）。只有确实期望使用制品时才提示（确认事项 271，`domain.AgentPackageSkipWarns`）：这个 Agent 没有任何可用的发布版本、租户也没有固定版本时静默使用镜像 CLI（控制面只记 Debug 日志），刚切到 `package`、还没有发布版本的平台不会每次启动都提示；租户固定的版本已不可用且通道上也没有版本时仍提示 `no_version`。实际的 Agent CLI 来源 = 平台允许覆盖且租户选了 image / package 时取租户的，否则取平台的。成员选择（确认事项 249）：租户策略 `member_version_choice` 打开时，实例的 `agent_versions`（`agent_instances.agent_versions`，`{"claude-code": "2.1.300"}`；`createInstance.agent_versions` 或 `PUT /instances/{id}/agent-versions` 设置，所有者与管理员可改，只接受已发布的版本，写审计 `setInstanceAgentVersions`；开关关闭时设置非空返回 `403 PERMISSION_DENIED`，`details.reason=member_version_choice_disabled`）排在租户固定版本之前；选择的版本被拉黑后退回固定版本或通道，开关关闭后选择保留但被忽略。成员在 T3 客户端的实例详情中选择（t3code#63）；界面数据来自 `GET /instances/{id}/agent-versions`（`getInstanceAgentVersions`，`service.InstanceService.AgentVersionChoice`：与版本解析相同的规则算出“组织默认”版本，可选版本为已发布且与实例下次启动的 Runtime 兼容的版本，选择不起作用的原因由 `domain.MemberVersionNotApplied` 判断；所有者与管理员可读，开关关闭时不返回候选版本）。`PUT` 只校验已发布，不校验兼容性（不兼容的选择按不兼容告警）。兼容回退（确认事项 250）：实际的 `compatible_fallback`（租户覆盖优先，否则平台）为真且解析出的版本不兼容时，改用通道中满足约束的最新发布版本（beta 没有时取 stable；只记 Info 日志），没有时仍按不兼容告警。K8s 与沙箱目标不下发（没有 Node Agent 缓存；PRD §8.3 把 K8s 节点缓存列为 P1），只记日志，实例使用镜像中的 CLI。
- **节点缓存（Docker）：** `EnsureInstance.agent_packages` 带各平台的 SHA-256、大小与预签名 GET 地址（有效期为部署配置 `agents.artifact_presign_ttl`，默认 0 即沿用 `objectstore.presign_ttl`，可设 1 分钟到 12 小时，确认事项 263；只经节点 mTLS 隧道下发，节点不记录），以及等待方式 `agent_package_wait` / `agent_package_wait_seconds` 与 `agent_package_strict_image`（平台设置，旧节点忽略）。Node Agent 在 `<state-dir>/agent-packages/<sha256>/`（`--agent-package-dir` / `OPENGENT_NODE_AGENT_PACKAGE_DIR`）准备制品：经宿主机网络下载、校验大小与 SHA-256、经 `os.Root` 解压、核对清单后原子改名；同一摘要并发只下载一次。下载的建立连接（含 TLS 握手）上限 10 秒、等待响应头上限 30 秒（`--agent-package-connect-timeout` / `OPENGENT_NODE_AGENT_PACKAGE_CONNECT_TIMEOUT`、`--agent-package-header-timeout` / `OPENGENT_NODE_AGENT_PACKAGE_HEADER_TIMEOUT`，Go 时长格式，确认事项 272），对象存储丢包时约 10 秒后失败、本次使用镜像 CLI 并告警，下次启动重新下载（失败不在后台重试）。Ensure 按平台的 `start_wait` 等待（确认事项 248）：`bounded`（默认）最多 `start_wait_seconds`（默认 180 秒，旧控制面不下发时节点默认 3 分钟），超时的下载在后台继续（单个上限 30 分钟），本次不挂载；`always` 一直等到下载完成（仍受单个上限与控制面 `lifecycle.ensure_timeout`，默认 15 分钟，约束，超出时启动失败）；`never` 不等待，只挂载已缓存的制品。就绪的制品只读 bind 挂载到 `/opt/opengent/agents/{agent}/{version}`（Node Agent 运行在容器中时用 `--agent-package-volume` 指定的卷按子路径挂载，需要 Docker 26+）；挂载列表计入容器规格摘要，版本变化在下次启动时重建容器（卷保留），容器标签 `opengent.agent_packages` 记录使用的摘要。每小时回收没有容器引用且 7 天未使用的目录。解压后在 `<sha256>.tree` 记录目录内容摘要（路径、类型、权限、文件大小与 SHA-256、链接目标）；节点配置 `--agent-package-reverify` / `OPENGENT_NODE_AGENT_PACKAGE_REVERIFY=1`（默认关，确认事项 266）时每次复用缓存前重新计算并比对，不一致或没有记录（旧版本节点缓存的制品）时把目录移开（以 `.tmp-` 开头，由回收删除）并重新下载。它能发现缓存损坏或被意外改动，不能防御宿主机 root（记录与目录同在 root 所有的缓存中）。
- **实例内：** 配置中的 `agent_packages`（Agent 与版本）由 Runtime Agent 核对挂载的清单（Agent、版本、本机平台）与入口（普通文件、可执行），通过的在 T3 进程环境中设置 `OPENGENT_AGENT_HOME_<KEY>`（如 `OPENGENT_AGENT_HOME_CLAUDE_CODE`），结果在配置响应与 `GET /v1/status` 的 `agent_packages` 中报告（`ready` / `missing`）；`missing` 时控制面发出 `reason=not_installed` 的警告。包装脚本 `/opt/opengent/bin/claude`、`codex` 在该变量指向 `/opt/opengent/agents/` 下且入口可执行时执行制品中的 CLI，否则执行镜像中的 CLI；订阅登录拦截不变（R8）。IDE（code-server）在默认的 `ide_terminal_env=proxy_only` 下也带上这些变量（不是密钥），终端里的 `claude` / `codex` 与 T3 使用同一个版本（确认事项 275）；变量变化时 og-init 重启 code-server。
- **SSH 节点：** 同一个缓存，默认放在 `<data-dir>/runtimes/.agent-packages`（与展平的 rootfs 同在 SELinux `bin_t` 目录下，实例能执行其中的 CLI；rootfs 回收跳过以 `.` 开头的目录）。systemd 单元以 `BindReadOnlyPaths=<缓存>/<sha256>:/opt/opengent/agents/{agent}/{version}` 挂入，挂载点经 `os.Root` 预先在共享的 rootfs 中创建（镜像中指向 rootfs 之外的链接不会让 Node Agent 在宿主机上建目录，这种情况下该制品不挂载、使用镜像 CLI；平台开关 `fail_on_noncompliant_image` 打开时改为启动失败，错误为"image structure is not compliant"，确认事项 262。Docker 节点由 Docker 在容器 rootfs 内解析挂载点，不受该开关影响）；运行中的单元在下次启动时才使用新的挂载。实例记录保存使用的摘要，缓存回收时跳过。
- **快照与出站：** 制品只读挂载，不在持久卷中，快照不包含；下载在宿主机侧完成，不经实例出站代理。
- **对象存储中的旧制品**（确认事项 251）：默认不回收。平台开关 `gc_unreferenced_objects` 打开时，River 任务 `agent_artifact_gc`（每 6 小时，`service.AgentArtifactGC`）列出 `platform/agent-artifacts/sha256/` 下的对象，删除不再被任何 `agent_artifacts` 记录（任何状态）引用的对象，但跳过：写入后不满 24 小时的对象；登记了写入保留期的对象（上传与拉取在写对象存储之前在 `agent_artifact_holds` 登记 2 小时，覆盖到登记制品记录为止）；第一次发现不再被引用后不满 24 小时的对象（节点可能还在用已签发的下载地址，有效期至多 12 小时）。判断与删除在该摘要的事务级咨询锁下进行，与写入前的登记互斥。每轮有删除时写系统审计 `collectAgentArtifactObjects`（数量、字节数、前 100 个摘要）。
- **真实验收（2026-10-25）：** 家用测试机上 amd64 的 Docker 节点与 SSH 节点（Rocky 9，SELinux enforcing）通过：拉取、按版本挂载、唤醒与重启、改通道 / 固定版本、制品未拉取与对象存储不可达时回退镜像 CLI 并告警、T3 中两个 Agent 的真实回合。同日 arm64 的 Docker 节点与 SSH 节点（Apple 芯片上 OrbStack 的 Debian 12 arm64 机器，平台仍在家用测试机上，节点经局域网接入）同样通过，挂载的是 `linux-arm64` 制品（Codex 为 `aarch64-unknown-linux-musl` 的二进制）。结果表见 `design/plan-execution-runtime.md` 6.1。验收中对象存储丢包（而不是拒绝连接）时，节点的下载要等 TCP 连接超时（Linux 默认约 2 分钟）才失败；之后加了上面的连接与响应头超时（确认事项 272）。拉取与其他出站请求共用受检的 HTTP 客户端（`egress.GuardTransport`），它对 npm 源等支持 HTTP/2 的服务器保留 HTTP/2。

## 经审核的 ACP Agent（D-074）

目录中 `kind=acp` 的条目（迁移预置，目前只有 Qwen Code 能下发；Gemini CLI 待 M6 A4）经 T3 的 `acpRegistry` 驱动以 `source: "local"` 启动，不使用 T3 自己的注册表安装。

- 下发条件（`service.ACPDelivery`，判断在 `domain.ACPDelivery`）：租户启用（`tenant_agents`）→ 实例的 Runtime 版本声明 `acp:<key>` → 有生效的发布版本（固定版本或 stable 最新）且版本登记了制品 → 本次下发到实例的模型供应商中有条目所需的类型（Qwen Code 为 `openai`，按项目范围与下发方式过滤后）；租户策略 `instance_model_gateway` 开启时改为要求有该 Agent 协议的网关条目（Qwen Code 为 `chat`，`responses` 条目不算），没有时跳过并发出 `instance.warning`（`code=no_model_route`）。下发的是与 Agent 无关的条目（`ConfigRequest.acp_agents`：key、版本、npm 规格 + `dist.integrity` + npm 源，或按平台的 binary 地址 + sha256，启动参数、`auth_method_id`、包装脚本名）；凭据不单独下发。已启用但缺少版本或供应商时跳过，记日志并发出 `instance.warning`（`code=acp_agent_unavailable`，`reason=no_version` / `model_provider_missing`）；Runtime 不支持时只记日志。启用变更在实例下次启动时生效。
- 安装：Runtime Agent 在 `start_runtime` 之前经 init.sock 调用 `install_acp`，og-init 以 agent 身份执行 `og-init install-acp`（整体上限 5 分钟），安装到持久卷 `~/.opengent/acp/<key>/<version>/`，`current` 指向当前版本、`previous` 指向上一版本，其余版本清理。npm：`npm pack` 后自行计算 tarball 的 sha512 与 `dist.integrity` 比对，一致才 `npm install --prefix … --ignore-scripts`；binary：https 下载、校验 sha256、解压（拒绝越出目录的路径与链接）。版本目录中的 `receipt.json`（版本、来源、摘要）一致时跳过下载。子命令只拿到代理变量（`HTTPS_PROXY` 等，节点型目标经 DNS 指向出站代理，不需要）。npm 源由控制面配置 `agents.npm_registry`（`OPENGENT_AGENTS__NPM_REGISTRY`，默认 `https://registry.npmjs.org/`）决定，出站由预设 `agent_packages` 放行（见 arch-egress.md）。
- 失败不阻止启动：安装失败（下载、校验、超时）的 Agent 不写入 T3 设置；Runtime Agent 在 `PUT /v1/config` 的结果与 `GET /v1/status` 中报告 `acp_agents`（`state` 为 `ready` / `install_failed` / `skipped`），控制面据此记日志并发出 `instance.warning`（`code=acp_install_failed`，带简短原因）。npm 失败时原因带上 npm 自己的错误码（例如 `npm pack: exit status 1 (npm error code ETIMEDOUT)`）：og-init 以 `--loglevel=error` 运行 npm，只从错误输出末尾取出 `npm error code <X>` 中的错误码，不返回其他文字（可能含带凭据的 registry 地址或代理认证信息）。
- T3 设置：Runtime Agent 为每个安装成功、且有对应供应商的 Agent 在 `providerInstances` 中写一项（与 `claudeAgent` / `codex` 一起整体替换，停用的条目下次启动时移除）。Qwen Code 的键为 `qwen-code`：

  ```json
  { "driver": "acpRegistry", "enabled": true, "displayName": "Qwen Code",
    "config": { "source": "local", "commandPath": "/opt/opengent/bin/qwen", "commandArgs": ["--acp"],
                "authMethodId": "openai", "customModels": ["$runtime|openai|<第一个模型>(openai)"] } }
  ```

  T3 进程环境另有 `OPENGENT_QWEN_BASE_URL`、`OPENGENT_QWEN_API_KEY`（代换方式下为本地模型端点 `/p/<供应商>` 与占位值，D-057）、`OPENGENT_QWEN_MODEL`（第一个模型）。Qwen Code 只能使用经 `OPENAI_MODEL` 指定的这一个模型，T3 平台模式只允许选择 `customModels` 中的模型并把所选值原样作为 ACP 的 `model` 选项，所以 `customModels` 只写这一个模型、且用 Qwen Code 自己的 ACP 模型 ID（2026-10-29 按 0.26.3 核对；写供应商的模型名时打开会话被拒绝）。模型选择器因此显示这个 ID。上架新版本时按 A4 验收清单复核。
- R8：包装脚本 `/opt/opengent/bin/qwen`（`runtime/bin/qwen`）执行 `current/opengent-entry`，把 `OPENGENT_QWEN_*` 映射为 Qwen Code 读取的 `OPENAI_API_KEY` / `OPENAI_BASE_URL` / `OPENAI_MODEL`，设置 `QWEN_DEFAULT_AUTH_TYPE=openai` 与 `QWEN_CODE_SYSTEM_SETTINGS_PATH=/etc/qwen-code/settings.json`，并拒绝 `auth` / `login`。镜像中的系统级设置 `/etc/qwen-code/settings.json`（root 所有，目录 0755、文件 0644，agent 可读；目录不可读时设置不生效，Qwen Code 0.26 起直接拒绝启动）强制 `security.auth.enforcedType=openai`，关闭使用统计与遥测；og-init 的订阅凭据清理包括 `~/.qwen/oauth_creds.json`。
- 登记 Runtime 版本时声明 `features` 含 `acp:qwen-code`（镜像带有 `runtime/bin/qwen` 与系统级设置）；旧镜像不声明，控制面不下发。

## 新增 Agent 适配

Agent 之间的差异只在 Runtime Agent 的适配层与 Runtime 镜像中处理（AGENTS.md §3.2）；控制面只认目录中的 `key` 与与 Agent 无关的条目。新增分两种情况。

**经审核的 ACP Agent**（经 T3 的 `acpRegistry` 启动，如 Qwen Code）：

| 位置 | 内容 |
| --- | --- |
| `server/internal/store/migrations/` | 新迁移在 `agent_definitions` 写入 `kind=acp` 的条目：`acp` 中的 `npm_package`（或 binary 来源）、`args`、`auth_method_id`、`model_provider_type`（决定下发哪种协议的供应商或网关条目）与 `wrapper`（参考 `20261020130000_acp_agents.sql`） |
| `server/internal/domain/catalog_acp.go` | 把 `acp:<key>` 加入 `ACPRuntimeFeatures` |
| `server/api/openapi.yaml` | Runtime `features` 枚举加入 `acp:<key>`，`make gen`；`admin-web/src/features/platform/runtimeFeatures.ts` 与 `platform.json`（中英）加上它的说明 |
| `server/internal/runtimeagent/adapter/<key>/` | `Configure(adapter.ACPAgent, adapter.ModelProvider) adapter.ACPOutput`：`providerInstances` 中的一项、包装脚本读取的环境变量与可选的文件；在 `runtimeagent/config.go` 的 `expandACPAgents` 中按 `Key` 分派。Agent 自己的模型变量需要被保护时加入 `runtimeagent/models.go` 的 `defaultModelEnv` |
| `runtime/bin/<wrapper>`、`runtime/etc/`、`runtime/Dockerfile` | 包装脚本（把 `OPENGENT_*` 映射为 Agent 读取的变量，拒绝登录类子命令，R8）与 root 所有的系统级设置（强制认证方式、关闭遥测）；系统目录同时加入 `domain/image_check.go` 与 `domain/custom_image.go` 的受保护路径 |
| `server/internal/oginit/subscriptions.go` | Agent 的订阅登录凭据文件，og-init 启动前删除 |
| `domain/llm_request_detail.go` | 用量明细按协议推断调用方；新 Agent 与已有 Agent 共用协议时在这里说明无法区分 |

登记 Runtime 版本时声明 `acp:<key>` 后控制面才会下发。上架后按真实模型回合验收（参考上文 Qwen Code 的模型 ID 核对）。

**Skill、MCP 与插件的新 Agent**（Skill 已适配 Claude Code、Codex、OpenCode、Pi、Antigravity、Qwen Code、Cursor；MCP 与插件已适配 Claude Code、Codex）：

| 位置 | 内容 |
| --- | --- |
| `server/internal/domain/capability.go` | `SupportedAgents`（条目可选择的 Agent），支持插件时同时加入 `PluginAgents`；Agent 制品另见 `domain/agent_package.go` 的 `AgentPackageAgents` |
| `server/internal/runtimeagent/adapter/<agent>/` | `Configure`（模型供应商 → 环境变量与文件，在 `runtimeagent/config.go` 的 `Expand` 中调用）与 `ApplyCapabilities(ctx, capsync.Env, capsync.Plan) error`（Skill 链接、MCP 配置、插件市场；遵守上文"托管条目只替换平台上次写入的部分、个人条目保留"的规则与仅托管策略的清理） |
| `server/internal/runtimeagent/capapply/capapply.go` | 把适配器加入 `adapters` 列表（与 `domain.SupportedAgents` 一一对应，由单测守卫）；一个 Agent 失败不影响其他 Agent |
| `server/api/openapi.yaml`、`admin-web/src/features/capabilities/components/AgentPicker.tsx` | 条目 Agent 的枚举（`AgentKind`）、`AGENT_KINDS` 与中英文案；`AgentPicker` 联动租户「Agent 与接入策略」默认展示已启用条目；`make gen` |

## 租户、用户与平台设置（D-024）

- 品牌：`PUT /tenants/{tenant}/branding`（显示名、主色 `#rrggbb`、浅色 / 深色 Logo），未设置的字段由界面继承平台品牌；对比度检查与回退在前端。Logo 先经 `POST /tenants/{tenant}/brand-assets` 上传（PNG / JPEG / WebP，≤ 256 KiB，存 PostgreSQL），通过 `GET /brand-assets/{asset}` 公开读取，素材不可变、可长期缓存。
- 安全策略：`PUT /tenants/{tenant}/security-policy`，包括最低沙箱等级（默认 `standard`）与是否允许成员自行添加 Skill / MCP / Agent 插件（默认允许；禁用时按上文仅托管策略同步清理）。新实例的沙箱等级取规格与租户最低等级中较强者，已有实例保持创建时的等级；提高最低等级前，必须先修改或删除低于该等级的规格（否则 `INVALID_STATE`）。
- 默认语言与时区沿用 `PATCH /tenants/{tenant}`。所有修改写审计。
- 用户偏好：`PATCH /me` 修改姓名、语言、时区（空字符串表示跟随租户默认）与界面偏好（明暗模式 `light` / `dark` / `system`，色彩主题 `zinc` / `slate` / `blue` / `violet` / `green` / `orange`，按项合并）；`GET /me` 返回偏好与 `preferences_updated_at`，桌面端据此按"最后一次修改"同步（需求文档 §10.4）。
- 平台管理（超级管理员）：`GET/PUT /settings`（平台品牌、平台默认语言与时区；`public_url`、`env_domain` 只读展示部署配置）、`POST /platform/brand-assets`、`PATCH /plans/{plan}`（`max_projects` 为 0 表示不限）、`GET /platform/projects` 与 `GET /platform/users`（跨租户列表与搜索，每次查询写审计）、`GET /platform/image-builds`（跨租户自定义镜像构建队列，只含元数据，每次查询写审计，见 `ops-image-build.md`）。登录页使用公开的 `GET /branding`。Admin Web 以超级管理员身份切换到某个租户时调用 `POST /tenants/{tenant}:enter-view`，写一条 `enterTenantView` 审计作为进入租户视图的标记。
- 控制面 API 请求体上限为 `http.max_body_bytes`（默认 1 MiB），超过返回 `PAYLOAD_TOO_LARGE`。

## 认证与数据

- Access Token：Ed25519 签名的 JWT（15 分钟，D-014），控制面与 Gateway 共用签名密钥；Refresh Token 为不透明令牌，按登录会话族轮换，宽限期外重放会吊销整个会话族。Web 端 Refresh Token 放在 `__Host-og_refresh` Cookie（Secure、HttpOnly、SameSite=Strict、Path=/）。刷新成功与轮换在同一事务中写 `refreshToken` / `session` 审计；拒绝和请求绑定失败也记录审计，令牌及其哈希不进入参数。格式错误或查不到的 Refresh Token 无法归属到会话，按来源 IP 限流：沿用 `auth.login_rate_limit` / `auth.login_rate_window`（默认每分钟 20 次），与登录分开计数；超出时返回 `429 RATE_LIMITED` 与 `Retry-After`，不写审计。能查到会话的令牌（包括有效、已轮换和已过期的令牌）不消耗该额度。
- 桌面端登录（OAuth 2.0 原生应用授权码 + PKCE，RFC 8252 / 7636）：客户端在系统浏览器中打开 `/admin/native-login?code_challenge=…&redirect_uri=opengent://auth/callback&state=…`，用户以账号密码或租户 OIDC 登录后，页面调用 `POST /auth/native/authorizations` 取得一次性授权码并跳回客户端；客户端用 `POST /auth/native/token` 以授权码与 `code_verifier` 换取令牌（Refresh Token 只在响应体中返回，由客户端存系统钥匙串），每次兑换开始一个独立的登录会话。授权码只存哈希、2 分钟有效、只能兑换一次，绑定 S256 挑战值与跳回地址（`auth.native_redirect_uris`，只接受自定义协议或回环 http）；任何不匹配都作废授权码，已兑换的授权码被重放时吊销它开始的会话。
- 本地账号 Argon2id；登录限流与连续失败锁定；首次启动生成超级管理员初始密码（写入 0600 文件，首次登录必须修改）。租户级 OIDC：授权码 + PKCE，组声明映射角色，Client Secret 信封加密。首次身份绑定默认独立验证邮箱；本租户已验证域名开启自动加入且平台尚无该邮箱账号时可以直接加入（见 `spec-access-control.md`）。后续按 `(tenant_id, issuer, subject)` 登录；超级管理员禁止绑定。生产 OIDC HTTP 客户端只允许 HTTPS 公网目的地，在实际拨号时检查 IP，元数据地址始终拒绝；仅 development 模式允许回环 HTTP。
- 首次 SSO 邮件验证前，通过不消费令牌的预览接口显示可信租户名；令牌从地址栏片段移入页面内存。验证令牌消费、身份绑定、成员同步、会话创建与成功审计在同一事务中完成，临时错误回滚后可重试。原 `return_to` 随验证记录保存，成功响应再次校验站内路径。等待邮件验证属于正常绑定过程，不计作登录失败。
- PostgreSQL 行级安全：应用以 `opengent_app` 角色查询，事务内设置作用域（`store.WithScope`）；未设置作用域时读不到租户数据。`audit_logs` 撤销了该角色的 UPDATE / DELETE 权限。
- `tenants` / `memberships` 的 RLS 保留当前用户所属租户的读取路径，供 `/me` 与租户解析使用；写入仍要求显式租户或平台作用域。OIDC state 与邮箱验证表均启用 FORCE RLS。
- 认证写接口支持 24 小时 `Idempotency-Key`：绑定调用者、租户、方法、路径和请求体；请求指纹是以主密钥派生密钥（HKDF 标签 `idempotency-fingerprint/v1`）计算的 HMAC-SHA256，不保存可离线穷举请求体中凭据的明文哈希。不同请求复用键返回 409；响应加密保存。通用写请求崩溃或响应保存失败时预约保持 pending，后续返回 409，需先查询资源实际结果；预约 24 小时后过期。实例生命周期在业务事务中保存 Operation 与请求指纹。
- 时间一律以 UTC 存取与返回（RFC 3339）。
- 文案：错误 `message`、邮件、站内通知按 `Accept-Language` 本地化（go-i18n，zh-CN / en-US）。

## 当前范围与限制

以下能力目前以简化方式提供，或在后续阶段实现；替换时同步修改本节：

| 能力 | 当前实现 | 计划 |
| --- | --- | --- |
| 管理界面 | Admin Web（`/admin/`）覆盖 PRD §10.2 的 P0 页面，含 K8s / K3s 接入向导（模式 A 与模式 B）与集群明细、沙箱平台接入与凭据校验、实例快照列表与从快照重建；对象存储与镜像仓库设置未提供 | 随 M2 能力补充 |
| 成员客户端 | M3 改造版用户 Web（Gateway 提供）与桌面端，经 OpenGent 线路访问实例（请求头 + 票据）；只有 Cookie 时只允许读取（D-038）；全界面 `zh-CN` / `en-US` 多语言已随 D-113 交付 | 移动端见 `design/decisions.md` D-100 |
| 模型 Key | 租户级模型供应商（每种类型一条，可限定项目）引用租户级密钥；开启 `instance_model_gateway` 后有可用路由组的 Agent 改走模型网关（`arch-model-gateway.md`）；平台托管时成员不能用 `env` 密钥覆盖模型变量，直接注入时可以 | 虚拟 Key 给实例外的调用方（P1） |
| Agent CLI | 默认预装在 Runtime 镜像中；平台开关改为"制品"后（平台允许时租户可以覆盖），Docker 与 SSH 机器上的实例按成员选择（租户允许时）、租户的固定版本或通道只读挂载制品（上文"Agent 制品"），失败时退回镜像 CLI | K8s、沙箱目标的制品；真实测试机验收后再改开关默认值 |
| 实例出站 | Docker：每实例内部网络 + 节点出站代理 + 宿主机 nftables（`arch-egress.md`）；开放模式只用于本地开发。K8s：集群内的代理 DaemonSet + 实例 NetworkPolicy 只放行代理（`arch-egress.md`"K8s / K3s 集群上的接入"）。沙箱平台：经实例主动隧道交给 Gateway（D-061） | — |
| 生命周期 | 创建、启动、停止、休眠、唤醒（显式与访问唤醒）、重启、保持唤醒、钉住、删除（宽限与撤销）、重试、快照与重建、定时快照（`spec-snapshots.md`）；Runtime 升级与发布计划；长期未用回收、归档恢复与转移所有权（`spec-instance-state-machine.md`）；空闲自动休眠（`spec-lifecycle-policy.md`） | 空闲条件 5（标签页可见）与 7（CPU 阈值）细化 |
| 实例规格 | 租户自定义规格（`/instance-classes`，可按项目限定；新租户写入 `small-1c2g`、`standard-2c4g`（默认）、`large-4c8g`）；允许 Docker 的规格可以是 `standard` 或 `gvisor`（节点需安装 runsc），允许 SSH 的只能是 `standard` | Docker 上的 Kata |
| Skill、MCP 与插件 | 包存于 PostgreSQL（单个 ≤ 10 MB）；Skill 适配 Claude Code、Codex、OpenCode、Pi、Antigravity、Qwen Code 与 Cursor，MCP 与插件适配 Claude Code 与 Codex | 对象存储（M2）；其余 Agent 的 MCP 适配 |
| 用量 | 采集并按小时汇总，按项目、成员、实例、机器等维度分组的报表与 CSV 导出（`spec-usage-metering.md`）；概览页显示近 7 天运行时长 | — |
| 密钥 | 实例启动或重启时注入（`/run/opengent/secrets` 与环境变量） | 不重启的热加载（P1） |
| 审计 | 查询、筛选与跨租户审计；随租户数据导出 ZIP 导出审计日志（`exportTenantData`） | 单独的审计导出 |
| SDK | Go、Python、TypeScript SDK（`sdk/{go,python,typescript}`，生成层 + 封装层，用法见各自的 README；Admin Web 使用 TypeScript SDK），`make sdk-contract` 对真实环境运行共用契约用例 | Python SDK 未收录二进制上传接口 |
| 执行目标 | Docker、SSH 主机（`ops-ssh-target.md`）、K8s / K3s（模式 A / B，`arch-k8s.md`）、沙箱平台（OpenSandbox、E2B 协议、Daytona、Vercel Sandbox，`arch-provider.md`、`ops-sandbox-target.md`） | Daytona、Vercel 只在替身上通过一致性测试，真实平台验收待账号；其他沙箱平台未接入 |
| 部署 | 单机 Compose；Helm（server 与 Gateway 可多副本，Gateway 多副本需要 Redis） | 高可用 PostgreSQL 与 Redis 的部署指引 |
