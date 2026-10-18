# 平台组件与通信

> 状态：有效
> 最后核对：2026-10-18（M2 B3：K8s 模式 B 凭据健康检查）
> 关联代码：server/internal/service/auth_native.go、admin-web/src/routes/native-login.tsx、server/cmd/、server/internal/app/、server/internal/service/tenant_settings.go、server/internal/tunnel/、server/internal/cache/、server/internal/lifecycle/、server/internal/nodeagent/、server/internal/provider/、server/internal/oginit/、server/internal/snapshot/、server/internal/runtimeagent/、server/proto/tunnel/v1/、server/internal/operator/、server/internal/provider/k8s/、deploy/helm/opengent-operator/、t3code/apps/server/src/opengent/providerConfigReload.ts

本文描述已实现的平台结构（截至 M1b 修复，2026-10-16）。需求来源为 PRD §4、§7、§8；实现决策见 `design/decisions.md`（M1a 为 D-014 至 D-023，M1b 起见各节引用）。接口以 `server/api/openapi.yaml` 为准，协议以 `server/proto/tunnel/v1/tunnel.proto` 为准。

## 组件

| 组件 | 命令 | 职责 |
| --- | --- | --- |
| 控制面 | `server/cmd/server` | 平台 API（`/api/v1`）、认证与授权、租户 / 项目 / 成员、机器与节点、Agent 目录与 Runtime 版本、模型供应商、实例生命周期控制器（River 任务队列）、节点注册服务 |
| Gateway | `server/cmd/gateway` | 统一入口：`/api/v1` 反向代理、Admin Web（`/admin/`，`http.admin_root`；M3 前 `/` 跳转到 `/admin/`）、节点安装文件下载、实例域名代理与平台层鉴权；承载 Tunnel Hub 与 NodeControlService（D-019、D-021） |
| Node Agent | `server/cmd/node` | `opengent-node register / run`：经隧道接收指令，用 Docker Provider 管理实例容器、卷与网络，上报心跳、实例状态与对账结果 |
| Operator | `server/cmd/operator` | K8s / K3s 目标（模式 A）：在目标集群中以 Deployment 运行（`opengent-system`，Lease 选主），以整个集群为一个节点接入 Tunnel Hub，把指令写成 `AgentInstance` 并调和为集群资源（见下文"实例（K8s / K3s）"） |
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
```

### 节点隧道（D-015）

- 首次接入：安装命令带注册服务地址、Hub 地址、服务名与平台 CA 指纹；`opengent-node register` 用一次性注册令牌（24 小时有效）提交 CSR，换取平台内部 CA 签发的节点证书（URI SAN `opengent://node/<节点 ID>`，30 天有效，剩余不足三分之一时经 Hub 自动续期）。私钥不离开节点。
- 控制通道：节点先发 Hello（主机、版本、部署形态、沙箱运行时、cgroup 版本、容量），Hub 回 HelloAck（心跳间隔默认 15 秒）。之后节点发心跳、实例状态、指令结果与全量对账；Hub 发 EnsureInstance、StopInstance、DeleteInstance、OpenStream。
- 断线重连：指数退避，1 秒起、上限 30 秒；节点状态按最后心跳计算，超过 2 分钟为 NotReady，期间实例保持原状态。连上隧道及每个心跳周期均发送全量对账。控制面只在实际状态、详情或恢复退避记录变化时更新实例；稳定的重复上报不写实例行，连续未上报的实例只在首次转为 `missing` 时写入。节点心跳时间仍持续更新。
- 宿主机重启：Node Agent 安装默认拒绝防火墙后才连接 Hub。全量对账中，仅对控制面状态和期望状态均为 `running`、节点连续报告 `stopped`、达到恢复等待时间且无进行中操作的实例排入系统重启操作，重新下发配置。首次停止至少等 15 秒再次确认，重复故障按 15 秒起指数退避、最长 15 分钟；持续运行 5 分钟后重置退避。等待期间重新检查期望状态与节点防护健康；已停止、休眠、待删除、失败或缺失的实例不自动启动（D-041）。
- 被移除的节点即使证书有效也被拒绝连接；已在线的会话在下一次心跳时断开。
- 数据流：Hub 发 OpenStream，节点连到实例端口后回连一条 OpenData 流（HTTP/2 多路复用），两端适配为 `net.Conn`；关闭有界（发送 fin 后最多等待 2 秒）。

