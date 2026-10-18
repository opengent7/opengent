# 实例快照

> 状态：有效
> 最后核对：2026-10-18（M2：沙箱平台目标上的快照与重建）
> 关联代码：server/internal/store/migrations/20261017091500_snapshots.sql、server/internal/store/migrations/20261017160000_snapshot_operations.sql、server/internal/store/migrations/20261018120000_snapshot_v2.sql、server/internal/snapshot/cdc.go、server/internal/snapshot/v2.go、server/internal/lifecycle/snapshot.go、server/internal/service/instance_snapshot.go、server/internal/store/queries/snapshots.sql、server/internal/service/snapshot.go、server/internal/service/quota.go、server/internal/domain/quota.go、server/internal/http/handler/snapshot.go、server/internal/snapshot/、server/internal/oginit/stream.go、server/internal/runtimeagent/snapshot.go、cmd/runtime-agent/main.go、cmd/og-init（snapshot-pack / snapshot-unpack）

需求来源：PRD §5.3.7；数据驻留规则见 D-017、D-047。接口以 `openapi.yaml` 的 `snapshots` 标签为准，表结构以迁移为准。本文只写语义。实例侧的打包、加密与直传（S3）见下文"实例侧格式与流程"；`:snapshot`、`:rebuild` 的生命周期操作（S4）见"快照与重建操作"。

## 内容与数据驻留

- 快照是实例持久卷（`/home/agent` 与 `/workspace`）在实例侧打包（tar + zstd）并分块 AES-256-GCM 加密后的密文，由实例用预签名 URL 直接写入对象存储的租户前缀（`tenants/<租户>/snapshots/<实例>/…`，`objectstore.TenantScope`），数据不经控制面中转。
- 每份快照一个数据密钥，由控制面以租户主密钥信封封装后保存在 `snapshots.wrapped_key`；对象键与被封装的密钥只在控制面与实例之间使用，**任何接口都不返回**。控制面不保存、不解包快照内容。
- 快照不含密钥（tmpfs，重建后重新注入）与 Agent Package。

## 实例侧格式与流程（M2 S3，D-055）

- **一致性**：打包前 T3 必须已停止（og-init 拒绝在 T3 运行时打包或恢复）。运行中的实例由控制面先排空，Runtime Agent 再经 og-init 停止 T3（Agent CLI 与终端是 T3 的子进程，一同停止）；容器与 og-init、Runtime Agent 继续运行。已停止的实例只启动容器、不下发配置（T3 只在收到配置后启动）。恢复在新卷上、下发配置之前进行。
- **打包**：og-init 以 agent 身份运行 `og-init snapshot-pack`，把 `/home/agent` 与 `/workspace` 打包为 tar（顶层目录 `home/`、`workspace/`；只含目录、普通文件与符号链接，符号链接不跟随，保留权限位与修改时间，不保留属主）并以 zstd 压缩；明文以分帧的流（`oginit/stream.go`，以结束帧加 JSON 响应收尾，能区分中途失败）经 init.sock 交给 Runtime Agent。
- **加密**：Runtime Agent 以本快照的数据密钥分块（1 MiB）AES-256-GCM 加密：格式头 `OGSNAP1` + 4 字节随机 nonce 前缀，每块 nonce 为前缀 ‖ 块序号，附加数据为固定前缀 ‖ 快照 ID ‖ 结束标记；最后一块带结束标记，其后不能有数据，因此截断、重排、替换或拼接其他快照的块都会被发现。
- **上传**：密文切成固定大小的段（默认 32 MiB），每段用控制面签发的一个短时效、单对象预签名 PUT 上传（键 `tenants/<租户>/instances/<实例>/snapshots/<快照>/<段序号>`），数据不经控制面中转；实例经出站代理（`OPENGENT_EGRESS_PROXY`）访问对象存储。预签名地址的数量按实例磁盘规格预先签发，段数超过地址数时失败。
- **恢复**：逆过程：按顺序以预签名 GET 下载各段、解密校验，再由 og-init 以 agent 身份运行 `og-init snapshot-unpack` 解包。解包经 `os.Root`：拒绝 `..`、绝对路径、未知顶层目录、设备与硬链接，不会经由归档中的符号链接写到目录之外，去掉 setuid / setgid 位。
- **Runtime Agent 接口**（控制端口，只接受平台组件证书）：`POST /v1/snapshot`（快照 ID、数据密钥、段大小、预签名 PUT 地址）与 `POST /v1/restore`（快照 ID、数据密钥、预签名 GET 地址）启动异步任务，返回 202；同一快照的重复请求沿用已有任务，同时只运行一个任务；`GET /v1/snapshot`、`GET /v1/restore` 返回最近一次任务的状态、段数与密文大小。错误信息不含预签名地址与密钥。

