# 实例状态机与生命周期操作

> 状态：有效
> 最后核对：2026-12-11（删除实例在 `deletion_grace_hours = 0`（平台默认）或 `force=true` 时直接进入 `deleting` 执行单步 `purge` 并补偿重试卡住的 `deleting` 实例；内存暂停型沙箱热唤醒保留 `t3` 热进程并自动解除排空，隧道断开支持 `SIGHUP` 踢重连与 `OpenStream` 会话结束即刻快败）。此前 2026-12-03（基线提交 89901416；补充环境 ID 字段与发布闸门、幂等重放收口、容量等待取消转换边与单调命令序号；新增租户操作记录列表 `GET /operations`）。此前 2026-12-01（唤醒耗时估计 `wake_estimate_seconds`，客户端融合方案 6.13 W2）。此前 2026-11-27（D-115：没有容量时等待 `lifecycle.schedule_timeout`（默认 10 分钟）再失败，启动 / 唤醒检查原节点剩余容量，等待中的操作可以取消；K8s / K3s 按单个节点判断能否放下，Docker 节点扣除非 OpenGent 容器的资源上限）。此前 2026-11-06（D-098：调度不再包含成员机器）。此前 2026-11-04（调度候选包含所有者自己的 SSH 机器与规格开关 `allow_member_ssh_targets`，D-092）。此前 2026-10-26（`when_idle` 的平台重启前读取实例内活跃度（第 329 项）；`idle_restart` 的重启上限与 `model_restart_required` 的 `reason=restart_limit`（第 327 项））。此前 2026-10-25（实例警告 `model_restart_required` 与租户策略 `model_gateway_restart_changes=idle_restart` 的系统重启（第 219、220 项），`agent_instances.model_restart_required_at`；同日实例警告 `agent_package_unavailable`，没有发布版本时不发出（确认事项 271）；同日实例的 `:revoke-sessions`、操作记录与事件列表；同日 Idempotency-Key 请求指纹改为主密钥派生密钥的 HMAC-SHA256（确认事项 200）；基线提交 03bd57ec；M4 计划收尾：已实现的流转补上升级、回收、恢复与转移，回收在实例没有运行位置时的处理与删除阶段失败）。此前 2026-10-24（实例上保存的 `rebuild_warning`：被拒绝的重建（`rebuild_data_not_protected`）的原因与可恢复快照，发起新的重建或重建成功时清除（t3code#57）；同日实例响应的 `sandbox.upgrade_apply`：沙箱实例上 `:upgrade` 的生效方式，没有待生效变更时也给出（t3code#56）；同日沙箱实例的管理开关（D-084，确认事项 117、137、145）：租户策略 `sandbox_upgrade_apply` 与 `auto_rebuild` 的受保护重建、实例的 `sandbox.upgrade_pending`、警告 `sandbox_upgrade_rebuild_skipped` / `platform_session_restart_soon`、强制重启的通知范围、实例上保存的 `egress_warning`；同日`rebuild_data_not_protected` 的 `reason=confirmation_required`；同日E2B 的会话上限按目标：E2B 云默认 `sandbox.e2b_session_cap`，自托管默认不限，目标选项 `session_cap` 覆盖；同日沙箱目标对成员的提示：实例响应的 `sandbox.wake`（`warm` / `cold`）与 `forced_restart_at`；同日 M7-5：沙箱单次运行上限前的计划内重启、实例的 `session_deadline` / `planned_restart_at`、警告 `platform_session_limit`；同日 `instance.warning` 的 `data.instance_id`；`custom_image_unavailable` 保存在实例的 `image_warning` 上）。此前 2026-10-23（自定义镜像 CI5：创建实例的镜像解析、`:upgrade` 换镜像与 `pending_image`、发布计划 `waiting_image`、拉黑回退标准镜像与 `custom_image_unavailable` 警告）。此前 2026-10-22（D-079：重建数据保护的实例警告与 DATA_NOT_PROTECTED；同日M6 L：`instance.warning` 的 `no_model_route`）。此前 2026-10-21（M6 A2：实例事件 instance.warning）
> 关联代码：server/internal/domain/instance.go、server/internal/lifecycle/、server/internal/pkg/envid/、server/internal/service/environment_id_rollout.go、server/internal/http/idempotency.go、server/internal/service/instance.go、server/internal/service/instance_history.go、server/internal/service/instance_offboarding.go、server/internal/service/instance_upgrade.go、server/internal/service/runtime_rollout.go、server/internal/service/runtime_rollout_notify.go、server/internal/domain/runtime_rollout.go、server/internal/service/reclaim.go、server/internal/store/migrations/00011_instances.sql、server/internal/store/migrations/00020_instance_keep_awake.sql、server/internal/store/migrations/00021_instance_events.sql、server/internal/store/migrations/00022_access_change_events.sql、server/internal/store/migrations/00023_lifecycle_policies.sql、server/internal/store/migrations/20261015111400_instance_drain_desired_state.sql、server/internal/store/migrations/20261202000000_operations_tenant_created_idx.sql、server/internal/store/migrations/20261202120000_lifecycle_and_environment_events.sql、server/internal/domain/lifecycle_policy.go、server/internal/service/idle.go、server/internal/service/event.go、server/internal/lifecycle/warning.go、server/internal/domain/quota.go、server/internal/service/quota.go、server/internal/store/queries/snapshots.sql、server/internal/lifecycle/rebuild_protection.go、server/internal/lifecycle/image.go、server/internal/service/instance_image.go、server/internal/domain/instance_image.go、server/internal/store/migrations/20261023210000_custom_image_instances.sql、server/internal/domain/sandbox_session.go、server/internal/service/sandbox_session.go、server/internal/store/migrations/20261024070000_instance_sandbox_session.sql、server/internal/domain/sandbox_wake.go、server/test/sandbox_session_restart_integration_test.go、server/internal/domain/sandbox_switches.go、server/internal/service/sandbox_switches.go、server/test/sandbox_instance_switches_integration_test.go、server/internal/store/migrations/20261024190000_instance_rebuild_warning.sql

本文描述已实现的实例状态、状态 × 操作矩阵与异步操作语义。需求来源为 PRD §5.2、§5.2.1、§6.4；实现决策见 D-021、D-023。

## 状态

对外 API 与数据库使用小写下划线形式：`pending`、`provisioning`、`starting`、`running`、`hibernating`、`hibernated`、`waking`、`restarting`、`stopping`、`stopped`、`reclaiming`、`archived`、`purged`、`failed`、`unavailable`、`snapshotting`、`rebuilding`、`delete_pending`、`deleting`。