### 沙箱平台目标（PRD §8.8；M2 U5、U6）

`execution_targets.type=sandbox` 的目标没有节点与注册令牌。配置在 `target_sandbox_configs`（RLS）：驱动（`opensandbox` / `e2b`）、托管方式（`self-hosted` / `saas`，OpenSandbox 只有自托管）、Endpoint、数据驻留地域与数据处理方（SaaS 必填）、平台账号的并发限额；平台账号的 API Key 以主密钥信封加密、只写不读（只显示末 4 位），保存时立即由驱动校验连通性与授权（首次校验失败也保存，更换健康的 Key 时新 Key 必须通过校验）。目标状态按凭据判断：未填写为 `pending`，最近一次校验通过为 `ready`，否则 `not_ready`；`running_instances` 是占用计算资源的实例数。SaaS 托管默认关闭：套餐的 `allow_saas_sandbox` 开放后，租户管理员创建时须确认数据处理（`acknowledge_data_processing`）。驱动只有通过 Provider 一致性测试才注册（`GET /sandbox-drivers` 只列出已注册的驱动）：目前是 OpenSandbox（M2 U6，平台侧配置与限制见 `ops-sandbox-target.md`）；接入向导随后提供。

生命周期（U5 第二步）：调度先在自有机器上选节点，没有容量时才使用沙箱目标（§8.8.1：自有基础设施是默认形态，沙箱平台应对弹性峰值）——候选是规格允许、凭据健康且未达并发限额的沙箱目标，负载比例最低者优先（`domain.PickSandboxTarget`）；要求 gVisor 及以上的规格暂不调度到沙箱目标。放置后 `node_id` 为空、`target_id` 为沙箱目标；已放置的实例只回到原目标。控制器的 `ProviderFor` 按目标类型选择 Provider（类型缓存），沙箱目标交给 `provider/sandbox.Router`：每次调用前读取目标的驱动、Endpoint 与解密后的 API Key（不缓存 Key），在后台调用驱动（创建 / 恢复、暂停、删除），完成后以 `Controller.RecordProviderResult` 写回本次尝试的结果（只接受当前这一次发送、且实例没有节点），控制器在等待阶段读取，与节点回报相同；`Dial` 经实例主动隧道。休眠映射为平台暂停，删除先停止、清除时删除平台上的沙箱。

### 实例证书与实例主动隧道（PRD §8.8.3、§6.5）

所有目标的实例都持有实例证书（M2 V1）：没有节点的目标（沙箱平台等 API 型目标，Provider 声明 `access=instance-tunnel`）用它主动连入 Tunnel Hub；节点型与 K8s 目标的实例不建立隧道，证书用于访问模型凭据代换端点（D-057）。

- 签发：生命周期控制器每次下发 Ensure 时为实例签发一次性引导令牌（前缀 `ogi_`，只保存哈希，30 分钟有效，单次使用），连同注册服务地址、证书名、平台 CA 指纹作为 `OPENGENT_TUNNEL_*` 注入实例；`access=instance-tunnel` 时另加 Hub 地址与 `OPENGENT_INSTANCE_TUNNEL=1`。og-init 只把 `OPENGENT_*` 交给 Runtime Agent，T3 拿不到。平台未配置注册地址（`tunnel.enroll_public_addr`、`tunnel.server_name`、CA）时，节点型目标照常启动、没有实例证书，没有节点的目标启动失败。
- 注册：Runtime Agent 用令牌换取只对本实例有效的证书（CommonName 与 URI SAN `opengent://instance/<实例 ID>`），保存在 `og-runtime` 的 0700 目录 `/var/lib/opengent-runtime/identity`（tmpfs，私钥 0600：Runtime Agent 重启后沿用，容器重启后消失，不进入快照；agent 用户读不到）。节点型与 K8s 实例只能经出站代理访问平台，注册经 `OPENGENT_EGRESS_PROXY` 的 HTTP CONNECT 进行，平台为所有实例隐式放行注册服务地址（与对象存储相同，D-056）。控制面在同一事务中登记证书序列号（`agent_instances.tunnel_cert_serial`），重新签发即取代旧证书，实例进入删除流程后拒绝连接、心跳时结束已有会话。续期时只有当前证书可以换新（实例隧道经 Hub 续期；节点型实例的续期随凭据代换端点提供）。Runtime Agent 的 `GET /v1/status` 以 `identity` 报告是否已持有证书。
- 会话：Hub 以实例 ID 为会话键（"单实例虚拟节点"），与节点隧道共用 H2 的归属表与 Router。实例会话只能打开本实例的数据流，只能接收数据流消息（出站策略由 Hub 截下交给 Gateway 的出站执行，见 `arch-egress.md`"实例主动隧道上的接入"）；实例可以经 `TunnelService.Egress` 发起出站流（D-061）；实例只能发送本实例的心跳、状态、对账与拦截记录，发送其他实例的事件时 Hub 关闭会话。Runtime Agent 只允许数据流到达自己的转发端口与控制端口。
- 访问：Gateway 与控制面不区分目标类型，实例没有节点时以实例 ID 作为隧道键（`gateway.Route.tunnelKey`），API 型 Provider 的 `Dial` 用 `provider/instancetunnel`。