## 格式 v2：按内容切块与去重（M2 S6，D-058）

新快照在 Runtime Agent 报告支持时（`GET /v1/status` 的 `snapshot_formats` 含 2）使用格式 v2，否则（旧版 Runtime）使用上文的格式 v1；已开始的快照重试时保持原格式。v1 快照照常恢复与删除，不参与去重。

- **流**：og-init 以 agent 身份输出未压缩的 tar 流（`snapshot-pack --raw`，条目按路径排序；整体压缩会让一处改动影响之后的全部字节，无法去重）。
- **切块**：Runtime Agent 在明文流上做 FastCDC 内容切块（最小 512 KiB、平均 2 MiB、最大 8 MiB，滚动哈希表由固定种子生成）：插入或修改少量字节只影响附近的块。
- **密钥**：每个实例一个快照密钥（`agent_instances.snapshot_key`，主密钥信封封装，绑定 `snapshot:<租户>:instance:<实例>`；第一份 v2 快照时生成），以 HKDF-SHA256 派生块 ID 密钥、块加密密钥与索引密钥。块 ID = HMAC-SHA256(块 ID 密钥, 明文块)，存储方不能用已知内容的哈希确认它是否存在。每块先 zstd 再 AES-256-GCM（随机 nonce，附加数据为块 ID），恢复时解密后再校验块 ID，换位与替换都会被发现。
- **pack**：新块追加写入约 64 MiB 的 pack，对象键 `tenants/<租户>/instances/<实例>/packs/<快照 ID>-<序号>`；名额由控制面按磁盘规格预先分配并签发预签名 PUT，实例只上传写满的 pack。
- **索引**：每份快照一个完整的加密索引（`…/snapshots/<快照>/index`，附加数据绑定快照 ID），按流的顺序列出全部块（块 ID、pack、偏移、长度、明文长度）。控制面为同一实例最近一份可用的 v2 快照的索引签发预签名 GET，Runtime Agent 解密后只上传其中没有的块；前一份索引读不出来时退回全量。
- **完成**：Runtime Agent 只回报本快照引用的 pack 名、新 pack 与大小、索引大小（不含块 ID）。控制面校验引用的 pack 都是本快照新写入或实例已有的，登记新 pack（`snapshot_packs`）与引用（`snapshot_pack_refs`）；`size_bytes` 为本次新增（新 pack + 索引），`referenced_bytes` 为引用的全部 pack + 索引。结果不可信时快照失败。
- **恢复**：控制面为索引与其引用的全部 pack 签发预签名 GET；Runtime Agent 按索引顺序以 Range 读取（同一 pack 中相邻的块合并为一次请求），解密校验后交给 og-init 解包（`snapshot-unpack --raw`）。
- **失败与删除**：快照失败时尽力删除本快照写入、尚未登记的 pack 与索引。删除快照时删除其索引与以快照 ID 命名的未登记 pack，删除记录（引用随之删除）后回收实例中不再被任何快照引用的 pack（先删对象再删记录，记录只在仍未被引用时删除）；部分仍被引用的 pack 保留（repack 为 P1）。
- **配额**：存储用量 = v1 快照的密文大小 + v2 快照的索引大小 + 实例 pack 的大小（每个 pack 只计一次，按实例所有者、项目、租户三级）。

## 快照与重建操作（M2 S4）

两者都是异步生命周期操作（`202` + Operation），同一实例同时只有一个变更类操作；状态矩阵见 PRD §5.2.1。需要平台配置对象存储与 `secrets.master_key`，否则返回 `503 UNAVAILABLE`。权限与其他生命周期操作相同；成功的请求写审计 `snapshotInstance` / `rebuildInstance`。

- **`POST /instances/{id}:snapshot`**（`running` / `hibernated` / `stopped` / `failed`，实例必须有所在节点或沙箱目标）：登记一份 `manual` 快照（操作的 `snapshot_id`），实例转 `snapshotting`。创建时要求三级存储用量都未达到上限。
  - 运行中：排空 T3 → Runtime Agent 停止 T3、打包上传 → 重新下发配置启动 T3，回到 `running`。
  - 其他状态：只启动容器（不下发配置，T3 不启动）→ 打包上传 → 停止容器，回到快照前的状态（`failed` 回到 `stopped`）。
  - 快照失败（打包、上传、节点或 Runtime Agent 不可达）时同样回到原状态：快照记录为 `failed` 并带原因，操作为 failed（`SNAPSHOT_FAILED`）。回到原状态本身失败（例如 T3 未能重新启动）时实例转 `failed`。
