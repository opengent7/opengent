# 用量计量

> 状态：有效
> 最后核对：2026-10-20（快照存储计量、平台资源池维度）
> 关联代码：server/internal/store/migrations/00027_usage.sql、server/internal/store/migrations/20261020080000_snapshot_storage_usage.sql、server/internal/store/queries/usage.sql、server/internal/service/usage.go、server/internal/service/usage_report.go、server/internal/nodeagent/usage.go

需求见 PRD §6.9。采集与按小时汇总；`GET /usage/daily` 供管理概览使用，`GET /usage/report` 与 CSV 导出提供报表（M5 P3）。不计费。表结构以迁移为准，这里说明口径。

## 原始事件 `usage_events`（保留 30 天）

| kind | 来源 | 含义 |
| --- | --- | --- |
| `running` | `agent_instances` 上的触发器 | 实例进入 `running` 时开始一段区间（记下当时的 CPU、内存、规格、沙箱等级、执行目标、所有者），离开 `running` 时写入 `ended_at`。时间是状态变化所在事务的时间 |
| `wake` | `operations` 上的触发器 | `wake` 操作变为 `succeeded`（显式唤醒与访问唤醒都是 `wake` 操作） |
| `storage` | Node Agent 每 30 分钟上报 `VolumeUsage` | 实例全部持久卷占用的字节数（`docker system df` 的卷用量）。控制面只接受上报节点上的实例，采样时间取控制面时钟 |
| `snapshot_storage` | 控制面汇总任务每次执行时采样 | 实例在对象存储中的快照字节数：v1 快照计整体包，v2 快照计索引，pack 按实例计一次（多个快照共用）。`uploading` / `available` / `failed` 的快照计入（对象仍占空间），`pending` 与正在删除的 pack 不计 |

用触发器记录运行区间，任何改变实例状态的代码路径都会计量。迁移时已在运行的实例从迁移时刻开始计量。仍在运行的区间不会被清理。

## 小时汇总 `usage_records`（保留 13 个月）

River 周期任务 `usage_rollup`（选主节点，每 10 分钟，启动时也执行一次）汇总每个已结束的小时，并重新计算最近 2 个小时，以覆盖晚到的样本。汇总按 `(tenant_id, instance_id, metric, period_start)` 幂等覆盖。进度记录在 `usage_rollup_state`；控制面停机后补算，每次最多 14 天。

| metric | 计算 |
| --- | --- |
| `instance_running_seconds` | 运行区间与该小时重叠的秒数之和；仍在运行的区间计到小时结束 |
| `vcpu_seconds` | 重叠秒数 × 区间开始时的 vCPU（`cpu_millis / 1000`） |
| `memory_gib_seconds` | 重叠秒数 × 区间开始时的内存（GiB） |
| `storage_gib_hours` | 该小时内卷用量样本的平均值（GiB）× 1 小时；没有样本的小时不产生记录（例如节点离线） |
| `wake_count` | 该小时内成功唤醒的次数 |
| `snapshot_storage_gib_hours` | 该小时内快照存储样本的平均值（GiB）× 1 小时，口径同 `storage_gib_hours`；控制面停机的小时没有样本 |

维度：租户、项目、成员（实例所有者）、实例、执行目标、`target_scope`（实例所在机器属于平台资源池时为 `platform`，否则为 `tenant`；资源池见 D-072）、实例规格、沙箱等级。同一小时内规格变化时，维度取该小时最近一条事件的值。

对账：运行时长直接来自状态变化的时间戳，与实例的实际运行时长一致（集成测试要求误差小于 1 分钟，实测为同一组时间戳）。

两张表都开启 RLS：租户作用域只能读本租户的记录。汇总与清理在平台作用域中执行。

## 每日概览

`GET /usage/daily?days=7&tz=Asia/Shanghai` 按请求时区返回连续自然日；仅租户管理员或超级管理员可查询，可用 `project_id` 缩小范围。`wake_duration_ms` 为该日成功 `wake` 操作从创建到完成的总毫秒数（包含排队），`wake_duration_count` 为样本数。平均值用总耗时除以总样本数，分母为零时显示暂无数据；失败或未完成操作不计入。跨日区间按完成日归属，与运行时长的小时汇总分开计算。

## 报表与导出（M5 P3）

`GET /usage/report?group_by=…&from=…&to=…&tz=…&project_id=…` 汇总一段日期内的小时记录：

- **分组：** `project`（项目）、`member`（实例所有者）、`instance`、`target`、`instance_class`、`target_scope`（租户自有机器 / 平台资源池）。每行带显示名，对象已删除时显示 ID。
- **排序与合计：** 按运行时长降序，另附合计。
- **日期：** `from` / `to` 是按 `tz` 划分的日期（含两端），默认最近 30 天，最长 366 天。
- **权限：** 租户管理员看全部；项目管理员只看所管理的项目，指定其他项目返回 `403`；其他角色 `403`。

`GET /usage/report/export` 参数相同，返回 CSV：第一行是表头，指标单位与 JSON 一致；以 `= + - @` 等开头的显示名加 `'` 前缀，防止电子表格执行公式。导出写审计 `exportUsageReport`。
