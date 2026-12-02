# 用量计量

> 状态：有效
> 最后核对：2026-12-02（基线提交 0181304d；`GET /usage/daily` 增加 `wake_failed_count` 供概览计算唤醒成功率）。此前 2026-11-05（模型网关方案归档后更新链接）。此前 2026-10-25（外部后端上报的实际费用：租户安全策略 `record_backend_cost`（第 202 项，默认关）开启后同步写入单独的 `llm_backend_costs`（`cost_source = backend`，原始单位与金额、被冲销的目录估算），只对租户管理员（`listLlmUsageBackendCosts`），不进入事件与小时汇总（迁移 `20261025234500_llm_backend_costs.sql`）。此前同日（尝试级用量：失败切换中被替换的尝试各一条尝试用量事件 `llm_attempt_usage_events`，小时汇总的 `attempt_count`，报表与请求明细的尝试数与失败切换用量；跨小时更正：落在已汇总旧小时的账本行由 `llm_usage_rollup_marks` 触发整小时重算，保留期之外只报告；后端上报的费用不入账（迁移 `20261025150000_llm_attempt_usage.sql`）。同日模型网关路径：回复的终止事件与用量已写给客户端之后的客户端断开记 `succeeded` / `complete`，不是 `aborted`；同日 `llm_attempts.continuation` 与 Responses 回复的 `backend_request_id` 只存哈希（有状态 continuation，D-085）；同日外部连接的对账报告只读地使用 `llm_attempts.backend_trace_id`，从不更正账本；同日 `llm_attempts.backend_trace_id`：外部后端报告的请求 ID）。此前 2026-10-24（报表与 CSV 的 `group_by=custom_image`（D-084 第 90 项）；同日虚拟 Key 调用的 `caller_kind = virtual_key` 与 `virtual_key_id`；同日模型网关请求的错误分类 `plugin_disabled`：路由组成员都因插件不可用被跳过，`denied`、没有尝试记录，迁移 `20261024010000_model_gateway_plugins.sql`；用量报表与 CSV 增加自定义镜像的 `image_build_seconds` / `image_storage_gib_hours`，按实例分组时以镜像名称为标签）。此前 2026-10-23（LLM 请求明细：`listLlmUsageRequests` / `listMyLlmUsageRequests`，事件的 `first_byte_ms` 与 `client_protocol`（迁移 `20261023140000_llm_usage_request_detail.sql`）；同日 LLM 用量费用对各可见角色返回、请求 / 服务模型、小时汇总的 `served_model` 维度（迁移 `20261023100000_llm_usage_served_model.sql`）；资源用量与 LLM 用量报表游标分页）。此前 2026-10-22（与 arch-model-gateway.md 互链、Admin Web 模型用量看板已上线；同日 M6 L 阶段 3：模型网关请求按目录价格估算费用、小时汇总的路由组与费用口径维度、LLM 用量读取接口与 CSV 导出；同日模型网关路径 Anthropic / Responses 的流缺终止事件记为 `failed` / `upstream_stream`、用量 `partial`，Chat 缺 `[DONE]` 维持 `succeeded` + `partial`；同日外部 connector 连接的尝试与事件没有账户：`account_id` 分别为空字符串与空）。此前 2026-10-21（模型网关调用前持久的尝试记录 `llm_attempts` 与崩溃后的 unknown 状态；此前同日：模型请求账本；模型网关路径的路由、账户与 Token 字段，小时汇总的 Token 合计）
> 关联代码：server/internal/store/migrations/00027_usage.sql、server/internal/store/migrations/20261020080000_snapshot_storage_usage.sql、server/internal/store/queries/usage.sql、server/internal/service/usage.go、server/internal/service/usage_report.go、server/internal/nodeagent/usage.go、server/internal/store/migrations/20261021120000_llm_usage.sql、server/internal/store/migrations/20261021150000_llm_usage_model_gateway_path.sql、server/internal/store/migrations/20261021200000_llm_usage_tokens.sql、server/internal/store/migrations/20261021220000_llm_attempts.sql、server/internal/store/queries/llm_usage.sql、server/internal/service/llm_usage.go、server/internal/gateway/credential.go、server/internal/gateway/modelgateway.go、server/internal/store/migrations/20261022090000_llm_usage_cost.sql、server/internal/service/llm_usage_report.go、server/internal/domain/llm_cost.go、server/internal/store/migrations/20261023140000_llm_usage_request_detail.sql、server/internal/service/llm_usage_requests.go、server/internal/domain/llm_request_detail.go、server/internal/store/migrations/20261024010000_model_gateway_plugins.sql、server/internal/store/migrations/20261025020000_model_gateway_management_scope.sql、server/internal/store/migrations/20261025150000_llm_attempt_usage.sql、server/internal/store/migrations/20261025234500_llm_backend_costs.sql、server/internal/service/llm_backend_cost.go、server/internal/domain/llm_backend_cost.go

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
| `image_build_seconds` | 自定义镜像构建（`usage_events.kind = image_build`，构建结束时记录）的耗时，含 Runtime 发布或拉黑触发的自动重建；`instance_id` 记构建 ID、`target_id` 记构建机 |
| `image_build_vcpu_seconds` | 构建耗时 × 构建限额的 vCPU（只进入小时汇总，报表不返回） |
| `image_storage_gib_hours` | 汇总任务每次对每个镜像采样未回收的新增层（租户内按 digest 去重，共用的层只计入 ID 最小的镜像）的平均值（GiB）× 1 小时；`instance_id` 记镜像 ID，项目自用镜像带 `project_id`，租户公用镜像为空 |