- **`POST /instances/{id}:rebuild`**（`running` / `hibernated` / `stopped` / `failed`；`unavailable` 仅管理员）：实例转 `rebuilding`，完成后为 `running`。
  1. 重建前快照：节点可达且未指定 `skip_snapshot` 时先创建一份 `pre_rebuild` 快照（流程同上，不回到原状态）。失败时不删除任何数据，实例转 `failed`（`SNAPSHOT_FAILED`）。
  2. 删除旧的计算资源与卷（节点失联或已移除时跳过，旧节点上的资源保留，见下文"限制"），清除节点；`target_id` 换到所属项目可用、实例规格允许的执行目标，否则保持原目标。
  3. 按当前规格与镜像重新调度并创建（可以落到目标中的任一节点），在新卷上恢复：`snapshot_id`（必须属于该实例且可用）> 重建前快照 > 跳过快照时最近一份可用快照；没有可恢复的快照时请求返回 `409 INVALID_STATE`。恢复失败时实例转 `failed`（`RESTORE_FAILED`），可以再次重建。
  4. 恢复完成后实例转 `starting`，下发配置启动 T3。恢复之前不响应停止要求（新卷是空的），之后照常。
- **上传与恢复**：控制面为每份快照生成数据密钥，以主密钥封装后写入 `wrapped_key`（重试沿用同一密钥），按实例磁盘规格（1.25 倍，至少 1 GiB）签发预签名 PUT 地址（段默认 32 MiB，地址约 4000 个以内，磁盘更大时增大段），有效期覆盖整个任务（2.5 小时）；恢复按记录的段数签发 GET 地址。完成后写入密文大小与段数（`segments`）。Runtime Agent 重启导致任务丢失时重新发起，次数用完后失败。
- **出站**：平台为所有实例隐式放行对象存储的地址（端点域名与 `<bucket>.<端点>` 两种寻址风格；IP 端点按单地址放行），与租户 / 项目规则一起下发。K8s 实例 Pod 与 Docker 实例一样注入 `OPENGENT_EGRESS_PROXY`。端点是解析到私有地址的域名时代理仍会拒绝，此时用 IP 端点或公网地址。
- **限制**：从 `unavailable` 或节点已移除的状态重建时，旧节点恢复后其上的容器与卷不会自动清理（后续由节点对账清理迁走的实例）。
- **沙箱平台目标**：快照、重建前快照与恢复的流程与节点型目标相同（启动 / 恢复沙箱、停止 T3、打包上传、暂停或回到运行）。实例的出站只能经实例主动隧道，Runtime Agent 经本地 CONNECT 入口（`127.0.0.1:3128`，D-061）访问对象存储，由 Gateway 按同一组隐式规则放行。重建删除平台上的沙箱与其数据后重新创建并恢复。

## 状态

| 状态 | 含义 | 可删除 |
| --- | --- | --- |
| `pending` | 已登记，等待实例打包 | 否（`409 INVALID_STATE`） |
| `uploading` | 实例正在上传 | 否 |
| `available` | 上传完成（`completed_at`、`size_bytes` 已写入），可用于恢复 | 是 |
| `failed` | 未完成，不可恢复；`error` 给出原因 | 是 |
| `deleting` | 正在删除对象 | 是（重试） |

类型：`manual`（成员或管理员手动）、`pre_rebuild`（重建前自动）为 P0；`reclaim`、`scheduled` 随 P1 功能使用，带 `expires_at`。

## 权限

与实例生命周期相同（`authz.CanInstance`）：实例所有者（仍是项目成员时）、所在项目的项目管理员、租户管理员可以查看与删除；同项目的其他成员、审计员与其他租户一律 `404`，不泄露实例或快照是否存在。已清除（`purged`）实例留下的快照仍可查看与删除。删除写审计 `deleteSnapshot`（参数：实例、类型、大小）。

## 删除

先在事务中把状态改为 `deleting`，再删除对象键前缀下的全部段（含上传失败留下的部分段，幂等），最后删除记录。对象存储不可用时返回 `503 UNAVAILABLE`，记录保持 `deleting`，再次调用会重试；没有对象的快照（例如上传前失败）直接删除记录。

## 存储配额

快照的密文大小计入实例所有者的成员配额、实例所在项目与租户的 `storage_gib`：三级的存储用量 = 计入总数的实例卷之和 + 快照 `size_bytes` 之和（配额查看接口的 `usage.disk_bytes` 同口径）。快照完成前大小为 0；创建快照时只要求三级存储用量都还未达到上限（`domain.CheckSnapshotQuota`），完成后的实际大小计入之后的检查。
