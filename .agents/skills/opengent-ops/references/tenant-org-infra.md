# 租户管理：组织、项目、成员、机器节点与实例运维

对应平面：`ogctl tenant`（仅使用 `OPENGENT_TENANT_TOKEN` + `--tenant <slug>` / `OPENGENT_TENANT`）。

> 凡路径含 `{tenant}` 或请求头含 `X-OpenGent-Tenant` 的租户操作，`ogctl tenant` 会自动绑定当前 `--tenant`，无需手动再传 `-p tenant=...`。

---

## 1. 租户总览、基础信息与套餐（`overview`）

```bash
# 租户一键巡检（推荐首选）
./bin/ogctl tenant summary --tenant acme

# 单独查询
./bin/ogctl tenant call getTenant
./bin/ogctl tenant call getSystemStatus
./bin/ogctl tenant call listAvailablePlans

# 修改租户基础信息 / 切换套餐（changeTenantPlan、restoreTenant 为高危）
./bin/ogctl tenant describe updateTenant
./bin/ogctl tenant call changeTenantPlan -d '{"plan_id":"pln_..."}' --dry-run

# 导出租户数据 ZIP
./bin/ogctl tenant call exportTenantData --out ./acme-export.zip
```

> `deleteTenant` 属于 `session-only`，必须在 `admin-web` 浏览器中操作。

---

## 2. 项目与项目成员（`projects`）

```bash
# 项目 CRUD 与归档
./bin/ogctl tenant call listProjects --all-pages
./bin/ogctl tenant describe createProject
./bin/ogctl tenant call createProject -d '{"name":"Payments","slug":"payments"}'
./bin/ogctl tenant call getProject -p project=prj_...
./bin/ogctl tenant call updateProject -p project=prj_... -d '{"name":"Payments Core"}'
./bin/ogctl tenant call listProjectImages -p project=prj_...

# 归档 / 取消归档 / 删除（archiveProject、deleteProject 为高危）
./bin/ogctl tenant call archiveProject -p project=prj_... --dry-run
./bin/ogctl tenant call unarchiveProject -p project=prj_...
./bin/ogctl tenant call deleteProject -p project=prj_... --dry-run

# 项目成员管理（removeProjectMember 为高危）
./bin/ogctl tenant call listProjectMembers -p project=prj_...
./bin/ogctl tenant describe addProjectMember
./bin/ogctl tenant call updateProjectMember -p project=prj_... -p user=usr_... -d '{"role":"project_admin"}'
./bin/ogctl tenant call removeProjectMember -p project=prj_... -p user=usr_... --dry-run
```

---

## 3. 租户成员与邀请（`members`）

```bash
./bin/ogctl tenant call listTenantMembers --all-pages
./bin/ogctl tenant call listInvitations

# 邀请成员 / 吊销邀请 / 修改角色 / 停用成员（disableTenantMember 为高危）
./bin/ogctl tenant describe inviteTenantMember
./bin/ogctl tenant call inviteTenantMember -d '{"email":"dev@acme.com","role":"project_member"}'
./bin/ogctl tenant call updateTenantMember -p user=usr_... -d '{"role":"tenant_admin"}'
./bin/ogctl tenant call disableTenantMember -p user=usr_... --dry-run
./bin/ogctl tenant call revokeInvitation -p invitation=inv_...
```

---

## 4. 执行目标（机器）与节点管理（`targets`）

支持 Docker、K8s / K3s（Operator 或 API 直连）、SSH、外部 Sandbox 驱动四种执行目标：

