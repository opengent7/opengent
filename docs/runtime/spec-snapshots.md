# 实例快照

> 状态：有效
> 最后核对：2026-12-13（基线提交 42a7a515；同步 D-144 对 D-058 同实例复合外键加固与跨实例 Fork 一次性恢复授权 `snapshot_restore_grants`）
> 关联代码：`server/internal/snapshot/`、`server/internal/lifecycle/`、`server/internal/service/`、`server/internal/oginit/`、`server/internal/runtimeagent/`、`server/internal/store/queries/snapshots.sql`、`server/internal/store/queries/ephemeral_and_fork.sql`

需求来源：PRD §5.3.7；数据驻留规则见 D-017、D-047。接口以 `openapi.yaml` 的 `snapshots` 标签为准，表结构以迁移为准。本文只写语义。实例侧的打包、加密与直传（S3）见下文"实例侧格式与流程"；`:snapshot`、`:rebuild` 的生命周期操作（S4）见"快照与重建操作"。

## 内容与数据驻留

- 快照是实例持久卷（`/home/agent` 与 `/workspace`）在实例侧打包并加密后的密文，由实例用预签名 URL 直接写入对象存储的租户前缀（`tenants/<租户>/instances/<实例>/…`，`objectstore.TenantScope`），数据不经控制面中转。当前支持两种存储格式：
  - **格式 v1（分段整包，旧版 Runtime 回退）**：`tar + zstd` 整体压缩并分块 AES-256-GCM 加密，每份快照独立生成数据密钥（封装于 `snapshots.wrapped_key`），对象写入 `tenants/<租户>/instances/<实例>/snapshots/<快照>/<段序号>`。
  - **格式 v2（FastCDC 内容切块去重，现代 Runtime 默认）**：未压缩有序 tar 流做 FastCDC 内容切块并逐块 `zstd + AES-256-GCM` 加密；使用**实例级**快照主密钥（封装于 `agent_instances.snapshot_key`，HKDF 派生块 ID/加密/索引密钥），新块写入共享 pack（`tenants/<租户>/instances/<实例>/packs/<快照 ID>-<序号>`），每份快照写入独立加密索引（`…/snapshots/<快照>/index`）。
- 对象键与封装后的密钥只在控制面与实例之间使用，**任何 API 接口都不返回**。控制面不保存、不解包快照内容。
- 快照不含密钥（tmpfs，重建后重新注入）与 Agent Package。

## 实例侧格式与流程（M2 S3，D-055）

