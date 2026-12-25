# 双令牌配置与安全边界

OpenGent 运维分为两个物理隔离的权限平面：**平台超管平面（`ogctl platform`）**与**租户管理平面（`ogctl tenant`）**。两者必须使用**不同的平台颁发令牌**，不可互相回退。

---

## 1. 令牌签发建议

| 平面 | 环境变量 | 推荐令牌类型 | 前缀 | 权限与隔离特性 |
| --- | --- | --- | --- | --- |
| **平台超管运维** (`ogctl platform`) | `OPENGENT_PLATFORM_TOKEN` | 超级管理员个人 API Token（在 `admin-web` 账号设置 → API Token 签发） | `ogt_` | 继承超管身份；建议按需签发两枚：日常巡检只给 `scopes: ["read"]`，变更维护用 `scopes: ["read", "write"]`（设置较短过期时间，如 30–90 天） |
| **租户管理** (`ogctl tenant`) | `OPENGENT_TENANT_TOKEN` + `OPENGENT_TENANT` | **优先：该租户内的服务账号 Key**（角色 `tenant_admin` 或 `project_admin`，在租户 → 服务账号中创建）<br>次选：非超管的租户管理员个人 API Token | `ogsa_`（推荐）<br>或 `ogt_` | `ogsa_` 在数据库与 RLS 层**不可变地硬绑定单个所属租户**，绝对无法访问 `/platform/*` 或其他租户；审计日志会自动记录 `actor_type=service_account` 与 `api_token_id` |

> **为什么不建议把超管 `ogt_` 填进 `OPENGENT_TENANT_TOKEN`？**
> 1. `ogctl` 会直接拒绝 `OPENGENT_PLATFORM_TOKEN == OPENGENT_TENANT_TOKEN`。
> 2. 即使填了另一枚超管 `ogt_`，`ogctl tenant doctor` 也会输出明显告警；使用 `ogsa_` 才能确保即便误输 `--tenant other`，服务端也会直接返回 `404`。

---

## 2. 环境变量与多租户凭据文件用法

基础配置：

```bash
export OPENGENT_BASE_URL="https://opengent.example.com"

# 平台超管运维专用
export OPENGENT_PLATFORM_TOKEN="ogt_..."

# 租户管理专用（默认租户）
export OPENGENT_TENANT="acme"
export OPENGENT_TENANT_TOKEN="ogsa_..."
```

管理多个租户时，推荐将各租户服务账号 Key 分别保存在权限为 `0600` 的本机凭据目录（绝不放入 Git 仓库）：

```bash
chmod 700 ~/.config/opengent/tokens
chmod 600 ~/.config/opengent/tokens/acme.token

./bin/ogctl tenant doctor --tenant acme --token-file ~/.config/opengent/tokens/acme.token
./bin/ogctl tenant summary --tenant acme --token-file ~/.config/opengent/tokens/acme.token
```

---

## 3. 启动体检（`doctor`）

```bash
./bin/ogctl platform doctor
./bin/ogctl tenant doctor --tenant acme
```

`doctor` 会检查：
- 平台 `/healthz` 可达性；
- 当前令牌种类（`personal_api_token` / `service_account`）与脱敏摘要；
- `platform doctor`：强校验 `is_super_admin == true` 及 `/platform/overview` 可访问；
- `tenant doctor`：校验目标租户可访问、展示调用者在该租户的角色（`tenant_role`），并在令牌属于 `super_admin` 时发出最小权限告警。

---

## 4. `session-only` 操作边界（仅限 `admin-web` 浏览器会话）

根据后端 `server/internal/http/auth.go` 的 `sessionOnlyOperations`，以下操作**禁止**通过个人 API Token 或服务账号 Key 调用（`ogctl` 会在发请求前本地直接拦截并提示改用 `admin-web`）：

| 类别 | `operationId` | 处理方式 |
| --- | --- | --- |
| 租户销毁 | `deleteTenant` | 在 `admin-web` 超管/租户设置中经交互二次确认执行 |
| 服务账号与 Key 管理 | `createServiceAccount`、`updateServiceAccount`、`createServiceAccountKey`、`revokeServiceAccountKey` | 只读查询可用 `ogctl tenant`；增删改/签发 Key 在 `admin-web` 执行 |
| Break-glass | `createBreakGlassGrant`、`approveBreakGlassGrant`、`denyBreakGlassGrant`、`revokeBreakGlassGrant`、`connectBreakGlassGrant` | 只读审计可用 `ogctl tenant`；申请、审批与连接在 `admin-web` 执行 |
| 实例直连与预览 | `connectInstance`、`createMcpConnection`、`openInstanceIde`、`createGatewayTicket`、`openInstancePreview` | 在用户客户端或 `admin-web` 执行 |
| 个人账号凭据管理 | `createMyAPIToken`、`revokeMyAPIToken`、`changeMyPassword`、`logout`、`revokeMySession`、`createNativeAuthorization` | 在 `admin-web` 账号设置中执行 |

---

## 5. 常见鉴权与错误排查

| 错误现象 | 原因与处理 |
| --- | --- |
| `OPENGENT_PLATFORM_TOKEN is required` | 未设置平台令牌（`ogctl platform` 不会回退读取 `OPENGENT_TENANT_TOKEN` 或 `OPENGENT_API_KEY`） |
| `service account token (ogsa_...) cannot be used with ogctl platform` | 误将租户服务账号 Key 传给平台命令；改用超管 `ogt_` |
| `OPENGENT_PLATFORM_TOKEN and OPENGENT_TENANT_TOKEN must be distinct` | 两个环境变量填了同一枚令牌；请分别签发 |
| `HTTP 403 [PERMISSION_DENIED] ... lacks the write scope` | 当前是只读 Token（`scopes: ["read"]`）；确认确需变更后切换 `write` Token |
| `HTTP 404 [NOT_FOUND]`（租户平面） | 服务账号不属于该 `--tenant`，或目标资源不在当前租户 |
| `high-risk operation ... requires --yes` | 先运行 `--dry-run` 核对影响范围并征得用户确认，再追加 `--yes` |
