# 生命周期策略与空闲休眠

> 状态：有效
> 最后核对：2026-12-11（`deletion_grace_hours` 平台默认值调整为 `0`，默认一步彻底删除并释放配额；租户显式配置 `> 0` 时保留 `delete_pending` 软删除宽限期）。此前 2026-10-26（`:effective` 的 `target_id` 必须对项目可见，第 334 项）。此前 2026-10-25（回收参数的取值范围写明，与服务端校验一致）。此前 2026-10-25（基线提交 03bd57ec；M4 计划收尾：回收提醒的内容、实例响应的 `reclaim_at`、Admin Web 中的回收参数）。此前 2026-10-22（M6 C17：浏览器 IDE 有连接时不休眠）。此前 2026-10-20（M6 J：定时任务唤醒）
> 关联代码：server/internal/domain/lifecycle_policy.go、server/internal/service/lifecycle_policy.go、server/internal/service/idle.go、server/internal/service/reclaim.go、server/internal/service/snapshot_schedule.go、server/internal/domain/snapshot_schedule.go、server/internal/domain/reclaim.go、server/internal/gateway/、server/internal/runtimeagent/activity.go、server/internal/oginit/scheduled.go、server/internal/service/instance_wake.go

需求见 PRD §5.3（空闲判定、休眠、唤醒、保持唤醒、钉住、删除宽限）与 §5.3.6（策略层级）；决策见 D-025、D-029、D-030。接口以 `openapi.yaml` 的 `lifecycle-policies` 为准，实例状态与操作矩阵见 `spec-instance-state-machine.md`。

## 层级与合并

策略按 **平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例** 合并。平台默认在代码中，其余五层各至多一份，存于 `lifecycle_policies`（RLS）。合并**按字段**进行：下层设置的字段覆盖上层，未设置的继承；每个生效值记录来源层级，`GET /lifecycle-policies:effective` 返回值与来源，Admin Web 的"生效策略预览"据此展示。按 `project_id` 预览并带 `target_id` 时，机器必须对该项目可见（`ListVisibleTargets`，与调度器相同），否则 `404`（第 334 项）。

| 字段 | 平台默认 | 取值范围 | 当前是否生效 |
| --- | --- | --- | --- |
| `idle_timeout_minutes` 存活时间 | 120 | 0（不自动休眠）或 10 – 43200（30 天） | 生效（空闲休眠） |
| `member_adjustable` 成员可调整存活时间 | 是 | — | 生效 |
| `keep_awake_max_hours` 保持唤醒上限 | 49 | 1 – 49 | 生效 |
| `member_pin_allowed` 成员可钉住 | 否 | — | 生效 |
| `deletion_grace_hours` 删除宽限 | 0（立即清除） | 0 – 720 | 生效 |
| `pending_approval_hold_minutes` 待处理确认阻止休眠 | 0（不阻止） | 0 – 10080 | 生效（见下文"空闲判定"） |
| `hibernate_grace_seconds` 休眠优雅停止时间 | 60 | 10 – 600 | 保存与展示 |
| `reclaim_after_days`、`reclaim_notice_days`、`snapshot_on_reclaim`、`archive_retention_days` | 30、[7, 1]、是、30 | 1 – 3650、至多 5 个且每个 1 – 90、—、1 – 3650 | 生效（见下文"长期未用回收"） |
| `snapshot_interval_hours` 定时快照间隔、`snapshot_retain` 保留份数 | 0（关闭）、7 | 0 或 6 – 720、1 – 30 | 生效（见下文"定时快照"） |

项目、机器、规格或实例记录物理删除时，其策略由数据库在同一事务中级联删除；项目删除时被级联删除的实例策略也随之清理。迁移会清理旧版本留下的孤儿策略，仍有效的策略保持不变。复合外键同时约束资源与策略属于同一租户，并防止并发写入重新留下孤儿。

## 写入规则

| 写入者 | 可写层级 | 可写字段 | 数值约束 |
| --- | --- | --- | --- |
| 租户管理员 | 租户、项目、执行目标、实例规格、实例 | 全部（实例层只有存活时间） | 平台范围内任意值；实例层同下 |
| 项目管理员 | 本项目 | 存活时间、保持唤醒上限、成员可调整 | 不超过租户生效值；记录标记 `bounded`，合并时也封顶（租户之后调低同样生效） |
| 实例所有者 | 自己的实例 | 存活时间 | 不超过上级生效值，且上级允许成员调整 |