- **一致性**：打包前 T3 必须已停止（og-init 拒绝在 T3 运行时打包或恢复）。运行中的实例由控制面先排空，Runtime Agent 再经 og-init 停止 T3（Agent CLI 与终端是 T3 的子进程，一同停止）；容器与 og-init、Runtime Agent 继续运行。已停止的实例只启动容器、不下发配置（T3 只在收到配置后启动）。恢复在目标卷上、下发配置之前进行；OpenSandbox 可复用独立保留的卷，完整恢复来源在覆盖前已持久化保护。
- **打包**：og-init 以 agent 身份运行 `og-init snapshot-pack`，把 `/home/agent` 与 `/workspace` 打包为 tar（顶层目录 `home/`、`workspace/`；只含目录、普通文件与符号链接，符号链接不跟随，保留权限位与修改时间，不保留属主）并以 zstd 压缩；明文以分帧的流（`oginit/stream.go`，以结束帧加 JSON 响应收尾，能区分中途失败）经 init.sock 交给 Runtime Agent。目录枚举后若遇到名称以 `.og-tmp-` 开头的原子写临时**普通文件**在 `Info` 或 `Open` 时因并发 rename 已消失（`ENOENT`），打包会跳过该临时文件而不中断；仍存在的 `.og-tmp-*` 文件照常归档，目录、符号链接、其他文件名以及非 `ENOENT` 错误保持原有失败语义。
- **加密**：Runtime Agent 以本快照的数据密钥分块（1 MiB）AES-256-GCM 加密：格式头 `OGSNAP1` + 4 字节随机 nonce 前缀，每块 nonce 为前缀 ‖ 块序号，附加数据为固定前缀 ‖ 快照 ID ‖ 结束标记；最后一块带结束标记，其后不能有数据，因此截断、重排、替换或拼接其他快照的块都会被发现。
- **上传**：密文切成固定大小的段（默认 32 MiB），每段用控制面签发的一个短时效、单对象预签名 PUT 上传（键 `tenants/<租户>/instances/<实例>/snapshots/<快照>/<段序号>`），数据不经控制面中转；实例经出站代理（`OPENGENT_EGRESS_PROXY`）访问对象存储。出站代理拒绝 CONNECT 时（例如沙箱实例刚连上隧道、出站策略还没下发），上传与下载按退避重试，最多 30 秒。预签名地址的数量按实例磁盘规格预先签发，段数超过地址数时失败。
- **恢复**：逆过程：按顺序以预签名 GET 下载各段、解密校验，再由 og-init 以 agent 身份运行 `og-init snapshot-unpack` 解包。解包经 `os.Root`：拒绝 `..`、绝对路径、未知顶层目录、设备与硬链接，不会经由归档中的符号链接写到目录之外，去掉 setuid / setgid 位。
- **恢复暂存空间**：每个目标卷需要额外空间容纳该卷的完整解包快照。普通失败只清理本次创建的暂存目录；进程被强制终止可能留下暂存数据占用空间，后续成功恢复会在精确替换目标内容时清除残留。空间不足时恢复失败并保留原文件与受保护来源，不能按目录名前缀批量删除可能属于用户的文件。
- **Runtime Agent 接口**（控制端口，只接受平台组件证书）：`POST /v1/snapshot`（快照 ID、数据密钥、段大小、预签名 PUT 地址）与 `POST /v1/restore`（快照 ID、数据密钥、预签名 GET 地址）启动异步任务，返回 202；同一快照的重复请求沿用已有任务，同时只运行一个任务；`GET /v1/snapshot`、`GET /v1/restore` 返回最近一次任务的状态、段数与密文大小。错误信息不含预签名地址与密钥。
- **安全恢复握手**：og-init 与 Runtime Agent 的状态需报告 `restore_protocol=staged-v1`，控制面才下发恢复；成功作业也必须带同一完成标记。文件与目录同步落盘后才报告成功。旧镜像未报告能力、或升级前的旧作业仅返回 `succeeded` 时，控制面报告 `RESTORE_FAILED` 并保留来源保护，不能把覆盖式解包当成安全恢复。

## 格式 v2：按内容切块与去重（M2 S6，D-058）

新快照在 Runtime Agent 报告支持时（`GET /v1/status` 的 `snapshot_formats` 含 2）使用格式 v2，否则（旧版 Runtime）使用上文的格式 v1；已开始的快照重试时保持原格式。v1 快照照常恢复与删除，不参与去重。