- **过渡状态**：`pending`、`provisioning`、`starting`、`waking`、`restarting`、`hibernating`、`stopping`、`snapshotting`、`rebuilding`、`reclaiming`、`deleting`。期间的变更类操作返回 `OPERATION_IN_PROGRESS`。
- **已实现的流转**：创建（`pending → provisioning → starting → running`）、启动（`stopped → starting → running`）、停止（`running → stopping → stopped`；休眠的实例直接 `hibernated → stopped`，同步完成）、休眠（`running → hibernating → hibernated`）、唤醒（`hibernated → waking → running`）、重启（`running → restarting → running`）、删除（`deletion_grace_hours == 0` 或 `force=true` 时直接 `→ deleting → purged`；`deletion_grace_hours > 0` 时 `→ delete_pending`，宽限期后 `deleting → purged`；对已 `stopped` 实例软删除同步进入 `delete_pending`）、撤销删除（`delete_pending → stopped`）、重试（`failed → pending`）、快照（→ `snapshotting` → 回到原状态）、重建（→ `rebuilding` → `starting` → `running`，见 `spec-snapshots.md`"快照与重建操作"）、升级（运行中的实例以重启操作生效，见下文"异步操作"）、回收（`hibernated` / `stopped` → `reclaiming` → `archived` 或 `purged`）、恢复（`archived → provisioning → running`）、转移所有权（状态不变），见下文"归档、恢复与转移"。`unavailable` 在后续阶段沿用同一控制器。
- **期望状态**：`desired_state` 取 `running`、`hibernated` 或 `stopped`。启动与唤醒写入 `running`，停止及策略停止写入 `stopped`；节点排空仅将原本期望 `running` 的实例改为 `hibernated`，使正在执行其他操作的实例在当前操作完成后继续休眠；已有 `stopped` 意图保持不变，防止覆盖停用租户等停止要求。排空期间，该节点上已放置实例的启动、显式唤醒（`:wake` 与 `hours>0` 的 `:keep-awake`）和重试返回 `409 INVALID_STATE`（`details.node_status=draining`），访问触发的唤醒（经 Gateway 访问或 `:connect`）返回 `409 INSTANCE_WAKE_FAILED`（`details.reason=INVALID_STATE`），解除排空并取消封锁后恢复；仅封锁（`cordoned=true`、`draining=false`）不影响已放置实例的启动与唤醒，但已放置节点实例的 `:retry` 仍要求原节点未封锁（封锁期间等待容量直至超时以 `NO_CAPACITY` 失败）。
- 状态图以 PRD §5.2 为准，另加失败边：`provisioning → failed`（拉镜像、建卷失败）、`stopping → failed`（节点失联导致停止失败）（D-021）；`hibernating → failed`、`waking → failed`、`restarting → failed`（D-025）。常规流转边见 `domain.instanceTransitions`；容量等待取消专用的回退边（`pending/provisioning → failed`、`starting → stopped`、`waking → hibernated | stopped`，仅限成功取消等待容量的创建/重试/启动/唤醒操作）由 `domain.CanTransitionOnCancel` 单独定义，两者均由单元测试逐条核对。
- **环境身份与采用状态（D-118）**：所有返回 `Instance` 的读、写与动作响应都带由实例 ID 派生的 `environment_id`（UUIDv5）、配置了 `gateway.env_domain` 时的 `environment_url`，以及 `environment_id_status`（`confirming` / `applied` / `outdated`）与 `environment_id_pending`（`status != applied`）。实例每次进入 `running` 在同一事务中把采用状态重置为 `confirming` 并更换运行标识；描述符确认后更新为 `applied` 或 `outdated`。平台发布闸门 `platform_settings.environment_id_rollout` 为 `pending` 时，所有 API 与事件流一律对外返回 `confirming` / `environment_id_pending=true`；为兼容滚动升级期间省略新字段的旧服务端响应，SDK 将三个环境 ID 字段作为可选字段解析，仅在显式收到 `status == applied && pending == false` 时视为已采用。

## 状态 × 操作矩阵

`domain.CheckAction(state, action, admin)` 实现 PRD §5.2.1 的矩阵，`domain/instance_test.go` 以表驱动测试覆盖 19 个状态 × 19 个操作 × 是否管理员。判定结果与错误码：

| 结果 | 错误码 |
| --- | --- |
| 不允许 | `INVALID_STATE`（`details.state`） |
| 过渡状态中的变更类操作 | `OPERATION_IN_PROGRESS` |
| 只有管理员可以（`unavailable` 时删除 / 重建；立即删除） | 非管理员 `PERMISSION_DENIED` |
| `:connect` 于 `hibernated` / `waking` | `INSTANCE_WAKING` |
| `:connect` 于 `stopped` | `INSTANCE_STOPPED` |

"管理员"指实例所在项目的项目管理员、租户管理员或超级管理员。管理员可以管理他人实例的生命周期，但**不能**进入他人实例：`:connect` 与网关票据只签发给所有者（管理员 `PERMISSION_DENIED`），经 Gateway 访问他人实例返回 `NOT_FOUND`。

## Runtime 发布计划与拉黑（M5 V2）

超级管理员创建发布计划时，同时将已发布的目标 Runtime 设为平台默认版本；新实例立即使用默认版本。同一时间最多一个 active 或 paused 计划。River 每 5 分钟检查，复用 `pending_runtime_version_id` 和系统发起的 restart 操作，不增加生命周期操作类型。

候选实例当前版本不同于目标，且状态为 running、hibernated 或 stopped。每种策略都先为没有待升级版本的候选实例登记 pending；已有其他待升级版本保持原值。实例下次启动时由控制器应用版本。各策略的区别是何时主动重启运行中的实例：

| 策略 | 主动重启条件 |
| --- | --- |
| `on_next_start` | 只登记待升级版本，等待成员下次启动或重启 |
| `when_idle` | 最近访问早于 30 分钟（或没有访问记录）、未钉住、没有进行中的操作，且实例内没有进行中的回合、待处理的权限确认、终端前台进程或打开的 IDE（重启前在事务外读取，读取失败或未知按仍在使用处理，第 329 项） |
| `scheduled` | 满足空闲条件，且当前处于该实例所属租户的维护窗口；未设窗口时只等待下次启动 |
| `canary` | 只选 `FNV-1 32(instance_id) % 100 < canary_percent` 的固定桶，并按空闲条件重启 |

