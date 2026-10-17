# 实例快照

> 状态：进行中
> 最后核对：2026-10-17（M2 S3：实例侧打包、加密与直传）
> 关联代码：server/internal/store/migrations/20261017091500_snapshots.sql、server/internal/store/queries/snapshots.sql、server/internal/service/snapshot.go、server/internal/service/quota.go、server/internal/domain/quota.go、server/internal/http/handler/snapshot.go、server/internal/snapshot/、server/internal/oginit/stream.go、server/internal/runtimeagent/snapshot.go、cmd/og-init（snapshot-pack / snapshot-unpack）

需求来源：PRD §5.3.7；数据驻留规则见 D-017、D-047。接口以 `openapi.yaml` 的 `snapshots` 标签为准，表结构以迁移为准。本文只写语义。实例侧的打包、加密与直传（S3）见下文"实例侧格式与流程"；`:snapshot`、`:rebuild` 的生命周期操作在 S4 交付，届时补充到本文。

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

先在事务中把状态改为 `deleting`，再删除对象（幂等），最后删除记录。对象存储不可用时返回 `503 UNAVAILABLE`，记录保持 `deleting`，再次调用会重试；没有对象的快照（例如上传前失败）直接删除记录。

## 存储配额

快照的密文大小计入实例所有者的成员配额、实例所在项目与租户的 `storage_gib`：三级的存储用量 = 计入总数的实例卷之和 + 快照 `size_bytes` 之和（配额查看接口的 `usage.disk_bytes` 同口径）。快照完成前大小为 0；创建快照时只要求三级存储用量都还未达到上限（`domain.CheckSnapshotQuota`），完成后的实际大小计入之后的检查。