维度：租户、项目、成员（实例所有者）、实例、执行目标、`target_scope`（实例所在机器属于平台资源池时为 `platform`，否则为 `tenant`；资源池见 D-072）、实例规格、沙箱等级。同一小时内规格变化时，维度取该小时最近一条事件的值。

对账：运行时长直接来自状态变化的时间戳，与实例的实际运行时长一致（集成测试要求误差小于 1 分钟，实测为同一组时间戳）。

两张表都开启 RLS：租户作用域只能读本租户的记录。汇总与清理在平台作用域中执行。

## 每日概览

`GET /usage/daily?days=7&tz=Asia/Shanghai` 按请求时区返回连续自然日；仅租户管理员或超级管理员可查询，可用 `project_id` 缩小范围。`wake_duration_ms` 为该日成功 `wake` 操作从创建到完成的总毫秒数（包含排队），`wake_duration_count` 为样本数；平均值用总耗时除以总样本数，分母为零时显示暂无数据。`wake_failed_count` 为该日结束且非用户取消（`status=failed` 且 `error_code<>CANCELLED`）的 `wake` 操作数，与 `wake_duration_count` 共同用于计算所选区间的唤醒成功率。跨日区间均按 `finished_at` 完成日归属，与运行时长的小时汇总分开计算。

## 报表与导出（M5 P3）

`GET /usage/report?group_by=…&from=…&to=…&tz=…&project_id=…` 汇总一段日期内的小时记录：

- **分组：** `project`（项目）、`member`（实例所有者）、`instance`、`target`、`instance_class`、`target_scope`（租户自有机器 / 平台资源池）、`custom_image`（自定义镜像，D-084 第 90 项）。每行带显示名，对象已删除时显示 ID。`custom_image` 只统计 `image_build_seconds` 与 `image_storage_gib_hours`（其他指标与合计为 0）：镜像存储记录的键就是镜像 ID，镜像构建记录的构建 ID 换成构建所属的镜像（构建记录已删除时保留构建 ID），显示名是镜像名称；可见范围与其他分组相同（租户公用镜像没有项目，项目管理员看不到）。
- **排序、分页与合计：** 按运行时长降序（相同时按分组键）；`page_size`（默认 50，最大 200）/ `page_token` 游标分页，有下一页时返回 `next_page_token`；`totals` 按筛选范围全量计算，不随分页变化。
- **日期：** `from` / `to` 是按 `tz` 划分的日期（含两端），默认最近 30 天，最长 366 天。
- **指标：** `UsageMetrics` 包含上表除 `image_build_vcpu_seconds` 以外的全部指标（`image_build_seconds`、`image_storage_gib_hours` 为自定义镜像，待确认第 82 项）。按 `instance` 分组时，镜像构建行的键为构建 ID、镜像存储行的键为镜像 ID，显示名都是镜像名称；租户公用镜像的记录没有项目，项目管理员的报表不含它们。
- **权限：** 租户管理员看全部；项目管理员只看所管理的项目，指定其他项目返回 `403`；其他角色 `403`。

`GET /usage/report/export` 筛选参数相同、不分页（全量），返回 CSV：第一行是表头（最后两列为 `image_build_seconds`、`image_storage_gib_hours`），指标单位与 JSON 一致；以 `= + - @` 等开头的显示名加 `'` 前缀，防止电子表格执行公式。导出写审计 `exportUsageReport`。

## 模型请求

模型请求账本（M6 L 阶段 0，方案见 [plan-model-gateway-plugins.md](../archive/plan-model-gateway-plugins.md) §5.4；模型网关的请求流程、路由与失败切换见 [arch-model-gateway.md](arch-model-gateway.md)）与上面的资源用量分开存放、分开汇总，不进入 `usage_records`、每日概览与报表；读取接口见下文“LLM 用量报表”，Admin Web 看板为“用量 → 模型用量”（`guide-admin-tenant.md`）。