### K8s 模式 B（API 直连，D-060）

模式 B 的集群由控制面调和：`service.K8sAPIRunner` 每 30 秒读取凭据校验通过的 `access_mode=api` 目标，为每个集群运行一个与 Operator 相同 `Reconciler` 的 controller-runtime manager（平台账号，集群内 Lease `opengent-platform-reconciler` 选主），并以 server-side apply 部署 / 升级集群内组件：隧道组件（Deployment `opengent-tunnel`，Operator 以 `OPENGENT_OPERATOR_TUNNEL_ONLY=1` 运行，不调和）与出站代理（DaemonSet + Service `opengent-egress`）。隧道组件未注册时控制面签发注册令牌写入 Secret `opengent-tunnel-registration`，注册后身份保存在 `opengent-tunnel-identity`。隧道组件注册为集群节点，之后的指令、结果、对账、心跳、数据流与出站策略与模式 A 相同。组件的 ServiceAccount 与权限、AgentInstance CRD 由管理员随 RBAC 清单执行（`k8s.RBACManifest`）；组件镜像默认为与平台同版本的公开镜像，可用 `tunnel.k8s_operator_image` / `tunnel.k8s_egress_image` 覆盖。

凭据健康检查（M2 B3）：`K8sAPIRunner` 对 `checked_at` 超过 2 分钟的凭据重新校验（并发最多 8 个集群，每个 30 秒超时），结果写入 `target_k8s_credentials.check_result` 与 `healthy`。`healthy=false` 的集群停止调和、不部署组件，调度查询 `ListSchedulableNodes` 排除它，目标状态由 `domain.APITargetStatus` 从 `ready` 降为 `not_ready`；隧道组件用自己的账号运行，已运行的 Pod 与端口访问不受影响。健康状态翻转时写系统审计 `k8sCredentialHealthChanged` 并给租户管理员发站内信与邮件（`k8s_credential_failed` / `k8s_credential_recovered`）；`RecordTargetK8sCredentialCheck` 在行锁下返回写入前的值，多个控制面副本只有翻转的那一次通知，校验期间凭据被更换时不写入。更换凭据时当前凭据健康而新凭据未通过校验，返回 `INVALID_ARGUMENT`（`details.check`），保留原凭据。

### 控制面访问节点（D-021）

Tunnel Hub 在 Gateway 中，控制面经 Gateway 的 NodeControlService 访问节点：`SendControl` 转发控制消息，`Dial` 打开到实例端口的数据流。该服务要求 mTLS，只接受平台组件证书（URI SAN `opengent://platform/<名称>`），节点证书即使由同一 CA 签发也被拒绝。多副本时（D-053）每个副本的 Hub 把连在本副本上的节点写入隧道归属表（Redis，`节点 → 本副本 NodeControlService 地址`，45 秒有效、每 15 秒续期，会话结束时比较后删除）；`tunnel.Router` 让任一副本都能到达任意节点：节点在本副本时直接经 Hub，否则以平台组件证书转发到持有隧道的副本，转发请求带 `x-opengent-forwarded` 元数据，接收方只在本地处理。控制面的 NodeControlService 请求与 Gateway 的实例代理都经 Router。单副本时没有归属表，Router 等同于 Hub。