租户管理员通过现有租户 PATCH 接口设置维护窗口，按租户 `default_timezone` 解释。days 是窗口开始日（0 为星期日），start 为本地 HH:MM，duration_minutes 为 30–720 分钟的实际经过时长；开始时刻包含、结束时刻不包含，允许跨午夜和周边界，时区规则包含夏令时。省略字段保留配置，null 清除窗口。

进度按实例记录 pending / waiting_image / upgrading / applied / failed。使用自定义镜像的实例（CI5）在目标版本上还没有该镜像已发布修订的可用构建时记为 waiting_image：不登记待升级版本、不计入失败率，并按需排队一次构建（`trigger = runtime_published`；构建服务关闭时只等待，最近一次构建失败时不重复排队，租户管理员已收到失败通知）；之后的检查发现构建成功时回到 pending 并照常登记、重启。自动重启以记录的 operation_id 为准：操作成功且实例版本等于目标才记 applied，失败记 failed；等待下次启动的 pending 行在版本应用后记 applied。完成尝试不少于 3 次且 `failed / (applied + failed)` 达到阈值时，canary 自动暂停并通知超级管理员。暂停保留已登记版本和正在执行的操作；恢复后继续按累计失败率检查。promote 只允许增加灰度比例。cancel 停止继续调度，保留平台默认版本、已登记的待升级版本和已开始的操作。目标版本被拉黑时发布计划自动暂停。所有状态变化写审计。

非 canary 计划或灰度已达到 100% 的计划，在没有候选实例、没有 pending / upgrading 行时完成（waiting_image 的实例仍是候选实例，计划等待它们）；未满 100% 的灰度保持开放，等待 promote。

拉黑版本的修复独立于发布计划：稳定状态实例使用被拉黑的当前版本时，将待升级版本强制替换为可用的平台默认版本；运行实例满足同样的空闲、未钉住、无操作条件时自动重启，休眠或停止实例等下次启动。通知所有者（站内信，以及已配置 SMTP 时的邮件），按实例和被拉黑版本持久化去重。未配置可用默认版本时仍通知，不发起升级。使用自定义镜像的实例（CI5，第 41 项）先等镜像在推荐版本上重建（`trigger = runtime_blocked`），期间不登记待升级版本；重建失败或被拒绝、构建服务不可用，或自第一次发现起 24 小时仍未就绪时，回退到推荐版本的**标准镜像**：`pending_image` 记为 `{"custom_image_id": null}` 并登记待升级版本，发出实例警告 `custom_image_unavailable`（`data.custom_image_id`、`runtime_version_id`、`reason` 为 `build_failed` / `build_timeout` / `build_service_unavailable`），同时保存在实例的 `image_warning` 上（`agent_instances.image_warning`，迁移 `20261024000000`，另有 `occurred_at`；实例响应中所有能看到实例的角色都能读到，离线的客户端不会错过；之后记录换到自定义镜像的待生效变更或启动时换上自定义镜像时清除），给所有者发站内信并写审计 `fallbackCustomImage`，之后按上面的空闲条件重启。已回退的实例不再重复判断。

Runtime 发布或拉黑触发的自动重建失败或被拒绝时，同一个周期任务给租户管理员发站内信（`custom_image.build_failed`，每个构建一次）。Runtime 版本 `:publish` 时，为所有 `auto_rebuild` 且已发布的自定义镜像在平台设置的每个架构上排队构建（已有成功或进行中构建的跳过；构建服务开启时）。

## 异步操作

