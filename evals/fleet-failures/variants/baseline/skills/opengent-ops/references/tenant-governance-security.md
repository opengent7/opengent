# 租户管理：配额、出站、密钥、能力分发、自定义镜像、设置与审计

对应平面：`ogctl tenant`（仅使用 `OPENGENT_TENANT_TOKEN` + `--tenant <slug>` / `OPENGENT_TENANT`）。

---

## 1. 配额与生命周期策略（`quotas` / `lifecycle`）

```bash
# 三级配额（租户 / 成员默认 / 项目 / 单成员）
./bin/ogctl tenant call getTenantQuota
./bin/ogctl tenant call getProjectQuota -p project=prj_...
./bin/ogctl tenant call getMemberQuota -p user=usr_...
# 修改配额为 high 风险，先 describe + dry-run 再 --yes
./bin/ogctl tenant describe setMemberQuotaDefaults
./bin/ogctl tenant describe setProjectQuota
./bin/ogctl tenant describe setMemberQuota

# 生命周期策略（空闲休眠 / 回收 / 保留期）与生效预览
./bin/ogctl tenant call listLifecyclePolicies
./bin/ogctl tenant call getLifecyclePolicy -p level=tenant -p scope_id=tnt_...
./bin/ogctl tenant call getEffectiveLifecyclePolicy -p instance_id=ins_...
./bin/ogctl tenant describe setLifecyclePolicy
./bin/ogctl tenant call deleteLifecyclePolicy -p level=project -p scope_id=prj_... --dry-run
```

---

## 2. 出站策略与审批（`egress`）

> 安全红线：云元数据地址（如 `169.254.169.254`）与私有地址段绝不可放行；审批成员申请前核实域名归属与用途。

```bash
# 排查拦截日志与待审批申请
./bin/ogctl tenant call listEgressBlocks -p page_size=50
./bin/ogctl tenant call listEgressRuleRequests -p status=pending
./bin/ogctl tenant call listEgressRules --all-pages
./bin/ogctl tenant call listEgressPresets

# 审批或拒绝申请
./bin/ogctl tenant call approveEgressRuleRequest -p egress_request=egr_...
./bin/ogctl tenant call rejectEgressRuleRequest -p egress_request=egr_... -d '{"reason":"域名范围过宽"}'

# 维护规则与预设（deleteEgressRule、setEgressPreset 为高危）
./bin/ogctl tenant describe createEgressRule
./bin/ogctl tenant call deleteEgressRule -p rule=eru_... --dry-run
./bin/ogctl tenant call setEgressPreset -p preset=<key> -d '{"enabled":true}' --dry-run
```

---

## 3. 密钥管理（`secrets`）

> 密钥在后端信封加密存储、**只写不读**（只返回 `last4`）。通过 `-d @secret.json` 或 stdin 传入，切勿将密钥明文写入命令历史或回复中。

```bash
./bin/ogctl tenant call listSecrets --all-pages
./bin/ogctl tenant call getSecret -p secret=sec_...
./bin/ogctl tenant describe createSecret
./bin/ogctl tenant call deleteSecret -p secret=sec_... --dry-run

# 实例密钥绑定
./bin/ogctl tenant call listInstanceSecretBindings -p instance=ins_...
./bin/ogctl tenant call setInstanceSecretBindings -p instance=ins_... -d @bindings.json
```

---

## 4. Agent 策略与能力分发（`agents` / `capabilities`）

### 租户级 Agent 开关与版本固定（`agents`）

```bash
./bin/ogctl tenant call listTenantAgents
./bin/ogctl tenant call getTenantAgentPackagePolicy
# 查看平台已发布的 Agent 与 Runtime 目录（只读）
./bin/ogctl tenant call listAgents
./bin/ogctl tenant call listAgentVersions -p agent=claude-code
./bin/ogctl tenant call listRuntimes

# 修改启用/固定版本或制品策略（高危）
./bin/ogctl tenant describe updateTenantAgent
./bin/ogctl tenant describe updateTenantAgentPackagePolicy
```

### Skill / MCP Server / Agent 插件（`capabilities`）