- **流**：og-init 以 agent 身份输出未压缩的 tar 流（`snapshot-pack --raw`，条目按路径排序；整体压缩会让一处改动影响之后的全部字节，无法去重）。
- **切块**：Runtime Agent 在明文流上做 FastCDC 内容切块（最小 512 KiB、平均 2 MiB、最大 8 MiB，滚动哈希表由固定种子生成）：插入或修改少量字节只影响附近的块。
- **密钥**：每个实例一个快照密钥（`agent_instances.snapshot_key`，主密钥信封封装，绑定 `snapshot:<租户>:instance:<实例>`；第一份 v2 快照时生成），以 HKDF-SHA256 派生块 ID 密钥、块加密密钥与索引密钥。块 ID = HMAC-SHA256(块 ID 密钥, 明文块)，存储方不能用已知内容的哈希确认它是否存在。每块先 zstd 再 AES-256-GCM（随机 nonce，附加数据为块 ID），恢复时解密后再校验块 ID，换位与替换都会被发现。
- **pack**：新块追加写入约 64 MiB 的 pack，对象键 `tenants/<租户>/instances/<实例>/packs/<快照 ID>-<序号>`；名额由控制面按磁盘规格预先分配并签发预签名 PUT，实例只上传写满的 pack。
- **索引**：每份快照一个完整的加密索引（`…/snapshots/<快照>/index`，附加数据绑定快照 ID），按流的顺序列出全部块（块 ID、pack、偏移、长度、明文长度）。控制面为同一实例最近一份可用的 v2 快照的索引签发预签名 GET，Runtime Agent 解密后只上传其中没有的块；前一份索引读不出来时退回全量。
- **完成**：Runtime Agent 只回报本快照引用的 pack 名、新 pack 与大小、索引大小（不含块 ID）。控制面校验引用的 pack 都是本快照新写入或实例已有的，登记新 pack（`snapshot_packs`）与引用（`snapshot_pack_refs`）；`size_bytes` 为本次新增（新 pack + 索引），`referenced_bytes` 为引用的全部 pack + 索引。结果不可信时快照失败。
- **恢复**：控制面为索引与其引用的全部 pack 签发预签名 GET；Runtime Agent 按索引顺序以 Range 读取（同一 pack 中相邻的块合并为一次请求），解密校验后交给 og-init 解包（`snapshot-unpack --raw`）。
- **失败与删除**：快照失败时尽力删除本快照写入、尚未登记的 pack 与索引。删除快照时先保留 `deleting` 快照行，删除其索引与未登记 pack、释放其 pack 引用；GC 在实例锁内确认没有进行中的快照操作，将无引用的 pack 持久化标记为 `deleting`，事务提交后才删除对象和 pack 行。全部成功后删除快照行；任一步失败时保留 `deleting` 行，同一个 DELETE 可以重试。仍被其他快照引用的 pack 保留（repack 为 P1）。
- **复用与 GC 互斥**：生命周期入口、快照删除、快照完成登记与 GC 共用实例行锁，锁顺序为实例 → 快照 → pack。`snapshot` / `rebuild` / `restore` / `reclaim` 处于 pending/running 时，禁止删除该实例的快照；保护从操作受理一直持续到结束，包括新快照尚未登记 pack 引用的上传阶段。重建 / 恢复另以 `instance_recoveries` 保护恢复来源和重建前备份，操作失败后继续有效，不因 pending/running 操作结束而失去保护。GC 的认领和新操作受理串行化，认领后的 pack 不再允许被新引用；控制器检查引用插入行数，缺失或已认领的 pack 会使快照失败，不能标为 available。基线选择排除 deleting 快照及引用已认领 pack 的快照。
- **数据库保护**：`snapshot_pack_refs` 的插入/更新触发器以共享行锁检查 pack，拒绝已认领的 pack。GC 先以单独语句锁定 pack，再用下一条语句重新检查引用并认领，以便看到等待期间提交的引用，兼容旧控制器已经开始的引用写入。
- **配额**：存储用量 = v1 快照的密文大小 + v2 快照的索引大小 + 实例 pack 的大小（每个 pack 只计一次，按实例所有者、项目、租户三级）。实例转移在同一事务内更新快照索引及所有 pack 的所有者；待删除 pack 在对象删除成功前继续计入新所有者额度。

## 快照与重建操作（M2 S4）

两者都是异步生命周期操作（`202` + Operation），同一实例同时只有一个变更类操作；状态矩阵见 PRD §5.2.1。需要平台配置对象存储与 `secrets.master_key`，否则返回 `503 UNAVAILABLE`。权限与其他生命周期操作相同；成功的请求写审计 `snapshotInstance` / `rebuildInstance`。

