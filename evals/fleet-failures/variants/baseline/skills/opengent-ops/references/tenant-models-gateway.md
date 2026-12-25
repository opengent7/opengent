# 租户管理：模型供应商、模型网关、路由组、虚拟 Key 与 LLM 用量

对应平面：`ogctl tenant`（仅使用 `OPENGENT_TENANT_TOKEN` + `--tenant <slug>` / `OPENGENT_TENANT`）。

> 模型网关涉及推理 Key 与生产模型路由。所有删除、停用插件、发布路由组、轮换 Key、吊销虚拟 Key 均为 `high` 风险，**必须先 `--dry-run` 经用户确认后再 `--yes`**。

---

## 1. 传统直连模型供应商与凭据代换（`model-providers`）

```bash
./bin/ogctl tenant call getModelProviderSettings
./bin/ogctl tenant call listModelProviders --all-pages
./bin/ogctl tenant call getModelProvider -p provider=<id>
./bin/ogctl tenant call testModelProvider -p provider=<id>

# 新建 / 修改 / 删除 / 更新全局设置
./bin/ogctl tenant describe createModelProvider
./bin/ogctl tenant describe updateModelProvider
./bin/ogctl tenant call deleteModelProvider -p provider=<id> --dry-run
./bin/ogctl tenant call updateModelProviderSettings -d @settings.json --dry-run
```

---

## 2. 模型网关供应商连接、账户、模型目录与插件（`model-gateway`）

### 插件启停（租户侧）

```bash
./bin/ogctl tenant call listModelGatewayPlugins
./bin/ogctl tenant call enableModelGatewayPlugin -p plugin=<slug>
./bin/ogctl tenant call disableModelGatewayPlugin -p plugin=<slug> --dry-run
```

### 供应商连接、内置预设与能力探测

```bash
./bin/ogctl tenant call listModelGatewayPresets
./bin/ogctl tenant call listModelGatewayProviders --all-pages
./bin/ogctl tenant call getModelGatewayProvider -p provider=mgw_...
./bin/ogctl tenant call testModelGatewayProvider -p provider=mgw_...
./bin/ogctl tenant call detectModelGatewayProtocols -d @probe.json
./bin/ogctl tenant call fetchModelGatewayUpstreamModels -d @probe.json
./bin/ogctl tenant call checkModelGatewayProviderManagement -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderCapabilities -p provider=mgw_...

# 创建 / 修改 / 删除
./bin/ogctl tenant describe createModelGatewayProvider
./bin/ogctl tenant call deleteModelGatewayProvider -p provider=mgw_... --dry-run
```

### 账户与模型目录管理

```bash
# 上游账户池
./bin/ogctl tenant call listModelGatewayAccounts -p provider=mgw_...
./bin/ogctl tenant describe createModelGatewayAccount
./bin/ogctl tenant call deleteModelGatewayAccount -p provider=mgw_... -p account=<id> --dry-run

# 模型目录与上游同步
./bin/ogctl tenant call listModelCatalogEntries -p provider=mgw_...
./bin/ogctl tenant call listModelGatewayProviderUpstreamModels -p provider=mgw_...
./bin/ogctl tenant call syncModelGatewayProviderModels -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderModelSync -p provider=mgw_...
./bin/ogctl tenant describe createModelCatalogEntry
./bin/ogctl tenant call deleteModelCatalogEntry -p provider=mgw_... -p model=<id> --dry-run
```

### 外部后端读取、费用对账与托管 Key 轮换

```bash
# 查看外部后端额度、用量、价格、账户、路由与对账报告
./bin/ogctl tenant call getModelGatewayProviderExternalQuota -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderExternalUsage -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderExternalPricing -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderExternalAccounts -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderExternalRoutes -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayProviderReconciliation -p provider=mgw_...

# 触发后端实际费用同步
./bin/ogctl tenant call syncModelGatewayProviderBackendCosts -p provider=mgw_...

# 托管轮换推理 Key（高危；支持 --wait 自动轮询 /model-gateway/operations/{op}）
./bin/ogctl tenant call rotateModelGatewayProviderInferenceKey -p provider=mgw_... --dry-run
# 确认后：
./bin/ogctl tenant call rotateModelGatewayProviderInferenceKey -p provider=mgw_... --yes --wait

# 查询模型网关异步操作记录
./bin/ogctl tenant call listModelGatewayProviderOperations -p provider=mgw_...
./bin/ogctl tenant call getModelGatewayOperation -p operation=op_...
```

