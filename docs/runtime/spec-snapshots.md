# 实例快照

> 状态：进行中
> 最后核对：2026-10-17（M2 S2：快照记录、查询与删除、存储配额）
> 关联代码：server/internal/store/migrations/20261017091500_snapshots.sql、server/internal/store/queries/snapshots.sql、server/internal/service/snapshot.go、server/internal/service/quota.go、server/internal/domain/quota.go、server/internal/http/handler/snapshot.go

需求来源：PRD §5.3.7；数据驻留规则见 D-017、D-047。接口以 `openapi.yaml` 的 `snapshots` 标签为准，表结构以迁移为准。本文只写语义。快照的创建、重建与恢复（实例侧打包加密、`:snapshot`、`:rebuild`）在 M2 S3 / S4 交付，届时补充到本文。

## 内容与数据驻留

- 快照是实例持久卷（`/home/agent` 与 `/workspace`）在实例侧打包（tar + zstd）并分块 AES-256-GCM 加密后的密文，由实例用预签名 URL 直接写入对象存储的租户前缀（`tenants/<租户>/snapshots/<实例>/…`，`objectstore.TenantScope`），数据不经控制面中转。
- 每份快照一个数据密钥，由控制面以租户主密钥信封封装后保存在 `snapshots.wrapped_key`；对象键与被封装的密钥只在控制面与实例之间使用，**任何接口都不返回**。控制面不保存、不解包快照内容。
- 快照不含密钥（tmpfs，重建后重新注入）与 Agent Package。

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