- `POST /instances`、`:start`、`:stop`、`:hibernate`、`:wake`、`:restart`、`:keep-awake`、`:retry`、`:snapshot`、`:rebuild`、`DELETE /instances/{id}` 返回 `202` 与 `{instance, operation}`；`:undelete`、对休眠实例的 `:stop`、对运行中实例或 `hours=0` 的 `:keep-awake` 同步完成，操作状态直接为 `succeeded`。进度用 `GET /operations/{id}` 查询或订阅事件流（`pending → running → succeeded | failed`）。
- `:upgrade`（M5 V1）把实例换到已发布的 Runtime 版本（默认为平台默认版本），先写入 `pending_runtime_version_id`：运行中的实例以重启操作立即生效（`202`），休眠或停止的实例返回 `200`、没有操作，下次启动时生效。控制器在下发 Ensure 前把待生效版本写入 `runtime_version_id` 与镜像，Provider 发现镜像变化后重建容器、Pod 或单元，持久卷不变；待生效版本此时已被拉黑时保留原版本。
- 沙箱目标（D-084，确认事项 145）：沙箱只在创建时确定镜像，之后的启动只恢复它，`:upgrade` 写入的版本与镜像在沙箱重新创建后才实际运行。控制面在沙箱目标上 Ensure 成功后记录这个沙箱的镜像与 Runtime 版本（`sandbox_image` / `sandbox_runtime_version_id`，已有记录时不变；重建、回收清除放置时清空）。与实例记录不同、或已有沙箱而还有待生效的变更时，实例响应的 `sandbox.upgrade_pending` 给出 `{apply, sandbox_runtime_version_id?}`。沙箱目标上的实例总带 `sandbox.upgrade_apply`（`on_rebuild` / `auto_rebuild`，与 `sandbox.wake` 一起给出，没有待生效变更时也给出），取值就是控制器判断是否自动重建时读取的租户策略（`tenantSandboxUpgradeApply`），所有者在发起 `:upgrade` 之前即可知道变更何时生效：`on_rebuild` 时运行中实例的 `:upgrade` 只是重启、沙箱仍运行原镜像，需要再发起 `:rebuild`（所有者即可发起：`running` / `hibernated` / `stopped` / `failed` 时允许，`unavailable` 仅管理员；不带参数即为受保护的重建，`rebuild_snapshot_fallback=require_confirmation` 时只有做不出重建前快照的回退需要 `confirm_snapshot_fallback`，见 `spec-snapshots.md`"快照与重建操作"）；`auto_rebuild` 时运行中实例的 `:upgrade` 直接返回 `rebuild` 操作，停止或休眠的实例在下一次启动 / 唤醒时重建。租户策略 `sandbox_upgrade_apply`：`on_rebuild`（默认）保持现状，等 `:rebuild`；`auto_rebuild` 时 `:start`、`:wake`（含访问唤醒、定时任务唤醒、保持唤醒）、`:restart` 与运行中实例的 `:upgrade` 改为受保护的重建（操作类型 `rebuild`，状态 `rebuilding`，先做重建前快照，与 `platform_entry_migration=rebuild_on_next_wake` 同一实现 `beginAutoRebuild`；两者同时成立时一次重建一并处理），审计 `rebuildInstance`（`reason=sandbox_image_changed`；`:upgrade` 的审计带 `rebuild=true`）；待生效的自定义镜像在目标版本上还没有构建、或待生效版本已不可用时不重建。不能安全重建时照常启动 / 重启并发出 `sandbox_upgrade_rebuild_skipped`（`reason` 同 `platform_entry_rebuild_skipped`）。系统发起的重启（发布计划、计划内重启、节点恢复）不改为重建，变更在下一次成员启动或唤醒时处理。节点型目标不受影响。
- `:upgrade` 可以同时换镜像（自定义镜像 CI5）：`custom_image_id` 为镜像 ID 或 null（换回平台标准镜像），写入 `pending_image`；项目不允许成员选择时只有项目管理员与租户管理员能换到其他镜像。使用自定义镜像时（换镜像或保持当前镜像），镜像已发布修订在目标版本与实例架构上必须有成功的构建，否则 `409 IMAGE_NOT_READY`（`details.build_status`）。控制器下发 Ensure 前（`lifecycle.ApplyPending`）合并待生效的版本与镜像：自定义镜像解析为"已发布修订 × 目标版本 × 架构"的最近成功构建，写入 `image`、`custom_image_id`、`custom_image_build_id`；还没有可用构建时（例如构建被回收）保留当前版本与镜像，待生效标记不清除。镜像发布新修订时，使用该镜像的实例（镜像验证实例除外）被记上 `pending_image`，下次启动换到新修订的构建（on-next-start；when-idle 未实现）。归档实例恢复时同样重新解析。指定版本的 `:rebuild` 对自定义镜像实例同样要求该版本上有构建。
- 同一实例同时只有一个进行中的操作（`operations` 的部分唯一索引）；冲突返回 `OPERATION_IN_PROGRESS`。
- 除返回一次性凭据的创建租户、节点注册令牌、实例 `:connect` 与 Gateway 票据接口外，认证写操作支持 24 小时 `Idempotency-Key`，键绑定调用者、租户、方法、路径与请求体；通用写请求保存的请求指纹是 HMAC-SHA256，密钥由主密钥 `secrets.master_key` 以用途标签 `idempotency-fingerprint/v1` 经 HKDF 派生，请求体可能含 SSH 密码或 API Key，能读数据库的人没有主密钥就无法离线穷举（实例生命周期操作的指纹只覆盖实例 ID、动作与名称等非凭据字段）。指纹算法上线（或轮换主密钥）前 24 小时内保存的键，用相同请求重试会按"不同请求"返回 `409`，调用方换一个新键即可。完全相同的请求返回已保存的响应：10 个由服务层管理幂等的实例接口（`Create`、`Start`、`Stop`、`Delete`、`Undelete`、`Retry`、`Hibernate`、`Wake`、`Restart`、`KeepAwake`）重新读取当前实例与第一次创建的 Operation 并按当前发布闸门投影，同时写重放审计；其余通用 HTTP 幂等缓存重放（如 `:upgrade`、`:pin`、`:snapshot` 等）由 `regateEnvironment` 把缓存响应中的顶层或嵌套 `instance` 一律改写为 `environment_id_status=confirming`、`environment_id_pending=true`（升级前缺少字段的旧缓存同时补齐派生的 `environment_id`），与重放当时的闸门值无关，避免暴露缓存期间已过期的 `applied`。不同请求复用同一键返回 `409`；通用写请求重放时若调用者角色快照已变化，也返回 `409`（`authorization_changed`），不重放旧权限下的响应。通用写请求在处理崩溃或响应保存失败后保留 pending 预约，后续重试返回 `409`，调用方应查询资源的实际结果；预约在 24 小时后过期。实例生命周期的 Operation 与请求指纹在同一业务事务中保存。
- 一次性凭据接口不缓存响应；即使带相同 `Idempotency-Key` 也重新执行，仍按业务规则检查冲突，不能靠重试找回初始密码或已签发令牌。
- API 在同一事务中校验矩阵与配额、改变状态、写入 `operations` 并放入 River 队列；控制器按阶段推进：

| 操作 | 阶段 |
| --- | --- |
| 创建 / 重试 | 调度 → 下发 EnsureInstance → 下发配置（`PUT /v1/config`，含模型供应商）→ 等待 Runtime 就绪 |
| 启动 / 唤醒 | 检查原节点容量（节点型目标）→ 下发 EnsureInstance → 下发配置 → 等待就绪 |
| 停止 / 休眠 / 删除 | 排空 Runtime（`POST /v1/drain`）→ 下发 StopInstance（优雅停止 `lifecycle.stop_grace`，默认 60 秒） |
| 重启 | 排空 Runtime → 下发 StopInstance → 下发 EnsureInstance → 下发配置 → 等待就绪（全程 `restarting`） |
| 清除 | 下发 DeleteInstance（删除容器与两个持久卷） |
| 快照 / 重建 | 见 `spec-snapshots.md`"快照与重建操作" |

控制器经执行目标的 Provider 下发（`arch-provider.md`）：表中的 EnsureInstance / StopInstance / DeleteInstance 对节点型目标（Docker、K8s）是隧道上的指令，对沙箱平台是平台 API 的创建 / 恢复、暂停与删除，结果都按尝试编号写回操作记录。

