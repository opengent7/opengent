# 成员自助接入 SSH 机器：实施方案

> 状态：已废弃
> 最后核对：2026-11-06（D-098：产品负责人取消成员自助 SSH 机器，代码已删除，成员自己的机器改用本地模式，经模型 API Key 使用平台模型；本文只供追溯）。此前 2026-11-05（P1–P6 全部完成：成员机器接入新节点时通知租户管理员；成员客户端"我的机器"（t3code#68）；真实 Runtime 验收通过，见第十节。有效内容已在 `runtime/`：`ops-ssh-target.md`、`guide-member-client.md`、`guide-admin-tenant.md`、`spec-instance-state-machine.md`）。此前 2026-11-04（D-093：平台不为成员代为连接 SSH 主机，P5 改为桌面端经成员本机 SSH 安装；同日第 380–382 项确认并实施（D-092）：连接信息只在成员客户端本地、停用冻结与删除即清理、规格开关 `allow_member_ssh_targets`；此前同日所有者分支改用独立参数 `owner_id`。SSH 安装通知、P5 成员客户端向导与真实 Runtime 验收仍未完成）
> 关联代码：server/api/openapi.yaml、server/internal/domain/settings.go、server/internal/domain/visibility_switches.go、server/internal/authz/authz.go、server/internal/service/target.go、server/internal/service/target_ssh_install.go、server/internal/service/instance.go、server/internal/lifecycle/controller.go、server/internal/store/queries/targets.sql、server/internal/store/queries/instances.sql、server/internal/store/migrations/、admin-web/src/features/settings/、admin-web/src/features/machines/、t3code/（成员客户端）

租户管理员增加一个开关：开启时本租户成员可以自己接入**只限 SSH** 的远程机器（`type=ssh` 的执行目标），在桌面端经自己本机的 SSH 安装 Node Agent（或在主机上自行执行安装命令），之后在自己的项目里把实例放到这台机器上。本文说明为什么现在不能直接放开、需要补哪些模型与判定、开关的冻结语义、残余风险，以及 PR 拆分与验收。需求口径以 PRD 为准（§3.2 角色、§6.8.7 机器的共享与分配、§8.5 SSH Host 目标），工程约定以 `AGENTS.md` 为准。

## 一、目标与范围

**做**：

1. 租户安全策略增加开关 `allow_member_ssh_targets`，默认**开启**（不限制）。
2. 执行目标引入**所有者**概念：成员自建的机器只对本人与租户管理员可见（管理员只读），只服务所有者自己的实例，可被自动调度选中。
3. 成员的接入路径：新建 `type=ssh` 目标 → 签发一次性注册令牌 → 桌面端经成员本机的 SSH 执行预检与安装，或成员在主机上自行执行安装命令。平台不为成员连接 SSH 主机（决策 8）。
4. 成员的移除路径：停掉自己的实例 → 移除节点 → 删除机器，并给出主机上的卸载方式。
5. 开关关闭的冻结语义、审计与通知、Admin Web 与成员客户端的界面。

**不做**（明确留在范围外）：

- Docker / K8s / K3s / 沙箱平台目标的自助接入——自助路径在服务层硬性限制为 `type=ssh`。
- 成员之间共享机器、把成员机器分配给项目、成员修改可见范围。
- 项目级覆盖（开关只有租户一级，与 `visibility_switches.go` 一致）。
- 按地域或私网限制 SSH 目标地址（产品负责人 2026-10-31 决定不限制）。
- 租户管理员转交所有权、停用成员机器（同上）。
- 成员机器的数量配额（同上：暂时不限制；滥用时再按开关收紧）。

## 二、已确认的决策（产品负责人 2026-10-31）