生命周期控制器不直接发送控制消息，而是经 `lifecycle.Provider` 驱动实例所在的执行目标（PRD §8.1，D-046）：`Ensure` / `Stop` / `Delete` 只下发这一次尝试（`<操作 ID>.<发送次数>`），结果由节点经 NodeService 回报到操作记录，控制器在等待阶段读取；`Dial` 打开到实例端口的连接。Docker 节点由节点型实现 `provider/node` 承担，它把这些调用转为上面的 EnsureInstance / StopInstance / DeleteInstance 与 `Dial`。出站策略等节点级消息仍直接经 NodeControlService 下发。

### 实例内控制：平台推送（D-020）

Runtime Agent 监听两个 mTLS 端口，只接受平台 CA 签发的客户端证书：

| 端口 | 用途 |
| --- | --- |
| 7443 | 转发到回环 `127.0.0.1:3773` 上的 T3 Runtime（Gateway 经此访问 T3） |
| 7444 | 控制 API：`PUT /v1/config`（下发配置并启动 T3）、`POST /v1/pairing`（签发配对凭据）、`POST /v1/sessions:revoke`、`GET /v1/status`（就绪：T3 已能响应 HTTP 请求）、`GET /v1/activity`（活跃度，D-030）、`POST /v1/drain`（停止前排空 T3，D-044）、`POST` / `GET /v1/snapshot` 与 `/v1/restore`（快照与恢复的异步任务，M2 S3，`spec-snapshots.md`）。除 `/v1/status` 外只允许平台组件证书 |

og-init 只向 Runtime Agent 开放固定操作：启动 / 停止 T3（写配置与环境变量）、以 agent 身份打包 / 恢复持久卷（快照，明文以分帧的流经 init.sock 交给 Runtime Agent 加密）、签发成员配对凭据、吊销 T3 会话、查询状态，热同步能力（`sync_capabilities`，成功后写入 Provider 重载信号，见下文"下发到实例"），以及签发只读（`issue_reader_session`，`orchestration:read`）会话供读取编排状态、签发排空（`issue_drain_session`，`environment:maintain`，10 分钟）会话供调用 T3 的 `/api/opengent/drain`。

Runtime Agent 的服务端证书为启动时自签，客户端不校验；安全边界是客户端证书校验与租户网络隔离。

## 实例容器（Docker）

- 出站代理模式（默认）下每个实例一个网络 `og-{instance}-net`（/28），网络中只有实例与本节点的出站代理。启用宿主机 nftables 时保留默认路由，由先行安装、覆盖当前地址池与既有托管路由子网的默认拒绝规则拦截并记录直接 IP 请求；显式关闭 nftables 时使用 Docker 内部网络，且拒绝复用已有路由网络（D-041、arch-egress.md）。开放模式（仅开发）下每个租户一个网络 `og-{tenant}`，`icc=false`，分配 /24。地址都来自 Node Agent `--subnet-pool` 指定的固定地址池。
- 两个持久卷：`og-{实例}-home`（`/home/agent`）与 `og-{实例}-workspace`（`/workspace`）。
- 加固：cap-drop ALL 只加 SETUID / SETGID、no-new-privileges、只读根文件系统 + tmpfs、pids / CPU / 内存限制、可选沙箱运行时（runsc）；不发布端口，不使用 `docker cp`；规格摘要变化时重建容器、保留卷。路由实例禁用 Docker 自动重启，由上述对账流程恢复；内部网络与开发开放模式保留 `unless-stopped`。旧内部网络只能在实例停止后迁移，保留 home / workspace 卷。
- 进程身份：og-init（root，只有 SETUID / SETGID）→ Runtime Agent（og-runtime，uid 10002）与 T3（agent，uid 10001）。init.sock 按对端 uid 只对 og-runtime 开放；家目录写入与发信号都以目标用户身份执行。密钥只经套接字进入 og-init 内存、T3 进程环境与 `/run/opengent/secrets`（归 agent 所有的 tmpfs，0700、noexec），不进入进程参数、持久卷与日志。
- Runtime 镜像（`runtime/Dockerfile`）：T3 nightly、Codex、Claude Code 预装；入口 tini → og-init。基础镜像 `node:24-trixie-slim` 按多架构 index digest 固定，升级时用 `docker buildx imagetools inspect` 取新 digest，标签与 digest 一起改，再跑 Runtime 冒烟检查（`ops-t3code-sync.md` 第 3 步）。Runtime 版本必须以固定 digest 登记，新实例使用唯一的默认版本。