- 每次向执行目标发送的指令带 `operation_id = <操作 ID>.<命令序号>`：数据库触发器持续在 `operations.max_dispatched_attempt` 中维护该操作已下发过的最大序号（迁移回填时对已开始执行的未完成操作将 `max_dispatched_attempt` 抬升至 `>= 100000` 并保留当前在途 `attempts`），并在 `operations.ensure_dispatched` 中独立锁存是否实际下发过 `Ensure`（与防复用高水位解耦，保证从未下发过 `Ensure` 的实例在首次重试时仍允许建卷）；新版控制器按 `GREATEST(attempts, max_dispatched_attempt) + 1` 单调递增 `operations.attempts`（无论迁移前或滚动升级期间上一版本副本如何在 `restart` 或 `HOST_FIREWALL_UNHEALTHY` 路径把 `attempts` 重置为 0，接手后都不会复用旧序号），并用 `operations.phase_attempts` 单独记录当前阶段已使用的发送次数；新版创建的操作直接放入专用 River 队列 `instance_operation_v2`，从默认队列领取的旧版在途操作在同一事务内登记 `worker_version=2`、插入 `instance_operation_v2` 任务并将原默认队列任务标为 `completed`（`lifecycle.workers >= 2` 时总上限在两队列之间切分，为 `1` 时两队列各保留 1 个槽位；完整回滚前可通过 `lifecycle.drain_v2_only=true` 仅消费 `instance_operation_v2` 并停用周期清扫与默认队列交接），此后只由新版 worker 推进，不会因进程崩溃救援回落到旧版 worker。只接受当前等待阶段这一次的结果（节点经 NodeService 回报，沙箱平台由 Router 写回）；普通阶段最多发送 3 次（指数退避），超过后实例转 `failed` 并记录原因（见 `spec-api-errors.md`）。防火墙安全拒绝 `HOST_FIREWALL_UNHEALTHY` 不消耗这 3 次普通重试，启动阶段保留操作等待恢复；期间收到停止或休眠意图时先执行停止，不在恢复后重新启动。清除（`purge`）以及正在撤回已下发启动的停止阶段（含带待吊销会话的停止重试）不会因暂时不可达而放弃，节点或集群恢复后继续确认释放；快照撤回进入恢复阶段时在同一事务内消费撤回标记。
- 排空（M3 R6，D-044）：停止类操作的第一个阶段 `drain_before_stop` 经 Runtime Agent 让 T3 拒绝新的 run（发送消息与委派任务返回"实例正在停止"，带首条消息的新建线程在创建前被拒绝；排队的回合保留在 outbox 中，恢复后启动），并等待 outbox 中正在执行与已到期的副作用完成（T3 侧最多 20 秒，控制器调用上限 35 秒）。进行中的回合不等待，SIGTERM 后由 T3 的重启恢复处理。节点已报告容器停止或不存在（`actual_state` 为 `stopped` / `missing`，例如意外退出后的恢复重启）时跳过排空。排空是尽力而为：Runtime Agent 不可达、排空失败或超时只记 Warn，随后照常停止；待吊销的会话在其后的停止阶段处理。T3 的排空只在内存中，重启后清除；停止没有发生时 15 分钟后自动解除。
- 时限：等待节点创建并启动容器 `lifecycle.ensure_timeout`（默认 15 分钟，含拉取镜像），等待就绪 `lifecycle.ready_timeout`（默认 5 分钟）。

## 事件流（D-026）

- `GET /events/stream`（SSE）推送当前租户中调用者可见实例的变化：`scope=mine`（默认）只有自己的实例，`scope=tenant` 与实例列表的可见范围一致。事件类型 `instance.updated`（状态、期望状态、所有者、节点、失败原因、钉住、保持唤醒、删除期限、名称或环境 ID 采用状态变化时；带单实例每次持久写入递增的单调 `revision`、按发布闸门与切换水位过滤后的 `environment_id_status` / `environment_id_pending`，且 `node_id`、`keep_awake_until`、`delete_after` 等可空字段清除时保留显式 JSON `null` 供对象展开合并的客户端清空旧值）与 `operation.updated`（操作创建、阶段或状态变化时），`data` 为摘要 JSON。实例所有权转移时，触发器同时向原所有者发送定向目录失效通知（`directory.resync`，携带 `instance_id`）并记录 `previous_owner_id`：转移后该订阅失去该实例可见性时（例如 `scope=mine` 的原所有者订阅），无论保持在线还是断线后带 `Last-Event-ID` 续传都会收到 `resync`（仅剪裁被转出实例的事件，保留同项目其余自有实例的完整事件序列）；转移后对该订阅仍具有可见性时（例如原所有者以 `scope=tenant` 订阅且作为租户管理员或该项目管理员仍能看到该实例），则接收带新 `owner_id` 的所有者更新事件 `instance.updated`。发布闸门在 `pending` 与 `complete` 之间切换时推进同步水位并通知在线事件流（同时扫描积压、待发队列与已缓冲在实时通道中的通知）丢弃切换前旧数据后推送 `resync`；单连接待发可见队列上限为 1000 条（无关租户或不可见通知当场丢弃，超限时收口为 `resync`）；携带切换前 `Last-Event-ID` 重连的客户端同样先收到 `resync` 再补发切换后的有界可见事件，实例历史接口也将切换水位之前的旧 `applied` 事件收口为 `confirming`。
- `instance.warning`（M6 A2）：实例照常启动但有需要注意的情况，由控制面在配置阶段经 `og_emit_event` 写入（`lifecycle.EmitInstanceWarning`）。`data` 为 `{code, instance_id, agent?, protocol?, reason?, version?, message?}`（`instance_id` 总是警告所属的实例，2026-10-24 起；客户端不必从其他字段推断）：`acp_agent_unavailable`（租户启用的 ACP Agent 没有下发，`reason` 为 `no_version` / `model_provider_missing` / `not_configured`）、`acp_install_failed`（实例内安装失败，`message` 为简短原因）、`agent_package_unavailable`（平台开启了 Agent 制品，但这个内置 Agent 本次使用镜像中的 CLI；`version` 为解析出的版本，`reason` 为 `no_version` / `incompatible` / `not_fetched` / `not_installed`，`not_installed` 带简短的 `message`；没有任何发布版本且租户没有固定版本时不发出（确认事项 271），见 `arch-platform.md`"Agent 制品"）、`custom_image_unavailable`（CI5：见上文"拉黑版本的修复"）、`no_model_route`（M6 L：租户策略 `instance_model_gateway` 开启时该 Agent 没有模型；`protocol` 为 `anthropic` / `responses` / `chat`，`reason` 为 `no_route_group`（项目没有该协议可用的已发布路由组）或 `gateway_unavailable`（部署未开启模型网关或 Runtime 不支持），`message` 为提示管理员发布路由组的固定英文文案；内置的 Claude Code、Codex 每次生成实例配置时判断，ACP Agent 在租户启用且 Runtime 支持时判断）。沙箱目标另有 `egress_policy_fallback` / `egress_policy_unenforced`（`egress=platform` 的出站策略收紧失败，带 `reason`、`target_id`；同时保存在实例的 `egress_warning` 上——`{code, reason, target_id, occurred_at}`，迁移 `20261024170000`，所有能看到实例的角色都能读到，策略重新下发成功（同步或下次启动随创建 / 恢复下发）时清除，D-084，确认事项 117；见 `arch-egress.md`）、`platform_session_limit` / `platform_session_restart_soon`（见下文"沙箱单次运行上限前的计划内重启"）、`platform_entry_rebuild_skipped` 与 `sandbox_upgrade_rebuild_skipped`（应当自动重建而本次照常启动）。网关专用模式下运行中实例的模型变更需要重启时（租户策略 `model_gateway_restart_changes=warn`）另有 `model_restart_required`（固定英文文案，`agent_instances.model_restart_required_at` 从空变为非空时发一次，实例进入 `running` 时清空）；`idle_restart` 时不发警告，实例空闲后由平台开始系统 `restart`（`lifecycle.RestartIfIdle`，审计 `restartInstanceForModelChange`）——同一实例 24 小时内已由平台重启过仍需要重启时改为发这条警告（`reason=restart_limit`，第 327 项），见 `arch-model-gateway.md`“撤销与生效”。重建的数据保护（D-079）另有 `rebuild_from_earlier_snapshot`（无法读取当前数据，从更早快照恢复到新卷，原卷保留待人工找回）与 `rebuild_data_not_protected`（重建被拒绝，原沙箱与卷不动；`reason=confirmation_required` 表示租户要求确认后才从历史快照恢复；同时保存在实例的 `rebuild_warning` 上——`{code, reason, snapshot_id?, snapshot_completed_at?, operation_id, occurred_at}`，迁移 `20261024190000`，发起新的重建或重建成功时清除，t3code#57），字段见 `spec-snapshots.md`。不含密钥与会话内容。
- 事件由数据库触发器在实例与操作变化时写入 `instance_events` 并在提交时 `pg_notify('og_events')`，控制面经 LISTEN 分发；只有提交的变化才会推送，任何代码路径都不会漏发。
- 事件 `id` 单调递增；断线后用 `Last-Event-ID`（或 `last_event_id`）续传。保留 24 小时；续传位置已被清理、可见积压超过 1000 条、权限或所有权变化或发布闸门切换时先发送 `resync`，客户端应重新拉取实例列表，并对当前展示告警的实例按游标重载事件历史（`GET /instances/{instance}/events`）直至恢复当前运行边界（返回 `404`/`403` 时清除该实例已缓存告警）。空闲时每 15 秒发送心跳注释。
- 订阅者处理过慢或与数据库的监听连接中断时，服务端结束该连接，客户端重连续传。
- 访问权随时生效：成员关系、项目成员、用户状态或租户状态变化时，触发器在同一频道发送 `access.changed`（不推送给客户端，迁移 00022）；事件流收到涉及自己的通知或每 15 秒心跳时重新计算可见范围——变化时先推送 `resync`，失去访问权（停用、移出租户、租户停用）时结束连接。自己的实例要求仍是该项目成员，与实例访问规则一致。