| # | 决策 | 推论 |
| --- | --- | --- |
| 1 | 开关默认**不限制**（`allow_member_ssh_targets=true`） | `DefaultSecurityPolicy()` 与 `lenient()` 的缺省都是 true；旧版本保存的策略没有这个键时按开启处理。这是本项目少见的"默认放宽"项，PR 描述与 `decisions.md` 要写明理由 |
| 2 | 开关关闭时：停止新建与接纳新实例，运行中的实例不动，管理员也**不能转交或停用**成员机器 | 关闭只影响"新接入 + 新放置"，不回收已有资源；对成员机器（`owner_id` 非空）管理员全程只读。管理员的治理杠杆是实例生命周期（`authz.CanInstance` 允许租户管理员管理项目内任意实例），而不是机器本身 |
| 3 | SSH 目标不限地域、不限私网 | 保留现有的 `egress.ForbiddenHost`（云元数据、链路本地）作为唯一地址红线，不新增私网拒绝与 CIDR 白名单；平台代为连接任意地址的残余风险在第五节如实记录 |
| 4 | （2026-11-04，第 380 项）平台不托管成员 SSH 机器的连接信息：主机、端口、用户名、主机指纹与凭据只保存在成员客户端本地 | （决策 8 后成员不能再让平台代装，平台完全不接触成员的连接信息；以下为 D-092 时的实现，已随决策 8 移除）成员发起的代装只在本次请求与安装过程的内存中使用连接信息与凭据，安装记录的 `host` / `username` 为空、`port` 为 0、不保存凭据密文，也不复用以前记录的指纹；首次连接观察到的指纹仍写入记录，供客户端取回后在本地固定。审计保留平台拨号的 `host` / `port`（安全记录），不记用户名与指纹 |
| 5 | （同上）成员停用时机器冻结，账号删除时平台清理其机器与节点记录；用户本地配置都不受影响 | 停用：可见范围查询的所有者分支要求所有者在本租户为 `active`，机器不接纳新放置（实例按 `disableTenantMember` 现有逻辑停止）；恢复后照常使用。删除：`execution_targets.owner_id` 改为 `ON DELETE CASCADE`（`agent_instances.owner_id` 不级联，账号删除前实例已不存在） |
| 6 | （第 381 项）开关关闭时成员仍可删除自己的机器 | 与 4.6 一致，冻结只针对新建与新放置 |
| 8 | （2026-11-04，D-093）平台不为成员代为连接 SSH 主机：成员机器由桌面端用 `@t3tools/ssh`（系统 `ssh`，成员本机的 `~/.ssh/config`、密钥、ssh-agent 与 `known_hosts`）执行预检与安装，Web 端只给安装命令 | `POST /targets/{t}/ssh-installs` 只限租户管理员（成员 403，与引入自助路径前一致），决策 4 中"成员发起的代装"不再存在；平台既不保存也不接触成员的连接信息，第五节"控制面成为内网拨号点"对成员不再成立 |
| 7 | （第 382 项）规格开关 `instance_classes.allow_member_ssh_targets`（默认关）：开启的规格可以用所有者自己的 SSH 机器，不受 `allowed_target_types` 限制 | 判定集中在 `domain.ClassAllowsTarget`，调度、建实例与重建共用；成员机器只有标准隔离，开关只能用于 `sandbox_level=standard` 的规格 |

## 三、现状核对（决定改动点的事实）