"不超过"的含义：上级为"不自动休眠"（0）时下级可设任意时长；上级为有限值时下级不能设为 0，也不能大于上级。超出范围或上限返回 `INVALID_ARGUMENT`；项目管理员、成员写入不允许的字段，或上级不允许成员调整时写实例层，返回 `PERMISSION_DENIED`。修改存活时间对运行中的实例立即生效，空闲计时从修改时刻重新开始，避免调低后立即批量休眠。

## 空闲判定与自动休眠

River 周期任务（选主节点，`lifecycle.idle_check_interval`，默认 1 分钟）筛选运行中、按访问时间已空闲至少 10 分钟的实例（每次最多 500 个），逐个判定：

1. **空闲起点** = 最近访问时间 `last_active_at`、进入 `running` 的时间、`keep_awake_until` 三者中最晚者。Gateway 在每个经过鉴权的实例请求（同一实例 30 秒内只记一次）、WebSocket 连接期间每 30 秒及断开时前移 `last_active_at`。
2. 空闲起点 + 生效存活时间未到，或存活时间为 0：不处理。实例响应（`GET /instances`、`GET /instances/{id}`，只对运行中的实例给出）与 `GET /lifecycle-policies:effective`（传入 `instance_id`）中的 `hibernate_at` 是同一计算的预计时间。
3. 到期后经 Runtime Agent `GET /v1/activity` 查询实例内活跃度（只在此时查询）。以下任一情况视为仍在使用，记一次活跃（前移 `last_active_at`）后不休眠：
   - 有进行中的 Agent 回合（T3 编排状态中 `activeRunId` 非空的线程）；
   - 终端中有前台进程（agent 用户在伪终端上、前台进程组中、不是交互式 shell）；
   - 浏览器中打开的 IDE 有连接（M6 C17）：Runtime Agent 统计经转发端口（端口预览）连到 code-server 端口的连接数。IDE 经端口预览访问，Gateway 不为预览请求前移访问时间，所以由这里判断；打开的 IDE 标签页与打开的 T3 标签页一样让实例保持唤醒；
   - 有待处理的权限确认，且 `pending_approval_hold_minutes` > 0、等待时间未超过该值；
   - 实例内 T3 的定时任务将在 15 分钟内运行（M6 J）；
   - 活跃度读取失败或状态未知（宁可不休眠，D-030）。

**定时任务唤醒（M6 J）：** 定时任务由实例内的 T3 自己保存和执行，平台不另做调度，只负责在它运行前唤醒休眠的实例。
- Runtime Agent 的活跃度中带有 T3 定时任务最早的下次运行时间：og-init 以 agent 身份只读查询 T3 状态库，旧版 og-init 不支持时为空。
- 休眠时把这个时间记在实例上（`next_scheduled_run_at`）。空闲检查每分钟一次，会唤醒距下次运行不到 3 分钟的休眠实例。
- 这次唤醒是系统操作，审计动作为 `wakeInstance`，`reason` 为 `scheduled_task`。唤醒后清除记录，随后按普通空闲规则判定。
- 配额不足等原因导致唤醒失败时只记录日志，任务由 T3 在下次运行时补跑或跳过（按 T3 自己的规则）。
- 已停止的实例不会被唤醒。
4. 否则在行锁内再次确认状态与空闲起点未变，以系统身份发起 `hibernate` 操作，写审计 `hibernateInstance`（`reason=idle`）。

PRD §5.3.1 的条件 5（浏览器标签页可见）与 7（CPU 阈值）目前不参与判定，计划在 M2 细化。

## 唤醒

