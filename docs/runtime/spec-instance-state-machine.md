# 实例状态机与生命周期操作

> 状态：有效
> 最后核对：2026-12-31（Gateway 侧不再把空转 WebSocket 与被动客户端建连/只读同步请求算作活跃；空闲判定以实例内真实活跃会话为准）
> 关联代码：`server/internal/domain/`、`server/internal/lifecycle/`、`server/internal/service/`、`server/internal/http/`、`server/internal/pkg/envid/`、`server/internal/store/migrations/`

本文描述已实现的实例状态、状态 × 操作矩阵与异步操作语义。需求来源为 PRD §5.2、§5.2.1、§6.4；实现决策见 D-021、D-023。

> **目录**：[状态](#状态) · [状态 × 操作矩阵](#状态--操作矩阵) · [Runtime 发布计划与拉黑（M5 V2）](#runtime-发布计划与拉黑m5-v2) · [异步操作](#异步操作) · [事件流（D-026）](#事件流d-026) · [生命周期策略（D-029 / D-100）](#生命周期策略d-029--d-100) · [活跃度（D-030）](#活跃度d-030) · [空闲休眠](#空闲休眠) · [沙箱单次运行上限前的计划内重启（M7-5）](#沙箱单次运行上限前的计划内重启m7-5) · [访问唤醒（D-141）](#访问唤醒d-141) · [保持唤醒与钉住](#保持唤醒与钉住) · [调度](#调度) · [删除与清除（D-100）](#删除与清除d-100) · [归档、恢复与转移（M4）](#归档恢复与转移m4) · [实例规格](#实例规格) · [配额](#配额) · [策略触发的停止](#策略触发的停止)

## 状态

对外 API 与数据库使用小写下划线形式：`pending`、`provisioning`、`starting`、`running`、`hibernating`、`hibernated`、`waking`、`restarting`、`stopping`、`stopped`、`reclaiming`、`archived`、`purged`、`failed`、`unavailable`、`snapshotting`、`rebuilding`、`delete_pending`、`deleting`。

- **过渡状态**：`pending`、`provisioning`、`starting`、`waking`、`restarting`、`hibernating`、`stopping`、`snapshotting`、`rebuilding`、`reclaiming`、`deleting`。期间的变更类操作返回 `OPERATION_IN_PROGRESS`。
- **已实现的流转**：创建（`pending → provisioning → starting → running`）、启动（`stopped → starting → running`）、停止（`running → stopping → stopped`；休眠的实例直接 `hibernated → stopped`，同步完成）、休眠（`running → hibernating → hibernated`）、唤醒（`hibernated → waking → running`）、重启（`running → restarting → running`）、删除（`deletion_grace_hours == 0` 或 `force=true` 时直接 `→ deleting → purged`；`deletion_grace_hours > 0` 时 `→ delete_pending`，宽限期后 `deleting → purged`；对已 `stopped` 实例软删除同步进入 `delete_pending`）、撤销删除（`delete_pending → stopped`）、重试（`failed → pending`）、快照（→ `snapshotting` → 回到原状态）、重建（→ `rebuilding` → `starting` → `running`，见 `spec-snapshots.md`"快照与重建操作"）、升级（运行中的实例以重启操作生效，见下文"异步操作"）、回收（`hibernated` / `stopped` → `reclaiming` → `archived` 或 `purged`）、恢复（`archived → provisioning → running`）、转移所有权（状态不变），见下文"归档、恢复与转移"。`unavailable` 在后续阶段沿用同一控制器。
- **期望状态**：`desired_state` 取 `running`、`hibernated` 或 `stopped`。启动与唤醒写入 `running`，停止及策略停止写入 `stopped`；节点排空仅将原本期望 `running` 的实例改为 `hibernated`，使正在执行其他操作的实例在当前操作完成后继续休眠；已有 `stopped` 意图保持不变，防止覆盖停用租户等停止要求。排空期间，该节点上已放置实例的启动、显式唤醒（`:wake` 与 `hours>0` 的 `:keep-awake`）和重试返回 `409 INVALID_STATE`（`details.node_status=draining`），访问触发的唤醒（经 Gateway 访问或 `:connect`）返回 `409 INSTANCE_WAKE_FAILED`（`details.reason=INVALID_STATE`），解除排空并取消封锁后恢复；仅封锁（`cordoned=true`、`draining=false`）不影响已放置实例的启动与唤醒，但已放置节点实例的 `:retry` 仍要求原节点未封锁（封锁期间等待容量直至超时以 `NO_CAPACITY` 失败）。
- 状态图以 PRD §5.2 为准，另加失败边：`provisioning → failed`（拉镜像、建卷失败）、`stopping → failed`（节点失联导致停止失败）（D-021）；`hibernating → failed`、`waking → failed`、`restarting → failed`（D-025）。常规流转边见 `domain.instanceTransitions`；容量等待取消专用的回退边（`pending/provisioning → failed`、`starting → stopped`、`waking → hibernated | stopped`，仅限成功取消等待容量的创建/重试/启动/唤醒操作）由 `domain.CanTransitionOnCancel` 单独定义；停机前条件排空复核失败专用的回退边（`hibernating / restarting / snapshotting → running`）由 `domain.CanTransitionOnAbort` 单独定义，均由单元测试与状态机不变量测试逐条核对。
- **环境身份与采用状态（D-118）**：所有返回 `Instance` 的读、写与动作响应都带由实例 ID 派生的 `environment_id`（UUIDv5）、配置了 `gateway.env_domain` 时的 `environment_url`，以及 `environment_id_status`（`confirming` / `applied` / `outdated`）与 `environment_id_pending`（`status != applied`）。实例每次进入 `running` 在同一事务中把采用状态重置为 `confirming` 并更换运行标识；描述符确认后更新为 `applied` 或 `outdated`。平台发布闸门 `platform_settings.environment_id_rollout` 为 `pending` 时，所有 API 与事件流一律对外返回 `confirming` / `environment_id_pending=true`；为兼容滚动升级期间省略新字段的旧服务端响应，SDK 将三个环境 ID 字段作为可选字段解析，仅在显式收到 `status == applied && pending == false` 时视为已采用。

## 状态 × 操作矩阵

`domain.CheckAction(state, action, admin)` 实现 PRD §5.2.1 的矩阵，`domain/instance_test.go` 以表驱动测试覆盖 19 个状态 × 19 个操作 × 是否管理员。判定结果与错误码：

| 结果 | 错误码 |
| --- | --- |
| 不允许 | `INVALID_STATE`（`details.state`） |
| 过渡状态中的变更类操作 | `OPERATION_IN_PROGRESS` |
| 只有管理员可以（`unavailable` 时删除 / 重建；立即删除；`hibernated` / `stopped` 时 `:archive`；`hibernated` / `stopped` / `failed` / `archived` 时 `:transfer`） | 非管理员 `PERMISSION_DENIED` |
| `:connect` 于 `hibernated` / `waking` | `INSTANCE_WAKING` |
| `:connect` 于 `stopped` | `INSTANCE_STOPPED` |

"管理员"指实例所在项目的项目管理员、租户管理员或超级管理员。管理员可以管理他人实例的生命周期，但**不能**进入他人实例：`:connect` 与网关票据只签发给所有者（管理员 `PERMISSION_DENIED`），经 Gateway 访问他人实例返回 `NOT_FOUND`。

## Runtime 发布计划与拉黑（M5 V2）

超级管理员创建发布计划时，同时将已发布的目标 Runtime 设为平台默认版本；新实例立即使用默认版本。同一时间最多一个 active 或 paused 计划。River 每 5 分钟检查，复用 `pending_runtime_version_id` 和系统发起的 restart 操作，不增加生命周期操作类型。

候选实例当前版本不同于目标，且状态为 running、hibernated 或 stopped。每种策略都先为没有待升级版本的候选实例登记 pending；已有其他待升级版本保持原值。实例下次启动时由控制器应用版本。各策略的区别是何时主动重启运行中的实例：

| 策略 | 主动重启条件 |
| --- | --- |
| `on_next_start` | 只登记待升级版本，等待成员下次启动或重启 |
| `when_idle` | 最近访问早于 30 分钟（或没有访问记录）、未钉住、没有进行中的操作，且经条件排空确认实例内无进行中/排队回合、后台/子代理任务、outbox 副作用、运行中 Workflow/定时任务、待处理权限确认、活跃终端进程或打开的 IDE，且距 `last_work_ended_at` 满 30 分钟（停机前复核若出现新任务则回退 `restarting → running` 并以 `IDLE_RESTART_DEFERRED` 延迟重试，不计入失败率） |
| `scheduled` | 满足空闲条件，且当前处于该实例所属租户的维护窗口；未设窗口时只等待下次启动 |
| `canary` | 只选 `FNV-1 32(instance_id) % 100 < canary_percent` 的固定桶，并按空闲条件重启 |

租户管理员通过现有租户 PATCH 接口设置维护窗口，按租户 `default_timezone` 解释。days 是窗口开始日（0 为星期日），start 为本地 HH:MM，duration_minutes 为 30–720 分钟的实际经过时长；开始时刻包含、结束时刻不包含，允许跨午夜和周边界，时区规则包含夏令时。省略字段保留配置，null 清除窗口。

进度按实例记录 pending / waiting_image / upgrading / applied / failed。使用自定义镜像的实例（CI5）在目标版本上还没有该镜像已发布修订的可用构建时记为 waiting_image：不登记待升级版本、不计入失败率，并按需排队一次构建（`trigger = runtime_published`；构建服务关闭时只等待，最近一次构建失败时不重复排队，租户管理员已收到失败通知）；之后的检查发现构建成功时回到 pending 并照常登记、重启。自动重启以记录的 operation_id 为准：操作成功且实例版本等于目标才记 applied，失败记 failed；等待下次启动的 pending 行在版本应用后记 applied。完成尝试不少于 3 次且 `failed / (applied + failed)` 达到阈值时，canary 自动暂停并通知超级管理员。暂停保留已登记版本和正在执行的操作；恢复后继续按累计失败率检查。promote 只允许增加灰度比例。cancel 停止继续调度，保留平台默认版本、已登记的待升级版本和已开始的操作。目标版本被拉黑时发布计划自动暂停。所有状态变化写审计。

非 canary 计划或灰度已达到 100% 的计划，在没有候选实例、没有 pending / upgrading 行时完成（waiting_image 的实例仍是候选实例，计划等待它们）；未满 100% 的灰度保持开放，等待 promote。

拉黑版本的修复独立于发布计划：稳定状态实例使用被拉黑的当前版本时，将待升级版本强制替换为可用的平台默认版本；运行实例满足同样的空闲、未钉住、无操作条件时自动重启，休眠或停止实例等下次启动。通知所有者（站内信，以及已配置 SMTP 时的邮件），按实例和被拉黑版本持久化去重。未配置可用默认版本时仍通知，不发起升级。使用自定义镜像的实例（CI5）先等镜像在推荐版本上重建（`trigger = runtime_blocked`），期间不登记待升级版本；重建失败或被拒绝、构建服务不可用，或自第一次发现起 24 小时仍未就绪时，回退到推荐版本的**标准镜像**：`pending_image` 记为 `{"custom_image_id": null}` 并登记待升级版本，发出实例警告 `custom_image_unavailable`（`data.custom_image_id`、`runtime_version_id`、`reason` 为 `build_failed` / `build_timeout` / `build_service_unavailable`），同时保存在实例的 `image_warning` 上（`agent_instances.image_warning`，迁移 `20261024000000`，另有 `occurred_at`；实例响应中所有能看到实例的角色都能读到，离线的客户端不会错过；之后记录换到自定义镜像的待生效变更或启动时换上自定义镜像时清除），给所有者发站内信并写审计 `fallbackCustomImage`，之后按上面的空闲条件重启。已回退的实例不再重复判断。

Runtime 发布或拉黑触发的自动重建失败或被拒绝时，同一个周期任务给租户管理员发站内信（`custom_image.build_failed`，每个构建一次）。Runtime 版本 `:publish` 时，为所有 `auto_rebuild` 且已发布的自定义镜像在平台设置的每个架构上排队构建（已有成功或进行中构建的跳过；构建服务开启时）。

## 异步操作

- `POST /instances`、`:start`、`:stop`、`:hibernate`、`:wake`、`:restart`、`:keep-awake`、`:retry`、`:snapshot`、`:rebuild`、`DELETE /instances/{id}` 返回 `202` 与 `{instance, operation}`；`:undelete`、对休眠实例的 `:stop`、对运行中实例或 `hours=0` 的 `:keep-awake` 同步完成，操作状态直接为 `succeeded`。进度用 `GET /operations/{id}` 查询或订阅事件流（`pending → running → succeeded | failed`）。
- `:upgrade`（M5 V1）把实例换到已发布的 Runtime 版本（默认为平台默认版本），先写入 `pending_runtime_version_id`：运行中的实例以重启操作立即生效（`202`），休眠或停止的实例返回 `200`、没有操作，下次启动时生效。控制器在下发 Ensure 前把待生效版本写入 `runtime_version_id` 与镜像，Provider 发现镜像变化后重建容器、Pod 或单元，持久卷不变；待生效版本此时已被拉黑时保留原版本。
- **沙箱目标升级与自动重建（D-084）**：沙箱只在创建时确定镜像，之后启动只恢复它，`:upgrade` 写入的版本与镜像须重建沙箱后生效。
  - **追踪字段**：Ensure 成功后记录 `sandbox_image` / `sandbox_runtime_version_id`（重建/回收清除时清空）；与实例目标版本不同或存在待生效变更时返回 `sandbox.upgrade_pending: {apply, sandbox_runtime_version_id?}`；沙箱实例始终返回 `sandbox.upgrade_apply`（`on_rebuild` / `auto_rebuild`，取自租户策略 `sandbox_upgrade_apply`）。
  - **`on_rebuild`（默认）**：运行中实例 `:upgrade` 仅重启、仍跑原镜像，须由所有者再发起 `:rebuild`（`running`/`hibernated`/`stopped`/`failed` 均允许，`unavailable` 仅管理员；默认受保护重建，见 [spec-snapshots.md](spec-snapshots.md)）。
  - **`auto_rebuild`**：`:start`、`:wake`、`:restart` 与运行中实例 `:upgrade` 自动转为受保护 `rebuild`（先快照，`reason=sandbox_image_changed`；若同时命中 `platform_entry_migration=rebuild_on_next_wake` 则合并为一次重建）。若自定义镜像在目标版本无构建或无法安全重建，照常启动并发出 `sandbox_upgrade_rebuild_skipped`。系统发起的重启（发布计划、计划内重启、节点恢复）不改为重建。
- `:upgrade` 可以同时换镜像（自定义镜像 CI5）：`custom_image_id` 为镜像 ID 或 null（换回平台标准镜像），写入 `pending_image`；项目不允许成员选择时只有项目管理员与租户管理员能换到其他镜像。使用自定义镜像时（换镜像或保持当前镜像），镜像已发布修订在目标版本与实例架构上必须有成功的构建，否则 `409 IMAGE_NOT_READY`（`details.build_status`）。控制器下发 Ensure 前（`lifecycle.ApplyPending`）合并待生效的版本与镜像：自定义镜像解析为"已发布修订 × 目标版本 × 架构"的最近成功构建，写入 `image`、`custom_image_id`、`custom_image_build_id`；还没有可用构建时（例如构建被回收）保留当前版本与镜像，待生效标记不清除。镜像发布新修订时，使用该镜像的实例（镜像验证实例除外）被记上 `pending_image`，按发布生效策略切换（支持 `on_next_start` 下次启动与 `when_idle` 空闲自动重启：后者由后台清扫任务对运行中且未固定的实例在空闲 30 分钟后重启生效）。归档实例恢复时同样重新解析。指定版本的 `:rebuild` 对自定义镜像实例同样要求该版本上有构建。
- 同一实例同时只有一个进行中的操作（`operations` 的部分唯一索引）；冲突返回 `OPERATION_IN_PROGRESS`。
- **幂等键（24 小时 `Idempotency-Key`）**：
  - **豁免操作**：返回一次性凭据/密钥的 `credentialResponseOperations`（创建租户、`:connect`、Gateway 票据、节点注册令牌、桌面原生授权、个人 API Token / 服务账号 Key / 模型虚拟 Key 创建与轮换、受控访问、MCP 连接、端口预览/IDE、未保存 Key 探测、策略干跑、Magpie 插件 OAuth）与实时只读探测 `transientProbeOperations`（各类探测、`POST /instances:delete-preview` 等）不缓存响应，每次按业务规则重新执行。
  - **指纹与防离线穷举**：其余认证写操作绑定 `(调用者, 租户, 方法, 路径, 请求体)`；通用写请求指纹用主密钥 `secrets.master_key` + `idempotency-fingerprint/v1` HKDF 派生的 HMAC-SHA256 保存（避免含密请求体被离线穷举；实例生命周期指纹仅覆盖非凭据字段）。不同请求或调用者角色快照变化复用同一键返回 `409`（`authorization_changed`）；崩溃残留的 `pending` 预约重试同样返回 `409`（24h 过期）。
  - **重放投影与环境 ID 安全**：10 个服务层管理幂等的实例接口（`Create`/`Start`/`Stop`/`Delete`/`Undelete`/`Retry`/`Hibernate`/`Wake`/`Restart`/`KeepAwake`）重放时实时重读当前实例并按当前发布闸门投影；其余通用 HTTP 幂等缓存重放经 `regateEnvironment` 将缓存中的 `instance` 统一改写为 `environment_id_status=confirming`、`environment_id_pending=true`，防止暴露过期 `applied`。
- 一次性凭据接口与实时探测接口不缓存响应；即使带相同 `Idempotency-Key` 也重新执行，仍按业务规则检查冲突，不能靠重试找回初始密码或已签发令牌。
- API 在同一事务中校验矩阵与配额、改变状态、写入 `operations` 并放入 River 队列；控制器通过 `Operation.phase`（如 `schedule → ensure → await_ensure → configure → await_ready`；停止/重启前增加 `drain_before_stop → stop → await_stop`）按阶段推进，事件流与 `GET /operations/{id}` 暴露阶段进度供客户端展示精细化状态：

| 操作 | 阶段 |
| --- | --- |
| 创建 / 重试 | 调度（`schedule`）→ 下发 EnsureInstance（`ensure` / `await_ensure`）→ 下发配置（`configure`，`PUT /v1/config`，含模型供应商）→ 等待 Runtime 就绪（`await_ready`） |
| 启动 / 唤醒 | 检查原节点容量（节点型目标）→ 下发 EnsureInstance → 下发配置 → 等待就绪（内存暂停型沙箱热唤醒保留 `t3` 热进程并自动解除排空，隧道断线支持 `SIGHUP` 重连） |
| 停止 / 休眠 / 删除 | 排空 Runtime（`POST /v1/drain`）→ 下发 StopInstance（普通停止使用 `lifecycle.stop_grace` 默认 60 秒；休眠优先采用实例生效生命周期策略的 `hibernate_grace_seconds`，默认 60 秒） |
| 重启 | 排空 Runtime → 下发 StopInstance → 下发 EnsureInstance → 下发配置 → 等待就绪（全程 `restarting`） |
| 清除 | 下发 DeleteInstance（删除容器与两个持久卷） |
| 快照 / 重建 | 见 `spec-snapshots.md`"快照与重建操作" |

控制器经执行目标的 Provider 下发（`arch-provider.md`）：表中的 EnsureInstance / StopInstance / DeleteInstance 对节点型目标（Docker、K8s）是隧道上的指令，对沙箱平台是平台 API 的创建 / 恢复、暂停与删除，结果都按尝试编号写回操作记录。

- **尝试编号围栏与专用队列**：
  - 每次指令携带 `operation_id = <操作 ID>.<命令序号>`，数据库触发器在 `operations.max_dispatched_attempt` 维护单调高水位并在 `operations.ensure_dispatched` 独立锁存是否下发过 `Ensure`；新版控制器按 `GREATEST(attempts, max_dispatched_attempt) + 1` 分配序号并用 `phase_attempts` 记当前阶段重试次数，杜绝滚动升级混部复用旧序号。
  - 新操作直入专用队列 `instance_operation_v2`（接管旧默认队列在途操作时同事务登记 `worker_version=2` 并交接；回滚排空可用 `lifecycle.drain_v2_only=true`，见 [dev-release.md](dev-release.md)）。
  - **重试与终态**：只接受当前等待阶段的对应回报；普通阶段最多 3 次指数退避，超限转 `failed`（见 [spec-api-errors.md](spec-api-errors.md)）。`HOST_FIREWALL_UNHEALTHY` 不消耗普通重试，保持等待并在收到停止/休眠意图时优先停机；`purge` 与撤回已下发启动的停止阶段不会因暂时不可达放弃。
- 排空（M3 R6，D-044）：停止类操作的第一个阶段 `drain_before_stop` 经 Runtime Agent 让 T3 拒绝新的 run（发送消息与委派任务返回"实例正在停止"，带首条消息的新建线程在创建前被拒绝；排队的回合保留在 outbox 中，恢复后启动），并等待 outbox 中正在执行与已到期的副作用完成（T3 侧最多 20 秒，控制器调用上限 35 秒）。进行中的回合不等待，SIGTERM 后由 T3 的重启恢复处理。节点已报告容器停止或不存在（`actual_state` 为 `stopped` / `missing`，例如意外退出后的恢复重启）时跳过排空。排空是尽力而为：Runtime Agent 不可达、排空失败或超时只记 Warn，随后照常停止；待吊销的会话在其后的停止阶段处理。T3 的排空只在内存中，重启后清除；停止没有发生时 15 分钟后自动解除。
- 时限：等待节点创建并启动容器 `lifecycle.ensure_timeout`（默认 15 分钟，含拉取镜像），等待就绪 `lifecycle.ready_timeout`（默认 5 分钟）。

## 事件流（D-026）

- `GET /events/stream`（SSE）推送当前租户中调用者可见实例的变化：`scope=mine`（默认）只有自己的实例，`scope=tenant` 与实例列表的可见范围一致。事件类型 `instance.updated`（状态、期望状态、所有者、节点、失败原因、钉住、保持唤醒、删除期限、名称或环境 ID 采用状态变化时；带单实例每次持久写入递增的单调 `revision`、按发布闸门与切换水位过滤后的 `environment_id_status` / `environment_id_pending`，且 `node_id`、`keep_awake_until`、`delete_after` 等可空字段清除时保留显式 JSON `null` 供对象展开合并的客户端清空旧值）与 `operation.updated`（操作创建、阶段或状态变化时），`data` 为摘要 JSON。实例所有权转移时，触发器同时向原所有者发送定向目录失效通知（`directory.resync`，携带 `instance_id`）并记录 `previous_owner_id`：转移后该订阅失去该实例可见性时（例如 `scope=mine` 的原所有者订阅），无论保持在线还是断线后带 `Last-Event-ID` 续传都会收到 `resync`（仅剪裁被转出实例的事件，保留同项目其余自有实例的完整事件序列）；转移后对该订阅仍具有可见性时（例如原所有者以 `scope=tenant` 订阅且作为租户管理员或该项目管理员仍能看到该实例），则接收带新 `owner_id` 的所有者更新事件 `instance.updated`。发布闸门在 `pending` 与 `complete` 之间切换时推进同步水位并通知在线事件流（同时扫描积压、待发队列与已缓冲在实时通道中的通知）丢弃切换前旧数据后推送 `resync`；单连接待发可见队列上限为 1000 条（无关租户或不可见通知当场丢弃，超限时收口为 `resync`）；携带切换前 `Last-Event-ID` 重连的客户端同样先收到 `resync` 再补发切换后的有界可见事件，实例历史接口也将切换水位之前的旧 `applied` 事件收口为 `confirming`。
- **`instance.warning` 实例告警（M6 A2）**：实例照常启动但有需关注事项时由控制面写入（`lifecycle.EmitInstanceWarning`），`data` 统一含 `{code, instance_id, agent?, protocol?, reason?, version?, message?}`，不含密钥与会话内容：

  | `code` | 触发场景与常见 `reason` | 持久字段 / 清除时机与参考 |
  | --- | --- | --- |
  | `acp_agent_unavailable` / `acp_install_failed` | 租户启用 ACP Agent 未下发（`no_version` / `model_provider_missing` / `not_configured`）或实例内安装失败 | 随配置事件发出；见 [arch-platform.md](arch-platform.md) |
  | `agent_package_unavailable` | 开启 Agent 制品通道但回退镜像 CLI（`no_version` / `incompatible` / `not_fetched` / `not_installed`；无任何发布版本且无固定版本时不发） | 随配置事件发出；见 [arch-platform.md](arch-platform.md) |
  | `custom_image_unavailable` | 自定义镜像在目标版本/架构下无可用构建（CI5） | 见上文「拉黑版本的修复」 |
  | `no_model_route` | 开启模型网关策略后某 Agent 协议无可用路由组（`no_route_group` / `gateway_unavailable`） | 提示管理员发布路由组；见 [arch-model-gateway.md](arch-model-gateway.md) |
  | `model_restart_required` | 模型网关变更、兼容旧单连接模型供应商运行时变更或 `instance_model_gateway` 模式切换需重启实例（`model_gateway_restart_changes=warn`，或 `idle_restart` 触发 24h 限制 `reason=restart_limit`；D-151 §9.7） | 记于 `Instance.model_restart_required_at`（只读暴露于 OpenAPI），实例重新进入 `running` 清空；客户端环境行展示「模型配置重启后生效」与一键重启 |
  | `mcp_gateway_unsupported` / `capability_restart_required` | 旧 Runtime 不支持 Gateway 代理 MCP 或能力环境变量变更需重启清理旧凭据（D-126） | 记于 `mcp_gateway_unsupported_servers` / `capability_restart_required_at` |
  | `egress_policy_fallback` / `egress_policy_unenforced` | 沙箱 `egress=platform` 出站策略收紧失败（带 `reason`、`target_id`） | 同步保存于实例 `egress_warning`，策略重新下发成功时清除；见 [arch-egress.md](arch-egress.md) |
  | `platform_session_limit` / `platform_session_restart_soon` | 沙箱单次会话上限强制重启或临近上限提前提醒（M7-5） | 见下文「沙箱单次运行上限前的计划内重启」 |
  | `platform_entry_rebuild_skipped` / `sandbox_upgrade_rebuild_skipped` | 满足自动重建条件但本次无法安全重建、照常启动 | 随启动事件发出 |
  | `rebuild_from_earlier_snapshot` / `rebuild_data_not_protected` | 重建数据保护：从更早快照恢复到新卷（原卷保留），或拒绝重建（含 `reason=confirmation_required`）（D-079） | 同步保存于实例 `rebuild_warning`，发起新重建或重建成功时清除；见 [spec-snapshots.md](spec-snapshots.md) |
- 事件由数据库触发器在实例与操作变化时写入 `instance_events` 并在提交时 `pg_notify('og_events')`，控制面经 LISTEN 分发；只有提交的变化才会推送，任何代码路径都不会漏发。
- 事件 `id` 单调递增；断线后用 `Last-Event-ID`（或 `last_event_id`）续传。保留 24 小时；续传位置已被清理、可见积压超过 1000 条、权限或所有权变化或发布闸门切换时先发送 `resync`，客户端应重新拉取实例列表，并对当前展示告警的实例按游标重载事件历史（`GET /instances/{instance}/events`）直至恢复当前运行边界（返回 `404`/`403` 时清除该实例已缓存告警）。空闲时每 15 秒发送心跳注释。
- 订阅者处理过慢或与数据库的监听连接中断时，服务端结束该连接，客户端重连续传。
- 访问权随时生效：成员关系、项目成员、用户状态或租户状态变化时，触发器在同一频道发送 `access.changed`（不推送给客户端，迁移 00022）；事件流收到涉及自己的通知或每 15 秒心跳时重新计算可见范围——变化时先推送 `resync`，失去访问权（停用、移出租户、租户停用）时结束连接。自己的实例要求仍是该项目成员，与实例访问规则一致。

## 生命周期策略（D-029 / D-100）

- 平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例，按字段合并（`/lifecycle-policies/{level}/{scope_id}` 读写，`/lifecycle-policies:effective` 预览最终值与来源）。平台默认：存活时间 120 分钟（0 表示不自动休眠，否则 10 分钟 – 30 天）、成员可调整、保持唤醒上限 49 小时、成员不能钉住、**删除宽限 `0` 小时**（默认直接彻底删除，租户可配置 `1–720` 小时保留软删除宽限期，D-100）、休眠优雅停止时间 `60` 秒（已生效，见 `spec-lifecycle-policy.md`）、长期未用回收与定时快照均已生效。
- 租户管理员可在租户、项目、执行目标、实例规格层设置任意合法值；项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，且不超过租户的生效值；实例层只能设置存活时间，不超过上级生效值并需要上级允许成员调整。
- 策略立即作用于：保持唤醒上限、成员钉住、删除宽限期（删除时按实例的生效值计算是否立即清除或设置 `delete_after`）、休眠优雅停止时间、空闲休眠存活时间、长期未用回收与定时快照。

## 活跃度（D-030）

- 访问：经 Gateway 的非被动业务 HTTP 请求（如外部 MCP、主动写操作）更新 `last_active_at`（同一实例 30 秒内只记一次），实例详情返回该字段。空转 WebSocket（建连、每 30 秒重鉴权、断开）以及客户端后台自动建连/发现/只读历史同步请求（`/.well-known/*`、`/api/auth/session`、`/api/auth/browser-session`、`/api/auth/websocket-ticket*`、`/oauth/token`、`/api/preview/tunnel`、`/api/project-favicon`、`GET /api/orchestration/shell`、`GET /api/orchestration/threads/*`、`GET /api/projects`、`HEAD`/`OPTIONS`）**不再前移 `last_active_at`**（`streamMonitor` 仍按 30 秒做安全重鉴权与吊销，但不再续活）；实例内真实会话/任务结束时间（`last_work_ended_at`）由空闲检查与手动休眠前排空回写至 `last_active_at`。因此客户端常开但无活跃会话（无进行中/排队回合、后台任务、Workflow、定时任务、活跃终端、打开的 IDE）时，实例会在超过空闲超时后正常自动休眠。
- 实例内：Runtime Agent 的 `GET /v1/activity`（只对平台证书开放）优先通过 T3 平台专用只读接口 `GET /api/opengent/activity` 并结合 `/proc` 终端/孤儿进程检测与 IDE 转发端口连接数，返回进行中回合、排队回合、后台/子代理任务、outbox 副作用、运行中 Workflow、运行中定时任务、待处理权限确认时间（含最早与最新）、终端活跃进程数、IDE 连接数、最早下次定时唤醒时间及最近任务结束时间 `last_work_ended_at`；任一读取失败时 `known=false`，按活跃处理。
## 空闲休眠

- 控制面每分钟（`lifecycle.idle_check_interval`，由 River 选主的节点执行）检查一次 `data_class = 'durable'` 的运行中持久实例（跳过 `ephemeral` 实例）。空闲起点是最近一次访问、转为运行、保持唤醒截止三者中最晚者；超过生效的存活时间（`idle_timeout_minutes`，0 为不自动休眠）后查询实例内活跃度：
  - 有任一在途任务（进行中/排队回合、后台/子代理任务、outbox 副作用、运行中 Workflow/定时任务、活跃终端/孤儿进程、打开的 IDE）、距 `last_work_ended_at` 不足完整空闲时长、15 分钟内有定时唤醒，或读取不到实例内状态：仍算活跃，前移 `last_active_at` 并重新计时；
  - 有待处理的权限确认（取最新一条待审批时间）且未超过策略的 `pending_approval_hold_minutes`（默认 0，不阻止）：仍算活跃；
  - 否则先经 `POST /v1/drain-if-idle` 条件排空并持久化持有者，再发起休眠（系统操作，审计 `hibernateInstance`，参数 `reason=idle`），停机前再次复核空闲与排空收敛，若期间出现新任务则回退 `hibernating → running` 并解除排空门闸。
- 修改生命周期策略（设置或删除任一层）时，受影响的运行中实例从修改时刻重新计算空闲时长。
- `GET /lifecycle-policies:effective?instance_id=` 返回预计休眠时间 `hibernate_at`（实例内活跃会推迟）。

## 沙箱单次运行上限前的计划内重启（M7-5）

E2B 云（Pro，部署配置 `sandbox.e2b_session_cap`，默认 24 小时）与 Vercel（24 小时）的一次运行（会话）有硬上限，到上限时平台暂停或停止沙箱。E2B 的上限按目标计算（`sandbox.RunLimiter`）：目标选项 `session_cap` 优先，未填写时 `hosting=saas` 为部署配置、自托管（E2B Embed、CubeSandbox）为不限；不限的目标不报告会话上限，不做计划内重启（`ops-sandbox-target.md`"E2B"）。驱动实现 `sandbox.SessionLimiter` 且目标有上限时：

- 控制面每分钟（River 周期任务 `sandbox_session_sweep`）读取运行中实例当前会话的上限，记录在实例上（`session_deadline` / `session_checked_at`，每次运行后重新读取，之后每 15 分钟核对）。实例响应给出 `session_deadline`、`planned_restart_at` 与 `forced_restart_at`（= `session_deadline` − `session_force_margin`，最迟强制重启的时间；三者同时给出，只对运行中、记录属于当前这次运行的实例）。
- 判定（`domain.DecideSessionRestart`）：从 `planned_restart_at`（上限前 `sandbox.session_restart_window`，默认 30 分钟，按实例错开最多 `session_restart_jitter`，默认 10 分钟）起，最近 `session_idle_quiet`（默认 10 分钟）没有访问或刚结束的任务、实例内无在途回合/排队回合/后台任务/Workflow/定时任务/活跃终端/IDE 连接/待处理权限确认且 15 分钟内无即将触发的定时唤醒（活跃度读不到按活跃）时，先经条件排空锁定空闲态再发起系统重启（`restart`，停机前复核若出现新任务则以 `IDLE_RESTART_DEFERRED` 回退 `running`）；到上限前 `session_force_margin`（默认 5 分钟）仍不空闲、或上限已过，强制重启（云沙箱硬限不可避免）。
- 重启与其他重启相同：排空 T3 → 停止 → 启动（E2B 暂停 + 恢复，进程保留；Vercel 停止快照 + 冷启动，进程重启），不创建新数据，持久数据保留。实例已有进行中的变更类操作时本轮不发起（下一分钟再判断）。同一目标上正在重启的实例达到 `session_max_restarts`（默认 5）时，空闲重启推迟到下一轮；强制重启不受限。
- 每次发起写审计 `restartInstance`（`actor_id=sandbox-session`，`reason=platform_session_limit`，`mode=idle|forced`）。强制重启另发实例警告 `platform_session_limit`（`data.session_deadline`、`operation_id`、`target_id`）并给所有者发站内通知（`instance.platform_session_limit`）；平台设置 `session_restart_notify_tenant_admins`（默认关闭，D-084）打开后同时通知租户管理员。空闲重启只写审计。
- 提前提醒（平台设置 `session_restart_warning_minutes`，默认 0 = 不提醒，最大 240）：实例在 [`forced_restart_at` − N 分钟, `forced_restart_at`) 内（周期任务看到时）仍未重启，提醒所有者一次——实例警告 `platform_session_restart_soon`（`data.forced_restart_at`、`session_deadline`、`target_id`）、站内通知、审计 `warnInstanceRestart`。每次运行最多一次（`agent_instances.session_warned_at`，早于本次运行的记录不算）；N 超过重启窗口时从窗口起提醒，提醒后实例仍可能在空闲时提前重启。

### 唤醒耗时估计

处于 `hibernated` 或 `waking`、已放置在目标上的实例，响应可带只读整数 `wake_estimate_seconds`（秒）：同一目标、同一唤醒方式最近 5 次合格唤醒的耗时（`finished_at - created_at`，微秒精度）中位数，向上取整到秒；样本少于 3 条时省略。

- 唤醒方式：节点型目标（Docker、K8s / K3s、SSH）休眠即停止，记为 `cold`；沙箱目标按驱动能力，休眠为停止的记 `cold`、为平台暂停的记 `warm`。沙箱驱动未注册时不能确认方式，既不记录样本也不给估计（`sandbox.wake` 的展示规则不变）。
- 合格样本：成功的 `wake` 操作，创建时记录了所在目标（`operations.target_id`，本版本创建），完成时与该目标相同，且从未等待过容量（`operations.capacity_waited`：由数据库触发器 `og_operation_capacity_waited` 在 `waiting_reason` 被写为非空时置位，之后不复位，因此滚动升级期间旧版本 worker 写入的等待也会被记录）。迁移前的历史操作与上一版本创建的唤醒不作为样本。
- 估计只作参考，客户端显示为“约 N 秒”，不做倒计时。

### 沙箱目标的唤醒方式

位于沙箱目标（`type=sandbox`）上的实例，响应带 `sandbox: {wake, upgrade_apply, upgrade_pending?}`（任何状态；其他目标上的实例省略整个对象；`upgrade_apply` / `upgrade_pending` 见上文"升级"中的沙箱目标）：目标驱动的能力（`sandbox.CapabilitiesFor`）休眠为停止（`hibernate=stop`，Daytona、Vercel）时为 `cold`——唤醒是冷启动，文件保留，运行中的进程与终端重启；休眠为暂停时为 `warm`（`domain.SandboxWake`）。只依据能力计算，不带目标的其他配置：目标后来只指定给其他项目、成员读不到 `GET /targets/{id}` 时，实例的所有者仍能看到。平台资源池的目标只能是 Docker / K8s，因此资源池上的实例不带 `sandbox`。成员客户端可据此标注冷启动，不必依赖 `GET /targets` 中成员可见的目标能力。

## 访问唤醒（D-141）

- 所有者访问端口预览、外部 MCP API Token 入口或调用 `:connect`（默认 `wake=true`）时，休眠的实例被唤醒（审计 `wakeInstance`，`reason=access`），响应 `503 INSTANCE_WAKING`；普通实例 Gateway 被动访问与 `:connect?wake=false` **不触发唤醒**（D-141，避免侧边栏轮询、健康探测与失联重连意外拉起休眠实例），响应 `409 INSTANCE_UNAVAILABLE`（`details.state=hibernated`）；未通过平台层鉴权的请求不会触发唤醒。唤醒在行锁内发起，并发访问只产生一个唤醒操作。
- 唤醒与 `:wake` 一样检查项目状态、实例所在节点是否正在排空与运行配额，被拒绝时返回 `409 INSTANCE_WAKE_FAILED`（实例保持休眠）；唤醒操作失败后实例为 `failed`，之后的访问与 `:connect` 返回 `INSTANCE_WAKE_FAILED` 与失败原因，可用 `:retry` 恢复。
- Gateway 不运行控制器，只在事务中放入唤醒操作，由控制面执行；客户端可订阅事件流获取进度。

## 保持唤醒与钉住

- `:keep-awake`（`hours` 0 至生效策略的上限，最多 49，0 取消）：记录 `keep_awake_until`，截止前不因空闲而休眠。仅 `hours>0` 时对休眠实例同时唤醒，返回唤醒操作并检查运行配额；`hours=0` 只清除时间，不触发唤醒。所有者与管理员可以操作。
- `:pin` / `:unpin`：同步修改 `pinned`（豁免长期未用回收，P1），任何状态（已清除除外）都可以操作；项目管理员、租户管理员可以操作，生效策略 `member_pin_allowed` 为真时所有者也可以。

## 调度

- **首次调度候选筛选**：候选机器 = 项目可用机器（租户共享 + 指定给该项目），未放置实例首次调度按规格当前 `allowed_target_types` 过滤（规格已被删则报 `INSTANCE_CLASS_DELETED`）。候选节点须 Ready（2 分钟内心跳）、防火墙健康、未封锁、未排空、支持规格与机器最低沙箱等级中的较强者，且剩余 CPU/内存足够（已分配 = 占用计算资源的实例之和 + 节点上报外部占用 `external`）。
- **节点打分与 K8s 单节点校验**：符合条件的自有节点优先选剩余内存最多者。K8s / K3s 集群在成员节点快照完整（`nodes_truncated=false`）时，额外要求至少一个满足架构的就绪成员节点剩余量（`allocatable - requested`）能同时放下规格 CPU 与内存，避免零散余量之和虚高导致 Pod 无法调度；快照被截断时退回集群总量并交由 K8s 调度器决定；模式 B 凭据不健康时不参与调度。
- **沙箱回退与已放置固定**：自有机器均无容量时才调度到沙箱平台目标（PRD §8.8.1，负载比例 `running / max_concurrency` 最低优先，要求 gVisor 及以上的规格暂不调度到沙箱）。已放置实例的 `:start` / `:wake` / `:retry` 固定回原节点或原目标，不受规格后续改型或删除影响（K8s 已放置实例 `:retry` 跳过单成员节点筛选，交由 K8s 调度器与调度超时处理），不自动迁移本地持久卷（换节点须重建）。

容量等待（D-115）：

- 创建、重试、启动、唤醒找不到容量时不立即失败：操作保持进行中，记录 `waiting_reason=NO_CAPACITY`、`waiting_message` 与 `waiting_since`，最多每 5 秒重新放置一次；期间其他实例停止、休眠、删除或机器接入后即可继续。从进入调度阶段起超过 `lifecycle.schedule_timeout`（默认 10 分钟，必须小于 `lifecycle.ensure_timeout`）仍没有容量时以 `NO_CAPACITY` 失败。
- 启动与唤醒回到原节点或原沙箱目标：节点型目标检查原节点的剩余容量（排除仍在 `schedule` 阶段等待容量的操作后），沙箱目标检查所在目标的并发上限 `max_concurrency`；原节点离线、凭据不健康或运行时不满足时照常下发，由执行目标回报结果；封锁不阻止原节点上的实例启动。平台资源池机器撤销对租户的分配后，休眠或停止的实例不能再在该机器上启动、唤醒或重试（返回 `INVALID_STATE` / `INSTANCE_WAKE_FAILED`，保持当前状态以便通过重建迁移）。
- K8s / K3s 中控制面已放下、但 Pod 不能被调度时（集群资源被其他负载占用、节点亲和或 RuntimeClass 不满足），执行目标在实际状态中报告等待调度，操作显示 `waiting_reason=UNSCHEDULABLE` 与调度器的说明；超过调度等待时间（模式 A 为 Operator 的 `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT` / Chart `scheduleTimeout`，模式 B 为 `lifecycle.schedule_timeout`，默认都是 10 分钟）后执行目标撤回 Pod（保留 PVC），确认撤回完成后操作以 `NO_CAPACITY` 失败、不再重试启动（若撤回尚未确认则由控制面转入停止阶段持续重试撤回直至确认停止，再以 `NO_CAPACITY` 结束）。
- 取消：`POST /operations/{operation}:cancel`（访问校验与实例的其他操作相同，跨租户或看不到实例返回 `404`），只能取消正在等待容量的创建、重试、启动、唤醒，其他操作返回 `409 INVALID_STATE`（有实例访问权限的 `409` 失败审计同样记录 `instance_id`）；重复取消返回同一操作并照常审计。请求写入 `cancel_requested_at`，控制器在下一轮按固定锁序加锁重读实例与操作后执行：还没有下发启动时直接结束；Pod 正在等待调度时先撤回这次启动（经停止阶段）再结束。操作以 `error_code=CANCELLED` 失败，实例回到操作前的状态：创建与重试为 `failed`（`status_reason=CANCELLED`），启动为 `stopped`，唤醒为 `hibernated`（若等待期间管理操作已将 `desired_state` 设为 `stopped`，则直接收敛到 `stopped`）。已离开等待阶段或已收到启动回报的操作不再取消，照常完成。节点上仍有未清除实例时不能移除节点。同一租户的调度串行进行。

## 删除与清除（D-100）

- **默认删除（生效策略 `deletion_grace_hours = 0`，平台默认）**：立即停止计算资源并直接进入 `deleting` 执行单步清除（`purge`），删除容器与持久卷并释放配额，完成后转为 `purged`（不再出现在列表与详情中，操作记录仍可查询）；卡住的 `deleting` 实例由补偿任务自动重试。**存在未完成恢复保护的实例**仍保持只停机不立即销毁卷的保护。
- **宽限期软删除（租户/项目等策略显式配置 `deletion_grace_hours > 0`，最长 720 小时）**：立即释放计算资源（停止容器），实例进入 `delete_pending`，`delete_after` 为生效策略的删除宽限期之后；宽限期内可调用 `:undelete` 撤销（恢复为 `stopped`），到期后由 River 任务转为 `deleting` 并清除至 `purged`。
- **立即删除（`DELETE ?force=true`，仅管理员）**：忽略 `deletion_grace_hours`，立即释放计算资源并清除；已在 `delete_pending` 的实例直接开始清除。
- **批量删除影响预览（`POST /instances:delete-preview`，`previewDeleteInstances`）**：接受最多 100 个实例 ID 与 `force` 标志，逐项按权限、状态机、生效 `deletion_grace_hours` 与 D-068 恢复保护（`recovery_snapshot_id`）实时分类为 `immediate_purge`、`grace_period`、`recovery_protected`、`recovery_blocked` 或 `ineligible` 并返回汇总计数，供 Admin Web 批量删除确认框展示服务端准确影响（只读、不写库、不进幂等缓存；跨租户或无权可见的实例 ID 静默忽略，不暴露存在性）。

## 归档、恢复与转移（M4）

- 回收（`reclaim` 操作，系统发起见 `spec-lifecycle-policy.md`"长期未用回收"；管理员 `:archive` 立即发起，必须填写原因，总是快照）：实例转 `reclaiming`，有回收快照时先打包（与快照相同：不在运行的实例先启动容器），再删除计算资源与卷，实例转 `archived`（`archive_expires_at` 为保留期截止）；不快照时删除后转 `purged`；快照失败时回到回收前的状态，操作失败；删除阶段失败时转 `failed`（D-064 增加的状态边）。实例已没有运行位置（例如节点已移除）时：要快照的回收按快照失败处理，不快照的回收直接完成。`archived` 不计入实例数配额，回收快照计入存储配额。
- 恢复（`:restore`，所有者、项目管理员、租户管理员；可选 `target_id`）：配额按新建校验，`restore` 操作重新调度、创建并从回收快照恢复（`archived → provisioning → running`）；开始后不再适用保留期，回收快照保留为普通快照，恢复失败时实例转 `failed`，可以经 `:rebuild` 再次恢复。
- 清除：回收检查清除保留期已过的归档（系统审计 `purgeInstance`），并删除其回收快照（对象存储暂时不可用时快照保留为 `deleting`，下次重试）；删除 `archived` 的实例直接转 `purged`，回收快照同样由回收检查删除。
- 转移所有权（`:transfer`，只有租户管理员；只允许 `stopped`、`hibernated`、`failed`、`archived`）：新所有者必须是该项目的成员且账号未停用；管理员不可将他人实例转给自己（`PERMISSION_DENIED`，`details.reason=self_transfer_forbidden`），也不可在原所有者仍为该项目活跃成员时强行转移（需先将原所有者移出项目或停用其租户成员身份，否则 `PERMISSION_DENIED`，`details.reason=active_owner_transfer_forbidden`；临时排查须走 Break-glass）。转移生效后原所有者立即失去访问，实例的 T3 会话在下次启动前清除（与移出项目相同的吊销标记），原所有者的个人密钥绑定解除，实例的快照随实例转移；新所有者在项目中已有同名实例时 `CONFLICT`。
- 吊销会话（`:revoke-sessions`，所有者、项目管理员、租户管理员；任何未清除的状态）：不是生命周期操作，不占用操作锁、不产生 Operation。先记下与移出项目相同的吊销标记（`session_revoke_version`），实例 `running` 时再经 Runtime Agent 立即吊销全部 T3 会话并清除本次及之前的标记（`status=revoked`）；其他状态在下一次停止或启动配置 T3 之前吊销（`status=pending`）。运行中但 Runtime Agent 不可达时返回 `INSTANCE_UNAVAILABLE`，标记保留。审计 `revokeInstanceSessions`（失败也记）。
- 历史：`GET /operations` 按创建时间倒序列出当前租户的操作记录（租户管理员看全部，项目管理员看所管理项目，可按 `status`、`project_id`、`actor_type` 筛选，带实例名称）；`GET /instances/{id}/operations` 列出单个实例的全部操作（含系统发起的空闲休眠、回收、恢复等，带 `actor_type` / `requested_by`）；`GET /instances/{id}/events` 读取保留期（24 小时）内的实例事件（与事件流相同，可按类型筛选）。单实例接口的可见范围与实例详情相同。

## 实例规格

规格由租户定义（`/instance-classes`，租户管理员维护）：CPU、内存、磁盘、沙箱等级、允许的目标类型、可用项目（空表示全部）、是否默认。创建实例时未指定规格则使用租户默认规格（默认规格必须对全部项目可用，不能删除）；实例记录创建时的资源与沙箱等级（规格与租户最低沙箱等级中较强者），之后修改或删除规格、调整租户最低等级都不影响已有实例。已有租户第一次读取规格时补齐 `small-1c2g`、`standard-2c4g`（默认）、`large-4c8g`。

## 配额

三级同时生效，任一级超限即拒绝；各级使用同一组配额键：`instances`（实例总数）、`running_instances`（同时运行数）、`cpu_cores`、`memory_gib`、`storage_gib`（运行中实例的规格资源合计；存储按全部计入总数的实例卷加上快照密文大小合计，见 `spec-snapshots.md`）。未设置的键表示不限制。

| 级别 | 来源 | 管理接口 |
| --- | --- | --- |
| 租户 | 套餐默认值叠加租户覆盖 | 租户管理（超级管理员） |
| 项目 | 项目覆盖 | `GET/PUT /projects/{project}/quota`（项目成员可读，租户管理员可写） |
| 成员 | 套餐的成员默认值（`member_instances` 默认 3、`member_running_instances` 默认 2）叠加租户管理员设置的成员默认值，再叠加单个成员的覆盖；按租户统计 | `GET /quotas`、`PUT /quotas/member-defaults`；`GET/PUT /tenants/{tenant}/members/{user}/quota`（成员本人可读） |

`PUT` 以整体替换方式写入该级覆盖（缺省的键回落到上一层）。创建检查全部配额，启动与重试只检查运行相关的配额。计入运行的状态：占用或即将占用计算资源的过渡状态与 `running`（`hibernated` 不计入，因此唤醒要检查运行配额）；计入总数：除 `purged`、`deleting`、`archived` 外的全部状态。超限返回 `QUOTA_EXCEEDED`，`details` 给出 `scope`、`quota`、`limit`。

## 策略触发的停止

以下事件在同一事务中把相关实例的期望状态置为 `stopped`：运行中或休眠的实例立即开始停止；过渡中的实例在当前操作完成后由控制器补做停止。

| 事件 | 范围 |
| --- | --- |
| 停用租户 | 租户内全部实例；恢复后保持 `stopped` |
| 归档项目 | 项目内全部实例；归档项目内不能新建或启动实例 |
| 移出项目成员 | 该成员在该项目中的实例；该成员不能再看到或操作这些实例，管理员可以 |
| 停用租户成员 | 该成员在租户内的全部实例 |

项目内仍有实例（`purged` 除外）时不能删除项目（`INVALID_STATE`）。