| 方面 | 现状 | 对本方案的影响 |
| --- | --- | --- |
| 机器权限 | 接入、改、删、可见范围、令牌、SSH 安装、节点运维全部经 `TargetService.manageTx` → `authz.CanTenant(p, authz.TargetManage)`，矩阵里只有 `tenant_admin`（`internal/authz/authz.go`） | 成员自助必须新增一条独立判定，不能改 `TargetManage` 的矩阵（管理员行为不变） |
| 所有权 | `execution_targets` 只有 `created_by text REFERENCES users ON DELETE SET NULL`，语义是"谁建的" | 需要新增 `owner_id`；`created_by` 不能顶替（要被停用/删除成员置空，而所有者需要稳定标识用于可见范围与冻结判定） |
| 可见范围 | `visibility text CHECK (visibility IN ('tenant','projects'))` + `target_project_assignments`（`migrations/00008_targets.sql`） | `visibility='tenant'` 意味着全租户所有成员可见可用。不引入所有者作用域就放开等于"成员给租户开了一台共享机器" |
| 唯一的可见范围查询 | `ListVisibleTargets`（`store/queries/targets.sql`），被四处逻辑复用：机器列表（成员分支与 `project_id` 分支）、机器详情（`service/target.go` `Get`）、实例创建校验（`service/instance.go` `createInTx`）、**自动调度**（`lifecycle/controller.go` `schedule`） | 新增 owner 分支后，各调用点都要传对 `owner_id`（见 4.4）：列表与详情传调用者、实例创建与调度传**实例所有者**（服务账号可以替成员建实例，见 `checkInstanceOwner`），否则成员机器要么选不到，要么被别人的实例占用 |
| 自动调度 | `schedule()` 用 `ListVisibleTargets(tenant, project_ids=[实例项目], target_id=实例目标)` 取候选，已放置实例只回原节点 | 冻结判定不能靠"从可见范围查询里去掉 owner 分支"实现，否则已放置实例重启时查不到目标、按 `ErrNoCapacity` 失败。冻结要放在**新放置**与**入口校验** |
| SSH 目标的隔离 | `Create` 强制 `type=ssh` 时 `min_sandbox_level=standard`；PRD §8.5.3 定性为"可信主机"、弱化 L1；租户最低等级为 gvisor/kata 时自动退出调度候选 | 成员机器继承同一约束；设置页要提示"最低沙箱等级 ≥ gvisor 时该开关无效" |
| SSH 凭据 | `target_ssh_installs`：凭据信封加密、装完删除、`keep_credential` 可选保留（`migrations/20261019120000_target_ssh_installs.sql`） | 成员路径强制 `keep_credential=false`；凭据只写不读、不进日志（现状已满足） |
| 删除的约束 | `Delete` 要求 `CountTargetNodes=0`；`DeleteNode` 在有实例时返回 `INVALID_STATE`；节点删除后其证书连不上隧道 | 成员的移除路径天然安全：必须先把实例处理完才能移除节点与机器 |
| 成员停止 | `disableTenantMember` 会异步停止该成员在本租户的实例；`RemoveMember` 同理 | 成员离职时机器记录会残留（按决策 2 管理员不处置），需要定义"自动冻结 + 成员可自助删除"的规则（第八节待确认 380） |
| 开关的既有范式 | `tenants.security_policy`（JSONB）+ domain 子结构 + `lenient()` 宽松解析（`domain/visibility_switches.go`、`domain/policy_switches.go`），PATCH 时 nil 保持当前值 | 本开关直接沿用，不新增表、不新增接口 |
| 机器不计配额 | 配额只管实例、规格与用量，机器数量没有配额 | 决策 1 的"不限制"不需要额外实现；滥用只能靠审计与注册令牌 TTL（24h，不延长） |

## 四、设计

### 4.1 开关

```
TenantSecurityPolicy（tenants.security_policy）
  allow_member_ssh_targets: boolean   # 默认 true
```

- `domain` 新增 `MemberTargetSwitches`（与 `VisibilitySwitches` 同构），嵌进 `SecurityPolicy`；`lenient()`：缺键取 true。
- `service/tenant_settings.go`：`SecurityPolicyOptions` 增加 `AllowMemberSSHTargets *bool`（nil 保持当前值），`applyMemberTargetSwitches` 写审计参数 `allow_member_ssh_targets`。
- 取值判定统一收在 `domain`：`SecurityPolicy.MemberSSHTargetsAllowed() bool`，服务层不各自读 JSON。
- 没有平台级总开关：本功能只影响单租户内部的信任边界，不需要超级管理员再审批一层（与 `allow_member_capabilities` 一致）。

### 4.2 数据模型

```sql
-- 20261031HHMMSS_member_ssh_targets.sql
ALTER TABLE execution_targets ADD COLUMN owner_id text REFERENCES users (id) ON DELETE SET NULL;
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_visibility_check;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_visibility_check
    CHECK (visibility IN ('tenant', 'projects', 'owner'));
CREATE INDEX execution_targets_tenant_owner ON execution_targets (tenant_id, owner_id)
    WHERE owner_id IS NOT NULL;
```

- `owner_id IS NOT NULL` 一律表示成员机器，且 `visibility='owner'`（由服务层保证，不写触发器）；成员机器不写 `target_project_assignments`。
- `owner_id` 初版用 `ON DELETE SET NULL`；按决策 5 由迁移 `20261104120000_member_ssh_targets_local_config.sql` 改为 `ON DELETE CASCADE`：删除账号即清理其机器与节点记录，不留孤儿机器。同一迁移增加 `instance_classes.allow_member_ssh_targets`，并允许成员安装记录的 `port` 为 0（不保存连接信息）。
- 不新增表、不改 RLS：`execution_targets_scope` 已按 `tenant_id` 隔离，所有者只是租户内的细分。
- 向前兼容：只加列 + 放宽 CHECK。旧版本 SQL 的 `ListVisibleTargets` 匹配不到 `visibility='owner'`（成员看不到，无害），`ListTargets` 会把它们以 `visibility='owner'` 返回给管理员——旧版 Admin Web 的枚举里没有该值，只影响显示。因此**部署顺序**是：迁移 → 全量升级控制面与 Admin Web → 再让成员接入（见第六节 P1–P4 与第五节的滚动升级一行）。