## 密钥与模型供应商（D-022、D-032）

- 密钥分租户 / 项目 / 成员三个作用域（`/secrets`），类型 `env`、`file`、`api_key`，值信封加密（D-018），接口只返回元数据与末 4 位。实例所有者把可用的 `env` / `file` 密钥绑定到实例（`secret_ids` 或 `/instances/{id}/secret-bindings`）。每次下发配置时重新判定可用性：租户级密钥对实例所在项目开放、项目级密钥属于该项目、成员级密钥属于所有者，且所有者仍是项目成员。写一条 `useInstanceSecrets` 审计（含跳过的密钥）。Runtime Agent 把密钥交给 og-init，由它以 agent 身份写入 `/run/opengent/secrets`（整体替换），`env` 类型同时进入 T3 环境并设置 `OPENGENT_SECRETS_DIR`。

模型供应商为租户级，每种类型一条：`anthropic`（Claude Code）、`openai`（Codex，Responses API），可限定项目（`allowed_project_ids`），Key 保存为租户级 `api_key` 密钥并以 `secret_id` 引用。实例启动的配置阶段，控制面解密本项目可用的供应商并下发与 Agent 无关的条目（同一操作只解密一次并写一条 `useModelProviderKeys` 审计）；Runtime Agent 的适配层（`internal/runtimeagent/adapter/<agent>`）生成 Claude Code 的 `ANTHROPIC_*` 环境变量、Codex 的 `~/.codex/config.toml` 托管段（只引用 `OPENAI_API_KEY`，保留成员的其他设置）与 T3 `settings.json` 的 `customModels`（合并，保留其他设置）。修改供应商需要重启实例生效。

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

  远程 MCP 与插件需要的域名由管理员确认后才加入出站白名单（S3，见 arch-egress.md）。托管的 Skill 只在 `~/.opengent/skills` 存一份（带 `.opengent-managed.json`、只读），各 Agent 的 Skill 目录中是指向它的符号链接；成员自己的同名目录或链接不覆盖；配置文件只替换平台上次写入的条目（状态在 `~/.opengent/state`），MCP 来源信息写入状态文件；共用配置文件保持可编辑，已托管条目修改后会在下一次同步恢复。成员的条目保留，首次遇到同名冲突时跳过并在 Runtime Agent 日志中警告。插件版本改写为 `<原版本>-og.<平台版本>`，版本未变化时不执行 Agent 命令。Codex 的平台模型供应商也以托管键写入 `config.toml`。

热同步后让运行中的 Agent 加载新配置（R13，D-045）：og-init 在热同步成功（或适配器部分失败）且计划内容（不含版本号）与 T3 已加载的不同时，以 agent 身份写入 `~/.t3/opengent/provider-config-reload`；平台模式的 T3 每 2 秒读取该文件，内容变化时把所有 Provider 会话标记为"空闲即重建"：没有进行中回合的立即释放，忙碌的在回合结束后立即释放，后台任务未结束时与空闲回收一样延后。下一个回合经恢复路径重新打开会话（Claude 续接原会话，Codex `thread/resume`），线程上下文保留，进行中的回合不受影响。启动时的同步不写信号（T3 随后启动即读取新配置）；补偿同步内容不变时不写；写入失败只在同步结果中给出警告，下一次同步重试。需要新环境变量（`restart_required`）的条目仍要等 T3 重启后才可用。

控制面启动时和此后每 15 分钟还会向运行中的实例安排补偿同步。周期扫描仅对尚未结束的任务去重，已完成任务不阻止下一轮；普通变更任务独立入队，每个实例的同步失败由 River 重试。