- **`POST /instances/{id}:snapshot`**（`running` / `hibernated` / `stopped` / `failed`，实例必须有所在节点或沙箱目标）：登记一份 `manual` 快照（操作的 `snapshot_id`），实例转 `snapshotting`。创建时要求三级存储用量都未达到上限。
  - 运行中：排空 T3 → Runtime Agent 停止 T3、打包上传 → 重新下发配置启动 T3，回到 `running`。
  - 其他状态：只启动容器（不下发配置，T3 不启动）→ 打包上传 → 停止容器，回到快照前的状态（`failed` 回到 `stopped`）。启动准备不得补建缺失卷；OpenSandbox 的旧版 Failed 沙箱不得删除重建后再对空卷打包。有未完成恢复保护的实例禁止创建新快照，以免把部分恢复结果当作完整数据。
  - 快照失败（打包、上传、节点或 Runtime Agent 不可达）时同样回到原状态：快照记录为 `failed` 并带原因，操作为 failed（`SNAPSHOT_FAILED`）。回到原状态本身失败（例如 T3 未能重新启动）时实例转 `failed`。
- **定时快照（M5 P1）**：周期任务按生命周期策略为实例登记 `scheduled` 快照，流程与手动快照相同，并按保留份数删除旧的定时快照；规则见 `spec-lifecycle-policy.md`"定时快照"。
- **`POST /instances/{id}:rebuild`**（`running` / `hibernated` / `stopped` / `failed`；`unavailable` 仅管理员）：实例转 `rebuilding`，完成后为 `running`。
  1. 重建前快照：原数据可读取时先创建一份 `pre_rebuild` 快照，即使请求显式选择了历史恢复快照也必须先保全当前数据；此时 `skip_snapshot=true` 被拒绝。失败时不删除任何数据，实例转 `failed`（`SNAPSHOT_FAILED`）。只有继续已有受保护恢复，或原资源不可达而无法打包时才跳过；不可达的原资源保持不动，不能把从历史快照恢复描述为保留了之后的写入。
  2. 删除前校验本实例的恢复来源为 `available`，在 `instance_recoveries` 中持久化固定来源及重建前备份。来源优先级为显式 `snapshot_id` → 本次重建前快照 → 无法制作快照时最近可用快照；没有来源则 `409 INVALID_STATE`。已有未完成恢复时必须沿用原来源，不能指定另一来源，也不再对部分恢复卷制作快照。
  3. 下发 `DeleteRequest.Rebuild=true` 替换旧计算资源。OpenSandbox 新卷独立保留，旧版卷只有在来源保护建立后才允许通过重建流程替换；节点失联或已移除时保留旧资源。`target_id` 换到所属项目可用、实例规格允许的执行目标，否则保持原目标。重新调度创建后恢复数据；缺失卷的创建仅在有受保护可用来源的恢复阶段允许。
  4. 恢复时先在每个目标卷内建立私有暂存目录，解包并验证所有卷、归档结束标记和完整传输流，再替换原目录内容；快照之后新增的文件也会被移除。下载、校验或暂存失败不改原文件。暂存需要额外磁盘空间；跨卷替换不是原子操作，替换中断后必须沿用受保护来源重试，不能启动部分恢复结果。
  5. 恢复失败时实例转 `failed`（`RESTORE_FAILED`），来源与重建前备份保持受保护，可以再次重建。普通启动、重试、升级、快照、回收与最终清除不能绕过未完成恢复；停止和软删除不解除保护。Runtime Agent 确认数据恢复完成后，控制器在事务中解除当前来源保护，实例转 `starting` 并下发配置启动 T3。恢复之前不响应停止要求（目标卷可能不完整），之后照常。
  6. **当前数据无法保全时（D-079）**：重建前快照未完成时按 `domain.DecideRebuildCapture` 处理，任何分支都不删除未保全的数据。
     - 重建前不是 `failed` 的实例、或目标不能保留持久卷（节点型目标、E2B）：操作失败（`SNAPSHOT_FAILED`），不删除任何数据，可稍后再试。仍可读取的实例不会被历史快照替换。
     - 原为 `failed` 且目标能保留持久卷（OpenSandbox）、有可恢复快照（显式 `snapshot_id`，否则最近一份可用快照）：重建前快照记为 `failed`，操作改为从该快照恢复并固定为恢复来源（无备份），阶段 `rebuild_keep_delete` 下发 `DeleteRequest{Rebuild, KeepData}`，只删除计算资源、原卷不动；成功后 `agent_instances.data_generation` 加 1（与进入调度同一事务），新沙箱挂载新的一组卷并恢复。发出 `instance.warning` `rebuild_from_earlier_snapshot`（`snapshot_id`、`snapshot_completed_at`、`data_generation`、`previous_data_generation`）：快照之后的写入保留在旧卷中，需管理员人工找回。
     - 同上但租户要求确认（安全策略 `rebuild_snapshot_fallback=require_confirmation`）而请求没有带 `confirm_snapshot_fallback=true`：`DecideRebuildCapture` 返回 `RebuildCaptureNeedsConfirmation`，操作与实例原因为 `SNAPSHOT_FALLBACK_NOT_CONFIRMED`，发出 `rebuild_data_not_protected`（`reason=confirmation_required`、`snapshot_id`、`snapshot_completed_at`），不删除任何数据。是否允许回退在发起重建时按策略与请求固定到 `operations.rebuild_fallback_allowed`（迁移 `20261024130000_policy_switches.sql`，默认 true），之后修改策略不影响进行中的重建。
     - 同上但没有可恢复快照：操作与实例原因为 `DATA_NOT_PROTECTED`，发出 `rebuild_data_not_protected`（`reason=no_snapshot`）。
     - Provider 拒绝 `KeepData` 删除（旧版沙箱的卷会随它删除）：不做任何改动，解除本次固定的恢复来源（没有删除任何数据），操作与实例原因为 `DATA_NOT_PROTECTED`，发出 `rebuild_data_not_protected`（`reason=volumes_not_retained`）。
     - 以上三种拒绝在发出 `rebuild_data_not_protected` 的同一事务中把结果保存在 `agent_instances.rebuild_warning`（迁移 `20261024190000_instance_rebuild_warning.sql`，`domain.InstanceRebuildWarning`），实例响应为 `rebuild_warning`：`{code, reason, snapshot_id?, snapshot_completed_at?, operation_id, occurred_at}`，`snapshot_*` 只在 `confirmation_required` 时给出（`snapshot_completed_at` 与快照记录的 `completed_at` 相同）。离线的客户端据此提示"从某时刻的快照恢复"并再次发起带 `confirm_snapshot_fallback=true` 的重建（t3code#57）。发起新的重建（`lifecycle.Begin`，成员、自动重建、发布计划等所有入口）时清除，重建成功时再兜底清除；`rebuild_from_earlier_snapshot` 发生在会成功的重建中，不保存。实例可见的角色（含所有者）都能读到。
     - 固定来源没有备份（来自更早快照）的未完成恢复，后续重建同样走 `KeepData` 删除并换用新卷，不会把恢复写到可能仍有未保全数据的卷上；这会留下部分恢复的旧卷组，同样需要人工清理。
     - 同步拒绝：`skip_snapshot=true`（已放置的实例）与没有可用快照时，`409 INVALID_STATE` 的 `details.reason` 为 `data_not_protected`。