### 4.3 权限

新增一个 authz 动作，判定集中在服务层：

```go
// TargetSelfServe 是成员接入/维护自己的 SSH 机器（需求文档 §6.8.7 的例外，
// 由租户安全策略 allow_member_ssh_targets 打开）。矩阵：member 允许，其他角色由原有动作覆盖。
TargetSelfServe TenantAction = "target.self_serve"
```

判定顺序（`TargetService` 内一个函数，避免每个入口重复写）：

1. `TargetManage` 通过 → 管理员路径，行为完全不变（包括对成员机器的写操作也拒绝，见下）。
2. 否则要求 `TargetSelfServe` + 租户开关开启 + 目标 `owner_id == 调用者`。
3. 对成员机器（`owner_id` 非空）的**任何写操作**，管理员路径直接 `PERMISSION_DENIED`（决策 2）：改名字/标签、可见范围、构建机设置、出站方式、平台入口、节点 cordon/drain/删除、令牌、SSH 安装、删除机器。读（列表、详情、节点状态、审计）保持允许。

| 动作 | 成员（开关开） | 成员（开关关，已有机器） | 租户管理员 | 超级管理员 |
| --- | --- | --- | --- | --- |
| `POST /targets`（新接入） | 允许，仅 `type=ssh` + `access_mode=agent` + `min_sandbox_level=standard` + 无 `sandbox` 配置 | 拒绝 `PERMISSION_DENIED`（`details.reason=member_ssh_targets_disabled`） | 允许（全部类型） | 允许 |
| 注册令牌 | 自己的机器 | 拒绝（冻结） | 仅管理员机器 | 仅管理员机器 |
| `ssh-installs`（平台代装） | 拒绝（决策 8） | 拒绝 | 仅管理员机器 | 仅管理员机器 |
| `PATCH /targets/{t}` | 仅 `name` / `labels` | 仅 `name` / `labels` | 仅管理员机器 | 仅管理员机器 |
| 可见范围、构建机、出站、平台入口 | 拒绝 | 拒绝 | 仅管理员机器 | 仅管理员机器 |
| 节点 cordon / drain | 拒绝（成员不需要封锁自己的机器；要下线就移除） | 拒绝 | 仅管理员机器 | 仅管理员机器 |
| `DELETE /targets/{t}/nodes/{n}` | 允许（有实例时按现状 `INVALID_STATE`） | 允许 | 仅管理员机器 | 仅管理员机器 |
| `DELETE /targets/{t}` | 允许（要求无节点） | 允许 | 仅管理员机器 | 仅管理员机器 |
| 读机器 / 节点 / 审计 | 自己的 | 自己的 | 只读（成员机器） | 只读（成员机器） |

### 4.4 可见范围与调度

`ListVisibleTargets` 的四处调用都要改，语义固定为"成员的机器只对该成员自己可见可用"：

```sql
-- 新增分支：独立参数 owner_id，不复用 user_id
OR (t.tenant_id = :tenant_id AND t.visibility = 'owner' AND t.owner_id = :owner_id)
```

`user_id` 原本的语义是"分配给调用者所属项目的机器也可见"，只用于成员的机器列表与详情。所有者分支必须用独立的 `owner_id`：
调度、实例创建与重建如果传 `user_id`，实例所有者同时属于其他项目时，分配给那些项目的机器也会被选中，破坏项目分配。