启动时，能力计划已解析但适配器应用失败（例如插件命令不存在、安装失败或超时）会记录告警；只要 T3 成功启动且响应就绪探测，实例即可进入运行状态。适配器同步总预算为 5 分钟，短于配置请求的 8 分钟，为报告失败和启动 T3 留出时间。启动所需的基础配置或密钥文件写入失败、同步子进程执行或报告解码失败、T3 启动失败仍阻止就绪。后续能力热同步保留失败响应，由事件任务重试及周期补偿恢复，不反复重启 T3。

## 租户、用户与平台设置（D-024）

- 品牌：`PUT /tenants/{tenant}/branding`（显示名、主色 `#rrggbb`、浅色 / 深色 Logo），未设置的字段由界面继承平台品牌；对比度检查与回退在前端。Logo 先经 `POST /tenants/{tenant}/brand-assets` 上传（PNG / JPEG / WebP，≤ 256 KiB，存 PostgreSQL），通过 `GET /brand-assets/{asset}` 公开读取，素材不可变、可长期缓存。
- 安全策略：`PUT /tenants/{tenant}/security-policy`，包括最低沙箱等级（默认 `standard`）与是否允许成员自行添加 Skill / MCP（默认允许）。新实例的沙箱等级取规格与租户最低等级中较强者，已有实例保持创建时的等级；提高最低等级前，必须先修改或删除低于该等级的规格（否则 `INVALID_STATE`）。
- 默认语言与时区沿用 `PATCH /tenants/{tenant}`。所有修改写审计。
- 用户偏好：`PATCH /me` 修改姓名、语言、时区（空字符串表示跟随租户默认）与界面偏好（明暗模式 `light` / `dark` / `system`，色彩主题 `zinc` / `slate` / `blue` / `violet` / `green` / `orange`，按项合并）；`GET /me` 返回偏好与 `preferences_updated_at`，桌面端据此按"最后一次修改"同步（需求文档 §10.4）。
- 平台管理（超级管理员）：`GET/PUT /settings`（平台品牌、平台默认语言与时区；`public_url`、`env_domain` 只读展示部署配置）、`POST /platform/brand-assets`、`PATCH /plans/{plan}`（`max_projects` 为 0 表示不限）、`GET /platform/projects` 与 `GET /platform/users`（跨租户列表与搜索，每次查询写审计）。登录页使用公开的 `GET /branding`。Admin Web 以超级管理员身份切换到某个租户时调用 `POST /tenants/{tenant}:enter-view`，写一条 `enterTenantView` 审计作为进入租户视图的标记。
- 控制面 API 请求体上限为 `http.max_body_bytes`（默认 1 MiB），超过返回 `PAYLOAD_TOO_LARGE`。

## 认证与数据