```bash
# 目标列表、详情与可见范围
./bin/ogctl tenant call listTargets --all-pages
./bin/ogctl tenant call getTarget -p target=tgt_...
./bin/ogctl tenant describe createTarget
./bin/ogctl tenant call setTargetVisibility -p target=tgt_... -d @vis.json --dry-run

# K8s API 直连：接入前获取 RBAC / 预检凭据，以及目标级配置与校验
./bin/ogctl tenant call getK8sRbacManifest
./bin/ogctl tenant call checkK8sCredential -d @k8s-cred.json
./bin/ogctl tenant call getTargetK8sRbac -p target=tgt_...
./bin/ogctl tenant call getTargetK8sCredential -p target=tgt_...
./bin/ogctl tenant call setTargetK8sCredential -p target=tgt_... -d @k8s-cred.json --dry-run
./bin/ogctl tenant call verifyTargetK8sCredential -p target=tgt_...

# Sandbox 驱动目标：查询驱动、接入前预检、凭据配置与校验、出站策略翻译与重新下发
./bin/ogctl tenant call listSandboxDrivers
./bin/ogctl tenant call checkSandboxDriver -d @sbx-check.json
./bin/ogctl tenant call getTargetSandboxCredential -p target=tgt_...
./bin/ogctl tenant call setTargetSandboxCredential -p target=tgt_... -d @sbx.json --dry-run
./bin/ogctl tenant call verifyTargetSandboxCredential -p target=tgt_...
./bin/ogctl tenant call getTargetEgressTranslation -p target=tgt_...
./bin/ogctl tenant call reapplyTargetSandboxEgress -p target=tgt_... --dry-run

# Docker / Operator / SSH 接入
./bin/ogctl tenant call createRegistrationToken -p target=tgt_...
./bin/ogctl tenant describe createSSHInstall
./bin/ogctl tenant call getSSHInstall -p target=tgt_... -p install=<id>

# 节点运维（封锁 / 解封 / 排空 / 删除）
./bin/ogctl tenant call listTargetNodes -p target=tgt_...
./bin/ogctl tenant call cordonNode -p target=tgt_... -p node=nod_...
./bin/ogctl tenant call uncordonNode -p target=tgt_... -p node=nod_...
./bin/ogctl tenant call drainNode -p target=tgt_... -p node=nod_... --dry-run
./bin/ogctl tenant call deleteTargetNode -p target=tgt_... -p node=nod_... --dry-run
```

---

## 5. 实例规格、实例生命周期、快照与异步操作（`instance-classes` / `instances`）

### 实例规格（`instance-classes`）

```bash
./bin/ogctl tenant call listInstanceClasses
./bin/ogctl tenant describe createInstanceClass
./bin/ogctl tenant call updateInstanceClass -p class=cls_... -d @cls.json
./bin/ogctl tenant call deleteInstanceClass -p class=cls_... --dry-run
```

### 实例查询与排障（`instances`）

```bash
./bin/ogctl tenant call getInstanceStats
./bin/ogctl tenant call listInstances -p scope=tenant --all-pages
./bin/ogctl tenant call getInstance -p instance=ins_...
./bin/ogctl tenant call listInstanceOperations -p instance=ins_...
./bin/ogctl tenant call listInstanceEvents -p instance=ins_...
./bin/ogctl tenant call getInstanceLogs -p instance=ins_...
./bin/ogctl tenant call getInstanceAgentVersions -p instance=ins_...
./bin/ogctl tenant call listInstanceSnapshots -p instance=ins_...
```

### 实例变更与异步等待

所有 `202` 生命周期操作均可加 `--wait` 自动轮询 `op_...` 直至终态：

- **常规操作（`write`）**：`createInstance`、`updateInstance`、`startInstance`、`stopInstance`、`hibernateInstance`、`wakeInstance`、`restartInstance`、`upgradeInstance`、`keepInstanceAwake`、`pinInstance`、`unpinInstance`、`undeleteInstance`、`retryInstance`、`snapshotInstance`、`setInstanceAgentVersions`、`cancelOperation`。
- **高危操作（`high`，必须先 `--dry-run` 经确认再 `--yes`）**：`deleteInstance`、`rebuildInstance`、`restoreInstance`、`archiveInstance`、`transferInstance`、`revokeInstanceSessions`、`deleteInstanceSnapshot`。
- **`session-only`（仅限客户端/浏览器）**：`connectInstance`、`createMcpConnection`、`openInstanceIde`、`createGatewayTicket`、`openInstancePreview`。

```bash
# 示例：启动实例并等待就绪
./bin/ogctl tenant call startInstance -p instance=ins_... --wait

# 单独查询或等待某个异步操作
./bin/ogctl tenant call listOperations -p page_size=20
./bin/ogctl tenant call getOperation -p operation=op_...
./bin/ogctl tenant wait op_... --timeout 5m
```