- **跨失败保护**：`instance_recoveries` 独立于 Operation 存续，控制面重启、失败或多次重建不改变固定来源。引用外键保护快照行，删除 / GC 路径在实例锁下检查恢复引用，来源与重建前备份的索引、密文段和 pack 不得被清理。来源已丢失的历史恢复以阻断记录保留，需修复真实数据与来源关联，不能删除阻断记录后直接启动部分恢复卷。
- **上传与恢复**：v1 由控制面为每份快照生成独立数据密钥（封装写入 `snapshots.wrapped_key`，重试沿用同一密钥），按实例磁盘规格（1.25 倍，至少 1 GiB）签发预签名 PUT 地址（段默认 32 MiB，地址约 4000 个以内，磁盘更大时增大段），有效期覆盖整个任务（2.5 小时），恢复按记录的段数签发 GET 地址；v2 沿用实例级 `agent_instances.snapshot_key` 并为 pack 与加密索引签发预签名 URL（见上文“格式 v2”）。完成后写入密文大小与段数（`segments`）。Runtime Agent 重启导致任务丢失时重新发起，次数用完后失败。
- **出站**：平台为所有实例隐式放行对象存储的地址（端点域名与 `<bucket>.<端点>` 两种寻址风格；IP 端点按单地址放行），与租户 / 项目规则一起下发。K8s 实例 Pod 与 Docker 实例一样注入 `OPENGENT_EGRESS_PROXY`。端点是解析到私有地址的域名时代理仍会拒绝，此时用 IP 端点或公网地址。
- **限制**：从 `unavailable` 或节点已移除的状态重建时，旧节点恢复后其上的容器与卷不会自动清理（后续由节点对账清理迁走的实例）。
- **沙箱平台目标**：快照、重建前快照与恢复的流程与节点型目标相同（启动 / 恢复沙箱、停止 T3、打包上传、暂停或回到运行）。实例的出站只能经实例主动隧道，Runtime Agent 经本地 CONNECT 入口（`127.0.0.1:3128`，D-061）访问对象存储，由 Gateway 按同一组隐式规则放行。重建仅在恢复来源受保护后替换沙箱并恢复；OpenSandbox 独立保留原卷，不随计算资源删除。最终 purge / 归档清理缺少独立卷删除能力时报告 `DATA_CLEANUP_REQUIRED`，保持资源记录与配额，详见 `ops-sandbox-target.md`。