- Access Token：Ed25519 签名的 JWT（15 分钟，D-014），控制面与 Gateway 共用签名密钥；Refresh Token 为不透明令牌，按登录会话族轮换，宽限期外重放会吊销整个会话族。Web 端 Refresh Token 放在 `__Host-og_refresh` Cookie（Secure、HttpOnly、SameSite=Strict、Path=/）。刷新成功与轮换在同一事务中写 `refreshToken` / `session` 审计；拒绝和请求绑定失败也记录审计，令牌及其哈希不进入参数。格式错误或查不到的 Refresh Token 无法归属到会话，按来源 IP 限流：沿用 `auth.login_rate_limit` / `auth.login_rate_window`（默认每分钟 20 次），与登录分开计数；超出时返回 `429 RATE_LIMITED` 与 `Retry-After`，不写审计。能查到会话的令牌（包括有效、已轮换和已过期的令牌）不消耗该额度。
- 桌面端登录（OAuth 2.0 原生应用授权码 + PKCE，RFC 8252 / 7636）：客户端在系统浏览器中打开 `/admin/native-login?code_challenge=…&redirect_uri=opengent://auth/callback&state=…`，用户以账号密码或租户 OIDC 登录后，页面调用 `POST /auth/native/authorizations` 取得一次性授权码并跳回客户端；客户端用 `POST /auth/native/token` 以授权码与 `code_verifier` 换取令牌（Refresh Token 只在响应体中返回，由客户端存系统钥匙串），每次兑换开始一个独立的登录会话。授权码只存哈希、2 分钟有效、只能兑换一次，绑定 S256 挑战值与跳回地址（`auth.native_redirect_uris`，只接受自定义协议或回环 http）；任何不匹配都作废授权码，已兑换的授权码被重放时吊销它开始的会话。
- 本地账号 Argon2id；登录限流与连续失败锁定；首次启动生成超级管理员初始密码（写入 0600 文件，首次登录必须修改）。租户级 OIDC：授权码 + PKCE，组声明映射角色，Client Secret 信封加密。首次身份绑定必须独立验证邮箱，后续按 `(tenant_id, issuer, subject)` 登录；超级管理员禁止绑定。生产 OIDC HTTP 客户端只允许 HTTPS 公网目的地，在实际拨号时检查 IP，元数据地址始终拒绝；仅 development 模式允许回环 HTTP。
- 首次 SSO 邮件验证前，通过不消费令牌的预览接口显示可信租户名；令牌从地址栏片段移入页面内存。验证令牌消费、身份绑定、成员同步、会话创建与成功审计在同一事务中完成，临时错误回滚后可重试。原 `return_to` 随验证记录保存，成功响应再次校验站内路径。等待邮件验证属于正常绑定过程，不计作登录失败。
- PostgreSQL 行级安全：应用以 `opengent_app` 角色查询，事务内设置作用域（`store.WithScope`）；未设置作用域时读不到租户数据。`audit_logs` 撤销了该角色的 UPDATE / DELETE 权限。
- `tenants` / `memberships` 的 RLS 保留当前用户所属租户的读取路径，供 `/me` 与租户解析使用；写入仍要求显式租户或平台作用域。OIDC state 与邮箱验证表均启用 FORCE RLS。
- 认证写接口支持 24 小时 `Idempotency-Key`：绑定调用者、租户、方法、路径和请求体。不同请求复用键返回 409；响应加密保存。通用写请求崩溃或响应保存失败时预约保持 pending，后续返回 409，需先查询资源实际结果；预约 24 小时后过期。实例生命周期在业务事务中保存 Operation 与请求指纹。
- 时间一律以 UTC 存取与返回（RFC 3339）。
- 文案：错误 `message`、邮件、站内通知按 `Accept-Language` 本地化（go-i18n，zh-CN / en-US）。

## 实例（K8s / K3s）

K8s / K3s 目标（`targets.type = kubernetes`）在模式 A 中由 Operator 接入（PRD §8.3.1；D-051）。安装命令是 `helm upgrade --install opengent-operator … --namespace opengent-system`（Chart `deploy/helm/opengent-operator`，令牌经 `--set-file` 从临时文件读取）。

- 身份：选主成功的副本首次启动时用注册令牌注册（与 Node Agent 相同的 CSR 流程），身份、平台 CA、证书与私钥保存在 Secret `opengent-operator-identity` 中，证书轮换后写回；换 Pod 或换主后沿用。只有主副本连接 Tunnel Hub。
- 节点模型：整个集群是一个节点。Hello 上报集群版本、各节点（就绪、架构、内核、可分配资源、标签）、StorageClass 与 RuntimeClass（`ClusterInfo`）；容量为就绪节点可分配 CPU / 内存之和，沙箱运行时为 `runc` 加各 RuntimeClass 的 handler。控制面把集群信息保存在 `target_nodes.cluster`（JSONB，限制条目数），节点接口以 `cluster` 字段返回，Admin Web 在机器详情中展示（M2 K5）。心跳的宿主防火墙状态固定为不需要（隔离由 NetworkPolicy 保证）。
- 指令：控制面仍用节点型 Provider 下发 EnsureInstance / StopInstance / DeleteInstance（EnsureInstance 带 `project_id`）。Operator 在租户 + 项目命名空间 `og-<租户>-<项目>` 中以 server-side apply 写入 `AgentInstance`（期望状态与尝试编号），调和器（`provider/k8s.Reconciler`，模式 B 共用）渲染并 apply 引导 Secret、PVC、Headless Service、NetworkPolicy 与 StatefulSet（属主为 `AgentInstance`），并回写阶段：Pod 就绪且来自当前模板版本为 `Running`，副本为 0 且 Pod 已删除为 `Stopped`，镜像拉取失败、配置错误、反复崩溃或无法调度为 `Failed`。Operator 按尝试编号等待阶段后回报结果；停止时按请求的宽限时间删除 Pod（模板宽限为 120 秒），删除用前台级联，`AgentInstance` 在 StatefulSet、Pod 与 PVC 都删除后消失。同一实例的操作串行执行；重复下发同一实例只会更新同名资源，隧道断开或换主后不会重复创建。
- 对账与数据流：全量对账以 `AgentInstance` 为准（删除中的不上报）；OpenStream 由 Operator 直连实例 Pod 的地址与端口（Runtime Agent 的 7443 / 7444），实例 NetworkPolicy 只放行来自 `opengent-system` 的入站。
- 权限：ClusterRole 管理命名空间、`AgentInstance`、StatefulSet、Service、PVC、NetworkPolicy 与 Pod；Secret 只能创建与 apply，不能跨命名空间读取或列举；身份 Secret 与 Lease 的读写权限只在 `opengent-system`。只缓存带 `app.kubernetes.io/managed-by=opengent` 标签的 Pod 与 StatefulSet。