## 生命周期策略（D-029）

- 平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例，按字段合并（`/lifecycle-policies/{level}/{scope_id}` 读写，`/lifecycle-policies:effective` 预览最终值与来源）。平台默认：存活时间 120 分钟（0 表示不自动休眠，否则 10 分钟 – 30 天）、成员可调整、保持唤醒上限 49 小时、成员不能钉住、删除宽限 24 小时、休眠宽限 60 秒；回收相关参数先保存与展示。
- 租户管理员可在租户、项目、执行目标、实例规格层设置任意合法值；项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，且不超过租户的生效值；实例层只能设置存活时间，不超过上级生效值并需要上级允许成员调整。
- 策略立即作用于：保持唤醒上限、成员钉住、删除宽限期（删除时按实例的生效值计算 `delete_after`）与空闲休眠的存活时间。

## 活跃度（D-030）

- 访问：经 Gateway 的实例请求与 WebSocket 连接更新 `last_active_at`（同一实例 30 秒内只记一次；连接期间每 30 秒、断开时再记一次），实例详情返回该字段。
- 实例内：Runtime Agent 的 `GET /v1/activity`（只对平台证书开放）返回进行中的 Agent 回合数、最早一个待处理权限确认的时间、终端前台进程数；读取 T3 编排状态失败时 `known=false`，按活跃处理。编排状态用 og-init 签发的只读会话（`orchestration:read`）读取。
## 空闲休眠

- 控制面每分钟（`lifecycle.idle_check_interval`，由 River 选主的节点执行）检查一次运行中的实例。空闲起点是最近一次访问、转为运行、保持唤醒截止三者中最晚者；超过生效的存活时间（`idle_timeout_minutes`，0 为不自动休眠）后查询实例内活跃度：
  - 有进行中的回合、终端前台进程，或读取不到实例内状态：仍算活跃，记录为最近活跃并重新计时；
  - 有待处理的权限确认且未超过策略的 `pending_approval_hold_minutes`（默认 0，不阻止）：仍算活跃；
  - 否则发起休眠（系统操作，审计 `hibernateInstance`，参数 `reason=idle`）。
- 修改生命周期策略（设置或删除任一层）时，受影响的运行中实例从修改时刻重新计算空闲时长。
- `GET /lifecycle-policies:effective?instance_id=` 返回预计休眠时间 `hibernate_at`（实例内活跃会推迟）。

## 沙箱单次运行上限前的计划内重启（M7-5）

E2B 云（Pro，部署配置 `sandbox.e2b_session_cap`，默认 24 小时）与 Vercel（24 小时）的一次运行（会话）有硬上限，到上限时平台暂停或停止沙箱。E2B 的上限按目标计算（`sandbox.RunLimiter`）：目标选项 `session_cap` 优先，未填写时 `hosting=saas` 为部署配置、自托管（E2B Embed、CubeSandbox）为不限；不限的目标不报告会话上限，不做计划内重启（`ops-sandbox-target.md`"E2B"）。驱动实现 `sandbox.SessionLimiter` 且目标有上限时：

- 控制面每分钟（River 周期任务 `sandbox_session_sweep`）读取运行中实例当前会话的上限，记录在实例上（`session_deadline` / `session_checked_at`，每次运行后重新读取，之后每 15 分钟核对）。实例响应给出 `session_deadline`、`planned_restart_at` 与 `forced_restart_at`（= `session_deadline` − `session_force_margin`，最迟强制重启的时间；三者同时给出，只对运行中、记录属于当前这次运行的实例）。
- 判定（`domain.DecideSessionRestart`）：从 `planned_restart_at`（上限前 `sandbox.session_restart_window`，默认 30 分钟，按实例错开最多 `session_restart_jitter`，默认 10 分钟）起，最近 `session_idle_quiet`（默认 10 分钟）没有访问、实例内没有进行中的回合、终端前台进程、IDE 连接、待处理的权限确认、15 分钟内没有定时任务（活跃度读不到按活跃）时，发起系统重启（`restart`，期间 `restarting`）；到上限前 `session_force_margin`（默认 5 分钟）仍不空闲、或上限已过，强制重启。
- 重启与其他重启相同：排空 T3 → 停止 → 启动（E2B 暂停 + 恢复，进程保留；Vercel 停止快照 + 冷启动，进程重启），不创建新数据，持久数据保留。实例已有进行中的变更类操作时本轮不发起（下一分钟再判断）。同一目标上正在重启的实例达到 `session_max_restarts`（默认 5）时，空闲重启推迟到下一轮；强制重启不受限。
- 每次发起写审计 `restartInstance`（`actor_id=sandbox-session`，`reason=platform_session_limit`，`mode=idle|forced`）。强制重启另发实例警告 `platform_session_limit`（`data.session_deadline`、`operation_id`、`target_id`）并给所有者发站内通知（`instance.platform_session_limit`）；平台设置 `session_restart_notify_tenant_admins`（默认关闭，D-084，确认事项 137）打开后同时通知租户管理员。空闲重启只写审计。
- 提前提醒（平台设置 `session_restart_warning_minutes`，默认 0 = 不提醒，最大 240）：实例在 [`forced_restart_at` − N 分钟, `forced_restart_at`) 内（周期任务看到时）仍未重启，提醒所有者一次——实例警告 `platform_session_restart_soon`（`data.forced_restart_at`、`session_deadline`、`target_id`）、站内通知、审计 `warnInstanceRestart`。每次运行最多一次（`agent_instances.session_warned_at`，早于本次运行的记录不算）；N 超过重启窗口时从窗口起提醒，提醒后实例仍可能在空闲时提前重启。