| 调用点 | 传 `owner_id` | 说明 |
| --- | --- | --- |
| `TargetService.List`（成员分支、带 `project_id` 参数的分支） | 调用者 | 成员分支同时传 `user_id`；`project_id` 分支只传 `owner_id` |
| `TargetService.Get`（成员分支） | 调用者 | 同时传 `user_id` |
| `LifecyclePolicyService.Effective`（项目 + 机器预览） | 调用者 | 不传 `user_id` |
| `rebuildTarget`（重建到指定机器） | **实例所有者** | 不传 `user_id` |
| `InstanceService.createInTx`（校验 `target_id`） | **实例所有者** `ownerID` | 服务账号替成员建实例时按成员自己的机器选；不传 `user_id` |
| `lifecycle.Controller.schedule`（新放置） | **实例所有者** `inst.OwnerID` | 自动调度（`target_id` 为空）也会用到成员机器，但只会在所有者自己的实例上；不传 `user_id` |

管理员分支（`TargetListAll`）继续用 `ListTargets`，能看到全部成员机器，只读。

### 4.5 接入流程与强制项

成员路径（`service/target.go` + `service/target_ssh_install.go`）：

1. `POST /targets`，`type=ssh`；服务层强制：`visibility='owner'`、`owner_id=调用者`、`access_mode='agent'`、`min_sandbox_level='standard'`、`sandbox` 必须为空。
2. 二选一：
   - **桌面端经本机 SSH 安装**（推荐，P5）：桌面端向平台领取一次性注册令牌（`POST /targets/{t}/registration-tokens`），用 `@t3tools/ssh` 以成员本机的 SSH 配置连接主机，执行预检与安装命令并实时显示输出；平台不参与 SSH 连接（决策 8）。
   - **成员自行执行安装命令**（Web 端与无桌面端时）：`POST /targets/{t}/registration-tokens` 拿到一次性令牌与安装命令，在主机上以 root 执行。
3. 预检（发行版、systemd、cgroup v2、磁盘、架构）与安装复用现有 Node Agent 安装链路，`--mode ssh`。
4. 安装完成、节点 Ready 后，成员在创建实例时选到这台机器（`target_id`）或留空由平台自动调度；实例规格要开启 `allow_member_ssh_targets`（决策 7）。

复用与不变量：`SSHInstallInput.validate()` 的地址红线（`egress.ForbiddenHost`：云元数据、链路本地）、主机密钥指纹格式、私钥解析、15 分钟安装超时、凭据只写不读，全部不动。

### 4.6 冻结语义（开关关闭）

| 对象 | 关闭后的行为 | 实现位置 |
| --- | --- | --- |
| 新建成员机器 | `PERMISSION_DENIED`，`details.reason=member_ssh_targets_disabled` | `Create` 的自助分支入口 |
| 签发注册令牌 / 发起 SSH 安装 | 拒绝（同 reason） | `CreateRegistrationToken`、`StartSSHInstall` 的自助分支 |
| 已注册节点 | 继续连接、继续上报（不做撤证） | 不动 |
| 已有成员机器上的运行中实例 | 不动：启动、休眠、唤醒、重启、重建照常，已放置实例仍回原节点 | `schedule()` 只在 `!inst.NodeID.Valid`（新放置）时跳过 owner 目标 |
| 在该机器上新建实例（显式 `target_id`） | `INVALID_STATE`（`details.reason=member_ssh_targets_disabled`） | 实例创建校验 |
| 自动调度到该机器 | 不选（新放置跳过 owner 目标） | `schedule()` |
| 成员移除自己的机器 | 允许（要先把实例处理完，按 4.7） | 自助分支 |
| 管理员转交所有权 / 停用 / 删除成员机器 | 拒绝（决策 2） | 管理员路径对 `owner_id` 非空的目标一律 `PERMISSION_DENIED` |
| 重新开启 | 立即恢复：可新建、可纳新、可新放置 | 无需数据修复 |

注意：**冻结不改任何存储状态**，是一个纯读时判定（开关 + `owner_id`），因此可逆、无迁移、无后台任务；不要为它加 `disabled` 列（会引出"谁改的、什么时候解除"的一堆状态机问题）。

### 4.7 成员移除机器

1. 成员的实例停到 `Stopped` 或删除（实例配额与生命周期策略照常生效）。
2. `DELETE /targets/{t}/nodes/{n}`——有实例时按现状返回 `INVALID_STATE`，天然防误删。
3. `DELETE /targets/{t}`——要求无节点。
4. 主机侧：成员在主机上执行 Node Agent 的卸载（随安装文档提供，不需要按目标签发任何秘密），卸载后控制面记录已删、节点不再出现。