- **Skills**：`listSkills`、`createSkill`、`getSkill`、`updateSkill`、`deleteSkill`(`high`)、`listSkillVersions`、`createSkillVersion`
- **MCP Servers**：`listMcpServers`、`createMcpServer`、`getMcpServer`、`updateMcpServer`、`updateMcpServerConfig`、`deleteMcpServer`(`high`)、`testMcpServer`、`getMcpServerEgress`、`allowMcpServerEgress`；Gateway 代理远程 MCP：`createGatewayMcpServer`、`updateGatewayMcpServer`、`listMcpProxyRequests`、`listMcpServerRequests`
- **Agent Plugins**：`listAgentPlugins`、`createAgentPlugin`、`getAgentPlugin`、`updateAgentPlugin`、`deleteAgentPlugin`(`high`)、`listAgentPluginVersions`、`createAgentPluginVersion`、`approveAgentPluginVersion`（未经租户管理员确认的版本不下发）、`getAgentPluginEgress`、`allowAgentPluginEgress`
- **分发与实例开关**：`listCapabilityAssignments`、`setCapabilityAssignment`、`listInstanceCapabilities`、`setInstanceCapabilities`

---

## 5. 自定义镜像、修订审批、构建与漏洞扫描（`custom-images`）

标准流程（定义/修订 → 审批 → 构建 → 看日志/扫描 → 发布）：

```bash
# 查看列表与详情
./bin/ogctl tenant call listCustomImages --all-pages
./bin/ogctl tenant call getCustomImage -p custom_image=cim_...

# 预览渲染后的 Dockerfile/规范（不落库）
./bin/ogctl tenant describe renderCustomImageSpec
./bin/ogctl tenant call renderCustomImageSpec -d @spec.json

# 修订版本与审批
./bin/ogctl tenant call listCustomImageRevisions -p custom_image=cim_...
./bin/ogctl tenant call approveCustomImageRevision -p custom_image=cim_... -p revision=1
./bin/ogctl tenant call rejectCustomImageRevision -p custom_image=cim_... -p revision=1 -d '{"reason":"..."}'

# 触发构建、追踪日志与扫描结果
./bin/ogctl tenant call buildCustomImage -p custom_image=cim_... -d '{}'
./bin/ogctl tenant call listCustomImageBuilds -p custom_image=cim_...
./bin/ogctl tenant call getCustomImageBuild -p build=cib_...
./bin/ogctl tenant call getCustomImageBuildLogs -p build=cib_...
./bin/ogctl tenant call getCustomImageBuildScan -p build=cib_...
./bin/ogctl tenant call rescanCustomImageBuild -p build=cib_...

# 发布 / 弃用 / 取消构建 / 豁免扫描（deprecate/delete/cancel/waive-scan 为高危）
./bin/ogctl tenant call publishCustomImage -p custom_image=cim_...
./bin/ogctl tenant call waiveCustomImageBuildScan -p build=cib_... -d '{"reason":"已评估误报"}' --dry-run
```

---

## 6. 租户安全策略、SSO、域名与品牌（`settings`）

```bash
# 镜像策略与安全策略（修改为高危）
./bin/ogctl tenant call getTenantImagePolicy
./bin/ogctl tenant describe setTenantImagePolicy
./bin/ogctl tenant describe setTenantSecurityPolicy

# SSO / OIDC（putTenantSSO 为高危；改完后用 testTenantSSO 验证）
./bin/ogctl tenant call getTenantSSO
./bin/ogctl tenant describe putTenantSSO
./bin/ogctl tenant call testTenantSSO

# 租户域名校验
./bin/ogctl tenant call listTenantDomains
./bin/ogctl tenant describe createTenantDomain
./bin/ogctl tenant call verifyTenantDomain -p id=<domain_id>
./bin/ogctl tenant call deleteTenantDomain -p id=<domain_id> --dry-run

# 品牌配置与素材
./bin/ogctl tenant describe setTenantBranding
./bin/ogctl tenant describe createTenantBrandAsset
```

---

## 7. 服务账号、Break-glass、计算用量与审计（`service-accounts` / `break-glass` / `usage` / `audit`）

```bash
# 服务账号与 Break-glass（仅只读查询；所有写操作为 session-only，需在 admin-web 执行；只读分享 createInstanceShare 为 high 风险）
./bin/ogctl tenant call listServiceAccounts
./bin/ogctl tenant call listServiceAccountKeys -p service_account=sa_...
./bin/ogctl tenant call listBreakGlassGrants

# 计算用量报表与 CSV 导出
./bin/ogctl tenant describe getUsageReport
./bin/ogctl tenant call getUsageReport -p from=2026-11-01 -p to=2026-12-01
./bin/ogctl tenant call getDailyUsage -p from=2026-11-01 -p to=2026-12-01
./bin/ogctl tenant call exportUsageReport -p from=2026-11-01 -p to=2026-12-01 --out ./usage.csv

# 租户审计日志
./bin/ogctl tenant describe listAuditLogs
./bin/ogctl tenant call listAuditLogs -p page_size=50
```