### 唤醒耗时估计

处于 `hibernated` 或 `waking`、已放置在目标上的实例，响应可带只读整数 `wake_estimate_seconds`（秒）：同一目标、同一唤醒方式最近 5 次合格唤醒的耗时（`finished_at - created_at`，微秒精度）中位数，向上取整到秒；样本少于 3 条时省略。

- 唤醒方式：节点型目标（Docker、K8s / K3s、SSH）休眠即停止，记为 `cold`；沙箱目标按驱动能力，休眠为停止的记 `cold`、为平台暂停的记 `warm`。沙箱驱动未注册时不能确认方式，既不记录样本也不给估计（`sandbox.wake` 的展示规则不变）。
- 合格样本：成功的 `wake` 操作，创建时记录了所在目标（`operations.target_id`，本版本创建），完成时与该目标相同，且从未等待过容量（`operations.capacity_waited`：由数据库触发器 `og_operation_capacity_waited` 在 `waiting_reason` 被写为非空时置位，之后不复位，因此滚动升级期间旧版本 worker 写入的等待也会被记录）。迁移前的历史操作与上一版本创建的唤醒不作为样本。
- 估计只作参考，客户端显示为“约 N 秒”，不做倒计时。

### 沙箱目标的唤醒方式

位于沙箱目标（`type=sandbox`）上的实例，响应带 `sandbox: {wake, upgrade_apply, upgrade_pending?}`（任何状态；其他目标上的实例省略整个对象；`upgrade_apply` / `upgrade_pending` 见上文"升级"中的沙箱目标）：目标驱动的能力（`sandbox.CapabilitiesFor`）休眠为停止（`hibernate=stop`，Daytona、Vercel）时为 `cold`——唤醒是冷启动，文件保留，运行中的进程与终端重启；休眠为暂停时为 `warm`（`domain.SandboxWake`）。只依据能力计算，不带目标的其他配置：目标后来只指定给其他项目、成员读不到 `GET /targets/{id}` 时，实例的所有者仍能看到。平台资源池的目标只能是 Docker / K8s，因此资源池上的实例不带 `sandbox`。成员客户端可据此标注冷启动，不必依赖 `GET /targets` 中成员可见的目标能力。

## 访问唤醒

- 所有者访问端口预览、外部 MCP API Token 入口或调用 `:connect`（默认 `wake=true`）时，休眠的实例被唤醒（审计 `wakeInstance`，`reason=access`），响应 `503 INSTANCE_WAKING`；普通实例 Gateway 被动访问与 `:connect?wake=false` 不触发唤醒，响应 `409 INSTANCE_UNAVAILABLE`（`details.state=hibernated`）；未通过平台层鉴权的请求不会触发唤醒。唤醒在行锁内发起，并发访问只产生一个唤醒操作。
- 唤醒与 `:wake` 一样检查项目状态、实例所在节点是否正在排空与运行配额，被拒绝时返回 `409 INSTANCE_WAKE_FAILED`（实例保持休眠）；唤醒操作失败后实例为 `failed`，之后的访问与 `:connect` 返回 `INSTANCE_WAKE_FAILED` 与失败原因，可用 `:retry` 恢复。
- Gateway 不运行控制器，只在事务中放入唤醒操作，由控制面执行；客户端可订阅事件流获取进度。

## 保持唤醒与钉住

- `:keep-awake`（`hours` 0 至生效策略的上限，最多 49，0 取消）：记录 `keep_awake_until`，截止前不因空闲而休眠。仅 `hours>0` 时对休眠实例同时唤醒，返回唤醒操作并检查运行配额；`hours=0` 只清除时间，不触发唤醒。所有者与管理员可以操作。
- `:pin` / `:unpin`：同步修改 `pinned`（豁免长期未用回收，P1），任何状态（已清除除外）都可以操作；项目管理员、租户管理员可以操作，生效策略 `member_pin_allowed` 为真时所有者也可以。

## 调度

候选机器 = 项目可用的机器（租户共享 + 指定给该项目，与成员列表、详情、创建时指定机器共用同一查询），未放置实例的首次调度（含创建、显式指定机器及尚未放置实例的 `:retry`）按实例规格当前的 `allowed_target_types` 筛选（规格在首次放置前已被删除则以 `INSTANCE_CLASS_DELETED` 失败）。候选节点必须 Ready（2 分钟内有心跳）、防火墙健康、未封锁、未排空，支持实例规格与机器最低沙箱等级中较强者对应的运行时，且剩余 CPU 与内存满足规格（已分配 = 该节点上占用计算资源的实例之和 + 节点上报的外部占用 `external`：Docker 节点为不由 OpenGent 管理的容器的资源上限之和，K8s / K3s 为就绪节点上非实例 Pod 的 requests 之和）。在满足条件的节点中选剩余内存最多的（K8s / K3s 集群整体是一个节点，容量为就绪节点可分配资源之和；在成员节点快照完整时——未标记 `nodes_truncated=true`，且无标记旧快照未达 500 节点保存上限——首次放置、启动与唤醒还要求至少一个满足架构的就绪成员节点的剩余量（`allocatable - requested`，旧版未上报 `requested` 时按 `0` 计）能同时放下规格的 CPU 与内存，避免各节点零散剩余之和够用而 Pod 无法调度；成员快照被截断时退回按集群总量判断并交由 Kubernetes 调度器作最终决定；模式 B 的集群凭据不健康时不参与调度）。自有机器都没有容量时才使用沙箱平台目标（PRD §8.8.1）：候选是规格允许、凭据健康且未达并发限额的沙箱目标，负载比例（运行中 / 并发限额）最低者优先；要求 gVisor 及以上的规格暂不调度到沙箱目标。放置在沙箱目标上的实例没有节点。已放置实例放置时已完成目标类型校验，后续 `:start`、`:wake` 与 `:retry` 固定回到原节点（沙箱实例回到原目标），不受规格后续修改 `allowed_target_types` 或规格删除影响；其中已放置节点实例的 `:retry` 仍要求原节点满足就绪、防火墙健康、未封锁、未排空与剩余容量条件（K8s / K3s 已放置实例的 `:retry` 因上一次失败尚未退出的 Pod 可能仍计入成员节点的 `requested`，控制面只校验集群总剩余容量而跳过单成员节点容量筛选，单节点能否容纳交给 Kubernetes 调度器与 `UNSCHEDULABLE` / 调度超时处理；原节点条件不满足则进入容量等待直至超时以 `NO_CAPACITY` 失败），不会自动迁移本地持久卷（换节点或目标用重建）。完全未放置且因无容量失败的实例仍可在节点就绪后重试调度。

