# 平台超管：共享资源池、镜像构建、中继证书、网关插件与全平台设置

对应平面：`ogctl platform`（仅使用 `OPENGENT_PLATFORM_TOKEN`）。

---

## 1. 平台共享资源池（`pool`）

> 平台共享池的机器与节点归属保留系统租户 `tnt_0000000000000000000000000p`（`platform-pool`）。使用 `ogctl platform` 的 `pool` 域别名操作时，CLI 会**自动注入**该租户头，无需手动处理。

### 共享池机器与节点操作

| 操作 | `operationId` | 风险 | 说明 |
| --- | --- | --- | --- |
| 列出共享池机器 | `listPoolTargets` | `read` | 查看全部平台池目标 |
| 查看/新建/修改/删除机器 | `getPoolTarget`、`createPoolTarget`、`updatePoolTarget`、`deletePoolTarget` | `read`/`write`/`high` | 删除需 `--yes` |
| 生成节点注册令牌 | `createPoolRegistrationToken` | `write` | 响应含一次性节点注册令牌，勿留存在日志中 |
| 列出池内节点 | `listPoolTargetNodes` | `read` | `-p target=tgt_...` |
| 封锁 / 解封 / 排空 / 移除节点 | `cordonPoolNode`、`uncordonPoolNode`、`drainPoolNode`、`deletePoolTargetNode` | `write`/`high` | `drain` 与 `delete` 需 `--yes` |

### 共享池授权（面向租户或套餐）

```bash
# 查看现有授权
./bin/ogctl platform call listPoolGrants

# 新增授权（先 describe 确认按 tenant_id 或 plan_id 授权）
./bin/ogctl platform describe createPoolGrant
./bin/ogctl platform call createPoolGrant -d @grant.json --dry-run

# 撤销授权（高危）
./bin/ogctl platform call deletePoolGrant -p pool_grant=pgr_... --dry-run
```

### 节点维护标准 SOP（安全下线池内节点）
1. `listPoolTargetNodes -p target=tgt_...` 确认节点状态与实例分布。
2. `cordonPoolNode -p target=tgt_... -p node=nod_...` 禁止新调度。
3. 确认可迁移/排空后，`drainPoolNode -p target=tgt_... -p node=nod_... --dry-run` → 用户确认后 `--yes`。
4. 确认节点排空后，如需下线再执行 `deletePoolTargetNode ... --yes`。

---

## 2. 跨租户镜像构建队列与设置（`image-builds`）

```bash
# 查看全平台构建队列（按状态/租户筛查）
./bin/ogctl platform describe listPlatformImageBuilds
./bin/ogctl platform call listPlatformImageBuilds -p page_size=20

# 查看与修改平台级镜像构建设置（高危，影响全平台构建与扫描策略）
./bin/ogctl platform call getImageBuildSettings
./bin/ogctl platform describe updateImageBuildSettings
./bin/ogctl platform call updateImageBuildSettings -d @image-build-settings.json --dry-run
```

---

## 3. 中继设置与证书续签审批（`relay`）

```bash
# 查看中继配置与待审证书续签
./bin/ogctl platform call getRelaySettings
./bin/ogctl platform call listRelayCertRenewals -p status=pending

# 审批或拒绝续签
./bin/ogctl platform call approveRelayCertRenewal -p renewal=<id> --dry-run
./bin/ogctl platform call rejectRelayCertRenewal -p renewal=<id> -d '{"reason":"..."}' --dry-run

# 修改中继设置（高危）
./bin/ogctl platform describe updateRelaySettings
./bin/ogctl platform call updateRelaySettings -d @relay.json --dry-run
```

---

## 4. 平台模型网关插件治理与全局设置（`model-gateway-plugins`）

```bash
# 查看平台模型网关插件目录与平台设置
./bin/ogctl platform call listPlatformModelGatewayPlugins
./bin/ogctl platform call getModelGatewaySettings

# 允许 / 禁止插件（deny 为高危）
./bin/ogctl platform call allowModelGatewayPlugin -p plugin=<slug>
./bin/ogctl platform call denyModelGatewayPlugin -p plugin=<slug> --dry-run

# 调整租户默认开关 / 专用管理模式 / 全局网关设置（均为高危，先 dry-run）
./bin/ogctl platform describe setModelGatewayPluginTenantDefault
./bin/ogctl platform describe setModelGatewayPluginDedicatedManagement
./bin/ogctl platform describe updateModelGatewaySettings
```

---

## 5. 全平台系统设置清单（`settings`）

所有修改类操作均为 `high` 风险，**必须先读取当前值（`get*`），展示变更 diff 并 `--dry-run`，获确认后再 `--yes`**：

| 配置域 | 查询（`read`） | 修改（`high`） |
| --- | --- | --- |
| 基础系统设置（注册、Runtime 校验等） | `getSystemSettings` | `updateSystemSettings` |
| 密钥环境变量白名单 | `getSecretEnvSettings` | `updateSecretEnvSettings` |
| 实例日志保留/采集设置 | `getInstanceLogSettings` | `updateInstanceLogSettings` |
| 沙箱实例默认设置 | `getSandboxInstanceSettings` | `updateSandboxInstanceSettings` |
| 平台沙箱驱动开关 | `getSandboxDriverSettings` | `updateSandboxDriverSettings` |
| Agent 制品源与同步设置 | `getAgentPackageSettings` | `updateAgentPackageSettings` |
| 平台品牌素材上传 | — | `createPlatformBrandAsset`（`write`） |