## 状态

| 状态 | 含义 | 可删除 |
| --- | --- | --- |
| `pending` | 已登记，等待实例打包 | 否（`409 INVALID_STATE`） |
| `uploading` | 实例正在上传 | 否 |
| `available` | 上传完成（`completed_at`、`size_bytes` 已写入），可用于恢复 | 实例没有进行中的快照 / 重建 / 恢复 / 回收操作，且该快照不是未完成恢复的来源或备份时可以 |
| `failed` | 未完成，不可恢复；`error` 给出原因 | 是 |
| `deleting` | 正在删除对象 | 是（重试） |

类型：`manual`（成员或管理员手动）、`pre_rebuild`（重建前自动）为 P0；`reclaim`、`scheduled` 随 P1 功能使用，带 `expires_at`。

## 权限

与实例生命周期相同（`authz.CanInstance`）：实例所有者（仍是项目成员时）、所在项目的项目管理员、租户管理员可以查看与删除；同项目的其他成员、审计员与其他租户一律 `404`，不泄露实例或快照是否存在。已清除（`purged`）实例留下的快照仍可查看与删除。删除写审计 `deleteInstanceSnapshot`（与接口的 operationId 相同；参数：实例、类型、大小）；系统删除（归档保留期到期、实例清除后的回收快照）记同一动作，执行者为 `system`，参数另有原因。2026-11-18 之前的记录动作名为 `deleteSnapshot`（审计日志只追加，旧记录不改写）。

## 删除

先锁定实例并校验权限，在同一事务中检查没有进行中的快照 / 重建 / 恢复 / 回收操作，并检查该快照未被 `instance_recoveries` 作为来源或备份引用，再把快照状态改为 `deleting`；保护期内返回 `409 INVALID_STATE`。删除对象键前缀下的全部段（含上传失败留下的部分段，幂等），v2 还要释放引用并完成 pack GC，最后删除记录。对象存储不可用时返回 `503 UNAVAILABLE`，快照与已认领 pack 保持 `deleting`，再次调用会重试；没有对象且没有 pack 的快照直接删除记录。对象存储 I/O 不持有实例行锁。

归档过期扫描会在实例锁内重新检查归档状态和保留期。如果候选查询后实例已恢复或保留期已延长，清除返回“未执行”，扫描必须同时跳过回收快照删除。成功恢复后保留的回收快照按普通快照管理，不能被旧的过期候选删除。

### 升级