---

## 3. 模型路由组、健康状态与版本发布（`model-route-groups`）

```bash
./bin/ogctl tenant call listModelRouteGroups --all-pages
./bin/ogctl tenant call getModelRouteGroup -p route_group=<id>
./bin/ogctl tenant call getModelRouteGroupHealth -p route_group=<id>
./bin/ogctl tenant call listModelRouteGroupRevisions -p route_group=<id>
./bin/ogctl tenant call getModelRouteGroupRevision -p route_group=<id> -p revision=1

# 重置成员/账户运行态冷却
./bin/ogctl tenant describe resetModelRouteGroupCooldown
./bin/ogctl tenant call resetModelRouteGroupCooldown -p route_group=<id> -d '{}'

# 编辑草稿后先 dry-run 再发布（publishModelRouteGroup 为高危，会即时切流）
./bin/ogctl tenant describe createModelRouteGroup
./bin/ogctl tenant describe updateModelRouteGroup
./bin/ogctl tenant call publishModelRouteGroup -p route_group=<id> --dry-run
./bin/ogctl tenant call deleteModelRouteGroup -p route_group=<id> --dry-run
```

---

## 4. 模型网关声明式策略规则（`model-gateway-policies`）

```bash
./bin/ogctl tenant call listModelGatewayPolicies --all-pages
./bin/ogctl tenant call getModelGatewayPolicy -p policy=mgp_...

# 干跑模拟策略命中（只读评估，不写库）
./bin/ogctl tenant describe evaluateModelGatewayPolicies
./bin/ogctl tenant call evaluateModelGatewayPolicies -d @eval.json

# 创建 / 修改 / 删除（删除为 high 风险）
./bin/ogctl tenant describe createModelGatewayPolicy
./bin/ogctl tenant describe updateModelGatewayPolicy
./bin/ogctl tenant call deleteModelGatewayPolicy -p policy=mgp_... --dry-run
```

---

## 5. 模型虚拟 Key 治理（`model-virtual-keys`）

> 提示：个人 API Token 默认不能创建/轮换/吊销“我的虚拟 Key”，**服务账号 Key（`ogsa_`）允许管理自身虚拟 Key**；租户管理员吊销任意虚拟 Key 走 `listModelVirtualKeys` / `revokeModelVirtualKey`。

```bash
# 租户管理员视角：查看与吊销租户内所有虚拟 Key
./bin/ogctl tenant call listModelVirtualKeys --all-pages
./bin/ogctl tenant call revokeModelVirtualKey -p key=<id> --dry-run

# 调用者自身视角（当前服务账号）
./bin/ogctl tenant call listMyModelKeys
./bin/ogctl tenant call listMyModelKeyModels
./bin/ogctl tenant describe createMyModelKey
./bin/ogctl tenant call rotateMyModelKey -p key=<id> --dry-run
./bin/ogctl tenant call revokeMyModelKey -p key=<id> --dry-run
```

---

## 6. LLM 用量、费用与请求明细（`usage`）

```bash
./bin/ogctl tenant describe getLlmUsageOverview
./bin/ogctl tenant call getLlmUsageOverview
./bin/ogctl tenant call getLlmUsageReport -p from=2026-11-01 -p to=2026-12-01
./bin/ogctl tenant call listLlmUsageBackendCosts -p from=2026-11-01 -p to=2026-12-01
./bin/ogctl tenant call listLlmUsageRequests -p page_size=50
./bin/ogctl tenant call exportLlmUsageReport -p from=2026-11-01 -p to=2026-12-01 --out ./llm-usage.csv
```
