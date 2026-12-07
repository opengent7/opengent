---
name: opengent-ops
description: Operates and troubleshoots OpenGent via `ogctl` across both super-admin platform ops (`ogctl platform`, 15 domains / 93 operations) and tenant administration (`ogctl tenant`, 24 domains / 293 operations) with strict dual-token isolation (`OPENGENT_PLATFORM_TOKEN` vs `OPENGENT_TENANT_TOKEN`). Use when asked to inspect platform health, triage failures, manage tenants/plans/signups, publish or roll out Runtimes and Agent versions, operate the shared machine pool, manage tenant projects/members/targets/nodes/instances/quotas/egress/secrets/capabilities/custom-images/model-gateway/SSO/usage/audit logs, or run admin-web workflows from the terminal.
---

# OpenGent Platform & Tenant Ops (`ogctl`)

本 Skill 将 `admin-web` 的**平台超管运维（`/platform/*`）**与**租户管理（`/t/$tenantSlug/*`）**全部能力收口到单一 Go 二进制 `ogctl`（由内嵌 OpenAPI 契约直接驱动，零漂移），并强制实施**双令牌物理隔离**与**风险分级护栏**。

---

## 1. 启动与二进制准备

优先使用仓库已构建的 `./bin/ogctl`（或 `PATH` 中的 `ogctl`）；若不存在，先构建：

```bash
make ogctl   # 输出 ./bin/ogctl
```

开始任何操作前，先确认目标平面并运行对应的只读体检：

```bash
# 平台超管运维（仅读取 OPENGENT_PLATFORM_TOKEN）
./bin/ogctl platform doctor

# 租户管理（仅读取 OPENGENT_TENANT_TOKEN + OPENGENT_TENANT 或 --tenant）
./bin/ogctl tenant doctor --tenant <slug>
```

---

## 2. 铁律：双令牌严格隔离与安全红线

1. **双令牌绝不混用（CLI 已硬强制）**：
   - **平台超管平面（`ogctl platform`）**：**只读 `OPENGENT_PLATFORM_TOKEN`**（须为超级管理员个人 API Token `ogt_...`），忽略 `OPENGENT_TENANT_TOKEN` / `OPENGENT_API_KEY`，并在本地拒绝 `ogsa_` 服务账号 Key。
   - **租户管理平面（`ogctl tenant`）**：**只读 `OPENGENT_TENANT_TOKEN` + `--tenant` / `OPENGENT_TENANT`**（强烈推荐使用该租户的 `tenant_admin` 服务账号 Key `ogsa_...`，天然在数据库/RLS 层硬绑定单一租户且非超管），忽略 `OPENGENT_PLATFORM_TOKEN` / `OPENGENT_API_KEY`，并拒绝访问保留共享池租户 `platform-pool` / `tnt_0000000000000000000000000p`。
   - 若两个环境变量配置了同一枚令牌，`ogctl` 会立即报错拒绝执行。
   - 多租户切换时使用 `--tenant <slug> --token-file <0600 文件>`，**禁止**把明文令牌拼进命令行参数或写进脚本/仓库。
2. **凭据与隐私零泄露**：
   - 严禁执行 `echo $OPENGENT_*`、`env`、`printenv` 或把令牌、密钥明文打印到对话上下文。
   - 遵循 OpenGent 安全红线：密钥只写不读；不尝试绕过成员私有边界访问他人实例正文。
3. **三级风险确认护栏**：
   - **`read`（只读查询）**：直接执行，无需额外确认。
   - **`write`（常规写操作）**：先用 `describe <op>` 确认准确字段，必要时 `--dry-run` 核对请求，向用户简述变更对象与参数后再执行（如审批申请、创建项目、拉取制品、触发验证）。
   - **`high`（高危 / 全局变更）**：`ogctl` **硬要求 `--yes`**。**必须先运行 `--dry-run`** 把目标对象、影响范围与请求体展示给用户，获得用户明确确认后，才允许追加 `--yes` 执行。涉及 `reason` 字段的停用/封禁/豁免操作，必须向用户确认明确原因。
   - **`session-only`（仅限交互登录会话）**：如删除租户（`deleteTenant`）、管理服务账号与 Key、Break-glass 申请/审批/连接、直连实例/IDE/端口预览、管理个人 API Token。API Token 与服务账号 Key 会被后端强制 `403`（`ogctl` 在本地即拦截），直接指引用户在 `admin-web` 浏览器中操作。

令牌签发、最小权限配置与 `session-only` 清单详见 [references/auth-and-tokens.md](references/auth-and-tokens.md)。

---

## 3. 通用工作流（零猜字段、零幻觉）

所有接口均以 `ogctl` 内嵌 OpenAPI 契约为唯一事实来源，按以下四步执行：

```bash
# 1) 查域与接口列表（先定位准确 operationId 与风险级别）
./bin/ogctl <platform|tenant> domains
./bin/ogctl <platform|tenant> ops [DOMAIN] [--query KEYWORD] [--read-only|--write-only]

# 2) 查看精确契约（路径参数、查询参数、请求体 schema 与官方示例）—— 写操作必做！
./bin/ogctl <platform|tenant> describe <operationId>

# 3) 预览（不发请求，Authorization 与请求体敏感凭据字段自动脱敏）
./bin/ogctl <platform|tenant> call <operationId> [-p k=v]... [-d JSON|@FILE] [--dry-run]

# 4) 执行（自动附带 Idempotency-Key；高危操作需用户确认后加 --yes）
./bin/ogctl <platform|tenant> call <operationId> [-p k=v]... [-d JSON|@FILE] [--all-pages] [--wait] [--yes]
```