**原始事件 `llm_usage_events`（保留 30 天，只追加）。** Gateway 模型凭据代换端点（`/p/`，以及开启模型网关插件时的 `/m/`，见 [arch-gateway-auth.md](arch-gateway-auth.md#模型凭据代换端点d-057)）每个请求结束后写一条终态事件（`event_kind = request_terminal`，`(tenant_id, request_id)` 唯一，重复写入忽略）：

| 字段 | 口径 |
| --- | --- |
| `tenant_id`、`project_id`、`user_id`、`instance_id` | 实例所在租户与项目；`user_id` 是实例所有者（D-066）；`caller_kind = instance`。实例外的虚拟 Key 调用（P1）为 `caller_kind = virtual_key`，`virtual_key_id` 是 Key，租户 / 项目 / 成员取自 Key，`instance_id` 是绑定的实例（没有绑定时为空字符串）；尝试记录同样带 `caller_kind` 与 `virtual_key_id`。汇总与报表不区分调用方 |
| `target_scope` | 实例所在机器属于平台资源池时为 `platform`，否则 `tenant`（同 `usage_records`） |
| `provider_id` | 代换路径为模型供应商（`mdp_`），请求被拒绝且路径中的供应商不存在时为空；模型网关路径（`/m/`）为最终尝试的连接（`mgw_`），没有发出上游请求（`403` / `404` / `400` / 无候选）时为空 |
| `route_group_id`、`revision_id`、`account_id` | 只有模型网关路径：解析到的路由组与当时的发布版本；最终尝试的账户（`mga_`，失败切换后是最后一个）；最终尝试是外部 connector 连接（如 CLIProxyAPI）时为空——凭据在连接上，外部后端的账户池由后端调度 |
| `requested_model`、`served_model`、`backend_request_id` | 只有模型网关路径：请求体中的 `model`（路由组的模型 slug，`404` 也记）；上游回答中报告的模型；上游响应的 `id`（D-076 白名单）。客户端协议为 Responses 时只保存 `sha256:` + 响应 ID 的哈希（`domain.ContinuationRef`，与 continuation 绑定的 `response_hash` 相同）：被上游保存的回复的 ID 能从上游账户读回回复内容（D-085） |
| `usage_status`、`input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_write_tokens` | 模型网关路径由 `modelgateway/meter` 从上游原始响应（含流式事件）中提取最后一次尝试的用量：上游报告了用量且回复完整结束为 `complete`；报告了部分用量但流中途结束（含 Anthropic 缺 `message_stop`、Responses 缺 `response.completed` / `response.incomplete` / `response.failed` 而正常关闭的流，此时事件同时为 `failed` / `upstream_stream`，已读到的 Token 照常记录）或流内出现错误事件为 `partial`；Chat 流只能以 `[DONE]` 判断是否完整，缺少 `[DONE]` 时记 `succeeded` + `partial`（已知限制：New API 等中继在上游中断时会自己补出 `[DONE]`，此时记为 `complete`）。跨协议转换时按上游协议判断；没有报告用量为 `unknown`，此时 Token 列为空（不能当作 0）。`cache_write_tokens` 是缓存写入合计（Anthropic 的 5 分钟与 1 小时写入之和）。代换路径一律 `unknown` |
| `status` / `error_class` | `succeeded`；`failed`（`upstream_http` 上游返回 ≥ 400——模型网关路径包括凭据被拒与限流、`upstream_unreachable` 没有拿到上游响应或没有可用候选、`upstream_stream` 响应中途中断、流内错误，或 Anthropic / Responses 的流在终止事件之前结束、`bad_request` 路径越界或请求体不合法、`internal` 解析凭据出错）；`denied`（`403`；模型网关路径的模型不可用 `404`；模型网关路径路由组的成员都因插件对租户不可用被跳过时 `403` / `plugin_disabled`，不调用上游、没有尝试记录）；`aborted`（`client_aborted`，客户端在响应结束前断开；模型网关路径以回复的结尾是否已经写给客户端为界：Anthropic `message_stop`、Responses `response.completed` / `response.incomplete`、Chat `[DONE]` 或 `finish_reason` 与 `usage` 都已送达之后客户端才断开——如 Codex 收到 `response.completed` 即关闭流、早于 Gateway 读到上游的 `[DONE]` / EOF——记 `succeeded`、用量 `complete`；代换路径不读正文，上游结束前断开一律 `aborted`） |
| `status_code` | 写给实例的状态码 |
| `method`、`protocol_path` | HTTP 方法（其他方法记 `other`）；路径类别 `messages` / `chat_completions` / `responses` / `models` / `embeddings` / `other`，模型网关路径（`/m/{protocol}/…`）为 `model_gateway`，不记完整路径 |
| `latency_ms`、`bytes_in`、`bytes_out` | 从收到请求到响应结束的毫秒数；请求与响应正文的字节数（只计数，不读取内容） |
| `first_byte_ms` | 从收到请求到向实例写出首个上游响应字节（状态行或正文）的毫秒数，与 `latency_ms` 同一起点（只计时，不读正文）；拒绝、上游不可达（Gateway 自己写的 `502`）、模型网关没有插件写出上游响应（全部候选失败后 OpenGent 写的错误）时为空。2026-10-23 之前的事件为空 |
| `client_protocol` | 实例内 Agent 的客户端协议 `anthropic` / `responses` / `chat`：模型网关路径取自 `/m/{protocol}`，代换路径按 `protocol_path`（`messages` / `responses` / `chat_completions`）归类，`models`、`embeddings` 等无法判断时为空。2026-10-23 之前的事件为空 |
| `attempt_id` | 只有模型网关路径：最后一条尝试（`llm_attempts`，见下文）；没有调用过上游时为空 |
| `price_snapshot`、`cost_status`、`cost_amount`、`cost_currency`、`cost_source` | 只有模型网关路径（有路由组）：见下文“费用”；代换路径与没有解析到路由组的请求全部为空 |
| `occurred_at` | 请求结束时间 |

代换路径不读正文，因此 Token、费用、模型、路由与账户列为空，`usage_status = unknown`（不能当作 0）。模型网关路径填写路由、账户、模型、Token 与费用（上表）；一个请求只有一条终态事件，它的 Token 与费用只是**最后一条尝试**的；每次上游尝试另记在 `llm_attempts`，失败切换中被替换的尝试的用量记在尝试用量事件（下文）。事件不含请求 / 响应正文、请求头的值与上游错误详情（D-057、D-076）。

**尝试记录 `llm_attempts`（保留 30 天，M6 L 阶段 1）。** 模型网关（`/m/`）每次调用上游之前，先在租户作用域写入一条尝试记录（`lat_`），写不进去就不调用上游，请求以 `503 UNAVAILABLE` 结束（终态事件 `failed` / `internal`，"调用前持久"，plan §5.4）。同一请求的每次失败切换是同一 `request_id` 下的一条新记录（`attempt_no` 从 1 递增；`(tenant_id, request_id, attempt_id)` 与 `(tenant_id, request_id, attempt_no)` 唯一）。账户凭据被拒等没有真正发出上游请求的候选不记。外部 connector 连接的尝试 `account_id` 为空字符串；尝试结束时记录后端在响应头报告的请求 ID `backend_trace_id`（New API `X-Oneapi-Request-Id`、Sub2API `X-Client-Request-ID`，成功与错误回复都记，没有时为空，迁移 `20261025020000_model_gateway_management_scope.sql`），供与后端日志按请求对账；`continuation` 为 `true` 表示请求继续上游已保存的回复（Responses 的 `previous_response_id`），此时 `revision_id` 是绑定的发布版本而不是当前发布版本（迁移 `20261025050000_model_continuation_bindings.sql`，见 [arch-model-gateway.md](arch-model-gateway.md#有状态-continuation)）。外部连接的对账报告（`GET /model-gateway/providers/{id}/reconciliation`，PR E.6，规则见 [arch-model-gateway.md](arch-model-gateway.md#外部连接的管理通道)）只读地读取连接在范围内开始的尝试（连同请求最后一次尝试的 Token 与目录估算费用）与后端上报的逐条记录比对，**从不更正**尝试、事件与小时汇总，后端上报的数字也不写入账本。

| 状态 | 含义与转换 |
| --- | --- |
| `dispatching` | 调用上游之前写入 |
| `succeeded` / `failed` / `aborted` | 尝试结束：首字节之前失败、切换到下一个候选时，在下一条开始前写入；最后一条与请求终态事件在同一事务提交（事件没有写入时单独写）。`error_class` 与请求终态同一套分类（不含 `denied`），`status_code` 是上游状态码（成功时为写给实例的状态码，没有上游响应时为空），`wrote` 表示已向实例写出字节（此后不再切换），`first_byte_ms` 是从发出到写出首字节的耗时，`latency_ms` 是尝试耗时 |
| `unknown` | 进程崩溃、或终态没有写入：开始早于 `model_gateway.attempt_unknown_after`（默认 1 小时，最短 5 分钟）仍为 `dispatching` 的记录，由 `usage_rollup` 周期任务（控制面启动时执行一次，之后每 10 分钟）逐租户标为 `unknown`。结果无法确认、待对账，不自动重放，也不能当作未消费；之后若仍拿到结果（实为超过阈值的长请求），终态照常写入。已是终态的记录不再改写 |

记录只有元数据：归属（租户、项目、成员、实例、`target_scope`）、路由组与发布版本、连接与账户、请求的模型 slug、状态、错误类别、状态码与耗时；不含正文、请求头值与凭据（D-076、D-078）。首字节之后不再写中间状态：进程在流式回答中途崩溃时记录保持 `dispatching`，随后变为 `unknown`。

**尝试用量事件 `llm_attempt_usage_events`（保留 30 天，只追加，M6 L 阶段 3）。** 模型网关失败切换时，被替换的尝试（首字节之前失败、切换到下一个候选；不是请求的最后一条尝试）在写终态的同一事务中追加一条尝试用量事件，`(tenant_id, request_id, attempt_id)` 唯一，重试与重复写入忽略（第一次写入为准）。归属（租户、项目、成员、实例、调用方、`target_scope`）、路由组与版本、连接与账户、请求模型、`attempt_no` 由 `INSERT … SELECT` 从该尝试的 `llm_attempts` 记录复制，不取调用方的值（在其他租户的作用域写入时 RLS 下找不到尝试，不写入）；Token、`usage_status`、`served_model` 由 `modelgateway/meter` 从该尝试的上游响应提取（规则同终态事件，没有报告为 `unknown`、Token 为空），费用按该尝试所用成员的目录价格估算（同下文“费用”，`estimated` / `unpriced`）。最后一条尝试的用量仍在终态事件上、不写尝试用量事件，因此一次尝试的 Token 与费用只记一次。可切换的失败是上游 HTTP 错误、凭据被拒、限流与不可达（首字节之后不再切换），它们通常没有报告用量，事件多为 `unknown`，仍计入尝试数；报告了用量（上游已经消费）时 Token 与费用照常计入（plan §5.4：已发生的失败尝试费用仍需计入）。事件只有元数据，应用角色不能 `UPDATE`。

**费用（M6 L 阶段 3，plan §5.4、§11 第 7 项）。** 模型目录条目可以设置价格（`price`：统一为 `USD`；省略币种字段时按 `USD`；每百万 Token 的输入、输出、缓存读、缓存写价格，十进制字符串、最多 10 位小数、不超过 1,000,000；输入与输出必填，缓存价格可省略），存于 `model_catalog_entries.price_snapshot`。Gateway 每次请求解析路由时读取目录条目的当前价格，终态事件按最后一条尝试所用条目的价格估算（`domain.EstimateLLMCost`）：

| 情形 | `cost_status` | 金额 |
| --- | --- | --- |
| 有价格，`usage_status` 为 `complete` 或 `partial`（`partial` 按已报告的 Token） | `estimated`，`cost_source = catalog_estimate` | 输入 × 输入价 + 输出 × 输出价 + 缓存读 × 缓存读价 + 缓存写 × 缓存写价，除以 1,000,000；定点数，保留 12 位小数（四舍五入，半数远离零）；四类 Token 互不包含 |
| 条目没有价格；用量 `unknown`（失败、流中断未报告用量等）；有缓存读 / 写 Token 但缺少对应价格 | `unpriced` | 空（未知，不是 0），不按输入价格猜测 |
| 代换路径、没有解析到路由组 | 空 | 空 |

`price_snapshot` 保存当时的价格与目录条目 ID（`catalog_entry_id`），之后修改或删除价格只影响新请求，看板不追溯历史价格。金额是按目录价格的**美元（USD）内部估算**，不是供应商账单、不能用于结算；不处理税费、折扣与汇率。历史上若存在非 USD 快照，迁移不改数据，新的价格写入会被拒绝；实际部署库应只有 USD。事件与小时汇总中只有这一种费用口径（`cost_source = catalog_estimate`），`cost_basis`、`raw_amount / raw_unit / conversion_rule_version` 为空：外部后端上报的费用（Sub2API 标准 / 实际费用、New API 额度点数）默认按产品决定 162、166（D5）**不写入账本**、不分摊到成员，只在租户管理员的外部连接“额度与用量”“对账”页实时读取并分列口径与原始单位（见 [arch-model-gateway.md](arch-model-gateway.md#外部连接的管理通道)），因此事件中没有后端计价（`priced`）、订阅配额（`quota`）与对账更正事件。租户可以开启“记录后端实际费用”，见下文“后端实际费用”。失败切换中被替换的尝试的费用见上文“尝试用量事件”。Anthropic 1 小时缓存写入（2 倍输入价）与 5 分钟写入使用同一缓存写价格。

**后端实际费用 `llm_backend_costs`（第 202 项，默认不记录，保留 30 天）。** 租户安全策略 `record_backend_cost`（默认 `false`，租户管理员，写 `setTenantSecurityPolicy` 审计）开启后，租户管理员可以对具备 `usage.reconcile` 能力的 New API / Sub2API 外部连接同步后端费用（`syncModelGatewayProviderBackendCosts`，范围规则同对账报告：UTC 日期、最多 7 天、近 30 天内）；部署配置 `model_gateway.backend_cost_sync_interval`（默认 `0` 不做；1–24 小时）大于 0 时另有周期同步（River 任务 `backend_cost_sweep` 每 10 分钟检查，只同步开启了开关的租户中申请了管理级别的启用连接，距上次同步满间隔时同步昨天与今天，系统审计）。同步读取与对账报告相同的后端逐条记录，按后端请求 ID 对上本租户这个连接在范围内开始的尝试（`backend_trace_id`），每条后端请求一行（`(tenant_id, provider_id, backend_trace_id)` 唯一，再次同步更新数字、不重复计算）：`cost_source = backend`，原始单位 `raw_unit`（Sub2API `usd`、New API `quota_points`）与币种，实际扣除 `actual_amount`（Sub2API `actual_cost`、New API 额度点数）、标准费用 `standard_amount`（Sub2API），换算后的美元 `actual_usd`（Sub2API 即实际扣除；New API 连接打开 `reconcile_quota_per_unit` 且后端报告了 QuotaPerUnit 时按它换算，记下所用的 `quota_per_unit`），以及该尝试的目录估算 `estimate_amount`（请求的最后一条尝试取终态事件、被替换的尝试取尝试用量事件，只取 `estimated` 的美元估算）——报表中它被后端费用替代（“已冲销”），终态事件、尝试用量事件与小时汇总中的估算不删除、不改写。没有对上尝试的后端记录不记录。行只有请求 / 尝试 ID、后端请求 ID 与连接，没有成员、项目与实例，不分摊到成员；成员与项目管理员看到的请求明细、报表与 `/me` 的数字不变。读取 `listLlmUsageBackendCosts`（`GET /usage/llm/backend-costs`，只有租户管理员与租户视图中的超级管理员，项目管理员、审计员与成员 `403`，其他租户 `404`）：UTC 日期，默认最近 7 天、最长 30 天，按尝试开始时间倒序游标分页，`totals` 按连接与原始单位合计（不同单位不相加）。关闭开关后不再同步，已记录的行仍可读取，按 `started_at` 30 天后与尝试记录一起清理。表开启 `FORCE` RLS，写入与读取都在所属租户的作用域内。

**小时汇总 `llm_usage_hourly`（保留 13 个月）。** 与资源用量共用 River 周期任务 `usage_rollup`，逐租户在租户作用域内汇总已结束的小时：从租户最近已汇总小时的前一小时开始重算（覆盖整点附近才提交的事件），首次从保留期起点开始；只重算有事件的小时，保留期起点所在、事件已部分清理的小时不再重算。每个小时整体重算：在同一事务中删除该小时的跨小时更正标记与全部汇总行，再按维度 `(user_id, project_id, instance_id, provider_id, requested_model, served_model, route_group_id, cost_currency, cost_basis, cost_source, cost_status)` 写入新的合计（唯一键带上 `tenant_id` 与 `period_start`，空值视为相同），重跑与重复事件（终态事件按 `(tenant_id, request_id)`、尝试用量事件按 `(tenant_id, request_id, attempt_id)` 去重）都不放大。汇总的输入是终态事件与尝试用量事件：终态事件增加请求数、失败 / 拒绝 / 中止数、耗时、字节与 `usage_reported_count`；尝试用量事件只增加 Token、费用与尝试数，归属它自己的连接、账户与服务模型（按连接分组时，被替换的尝试的连接请求数为 0 而尝试数、Token 与费用不为 0，各连接请求数之和等于业务请求数）。`attempt_count` = 带最后一条尝试的终态事件数 + 尝试用量事件数（上游尝试数；崩溃后为 `unknown`、没有终态的尝试不计）。一个事件只有一种费用口径，因此请求数与 Token 不会因口径维度重复计数；`cost_amount` 是 `estimated` 事件的金额合计（其余口径为 0）。`request_count` 是全部终态请求，`failed_count`、`denied_count`、`aborted_count` 分别计数、互不包含；`latency_ms`、`bytes_in`、`bytes_out` 为合计（平均耗时 = `latency_ms / request_count`）；`usage_reported_count` 是 `usage_status` 不为 `unknown` 的请求数，`input_tokens`、`output_tokens`、`cache_read_tokens`、`cache_write_tokens` 是这些请求（最后一条尝试）与报告了用量的被替换尝试的 Token 合计（覆盖率 = `usage_reported_count / request_count`）；`target_scope` 取该小时最近一条事件的值。模型网关路径的 `provider_id` 是连接（`mgw_`）、`model`（即 `requested_model`）是请求的模型 slug、`served_model` 是上游报告的实际模型、`route_group_id` 是路由组。升级前已汇总的小时没有路由组、费用口径与 `served_model` 维度（为空）、`attempt_count` 为 0，重算时整小时替换。

**跨小时更正（plan §5.4）。** 汇总只自动重算租户最近已汇总小时的前一小时起的小时；账本行（终态或尝试用量事件）落在更早的小时（写入时数据库时间两小时之前开始的小时，例如写入重试或晚到的事件）时，写入方在同一事务中向 `llm_usage_rollup_marks`（`(tenant_id, period_start)`，FORCE RLS）写入标记（`ON CONFLICT DO UPDATE`，持有行锁）；重复写入（唯一键冲突、没有新行）不标记。`usage_rollup` 每次另外取出早于当前小时的标记：在原始事件保留期之内（不早于上文的保留期起点）的小时整体重算——重算事务先删除标记再读取事件，与之并发的写入要么在删除之前提交（被读到），要么在之后写入新标记（下一次汇总重算），不会漏算，重跑不放大；保留期起点之前的标记不重算（原始事件已部分清理，重算会把合计改小），只记 Warn 日志 `late model usage outside the raw event retention window was not applied to the hourly rollup`（租户、小时）报告差异并删除标记，已有的小时汇总不变。

**清理与权限。** 控制面每 10 分钟逐租户删除早于 30 天的事件、尝试用量事件与尝试记录（尝试按 `started_at`）、早于 13 个月的小时汇总。这些表与跨小时更正标记都开启 `FORCE` RLS（策略同 `usage_events`），写入、汇总、标记 `unknown` 与清理都在所属租户的作用域内执行，只有列出租户使用平台作用域；应用角色不能 `UPDATE` 事件与尝试用量事件（尝试记录需要改状态，可以 `UPDATE`）。租户删除时级联删除。

## 请求明细（2026-10-23）

产品负责人 2026-10-23 决定提供 LLM 请求明细（类似 New API 的“使用日志”）：`listLlmUsageRequests`（`GET /usage/llm/requests`）与 `listMyLlmUsageRequests`（`GET /me/llm-usage/requests`，本人），每个终态事件一行，按 `(occurred_at, event_id)` 倒序游标分页（`page_size` 默认 50、最大 200）。数据直接来自原始事件 `llm_usage_events`，因此**只有最近 30 天**有明细；更早的用量只在小时汇总与报表中。筛选：`from`、`to`、`tz`（同报表，按 `tz` 划分日期、最长 366 天）、`project_id`、`user_id`（只有租户接口）、`model`（精确匹配请求模型或服务模型）、`status`。可见范围与费用同下文“LLM 用量报表”的表格（`service.llmUsageView` 共用）：租户管理员 / 超级管理员与审计员全租户，项目管理员只看所管理的项目（不管理的项目 `403`、看不到的 `404`），其他成员 `403`、只能用 `/me`（`/me` 不接受 `user_id`），其他租户 `404`。

| 列 | 字段 | 来源与口径 |
| --- | --- | --- |
| 时间 | `occurred_at` | 请求结束时间（RFC 3339 UTC，界面按统计时区显示到秒） |
| 项目、成员 | `project_id` / `project_label`、`user_id` / `member_label` | 事件归属；显示名同报表（项目名、“名字 <邮箱>”），对象已删除时为 ID |
| 应用 | `app`、`client_protocol`、`protocol_path` | 由客户端协议推断（平台不读请求头与正文）：`anthropic` → `claude_code`，`responses` → `codex`，`chat` → `qwen_code`（Runtime 中只有 Claude Code 用 Anthropic Messages、只有 Codex 用 Responses，Chat 是 Qwen Code 等 OpenAI 兼容的 ACP Agent）。协议取事件的 `client_protocol`，旧事件按 `protocol_path` 推断；仍无法判断时（代换路径的 `models` 等）按代换供应商类型推断——`anthropic` 类型只供 Claude Code，`openai` 类型 Codex 与 Qwen Code 都用、不推断；`app` 为空时界面显示协议或接口类别 |
| 模型 | `requested_model`、`served_model` | 请求模型；服务模型不同时一并显示。代换路径没有模型 |
| 新增输入、输出、缓存命中 | `input_tokens`、`output_tokens`、`cache_read_tokens` | 事件的 Token（四类互不包含，输入不含缓存读写）；`usage_status = unknown` 时省略（界面“—”，不是 0） |
| 成本 | `cost_usd` | `cost_status = estimated` 的美元内部估算金额（最多 12 位小数、去掉末尾的 0）；未计价与代换路径省略 |
| 速度 | `tokens_per_second` | `output_tokens ÷ ((latency_ms − first_byte_ms) / 1000)`；没有报告输出 Token、输出为 0、没有首字节耗时或首字节之后没有耗时时省略 |
| 首字 | `first_byte_ms` | 事件的 `first_byte_ms`；旧事件回退到最后一条尝试（`llm_attempts.first_byte_ms`，从该尝试发出算起） |
| 耗时 | `latency_ms` | 事件总耗时 |
| 状态 | `status`、`error_class`、`status_code` | 终态与错误类别、写给实例的状态码 |
| 尝试 | `attempt_count`、`failover_usage` | 上游尝试数（`llm_attempts` 中该请求的记录数，模型网关路径；代换路径与没有调用上游时省略）；失败切换中被替换的尝试的用量合计（尝试用量事件：尝试数、报告了用量的尝试数、四类 Token（没有报告时省略）与有估算费用的尝试的 `cost_usd`；没有被替换的尝试时省略）。行上的 Token 与成本只是最后一条尝试的 |

响应只有上述元数据：不返回连接账户、上游响应 ID、价格快照、请求头与任何正文。

## LLM 用量报表（M6 L 阶段 3）

接口（tag `llm-usage`）：`getLlmUsageOverview`（`GET /usage/llm`，合计与按天，没有请求的日期为 0）、`getLlmUsageReport`（`GET /usage/llm/report?group_by=member|project|provider|model|route_group|day`，游标分页）、`exportLlmUsageReport`（`…/report/export`，全量 CSV）、`getMyLlmUsage`（`GET /me/llm-usage`，本人的合计与按天）。参数 `from`、`to`、`tz`、`project_id` 与资源用量报表相同（默认最近 30 天、最长 366 天、按 `tz` 划分日期；`service.newReportWindow` 共用），数据来自小时汇总，最近一小时可能尚未汇总。指标为请求数、失败 / 拒绝 / 中止数、上游尝试数（`attempt_count`）、报告了用量的请求数、四类 Token（含被替换尝试的 Token）与平均耗时；`provider` 的显示名是连接或单连接模型供应商的名称，`route_group` 为“名称 (slug)”，`model` 按请求模型分组，行中返回 `requested_model` 与 `served_model`（同一请求模型对应多个服务模型时 `served_model` 为空，按其他维度分组时两者都不返回）；没有供应商 / 模型 / 路由组的请求（未路由的拒绝、代换路径没有路由组）键为空字符串。报表不含账户维度，不返回账户或外部账户标识。所有可见角色（租户管理员、超级管理员、审计员、项目管理员及成员自己的 `/me`）都返回费用；`cost_visible` 为兼容旧客户端保留且恒为 `true`。

可见范围（plan §11 第 5、7 项，`authz.ModelUsageRead`、`ProjectReadModelUsage`；费用随可见范围返回，不单独授权）：

| 调用者 | 租户报表与导出 | 费用 | `/me/llm-usage` |
| --- | --- | --- | --- |
| 租户管理员、超级管理员 | 全租户 | 有 | 本人，有费用 |
| 审计员 | 全租户（只读，可按成员） | 有 | 本人，有费用 |
| 项目管理员 | 只限所管理的项目；指定不管理的项目 `403`，看不到的项目 `404` | 有 | 本人，有费用 |
| 其他成员 | `403` | — | 本人（可按自己所属的项目筛选），有费用 |
| 其他租户的成员 | `404` | — | `404` |

费用（`cost`、`total_cost`）统一为 USD：估算金额（十进制字符串，含被替换尝试的估算费用）与有估算费用的请求数（被替换的尝试不计入），另有 `unpriced_request_count`（没有估算费用的请求，费用未知）。`getLlmUsageReport` 与资源 `GET /usage/report` 使用 `page_size`（默认 50，最大 200）、`page_token` 和 `next_page_token` 游标分页（排序同上：按日期分组时按日期升序，其余按请求数降序、相同时按分组键），`totals` 与 `total_cost` 始终按筛选范围全量计算；CSV 第一行是表头并始终全量导出，`avg_latency_ms` 之后是 `attempt_count`，另包含 `estimated_cost_USD` 与 `unpriced_request_count`，模型分组另外包含 `requested_model` 与 `served_model`；显示名做公式注入转义；导出写审计（`exportLlmUsageReport`，参数含日期范围、分组、行数与费用可见性）。