成员机器上只有所有者自己的实例（可见范围决定），所以"停实例"不涉及别人的数据。

### 4.8 成员停用 / 离职（决策 5）

- 停用：`disableTenantMember` 异步停止该成员在本租户的实例；机器冻结——可见范围查询的所有者分支要求所有者为 `active`，调度与建实例都选不到它。已放置实例被管理员显式启动时仍回原节点（与 4.6 相同，管理员的治理杠杆是实例生命周期）。恢复成员后立即可用，不改存储状态。
- 删除账号：`owner_id` 级联删除其机器，节点记录随之删除；主机上的 Node Agent 连不上隧道后由用户自行卸载。用户本地的连接配置不受影响，可以重新接入。

### 4.9 审计与通知

- `createTarget` 审计参数增加 `self_served: true`、`owner_id`、`host`（不写凭据）；`deleteTarget`、`deleteTargetNode`、`createRegistrationToken`、`ssh install` 沿用现有动作。
- 接入成功与安装失败都发站内通知给租户管理员（`notify.Notifier`，与"机器凭据失效"同一路径），文案中英齐全。
- 冻结拒绝不写审计（属于权限拒绝，避免噪声），只在响应里给 reason。

### 4.10 API 变更（先在 `openapi.yaml` 改，再 `make gen`）

| 位置 | 变更 |
| --- | --- |
| `TenantSecurityPolicy` | 新增 `allow_member_ssh_targets: boolean`，描述写明默认 true 与关闭语义 |
| `Target` | 新增 `owner_id`、`owner_name`（可空；非空表示成员机器）；`visibility` 枚举增加 `owner`，描述写明"由服务端赋值，成员不能通过接口设置" |
| `POST /targets`、`/registration-tokens`、`/ssh-installs`、`PATCH`、`DELETE`（含 `nodes`） | 补权限说明：成员（开关开启）仅限自己的 `type=ssh` 机器；管理员对成员机器只读 |
| 错误 | 复用 `PERMISSION_DENIED` / `INVALID_STATE`，`details.reason` 区分 `member_ssh_targets_disabled`、`member_ssh_target_owner_only`；不新增错误码。成员对不属于自己的目标（不存在、管理员的、其他成员的）做写操作一律得到同一个 `PERMISSION_DENIED`（`member_ssh_target_owner_only`），与引入自助路径前一致，不泄露目标是否存在；读操作仍按可见范围返回 `NOT_FOUND`。服务账号不能自助接入 |
| SDK | 三种 SDK 由 `make gen` 生成；`owner_id` 可空字段不破坏既有调用 |

### 4.11 前端

**Admin Web**（`admin-web/src/`）：

- `features/settings/components/`：新增 `MemberTargetSwitch.tsx`（开关 + 说明"成员可自行接入 SSH 机器；关闭只冻结新建与纳新，运行中的实例不受影响，管理员不转交也不停用"），接进 `SecurityCard`；i18n 中英（`settings` 命名空间）。
- `features/machines/`：列表与详情在 `owner_id` 非空时显示"成员机器 · 所有者"，隐藏写操作（可见范围、构建机、节点封锁/排空、删除、令牌、SSH 安装），保留只读的节点状态与审计入口。
- 开关打开且租户 `min_sandbox_level` 为 `gvisor`/`kata` 时，在开关下方给提示"SSH 机器只提供标准等级隔离，当前租户最低等级更高，这些机器不会被调度"。

**成员客户端（t3code，submodule 内改动）**：

- 新增"我的机器"面板（设置页或实例页入口）：列表（名称、状态、节点数、所在目标）、接入向导、移除（提示先停实例、给卸载命令）。
- 接入向导（决策 8，复用上游 `packages/ssh` 即 `@t3tools/ssh`，与上游桌面端 `DesktopSshEnvironment` 同一套能力）：桌面端从 `~/.ssh/config` 发现主机或手动输入，密码经 askpass 提示，主机密钥按成员本机 `known_hosts` 校验；向平台领取注册令牌后经 SSH 标准输入执行预检与 `install-node.sh --mode ssh`，实时显示输出；卸载同样经本机 SSH 执行。连接信息只在本机（SSH 配置或桌面端本地存储），不上传平台。Web 端没有 SSH 能力，只显示安装命令。代码放在 `packages/opengent-*` 与桌面端扩展点，本地模式不受影响。
- 沿用 `OpengentCreateInstanceDialog` 的目标选择：成员机器出现后无需改动，靠 `GET /targets` 的新可见范围生效；`AUTO_TARGET` 也能选中自己的机器。
- i18n 中英跟随现有 `OpengentI18nProvider`。