本次数据保护修复还需执行 `20261020020000_instance_recovery_sources.sql`。迁移为所有非 Purged 实例中已进入删除 / 恢复阶段、恢复尚未完成的历史任务回填保护记录，包括失败后又停止、软删除或普通启动的实例。只有后续明确完成同一来源的恢复才解除旧保护；普通启动成功，以及把部分卷另存为新来源后恢复成功，都不能替代原来源的恢复。找不到可用来源时保留空来源的阻断记录，防止启动部分恢复卷。迁移不会修复已经丢失的快照对象或原始数据。升级前暂停旧版本生命周期 worker、快照删除与 GC，迁移完成后再启动新版本，避免旧版本绕过保护；不应在有未完成恢复时回滚迁移移除保护表。

还必须构建并发布包含本修复的 Runtime 镜像（og-init 与 Runtime Agent 一起更新）。已有实例仍固定原镜像；若因缺少安全恢复能力失败，可以在后续 `POST /instances/{id}:rebuild` 中显式指定 `runtime_version_id`，切换到目录中已发布的新版本。此字段仅允许用于已有受保护来源的未完成恢复，不能改变固定快照；默认仍使用原版本。显式选择恢复版本时会同时清除先前待生效的 Runtime 升级，避免启动阶段覆盖恢复镜像。不存在的版本返回 404，未发布或拉黑的版本、没有恢复保护时切换版本均被拒绝。

应用新版本前执行 `20261019170000_snapshot_pack_gc.sql`。迁移增加带默认值的 `snapshot_packs.deleting` 列与引用检查触发器，旧版本未完成的引用写入会被新 GC 正确等待；无需迁移已有快照密文。部署本修复时应先停止旧版本的快照删除 / GC 写进程，再迁移并启动新版本：旧 GC 直接删除对象，无法由数据库触发器拦截其 S3 删除，因此不能与新版本 GC 混跑。对象删除失败不回滚认领状态，重试同一快照删除即可继续。

## 存储配额与计量口径差异

- **存储配额（`storage_gib`，成员 / 项目 / 租户三级）**：三级存储用量 = 计入总数的实例卷之和 + **v1 快照密文大小** + **v2 快照索引大小** + **实例全部 `snapshot_packs` 大小（含尚未完成对象清理的 `deleting` pack，防止清理失败前绕过配额）**（配额接口 `usage.disk_bytes` 同口径）。快照完成前大小为 0；创建快照时要求三级存储用量都未达上限（`domain.CheckSnapshotQuota`），完成后实际大小计入后续检查。
- **用量计量（`snapshot_storage_gib_hours`，见 `spec-usage-metering.md`）**：按对象存储实际稳定占用采样，**排除已标记 `deleting` 的 pack**；因此短时删除窗口内配额读数可能略高于同期计量采样，对象删除成功后两者一致。

实例所有者转移在事务内同步更新快照索引及所有 pack 的所有者（含 `deleting` pack）。
- **已知限制**：v2 中仍被其他快照引用的共享 pack 不会因单份快照删除而立即部分回收（pack 紧缩 / repack 为后续优化项）。

## D-058 同实例加固与跨实例 Fork 一次性恢复授权（D-144）

- **数据库层强制不跨实例共享 pack**：`snapshot_pack_refs` 携带 `instance_id` 并通过触发器与复合外键 `(tenant_id, instance_id, snapshot_id)` / `(tenant_id, instance_id, pack_id)` 强制保证快照与其引用的所有 pack 属于同一实例，D-058 保持不变。
- **跨实例 Fork 一次性授权（`snapshot_restore_grants`）**：仅允许同租户同 `owner_id` 发起，由 `SnapshotService.IssueRestoreGrant` 签发 `scope='restore'`、一次性、带 TTL 且全量审计的短期授权；数据库 `BEFORE DELETE ON snapshots` 触发器在活跃授权消费/取消前自动钉住源快照防止 GC 误删。恢复期间仅向新实例临时下发解包密钥并永不持久化父密钥，子实例后续快照使用独立 `snapshot_key` 重加密；`ephemeral` Eval 种子仅支持 `read_only=true` 只读恢复且禁止写子快照。