- 显式：`:wake`（受运行配额限制）；`:keep-awake` 仅在 `hours>0` 时同时唤醒休眠实例；`hours=0` 只取消保持唤醒，不改变休眠状态。
- 访问唤醒：通过平台层鉴权的**所有者**访问端口预览、外部 MCP API Token 入口或调用 `:connect`（默认 `wake=true`）遇到休眠实例时，在行锁内发起 `wake`，返回 `503 INSTANCE_WAKING`（`Retry-After: 3`）；并发请求只唤醒一次。普通实例 Gateway 被动入口与 `:connect?wake=false` 不触发唤醒，返回 `409 INSTANCE_UNAVAILABLE`（`details.state=hibernated`）。匿名与非所有者的访问不会唤醒（401 / 404）。唤醒被拒绝或失败返回 `409 INSTANCE_WAKE_FAILED` 与 `details.reason`（错误码见 `spec-api-errors.md`，Gateway 行为见 `arch-gateway-auth.md`）。
- 性能（测试主机 4 核 6G、真实 Runtime 镜像，各 20 次；2026-10-14 M1b 验收）：休眠 P95 2.2 秒，访问唤醒 P95 5.3 秒，`:wake` P95 6.3 秒，其中排队 ≤ 0.1 秒、容器启动到就绪约 4–6 秒、Runtime 首个响应 0.2 秒。复测方法见 `ops-deploy-compose.md` 的"端到端检查"。

## 长期未用回收（M4，D-064）

`ReclaimService`（River 周期任务，每 10 分钟，跨租户读取候选、按租户作用域判定与写入）：

- 候选：`hibernated` / `stopped`、未钉住的实例。计时起点是最近一次访问，没有访问时为创建时间；到期时间 = 起点 + `reclaim_after_days`。
- 提醒：到期前 `reclaim_notice_days` 中的每个时间点各发一次（站内信 `instance.reclaim.notice` + 邮件，发给所有者）；同时越过多个时间点只发最近的一次；记录在实例的 `reclaim_notice_ref / day / at`，实例再次活跃（起点变化）后作废。提醒写明回收时间，以及回收前会保存快照、保留期内可以恢复，或（`snapshot_on_reclaim` 为假时）数据将被删除、无法恢复；继续使用实例即可取消本次回收。
- 预计时间：实例响应中的 `reclaim_at`（只对休眠或停止、未钉住的实例给出）是到期时间；提醒晚发时实际回收相应推迟（D-064）。四个回收字段在 Admin Web 的生命周期策略表单中设置，与其他字段一样按层级合并。
- 回收：到期且最后一次（天数最小的）提醒发出后至少经过该天数（没有配置提醒时到期即回收），开始 `reclaim` 操作（系统审计 `reclaimInstance`）。`snapshot_on_reclaim` 为真时登记回收快照（类型 `reclaim`）并写入归档截止时间 = 开始时间 + `archive_retention_days`；平台没有对象存储时不回收。
- 管理员归档（`:archive`）与转移所有权（`:transfer`）见 `spec-instance-state-machine.md`"归档、恢复与转移"。

## 定时快照（M5 P1）

每 10 分钟检查一次，对开启了定时快照（`snapshot_interval_hours` > 0）的实例：

- **回收：** 只保留最近 `snapshot_retain` 份可用的定时快照，多出的从最旧的开始由系统删除。手动、重建前与回收快照不计入，也不会被删除。关闭定时快照后，已有的定时快照保留。
- **快照：** 同时满足以下条件时，开始一次 `scheduled` 类型的快照（与手动快照相同的流程，审计动作 `scheduledSnapshot`）：
  - 实例运行中、休眠或停止，并且有运行位置；
  - 距最近一份可用快照（任何类型）超过间隔，没有快照时从创建算起；
  - 之后有过访问（`last_active_at` 晚于该快照），没有变化的实例不重复快照；
  - 运行中的实例最近 30 分钟没有访问，因为快照会排空并短暂停止 T3；
  - 存储配额足够，实例上没有进行中的操作。
- **跳过：** 平台没有配置对象存储时不做任何事。

## 验证

- 合并与写入规则：`server/internal/domain/lifecycle_policy_test.go`（全部层级组合）。
- 空闲判定：`server/internal/service/idle_test.go`；`server/test/idle_integration_test.go`（注入时钟推进，含进行中回合不休眠）。
- 唤醒：`server/test/wake_integration_test.go`；`make e2e-m1b`（真实 Docker 上的休眠、匿名访问不唤醒、并发访问唤醒一次、`:wake`）。

项目管理员不能覆盖租户管理员建立的项目策略；`member_adjustable=false` 是上级约束，下级不能重新打开。`delete_pending` 仍允许钉住，但钉住不会撤销已安排的删除；撤销删除需调用 `:undelete`。