**常用标志速查**：
- `-p key=value`：路径或查询参数（可重复传递数组参数，如 `-p id=tnt_a -p id=tnt_b`）；未知参数会本地直接报错。
- `-d '{...}'` / `-d @body.json` / `-d @-`：JSON 请求体。
- `--file PATH`：非 JSON 二进制上传（如 `uploadAgentArtifact` 的 `application/gzip`）。
- `-o FILE`：保存导出文件（ZIP/CSV 报表必传或建议传，大文件直接流式落盘）。
- `--all-pages`：自动沿 `next_page_token` 翻页合并 `items`（默认上限 `--max-pages 50`）。
- `--wait`：当返回包含异步 `op_...` 时自动轮询直至终态（支持普通实例操作与模型网关操作）；单独等待可用 `ogctl tenant wait <op_id>`。

---

## 4. 一键巡检入口

遇到“巡检 / 排障 / 看一下当前状态”类请求时，优先使用内置只读聚合命令：

```bash
# 平台超管一键巡检：健康检查 + 总览 KPI + 待审注册 + 待审中继续签 + 最近镜像构建 + Runtime 灰度 + 停用租户
./bin/ogctl platform health --days 7 --tz Asia/Shanghai

# 租户一键巡检：租户状态 + 系统状态 + 实例统计 + 配额 + 待审出站申请 + 最近异步操作
./bin/ogctl tenant summary --tenant <slug>
```

---

## 5. 按业务域按需查阅参考文档

不要猜测多步骤 SOP 或参数细节；按当前任务所属域读取对应参考文档：

| 场景 / 域 | 参考文档 | 覆盖 `ogctl` 域 |
| --- | --- | --- |
| 令牌签发、双令牌配置、多租户切换、排错 | [auth-and-tokens.md](references/auth-and-tokens.md) | `doctor`、`session-only` 边界 |
| **平台**：总览、租户生命周期、套餐、注册审批、跨租户项目/用户、平台审计 | [platform-tenants-governance.md](references/platform-tenants-governance.md) | `platform`: `overview`, `tenants`, `plans`, `signup-requests`, `projects`, `users`, `audit` |
| **平台**：Runtime 发布与灰度、Agent 全局目录与制品上传、桌面端发布 | [platform-runtimes-agents.md](references/platform-runtimes-agents.md) | `platform`: `runtimes`, `agents`, `desktop-releases` |
| **平台**：共享资源池（机器/节点/授权）、镜像构建队列、中继证书、网关插件与全平台设置 | [platform-pool-infra-settings.md](references/platform-pool-infra-settings.md) | `platform`: `pool`, `image-builds`, `relay`, `model-gateway-plugins`, `settings` |
| **租户**：总览、项目、成员邀请、机器/节点接入、实例生命周期/快照/操作、实例规格 | [tenant-org-infra.md](references/tenant-org-infra.md) | `tenant`: `overview`, `projects`, `members`, `targets`, `instances`, `instance-classes` |
| **租户**：配额、生命周期策略、出站审批、密钥、能力(Skill/MCP/插件)、自定义镜像、SSO/域名/品牌、服务账号、Break-glass、用量与审计 | [tenant-governance-security.md](references/tenant-governance-security.md) | `tenant`: `quotas`, `lifecycle`, `egress`, `secrets`, `capabilities`, `custom-images`, `agents`, `settings`, `service-accounts`, `break-glass`, `usage`, `audit` |
| **租户**：模型供应商、模型网关（连接/预设/账户/模型目录/同步/对账/插件）、声明式策略、路由组、虚拟 Key、LLM 用量 | [tenant-models-gateway.md](references/tenant-models-gateway.md) | `tenant`: `model-providers`, `model-gateway`, `model-gateway-policies`, `model-route-groups`, `model-virtual-keys`, `usage` (LLM) |

---

## 6. 高频复合排障建议

- **用户报“实例起不来 / 卡住”**：`tenant summary` → `listInstances` → `getInstance` → `listInstanceOperations` + `listInstanceEvents` + `getInstanceLogs` → 检查对应 `getTarget` / `listTargetNodes` 与 `getTenantQuota`。
- **自定义镜像构建失败**：
  - 平台侧排队列：`platform call listPlatformImageBuilds` + `getImageBuildSettings` + 检查共享池/构建节点 `listPoolTargets` / `listPoolTargetNodes`。
  - 租户侧看日志：`tenant call getCustomImageBuild` + `getCustomImageBuildLogs` + `getCustomImageBuildScan`。
- **出站被拦截**：`tenant call listEgressBlocks` → `listEgressRules` / `listEgressPresets` / `listEgressRuleRequests` → 确认合规（非云元数据、非私有网段）后 `approveEgressRuleRequest` 或 `createEgressRule`。
- **模型调用异常或费用对账**：`tenant call listModelGatewayProviders` → `testModelGatewayProvider` / `getModelGatewayProviderCapabilities` / `getModelGatewayProviderReconciliation` → `listLlmUsageRequests`。