## 五、残余风险（按决策接受，不做额外限制）

| 风险 | 说明 | 处置 |
| --- | --- | --- |
| 控制面成为内网拨号点 | （D-093 后只涉及租户管理员：成员不能再让平台代为连接）租户管理员可让平台从控制面网络向任意地址发起 SSH 连接（`egress.ForbiddenHost` 仍挡云元数据与链路本地）。平台侧能看到租户内网/控制面网络的可达性 | 按决策 3 不限制。兜底：连接失败与安装失败入审计（含目标地址）、不重试、失败主机不记录指纹、会话 15 分钟上限。需要收紧时再做"解析后私网拒绝 + CIDR 白名单"，届时追加决策 |
| 出站策略不可强制 | SSH 目标是弱化 L1，成员有 root，可绕 `opengent-egress` 与 systemd 限制 | 沿用 PRD §8.5.3 的"可信主机"定位：策略 + 检测 + 审计；Admin Web 标注目标类型，出站规则照常下发但不当成边界 |
| 模型 Key 直接注入 | `allow_direct_model_keys` 默认允许时 Key 以明文进实例 env，成员在自己的 root 主机上可读 | 既有风险（成员在自己的实例里本来就能读），本方案不额外限制；管理员需要时关闭该策略改用凭据代换。文档与设置页说明 |
| 容量谎报 | 成员可以让 agent 上报任意容量，导致自己主机超卖 | 只影响自己的实例；调度按上报容量计算，平台不做额外校验 |
| 成员把机器转给他人 | 平台无感知 | 设计边界：机器归属按账号，主机归属不校验 |
| 记录残留 | 成员撤掉主机后目标记录与离线节点保留 | 成员可自助删除；管理员只读可见，便于审计 |
| 滚动升级窗口 | 旧版本 Admin Web 不认识 `visibility='owner'` | 部署顺序：迁移 → 控制面与 Admin Web 全量升级 → 再放开成员接入 |

## 六、实施拆分

| PR | 内容 | 验收 |
| --- | --- | --- |
| P1 数据与领域 | 迁移（`owner_id`、CHECK、索引）；`queries/targets.sql` 加 owner 分支；`domain.MemberTargetSwitches` + `SecurityPolicy` 接入 + 单测（缺键取 true、PATCH 保持当前值） | `make gen` 无 diff；`go test ./internal/domain/...` |
| P2 服务与权限 | `authz.TargetSelfServe`；`TargetService` 自助分支（Create / Update / Delete / 令牌 / SSH 安装 / 节点删除）；管理员对成员机器只读；实例创建校验与 `schedule()` 的冻结判定；`ListVisibleTargets` 四处调用补 `user_id` | 单测：成员建非 ssh 目标 403、开关关新建 403、成员 A 看不到成员 B 的机器（`NOT_FOUND`）、管理员写成员机器 403、跨租户 404；集成：成员接入→建实例→调度到该机器 |
| P3 openapi 与 SDK | `openapi.yaml` 变更 + `make gen`（服务端与三种 SDK） | 生成代码一致；契约测试通过 |
| P4 Admin Web | 开关 + 机器列表/详情标注与只读 + 最低等级提示 + i18n | `vp test`、`vp lint`；手工：开/关开关后的列表与按钮 |
| P5 成员客户端（t3code） | "我的机器"面板、接入向导、移除与卸载提示、i18n；子模块指针更新 | 真实 Runtime 上成员全流程：接入 → 实例调度到该机器 → 运行 → 冻结开关后不能再新建但实例不中断 → 重新开启恢复 |
| P6 文档与决策 | `decisions.md` 追加一条（D-091：成员自助 SSH 机器、默认不限制、管理员不转交不停用、不限制私网）；`runtime/` 的机器与成员指南同步；`docs/README.md` 索引 | 三行抬头与核对日期更新 |

估计：后端约 2.5 人日（含测试），Admin Web 约 0.5 人日，t3code 约 1.5–2 人日，合计 **5–6 人日**。P1–P4 可先合并，成员客户端 P5 单独一期。