## 当前范围与限制

以下能力目前以简化方式提供，或在后续阶段实现；替换时同步修改本节：

| 能力 | 当前实现 | 计划 |
| --- | --- | --- |
| 管理界面 | Admin Web（`/admin/`）覆盖 PRD §10.2 的 P0 页面，含 K8s / K3s 接入向导（模式 A 与模式 B）与集群明细、实例快照列表与从快照重建；对象存储与镜像仓库设置未提供 | 随 M2 能力补充 |
| 成员客户端 | M3 改造版用户 Web（Gateway 提供）与桌面端，经 OpenGent 线路访问实例（请求头 + 票据）；只有 Cookie 时只允许读取（D-038） | 其余 M3 客户端能力见 `design/plan-m3-client.md` |
| 模型 Key | 租户级模型供应商（每种类型一条，可限定项目）引用租户级密钥；成员可绑定自己的 `env` 密钥覆盖同名变量 | 真实 Key 不进入实例的 LLM 代理（P2） |
| Agent CLI | 预装在 Runtime 镜像中，Agent 目录只记录版本 | Agent Package 分发（M2，依赖对象存储） |
| 实例出站 | Docker：每实例内部网络 + 节点出站代理 + 宿主机 nftables（`arch-egress.md`）；开放模式只用于本地开发。K8s：Operator Chart 部署的代理 DaemonSet + 实例 NetworkPolicy 只放行代理（`arch-egress.md`"K8s / K3s 集群上的接入"） | 沙箱目标经实例隧道出站（M2 U4） |
| 生命周期 | 创建、启动、停止、休眠、唤醒（显式与访问唤醒）、重启、保持唤醒、钉住、删除（宽限与撤销）、重试；空闲自动休眠（`spec-lifecycle-policy.md`） | 升级、快照、重建（M2）；空闲条件 5（标签页可见）与 7（CPU 阈值）细化（M2）；长期未用回收（M4） |
| 实例规格 | 租户自定义规格（`/instance-classes`，可按项目限定；新租户写入 `small-1c2g`、`standard-2c4g`（默认）、`large-4c8g`）；允许 Docker 的规格只能是 `standard` 沙箱等级 | Docker 上的 gVisor（M5） |
| Skill、MCP 与插件 | 包存于 PostgreSQL（单个 ≤ 10 MB）；适配 Claude Code 与 Codex | 对象存储（M2）；OpenCode、Cursor 适配 |
| 用量 | 采集并按小时汇总（`spec-usage-metering.md`），概览页显示近 7 天运行时长 | 报表与导出（P1） |
| 密钥 | 实例启动或重启时注入（`/run/opengent/secrets` 与环境变量） | 不重启的热加载（P1） |
| 审计 | 查询、筛选与跨租户审计 | 导出（P1） |
| SDK | TypeScript SDK（`sdk/typescript`，Admin Web 使用） | Go、Python SDK（M5） |
| 执行目标 | 只有 Docker | K8s / K3s、SSH（后续阶段） |
| 部署 | 单机 Compose；Helm（server 与 Gateway 可多副本，Gateway 多副本需要 Redis） | 高可用 PostgreSQL 与 Redis 的部署指引 |
