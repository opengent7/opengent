# 平台超管：总览、租户、套餐、注册审批与审计

对应平面：`ogctl platform`（仅使用 `OPENGENT_PLATFORM_TOKEN`）。

---

## 1. 平台总览与一键巡检（`overview`）

```bash
# 一键聚合巡检（推荐首选）
./bin/ogctl platform health --days 7 --tz Asia/Shanghai

# 单独拉取总览 KPI
./bin/ogctl platform call getPlatformOverview -p days=30 -p tz=Asia/Shanghai

# 仅探测健康检查
./bin/ogctl platform call getHealth
```

---

## 2. 租户管理（`tenants`）

| 操作 | `operationId` | 风险 | 说明 |
| --- | --- | --- | --- |
| 列表 | `listTenants` | `read` | 支持 `-p status=active|suspended|deleting`、`-p id=...`、`-p include_total=true`、`--all-pages` |
| 详情 | `getTenant` | `read` | `-p tenant=<slug|id>` |
| 创建 | `createTenant` | `write` | 先 `describe createTenant`；响应可能包含一次性初始凭据，注意脱敏汇报 |
| 修改 | `updateTenant` | `write` | `-p tenant=<slug|id>` |
| 停用 | `suspendTenant` | `high` | 需 `--dry-run` → 用户确认 + 明确原因 → `--yes` |
| 恢复 | `resumeTenant` | `write` | `-p tenant=<slug|id>` |
| 撤销删除 | `restoreTenant` | `high` | 删除宽限期内撤销删除（需 `--yes`） |
| 绑定套餐/配额覆盖 | `setTenantPlan` | `high` | 修改租户套餐与配额上限（需 `--yes`） |
| 导出租户数据 | `exportTenantData` | `read` | 返回 ZIP，**必须传 `--out <file.zip>`** |
| 记录进入租户视图 | `enterTenantView` | `write` | 审计事件记录 |
| 删除租户 | `deleteTenant` | `session-only` | 必须在 `admin-web` 浏览器会话中执行 |

示例：

```bash
# 查看所有停用中的租户
./bin/ogctl platform call listTenants -p status=suspended -p include_total=true --all-pages

# 给租户变更套餐（先查 schema 与 dry-run）
./bin/ogctl platform describe setTenantPlan
./bin/ogctl platform call setTenantPlan -p tenant=acme -d '{"plan_id":"pln_..."}' --dry-run
# 经用户确认后：
./bin/ogctl platform call setTenantPlan -p tenant=acme -d '{"plan_id":"pln_..."}' --yes

# 停用租户（高危：先 dry-run，附 reason，用户确认后 --yes）
./bin/ogctl platform call suspendTenant -p tenant=acme -d '{"reason":"欠费停服"}' --dry-run

# 导出租户归档（流式写入 ZIP）
./bin/ogctl platform call exportTenantData -p tenant=acme --out ./acme-export.zip
```

---

## 3. 套餐管理（`plans`）

```bash
./bin/ogctl platform call listPlans
./bin/ogctl platform describe updatePlan
# 高危：影响套餐默认配额，先 --dry-run 确认再 --yes
./bin/ogctl platform call updatePlan -p plan=pln_... -d @plan.json --dry-run
```

---

## 4. 自助注册审批（`signup-requests`）

标准审批 SOP：
1. 查看待审批列表：`./bin/ogctl platform call listSignupRequests -p status=pending --all-pages`
2. 核对申请人邮箱、组织名、所选套餐与申请说明。
3. 批准或拒绝（拒绝需写明 `reason`）：

```bash
./bin/ogctl platform describe approveSignupRequest
./bin/ogctl platform call approveSignupRequest -p signup_request=srq_... --dry-run
./bin/ogctl platform call approveSignupRequest -p signup_request=srq_...

./bin/ogctl platform call rejectSignupRequest -p signup_request=srq_... -d '{"reason":"信息不完整"}'
```

---

## 5. 跨租户项目、用户检索与平台审计（`projects` / `users` / `audit`）

```bash
# 跨租户检索项目（支持 tenant_id、q 等过滤，先 describe 查看全部过滤项）
./bin/ogctl platform describe listPlatformProjects
./bin/ogctl platform call listPlatformProjects -p q=backend --all-pages

# 跨租户检索用户
./bin/ogctl platform call listPlatformUsers -p q=alice@example.com

# 查询平台级审计日志
./bin/ogctl platform describe listPlatformAuditLogs
./bin/ogctl platform call listPlatformAuditLogs -p page_size=50
```