## 七、验收清单

- 开关开启：成员 A 接入 SSH 机器成功，成员 A 在所属项目创建实例能选到该机器，自动调度也能落到该机器；成员 B 的机器列表里没有它（`GET /targets/{id}` 返回 404）。
- 成员 A 不能新建 `docker` / `kubernetes` / `sandbox` 目标；不能改可见范围、不能改构建机设置。
- 管理员在机器列表能看到成员机器并标注所有者，但改名、可见范围、节点封锁/排空、删除、令牌、SSH 安装全部 `PERMISSION_DENIED`。
- 开关关闭：成员不能新建、不能签令牌、不能发起 SSH 安装；在已有成员机器上新建实例 `INVALID_STATE`；自动调度不再选它；**运行中实例的休眠/唤醒/重启/重建全部成功**（回到原节点）。
- 重新开启后立即恢复，无需数据修复。
- 成员移除机器：有实例时 `DELETE nodes` 返回 `INVALID_STATE`；实例停掉后可移除节点与目标；主机上的 agent 停止后不再出现。
- SSH 凭据：安装结束后 `target_ssh_installs.credential_enc` 为空，`keep_credential` 强制 false；日志与审计中没有私钥/密码。
- 租户 `min_sandbox_level=gvisor` 时机器可接入但不被调度，Admin Web 有提示。

## 八、待确认

第 380–382 项已于 2026-11-04 确认，见第二节决策 4–7 与 D-092。验收中新发现的第 392 项（成员能否立即清除自己机器上的实例，删除宽限期内的实例会挡住移除机器）记在 `用户待确认下.md`，默认不改，客户端已说明原因。

## 九、与既有设计的一致性

- 权限仍统一走 `authz`，不为本功能在 handler 里手写判定（`AGENTS.md` §3.2）。
- 开关沿用 `tenants.security_policy` + `lenient()` 范式，不新增表与接口（`domain/visibility_switches.go` 的同构做法）。
- 可见范围仍只有 `ListVisibleTargets` 一处查询，调度、列表、实例创建共用，避免出现第二套口径（`AGENTS.md` §3.5）。
- SSH 目标的隔离等级约束、凭据处理、安装链路全部复用，不引入新的 Provider 分支。

## 十、实施与验收记录

- P1–P4、P6：#363、#364、#366（服务端、Admin Web、SDK、决策 D-091–D-093）。
- 通知（4.9）：节点注册是成员自行安装时平台唯一能看到的事件，`NodeService.Redeem` 在同一事务中给本租户的租户管理员写站内信 `member_target.node_registered`；平台看不到成员侧的安装失败。集成测试 `TestMemberSSHTargets` 覆盖通知只发给管理员。
- P5（t3code#68）：个人设置"我的机器"。桌面端主进程自己向平台领取注册令牌（渲染进程不能让主进程执行任意命令），先用无害命令探测认证（密码重试不会重复执行安装），预检与安装经 SSH 标准输入执行，输出隐去令牌；`user@host[:port]` 在主进程解析。Web 端给一次性安装命令。移除时依次删除节点与机器，之后给出卸载命令（`pipefail`、root 无 sudo 也能执行），桌面端可经 SSH 卸载。服务端生成的安装命令同样改为 root 无 sudo 也能执行。
- 真实验收（2026-11-05，开发机）：Compose 平台（开发模式，`http://localhost` 平台地址）+ 真实 Runtime 镜像 + OrbStack Debian 12 arm64 机器作为成员的 SSH 主机，桌面端为 `OPENGENT_REMOTE=1` 开发构建，用例 `admin-web/e2e-live/member-ssh-machines.spec.ts`（`E2E_MEMBER_SSH_HOST`）3/3 通过：经本机 SSH 安装、节点就绪、管理员收到通知且对机器只读、实例在成员机器上运行、关闭开关后新建机器与新放置被拒而运行中实例重启回到原节点、重新开启恢复、仍有实例时移除被拒并说明原因、清除后移除、经 SSH 卸载后主机上不再有 Node Agent。验收中发现并修复：主机串 `user@host` 被重复拼接用户名、冻结原因未传到桌面端、卸载缺 `pipefail`、root 无 sudo、安装输出带颜色控制符。