容量等待（D-115）：

- 创建、重试、启动、唤醒找不到容量时不立即失败：操作保持进行中，记录 `waiting_reason=NO_CAPACITY`、`waiting_message` 与 `waiting_since`，最多每 5 秒重新放置一次；期间其他实例停止、休眠、删除或机器接入后即可继续。从进入调度阶段起超过 `lifecycle.schedule_timeout`（默认 10 分钟，必须小于 `lifecycle.ensure_timeout`）仍没有容量时以 `NO_CAPACITY` 失败。
- 启动与唤醒回到原节点或原沙箱目标：节点型目标检查原节点的剩余容量（排除仍在 `schedule` 阶段等待容量的操作后），沙箱目标检查所在目标的并发上限 `max_concurrency`；原节点离线、凭据不健康或运行时不满足时照常下发，由执行目标回报结果；封锁不阻止原节点上的实例启动。平台资源池机器撤销对租户的分配后，休眠或停止的实例不能再在该机器上启动、唤醒或重试（返回 `INVALID_STATE` / `INSTANCE_WAKE_FAILED`，保持当前状态以便通过重建迁移）。
- K8s / K3s 中控制面已放下、但 Pod 不能被调度时（集群资源被其他负载占用、节点亲和或 RuntimeClass 不满足），执行目标在实际状态中报告等待调度，操作显示 `waiting_reason=UNSCHEDULABLE` 与调度器的说明；超过调度等待时间（模式 A 为 Operator 的 `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT` / Chart `scheduleTimeout`，模式 B 为 `lifecycle.schedule_timeout`，默认都是 10 分钟）后执行目标撤回 Pod（保留 PVC），确认撤回完成后操作以 `NO_CAPACITY` 失败、不再重试启动（若撤回尚未确认则由控制面转入停止阶段持续重试撤回直至确认停止，再以 `NO_CAPACITY` 结束）。
- 取消：`POST /operations/{operation}:cancel`（访问校验与实例的其他操作相同，跨租户或看不到实例返回 `404`），只能取消正在等待容量的创建、重试、启动、唤醒，其他操作返回 `409 INVALID_STATE`（有实例访问权限的 `409` 失败审计同样记录 `instance_id`）；重复取消返回同一操作并照常审计。请求写入 `cancel_requested_at`，控制器在下一轮按固定锁序加锁重读实例与操作后执行：还没有下发启动时直接结束；Pod 正在等待调度时先撤回这次启动（经停止阶段）再结束。操作以 `error_code=CANCELLED` 失败，实例回到操作前的状态：创建与重试为 `failed`（`status_reason=CANCELLED`），启动为 `stopped`，唤醒为 `hibernated`（若等待期间管理操作已将 `desired_state` 设为 `stopped`，则直接收敛到 `stopped`）。已离开等待阶段或已收到启动回报的操作不再取消，照常完成。节点上仍有未清除实例时不能移除节点。同一租户的调度串行进行。

## 删除与清除

- 删除：立即释放计算资源（停止容器），实例进入 `delete_pending`，`delete_after` 为生效策略的删除宽限期之后（默认 24 小时）；期间可撤销，撤销后为 `stopped`。
- 到期清除：宽限期到期的 River 任务把实例转为 `deleting` 并删除容器与卷，完成后为 `purged`（不再出现在列表与详情中，操作记录仍可查询）。
- 立即删除（`DELETE ?force=true`，仅管理员）：宽限期为零，释放计算资源后立即清除；已在 `delete_pending` 的实例直接开始清除。

## 归档、恢复与转移（M4）

- 回收（`reclaim` 操作，系统发起见 `spec-lifecycle-policy.md`"长期未用回收"；管理员 `:archive` 立即发起，必须填写原因，总是快照）：实例转 `reclaiming`，有回收快照时先打包（与快照相同：不在运行的实例先启动容器），再删除计算资源与卷，实例转 `archived`（`archive_expires_at` 为保留期截止）；不快照时删除后转 `purged`；快照失败时回到回收前的状态，操作失败；删除阶段失败时转 `failed`（D-064 增加的状态边）。实例已没有运行位置（例如节点已移除）时：要快照的回收按快照失败处理，不快照的回收直接完成。`archived` 不计入实例数配额，回收快照计入存储配额。
- 恢复（`:restore`，所有者、项目管理员、租户管理员；可选 `target_id`）：配额按新建校验，`restore` 操作重新调度、创建并从回收快照恢复（`archived → provisioning → running`）；开始后不再适用保留期，回收快照保留为普通快照，恢复失败时实例转 `failed`，可以经 `:rebuild` 再次恢复。
- 清除：回收检查清除保留期已过的归档（系统审计 `purgeInstance`），并删除其回收快照（对象存储暂时不可用时快照保留为 `deleting`，下次重试）；删除 `archived` 的实例直接转 `purged`，回收快照同样由回收检查删除。
- 转移所有权（`:transfer`，只有租户管理员；只允许 `stopped`、`hibernated`、`failed`、`archived`）：新所有者必须是该项目的成员且账号未停用；原所有者立即失去访问，实例的 T3 会话在下次启动前清除（与移出项目相同的吊销标记），原所有者的个人密钥绑定解除，实例的快照随实例转移；新所有者在项目中已有同名实例时 `CONFLICT`。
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
