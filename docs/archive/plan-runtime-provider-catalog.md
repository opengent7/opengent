# Runtime 自动登记与统一 T3 Provider 策略重构规划（D-131）

> 状态：已完成（Phase 0–4 全部收口；最终运行时语义已沉淀至 `docs/runtime/arch-capabilities.md` 与 `docs/runtime/spec-opt-in-switches.md`）
> 最后核对：2026-12-12（基线提交 29918391；于 `opengent.191027.xyz` / `eos-docker1` / `eos-work1` 补齐 Phase 0 多架构镜像体积实测、`@opencode/cli` 780 MiB 去重修复与 `opencode`/`pi`/`agy` 隔离容器网关实测并归档）
> 关联代码：runtime/Dockerfile、Makefile、scripts/build-runtime-multiarch.sh、server/internal/domain/、server/internal/service/、server/internal/registry/、server/internal/oginit/、server/internal/runtimeagent/、admin-web/src/features/platform/、admin-web/src/features/agents/、t3code/apps/server/src/policy/、t3code/apps/web/src/opengent/

本文承载 OpenGent 对 **Runtime 版本运维流程** 与 **Agent 目录 / T3 Provider 配置改写机制** 的重构实施方案，对应正式技术决策 **[D-131](../design/decisions.md)**（含对 D-074 的部分修订、D-129 个人订阅开关落地，以及 PRD v1.51 §9 / §18.2 第 10 项更新）。

各阶段代码合并后，最终生效语义同步沉淀进 `docs/runtime/`，全部分期完成后本文按 [docs/README.md](../README.md) §五移入归档或删除。

---

## 一、已确认决策摘要（正式条目见 [decisions.md](../design/decisions.md) D-131）

产品负责人已于 2026-12-08 确认以下核心口径，正式决策正文与 D-074 / PRD v1.51 修订均已落库：

1. **Runtime 自动登记**：构建期写入 OCI Image Config Labels（`io.opengent.runtime.*`）与镜像内只读 `/opt/opengent/runtime.json`，支持 CI / CLI 与控制面启动幂等登记；自动触发验证，`runtime_registration.auto_promote` 默认保持 **`"manual"`**。
2. **CLI 分层预装与通道收敛**：
   - **通道 A（默认核心镜像预装）**：在 `claude-code`、`codex` 基础上，Phase 2 首批扩展预装 **`opencode`、`pi`、`antigravity`（`agy` CLI）**；`cursor`、`kiro`、`fx`、`muse` 暂不预装进默认镜像；
   - **通道 B（`agent-packages`）**：两步废弃，先折叠隐藏，保留已发布 OpenAPI `operationId` 向前兼容；
   - **通道 C（`og-init` 启动期受审安装）**：泛化为支持全目标（Docker / SSH / K8s / 沙箱）的长尾 CLI（如 `qwen-code`）与 CVE 应急覆盖通道。
3. **统一声明式 T3 Provider 策略**：按 T3 Code `ProviderDriverKind` 统一建模，远端平台实例与桌面本地模式（D-098）共用声明式改写清单，仅凭据绑定层分叉（远端回环占位符 vs 本地项目级可撤销虚拟 Key）；远端接入 T3 原生 `ManagedPolicy`（只读 `/etc/t3code/policy.json`）。租户禁用全部 Provider 时，允许进入实例使用终端/文件/IDE，仅在发起 AI 对话时提示管理员未启用任何 Provider。
4. **D-129 个人订阅开关与 Provider 审批流**：平台总闸门 + 租户开关默认全关；`antigravity` 等支持多种认证模式的驱动在默认基线下不开放 OAuth 个人登录，开启 D-129 开关与对应出站预设后按租户策略放行；远端与本地均支持「自由选 Driver + 一键申请」审批联动。

---

## 二、目标架构与核心设计

```mermaid
flowchart TB
    subgraph Build["1. 构建与自动登记 (Runtime)"]
        DF["runtime/Dockerfile<br/>核心网关 CLI 独立层 + OCI Labels + /opt/opengent/runtime.json"]
        CI["CI / ogctl / 启动引导<br/>读取 OCI Config Labels 幂等登记"]
        RV["runtime_versions<br/>自动填充 features + 预装 CLI 清单"]
        DF --> CI --> RV
    end

    subgraph CP["2. 控制面统一 Provider 策略中心"]
        CAT["代码权威能力矩阵<br/>(10 个 T3 ProviderDriverKind)"]
        POL["平台/租户 Provider 策略<br/>启停 + D-129 个人登录开关 + 审批流"]
        SPEC["声明式 ProviderRewriteSpec<br/>协议映射 / 改写模板 / 锁定字段 / 模型列表"]
        CAT --> SPEC
        POL --> SPEC
    end

    subgraph Remote["3A. 远端平台实例"]
        RA["runtime-agent<br/>凭据绑定 = 127.0.0.1/m/... + og-ph-占位符"]
        OGI["og-init (root)<br/>写只读 /etc/t3code/policy.json<br/>+ 通道 C 应急安装 + 包装脚本"]
        T3R["T3 Server (agent)<br/>原生 ManagedPolicy 锁字段 + 热同步 customModels"]
        SPEC --> RA --> OGI --> T3R
    end

    subgraph Local["3B. 桌面本地模式 (D-098)"]
        T3L["T3 Desktop Client<br/>凭据绑定 = 公网网关 URL + 项目级可撤销 Model API Key"]
        SPEC --> T3L
    end
```

### 2.1 Runtime 版本自动化：镜像自描述与零人工登记

#### 2.1.1 镜像自描述规范（Schema v1）
在 [runtime/Dockerfile](../../runtime/Dockerfile) 构建阶段同时写入两处等价元数据（统一由构建脚本生成，杜绝手工漂移）：

1. **OCI Image Config Labels**（供控制面或 `ogctl` 无需拉取整层镜像即可读取；规范解析由 [runtime_manifest.go](../../server/internal/domain/runtime_manifest.go) 承载）：
   - `io.opengent.runtime.schema="1"`
   - `io.opengent.runtime.version="<runtime-version>"`（默认来自 `$(VERSION)`，拒绝 `latest`，推送时拒绝 `-dirty`）
   - `io.opengent.runtime.t3_version="<t3-version>"`（须与 `/opt/t3/SOURCE` 归档版本一致）
   - `io.opengent.runtime.min_client_version="<optional-min-client-version>"`（可选）
   - `io.opengent.runtime.features="trusted_issuer,mcp_assertion,ide:code-server,acp:qwen-code,agent-packages"`（逗号分隔，值域严格受 `domain.NormalizeRuntimeFeatures` 校验并按字典序归一化；`managed_policy` 待 Phase 3 实现后再加入）
   - `io.opengent.runtime.cli.<agent-key>="<version>"`（每个预装 CLI 单独一个标签，如 `io.opengent.runtime.cli.claude-code="2.1.300"`、`io.opengent.runtime.cli.codex="0.162.1"`，避免 Dockerfile JSON 转义漂移）
   - 注：`runtime-agent` 版本已由二进制编译期 `-X version.Version=$(VERSION)` 注入并在 `GET /v1/status` 的 `version` 字段权威返回，不在 manifest / Labels 中重复声明。
2. **镜像内只读文件 `/opt/opengent/runtime.json`**（`root:root 0644`）：与上述 Labels 语义完全等价（`clis` 以有序 JSON 对象表示），由 `runtime-agent` 启动时限长只读加载（普通文件检查 + 64 KiB 上限）并在 `GET /v1/status` 中以 `manifest`（或封闭错误类别 `manifest_error`，老镜像缺失文件则静默省略）透出。

#### 2.1.2 两条自动登记入口
1. **CI / CLI 一键登记**：
   - 新增服务端端点 `POST /api/v1/runtimes:register-from-image`（`registerRuntimeFromImage`，超级管理员，幂等，按 `image` digest 去重）与 `ogctl platform runtime register --from-image <ref@sha256:…>`。
   - 控制面复用并扩展 [server/internal/registry/client.go](../../server/internal/registry/client.go) 读取 OCI Manifest（若为 multi-arch Index 则取首个 `linux/amd64` 或 `linux/arm64` 子清单）→ 拉取小体积 Config Blob（上限 1 MiB）→ 解析 `io.opengent.runtime.*` Labels → 校验未知 feature（fail closed 拒绝登记）。
   - **离线 / 私有仓库凭据不可达场景**：支持 `POST /api/v1/runtimes` 扩展接收 `manifest`（即 `runtime.json` 内容）或 `ogctl --manifest-file` 传入，仍免去手工勾选。
2. **随平台发布自动引导（Bootstrap）**：
   - 新增可选部署配置 `runtime.bootstrap_image_ref`（须含 `@sha256:`）与 `runtime.bootstrap_manifest_file`（可选，离线部署使用），随 Compose / Helm `values.yaml` 在每次发布时携带对应版本的固定摘要。
   - 控制面启动时在 `runtime_versions` 上执行幂等 upsert（按 `image_ref` 判断已存在则跳过），并写系统审计 `bootstrapRuntime`。

#### 2.1.3 自动验证与晋升策略
在 `platform_settings` 新增 JSONB 列 `runtime_registration`（`domain.RuntimeRegistrationSettings`，宽容解析、默认保守）：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `auto_verify_on_register` | `true` | 自动登记新 Runtime 且已配置验证项目时，自动发起一次验证任务 |
| `auto_promote` | `"manual"` | `"manual"`（仅自动验证，仍需管理员一键发布或建灰度计划）/ `"on_verified"`（验证通过后自动 `publish` 并 `set-default`，适合单租户或小团队私有化） |

#### 2.1.4 Admin Web 表单收敛
- 「Runtime 版本」页保留：**当前默认版本**、**新版本状态与一键「验证 / 发布 / 设为默认 / 灰度 / 拉黑」**、**只读展示预装 CLI 版本清单**。
- 新建弹窗默认折叠为「从镜像摘要自动读取（推荐）」，仅在兼容旧镜像（无 OCI Labels）时展开手工填写表单；`t3_version`、`runtime_agent_version`、`min_client_version` 与 `features` 默认只读展示。

---

### 2.2 CLI 交付分层与通道收敛

#### 2.2.1 三通道收敛表

| 通道 | 定位变化 | 适用目标 | 覆盖对象 | 生命周期与缓存 |
| --- | --- | --- | --- | --- |
| **通道 A（镜像核心预装）** | **唯一默认主路径** | Docker / SSH / K8s / 全部沙箱 | 核心预装 CLI：`claude-code`、`codex`、`opencode`、`pi`、`antigravity`（`agy` CLI） | 置于 Dockerfile 独立层，随 Runtime 镜像升级与回滚；`cursor`、`kiro`、`fx`、`muse` 暂不预装进默认镜像 |
| **通道 B（`agent-packages` 对象存储挂载）** | **两步废弃** | 原仅 Docker / SSH | 原仅 `claude-code`、`codex` | Phase 1 折叠隐藏到“高级（即将废弃）”；Phase 3 停止新增，仅对存量显式开启的部署保持读取兼容 |
| **通道 C（`og-init` 启动期受审安装）** | **全目标长尾与应急覆盖通道** | **全部目标（含 K8s / 沙箱）** | ① 未预装的长尾 CLI / ACP；② 核心 CLI 的 CVE 紧急覆盖版本 | `og-init` 在启动期下载校验 `npm integrity (sha512)` 或 `binary sha256`，解压至持久卷 `~/.opengent/cli/<driver>/<version>`，缓存命中免重下；包装脚本优先解析覆盖路径 |

#### 2.2.2 镜像体积与沙箱模板红线控制
- **分层顺序**：[runtime/Dockerfile](../../runtime/Dockerfile) 将基础 OS + Chrome 依赖 + `code-server` 置前，T3 Runtime 归档居中，**核心 Agent CLI 置于最末业务层**（在 `og-init`/`runtime-agent` 之前），CLI 升级仅重建/重拉最薄一层。
- **准入门槛**：默认镜像按高频核心使用集合收录 `claude-code`、`codex`、`opencode`、`pi`、`antigravity`，避免塞入 `cursor`/`kiro`/`fx`/`muse` 等非核心大体积专有捆绑包；Phase 0 先实测当前镜像及各新增 CLI（含 `antigravity` 双架构 tar.gz）的实际解压/压缩体积，并核对 E2B / CubeSandbox / SPACE / Daytona / Vercel 的模板体积与冷启动上限。

#### 2.2.3 CVE / 上游 CLI 破坏性变更三道防线
1. **秒级止血（< 30 秒）**：平台/租户通过策略将问题 driver 移出 `allowedDrivers`（或平台级紧急拉黑该 driver），下发后立即禁止新回合使用。
2. **标准修复（30–60 分钟）**：CI 更新 `Dockerfile` 对应 CLI 版本 ARG → 构建推多架构镜像 → 自动登记 + 自动验证 → 灰度/发布并设为默认。
3. **免重打应急兜底**：若遇线上存量沙箱/集群短期不便重建镜像，超级管理员通过通道 C 为该 driver 登记带 `sha512`/`sha256` 的紧急覆盖版本，实例下次启动时由 `og-init` 安装并经 `/opt/opengent/bin/<cli>` 包装脚本优先路由。

---

### 2.3 统一声明式 T3 Provider 策略与配置改写中心

#### 2.3.1 T3Code 全部 10 个 Driver 权威能力矩阵（代码常量）
权威定义迁入 `server/internal/domain/provider_catalog.go`（与 `t3code/apps/server/src/policy/managedProviders.ts` 的 `KNOWN_DRIVERS` 对齐，并通过单测/CI 核对一致性）：

| `ProviderDriverKind` | 类别 | 模型网关协议 | 配置改写方式 | 必须锁定的绕过字段 | R8 包装脚本 | 默认进镜像 |
| --- | --- | --- | --- | --- | --- | --- |
| `claudeAgent` | 网关可改写 | `anthropic` | Env：`ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_MODEL`；T3 `customModels` | `binaryPath`、`launchArgs`、`homePath` | `/opt/opengent/bin/claude` | 是 |
| `codex` | 网关可改写 | `responses` | Env：`OPENAI_API_KEY`（或 `OPENGENT_API_KEY`）；`.codex/config.toml` 或 `-c model_providers.opengent.*`；T3 `customModels` | `setupMode="existing"`、`binaryPath`、`launchArgs`、`homePath`、`shadowHomePath` | `/opt/opengent/bin/codex` | 是 |
| `opencode` | 网关可改写 | `anthropic` / `chat` | Env / OpenCode 配置注入自定义兼容 provider（`baseURL` + `apiKey` + models）；T3 `customModels` | `serverUrl=""`、`binaryPath` | `/opt/opengent/bin/opencode`（新增） | 是（Phase 2 验收后） |
| `pi` | 网关可改写（待验收） | `anthropic` / `chat` | Env / Pi `models.json` 注入自定义 `baseUrl` + `apiKey`；T3 `customModels` | `binaryPath`、`launchArgs` | `/opt/opengent/bin/pi`（新增） | 是（Phase 0 验收后） |
| `acpRegistry` | 逐条目判定 | 依条目（`qwen-code`→`chat`；`gemini`→待 `gemini` 协议） | `source="local"`、`commandPath`、`commandArgs`、`authMethodId` + 对应 Env；T3 `customModels` | `source="local"`、`commandPath`、`commandArgs`、`allowInstall=false`、`allowRegistryFetch=false` | `/opt/opengent/bin/qwen` 等 | 选装或走通道 C |
| `cursor` | 闭源账号绑定 | 不支持 | 不走模型网关；仅 D-129 个人登录开关启用 | `binaryPath` | 需登录放行时按 D-129 开关控制 | 否 |
| `kiro` | 闭源账号绑定 | 不支持 | 不走模型网关；仅 D-129 个人登录开关启用 | `binaryPath` | 同上 | 否 |
| `antigravity` | 多认证混合（核心预装） | `gemini`（待网关支持且 Phase 0 核验 `gemini-api-key` 是否吃自定义 baseURL）；否则走账号/GCP 认证 | `authMethod` 支持 `gemini-api-key` / `agent-platform` / `oauth-business` / `oauth-personal`（[settings.ts](../../t3code/packages/contracts/src/settings.ts)） | `binaryPath` | `/opt/opengent/bin/agy`（或 `antigravity`，按 D-129 管控 OAuth 登录） | 是（Phase 2 首批预装，默认关闭 OAuth 登录，由 D-129 开关或 `gemini` 网关控制） |
| `fx` | 闭源账号绑定 | 不支持 | 不走模型网关（共享 `fx login`）；仅 D-129 个人登录开关启用 | `binaryPath` | 同上 | 否 |
| `muse` | 闭源账号绑定 | 不支持 | 不走模型网关（`muse login`）；仅 D-129 个人登录开关启用 | `binaryPath` | 同上 | 否 |

> 注：Skill / MCP / Agent 插件（[capability.go:29](../../server/internal/domain/capability.go)）继续按其自身格式适配范围工作，在前端与 API 层补齐 `agent_key ↔ provider_driver` 显式映射（如 `claude-code ↔ claudeAgent`），不再让管理员面对两套割裂命名。

#### 2.3.2 统一声明式改写清单（`ProviderRewriteSpec`）
控制面按 `(tenant_id, project_id)` 产出统一的声明式 `ProviderRewriteSpec` 列表（同时被远端实例配置构造器和桌面本地端 API 消费）：

```json
{
  "driver": "claudeAgent",
  "instance_id": "claudeAgent",
  "display_name": "Claude Code",
  "mode": "gateway",
  "protocol": "anthropic",
  "models": [
    { "slug": "claude-opus-5-5", "name": "Claude Opus 5.5", "default": true }
  ],
  "rewrite": {
    "env": [
      { "name": "ANTHROPIC_BASE_URL", "template": "{{base_url}}", "sensitive": false },
      { "name": "ANTHROPIC_AUTH_TOKEN", "template": "{{api_key}}", "sensitive": true },
      { "name": "ANTHROPIC_MODEL", "template": "{{default_model}}", "sensitive": false }
    ],
    "config": {
      "customModels": ["{{models}}"]
    },
    "files": []
  },
  "lock_fields": ["config.binaryPath", "config.launchArgs", "environment.ANTHROPIC_BASE_URL", "environment.ANTHROPIC_AUTH_TOKEN"],
  "personal_login_allowed": false
}
```

#### 2.3.3 凭据绑定层双轨隔离（远端 vs 本地唯一分叉点）

| 维度 | 远端平台实例（`runtime-agent`） | 桌面本地模式（D-098，T3 Client） |
| --- | --- | --- |
| 数据来源 | 控制器经 mTLS 下发 `PUT /v1/config` & `PUT /v1/models` | 客户端调用 `GET /api/v1/me/provider-configs?project_id=...` |
| `{{base_url}}` | `http://127.0.0.1:<loopback>/m/<proto>`（或兼容 `/p/<id>`） | `https://<gateway-public-host>/m/<proto>` |
| `{{api_key}}` | 临时占位凭据 `og-ph-<48 hex>`（存 tmpfs，真实 Key 永不进沙箱） | `POST /api/v1/me/model-keys` 签发的项目级可撤销虚拟 Key |
| 写入落点 | `og-init` 写进程环境、配置文件与 `.t3/userdata/settings.json`；另写只读 `/etc/t3code/policy.json` | 写入本地 `providerInstances["opengent-<driver>"]`，记录 `OPENGENT_MODEL_KEY_ID` 供重应用/移除时吊销旧 Key |
| 约束力度 | 受 T3 原生 `ManagedPolicy` 强锁定 | 不套 `ManagedPolicy`，保留用户本机其他个人 Provider 自由配置 |

> **关键收益**：彻底消除目前 `server/internal/runtimeagent/adapter/*`（Go）与 `t3code/apps/web/src/opengent/localPlatformModels.ts`（TS）维护两套改写逻辑、已经漂移的问题；同时直接补齐 [plan-client-instance-environment.md](../design/plan-client-instance-environment.md) 中 Q8（创建实例前即可预览与实例完全一致的可用 Provider 与模型列表）。

#### 2.3.4 接入 T3Code 原生 `ManagedPolicy` 的精确分工与边界
核对 [managedPolicy.ts](../../t3code/packages/contracts/src/managedPolicy.ts)、[managedPolicyFile.ts](../../t3code/packages/shared/src/managedPolicyFile.ts) 与 [managedProviders.ts](../../t3code/apps/server/src/policy/managedProviders.ts) 后，有四个必须显式处理的工程约束：

1. **文件路径与最小权限写入**：
   - Linux 下固定路径为 `/etc/t3code/policy.json`。
   - `og-init` 以 root（UID 0，仅留 `CAP_SETUID`/`CAP_SETGID`，无 `CAP_DAC_OVERRIDE`）运行；只要 `runtime/Dockerfile` 预先创建 `mkdir -p /etc/t3code && chown root:root /etc/t3code && chmod 0755 /etc/t3code`，`og-init` 即可通过原子写文件 + 重命名写入 `0644` 的 `/etc/t3code/policy.json`，T3（`agent` UID 10001）可读但绝对无法篡改。
2. **严禁未知键（`onExcessProperty: "error"`）**：
   - T3 启动时严格校验 `ManagedPolicyDocument`（schemaVersion = `1`），出现任何未知字段会直接以 `SERVER_EXIT_CODE_MANAGED_POLICY` 退出。
   - 因此 `og-init` 生成 `/etc/t3code/policy.json` 必须使用强类型结构体并受 Runtime 版本 `features` 中的 `managed_policy` 能力门控；旧版 Runtime 不写入该文件，退回既有 `providerPolicy.ts` 行为。
3. **`ManagedPolicy` 与 `runtime-agent` 的职责边界（不重叠、不强行硬塞）**：
   - **`ManagedPolicy` 负责**：
     - `limits.providers.allowedDrivers`（租户/项目启用的驱动集合；若租户把所有驱动全关闭，因 schema 要求 `NonEmptyArray`，采用已确认兜底语义：允许成员进入实例正常使用终端、文件与 IDE，不写入非法空数组导致 T3 崩溃，由 `providerPolicy.ts` 拦截 AI 线程创建并返回明确提示“管理员未启用任何 Provider”）；
     - `limits.providers.instances.<driver>`（`locked: true`，固定 `binaryPath: "/opt/opengent/bin/<cli>"`、`launchArgs` 及受管模型/代理环境变量，由上游 `PIN_BYPASS_FIELDS` 自动锁定 Codex `setupMode: "existing"` 与 OpenCode `serverUrl: ""`）；
     - `limits.connect: false`、`limits.updates: { mode: "off" }`、`limits.telemetry: false`（按租户遥测开关）。
   - **`runtime-agent` + `.t3/userdata/settings.json` 继续负责**：
     - `customModels` 动态模型列表（`ManagedProviderInstance` schema 不含 `customModels`，且继续走 `PUT /v1/models` 免重启热同步）；
     - `acpRegistry` 的具体本地实例配置（`source: "local"`、`commandPath`、`commandArgs`、`authMethodId`）；
     - 平台模式专属的 `platformAcpRegistryCatalogOptions`（`allowInstall: false`, `allowRegistryFetch: false`），因为 `allowedDrivers` 只能控到 `acpRegistry` 驱动粒度，控不到具体注册表条目。
4. **策略变更的生效时机**：
   - 上游 `ManagedPolicy` 在 T3 Server 启动时只读取一次。
   - **Phase 3 初期**：修改 `allowedDrivers` 或 D-129 策略导致 `/etc/t3code/policy.json` 内容变化时，`runtime-agent` 对比新旧策略摘要返回 `restart_required: true`，复用现有的空闲自动重启与实例重启横幅机制（D-126）。
   - **Phase 3 后期（与 `plan-client-instance-environment.md` §5.4 衔接）**：在 `t3code/` 为 `ManagedPolicy` 增加受控的重载信号/热刷新机制，使新增可用 Provider 或放行 driver 无需重启实例。

---

### 2.4 D-129 个人订阅登录开关落地与「自由选 Driver + 一键申请」

#### 2.4.1 D-129 双层开关设计（默认全关，审计可追溯）
1. **平台总闸门（`platform_settings.provider_policy` JSONB）**：
   ```json
   {
     "allow_personal_provider_login": false,
     "allowed_personal_login_drivers": []
   }
   ```
   - 仅超级管理员可修改（`PUT /api/v1/platform/provider-policy`，写跨租户审计 `updatePlatformProviderPolicy`）。
   - 平台总闸门关闭时，所有租户即使历史打开过也立即按关闭处理（下限覆盖原则，与自定义镜像构建设置一致）。
2. **租户开关（`tenants.security_policy` 新增嵌入结构 `ProviderPolicySwitches`）**：
   - `allow_personal_provider_login`（`bool`，默认 `false`）：开启时界面强制提示“开启后各 Agent CLI 个人订阅服务条款与数据合规责任由本租户承担”（D-129）。
   - `personal_login_drivers`（`[]string`，默认空）：必须在平台 `allowed_personal_login_drivers` 子集内。
   - `allow_member_provider_requests`（`bool`，默认 `true`）：是否允许成员在客户端发起启用 Provider 申请。
   - 修改写租户审计 `updateTenantSecurityPolicy`。
3. **四处受控联动（全部仅对命中的 driver 放行，其余保持 R8 基线）**：
   - **`og-init` 凭据清理（[subscriptions.go](../../server/internal/oginit/subscriptions.go)）**：跳过 `personal_login_drivers` 对应 CLI 的凭据目录清理；
   - **包装脚本（`/opt/opengent/bin/*`）**：检查由 `og-init` 注入且被 `ManagedPolicy` 锁定的环境变量 `OPENGENT_PERSONAL_LOGIN_DRIVERS`（逗号分隔白名单），命中本脚本 driver 时放行 `login` / `auth login` 子命令；
   - **T3Code（[providerPolicy.ts](../../t3code/apps/server/src/opengent/providerPolicy.ts)）**：对命中的 driver 放行 `platformProviderSetupRestriction` 与登录 UI；**但始终维持 `binaryPath` 锁定与禁止任意未审 ACP 公网安装**；
   - **出站预设联动**：平台代码内置每个需登录的 driver 的官方认证/API 域名预设清单（例如 Cursor / Kiro / Anthropic OAuth / OpenAI OAuth），当租户开启或审批通过某 driver 的个人登录模式时，提供一键勾选同步写入租户/项目级出站规则（`source = 'provider_preset'`），避免“开了登录却被出站防火墙挡住”。

#### 2.4.2 「自由选 Driver + 一键申请」交互与审批流

**客户端（T3Code 设置 → Providers）行为矩阵：**

| 场景 | 平台已支持且租户已开通 | 平台已支持但租户未开通 | 平台暂不支持（无适配器） |
| --- | --- | --- | --- |
| **远端平台实例（默认合规）** | 可直接添加/启用；平台自动改写并注入回环网关配置，锁定启动字段与凭据变量 | 灰态显示，提供 **「申请启用」** 按钮（选择申请接入模式：网关 / 个人登录（若平台开放）） | 灰态显示并注明“当前平台未适配”，可选提交需求反馈（不走自动生效审批） |
| **远端平台实例（D-129 已开）** | 网关型自动注入网关配置；已获批个人登录型允许在沙箱内执行登录引导 | 同上，点 **「申请启用」** | 同上 |
| **桌面本地模式（D-098）** | 用户可自由添加任意 Provider；命中平台已开通的网关型 Provider 时，显示 **「一键接入平台模型」** 自动改写 URL + 虚拟 Key | 用户仍可按个人方式在本地自用；旁挂 **「申请平台模型支持」** | 用户在本地自由使用个人账号，不受平台约束 |

**审批数据结构（复用 [00025_egress_rule_requests.sql](../../server/internal/store/migrations/00025_egress_rule_requests.sql) 模式）：**
- 新增表 `provider_enable_requests`（ID 前缀 `ids.ProviderRequest = "pvq"`，开启 `ENABLE` + `FORCE ROW LEVEL SECURITY`）：
  - 字段：`id`, `tenant_id`, `project_id`, `requested_by`, `driver`（校验为已知 `ProviderDriverKind`）, `acp_key`（仅 `driver = 'acpRegistry'` 时非空）, `requested_mode`（`gateway` | `personal_login`）, `reason`, `status`（`pending` | `approved` | `rejected`）, `decided_by`, `decided_at`, `decision_reason`, `applied_egress_rule_ids`（`text[]`）, `created_at`, `updated_at`。
  - 同一 `(tenant_id, driver, acp_key, requested_mode)` 下仅允许一条 `pending` 记录（部分唯一索引防刷单）。
- **权限与审计**：
  - 项目成员或项目管理员可提交申请（`POST /api/v1/provider-requests`，需 `allow_member_provider_requests = true`），通知租户管理员；
  - 租户管理员审批（`POST /api/v1/provider-requests/{provider_request}:approve` / `:reject`，写审计 `approveProviderRequest` / `rejectProviderRequest`）；
  - 批准事务内**原子执行**：① 更新 `tenant_providers` 启用该 driver；② 若 `requested_mode = personal_login`（需校验平台 D-129 总闸门已开）则同步把该 driver 加入租户 `personal_login_drivers` 并按审批选项生成对应出站放行规则；③ 发送站内通知给申请人；④ 触发在线实例配置同步（免重启项直接生效，需改 `ManagedPolicy` 或通道 C 安装的标 `restart_required` 在下次启动生效）。

---

## 三、API、数据模型与兼容性红线

### 3.1 数据库迁移（全部加法、向前兼容 N−1）

| 迁移（按阶段） | 变更内容 | N−1 兼容性说明 |
| --- | --- | --- |
| Phase 1 | `runtime_versions` 新增 `installed_clis jsonb NOT NULL DEFAULT '{}'`、`manifest_source text NOT NULL DEFAULT 'manual'`；`platform_settings` 新增 `runtime_registration jsonb NOT NULL DEFAULT '{}'` | 全带默认值，旧版控制面忽略新列 |
| Phase 2 | 新增 `tenant_providers`（`tenant_id`, `driver`, `acp_key`, `enabled`, `route_protocol_override`, `default_model`, `config_overrides jsonb`, `updated_by`, `updated_at`，`FORCE RLS`）；保留旧 `agent_definitions`/`tenant_agents` 只读/双向同步 | 旧接口 `/tenant-agents` 与新接口共存，互不破坏 |
| Phase 3 | 新增 `runtime_cli_overrides`（通道 C 通用覆盖版本表：`driver`, `version`, `packages jsonb`, `status`, `blocked_reason`）；`runtime_versions` features 扩展枚举支持 `managed_policy` | 纯新增表，不改动 `agent_artifacts` / `agent_versions` |
| Phase 4 | `platform_settings` 新增 `provider_policy jsonb NOT NULL DEFAULT '{}'`；新增 `provider_enable_requests` 表（`FORCE RLS`） | 纯新增表与带默认值列，可随时安全回滚 |

### 3.2 OpenAPI 契约原则
- **严禁删除或重命名任何已发布 `operationId`**（`/agents*`、`/tenant-agents*`、`/agent-package-policy`、`/instances/{instance}/agent-versions` 等全部保留）：
  - `enabled_by_default` 字段在请求体中保持接受但记录弃用日志（无副作用），响应中固定返回真实语义；
  - 新增端点均按 Spec-first 先改 `server/api/openapi.yaml` → `make gen` → `make api-compat` 校验 Go/Python/TS SDK 兼容：
    - `POST /api/v1/runtimes:register-from-image`（`registerRuntimeFromImage`）
    - `GET/PUT /api/v1/platform/runtime-registration-settings`（`getRuntimeRegistrationSettings` / `updateRuntimeRegistrationSettings`）
    - `GET/PUT /api/v1/platform/provider-policy`（`getPlatformProviderPolicy` / `updatePlatformProviderPolicy`）
    - `GET /api/v1/providers`、`GET/PATCH /api/v1/tenant-providers/{driver}`（`listProviderDefinitions` / `listTenantProviders` / `updateTenantProvider`）
    - `GET /api/v1/me/provider-configs`（`getMyProviderConfigs`，供桌面本地模式与客户端预检统一拉取声明式改写清单）
    - `GET/POST /api/v1/provider-requests`、`POST /api/v1/provider-requests/{provider_request}:approve` / `:reject`

### 3.3 安全红线自查表（对齐 `AGENTS.md`）
- **零明文密钥入沙箱 / 日志 / 审计**：`ProviderRewriteSpec` 仅含模板占位符，远端实例始终走 `127.0.0.1` 回环代理 + `og-ph-…` 占位凭据；桌面本地端仅签发可撤销虚拟 Key 且只显示一次。
- **RLS 与跨租户隔离**：`tenant_providers`、`provider_enable_requests` 强制开启 `ENABLE` + `FORCE ROW LEVEL SECURITY`，跨租户查询一律返回 404。
- **审计全覆盖**：所有 Runtime 自动/手工登记、策略变更、D-129 开关修改、Provider 申请与审批均须调用 `audit.Record(ctx, …)`。
- **防配置逃逸**：远端模式下即使用户开启 D-129 个人登录，也绝不放开自定义 `binaryPath`、任意 shell 启动参数或公网未审 ACP 自动执行。

---

## 四、分阶段迁移计划与 PR 拆分

### Phase 0：前置实测与技术核验（已完成，2026-12-12 于 `opengent.191027.xyz` / `eos-docker1` / `eos-work1` 真机实测收口）
- **目标**：消除估算盲区，为镜像预装清单与体积优化提供实测数据。
- **产出 1（真实多架构 OCI 镜像层压缩与解压体积实测）**：

  | Runtime 版本（Aliyun 多架构 Index） | `linux/amd64` 压缩总大小 | `linux/arm64` 压缩总大小 | 核心 npm CLI 层（压缩） | `antigravity` 层（压缩） | T3 层（压缩） | 实测验证结果（`opengent.191027.xyz`） |
  | --- | --- | --- | --- | --- | --- | --- |
  | `0.1.13`（D-131 前基线，`sha256:55824de6…`） | `1,900.9 MiB`（解压 `5.70 GB`） | `1,424.2 MiB` | `208.7 MiB`（仅 `claude`+`codex`） | 无 | `~737 MiB`（含 `t3-archive` 死层） | `passed`（2026-12-07） |
  | `v0.1.15-og-05313fd969`（默认已发布，`sha256:388de943…`） | `1,892.5 MiB`（解压 `6.59 GB`） | `1,602.7 MiB` | `822.3 MiB` / `554.6 MiB` | `105.5 MiB` / `96.8 MiB` | `511.3 MiB`（含 `335.2 MiB` 死层） | `passed`（270s，2026-12-11） |
  | `v0.1.15-og-dde1fef17e`（已启用 `t3-archive` bind mount 裁剪，`sha256:edb383e8…`） | `1,458.9 MiB`（较 0.1.13 **−442 MiB**） | `1,173.8 MiB`（较 0.1.13 **−250 MiB**） | `822.3 MiB` / `554.5 MiB` | `105.5 MiB` / `96.8 MiB` | `77.9 MiB` / `75.4 MiB` | `passed`（304s，2026-12-12） |

- **产出 2（容器内各组件真实解压体积与 `@opencode/cli` 780 MiB 去重优化）**：

  | 组件 | 实测版本 | 镜像内实测解压体积（`linux/amd64`） | 备注与实测结论 |
  | --- | --- | --- | --- |
  | `@anthropic-ai/claude-code` | `2.1.300` | `255 MiB` | 单原生二进制 |
  | `@openai/codex` | `0.162.1` | `432 MiB` | `codex` 281M + `codex-code-mode-host` 71M + `voice`/GStreamer 75M |
  | `@opencode/cli` | `2.4.6` | **`1,041 MiB` → 去重后 `261 MiB`** | **实测发现**：`npm install -g` 在 Debian glibc 上残留全部 4 份平台包（`x64`/`x64-baseline`/`x64-musl`/`x64-baseline-musl`），而 `postinstall.mjs` 已硬链接 `bin/opencode.exe`。`runtime/Dockerfile` 已固定链接 `cli-linux-x64-baseline`（防止无 AVX2 沙箱 `SIGILL`）/ `cli-linux-arm64` 并删除 `node_modules/@opencode`，容器实测 **直降 780 MiB 解压体积（压缩约 −270 MiB，arm64 约 −255 MiB）** 且 `opencode v2.4.6` 正常执行 |
  | `@earendil-works/pi-coding-agent` | `1.8.0` | `171 MiB` | `dist` 23M + `node_modules` 144M |
  | `antigravity-cli`（`/opt/antigravity/antigravity`） | `1.5.26` | `306 MiB` | 压缩 tar.gz `105.5 MiB`（amd64）/ `96.8 MiB`（arm64） |
  | `code-server` / `/opt/t3` / `/opt/opengent` | `4.141.0` / `0.1.15` | `705 MiB` / `482 MiB` / `25 MiB` | `t3` 经 bind mount + 裁剪 `client`/`@transcribe-cpp` 后压缩仅 `77.9 MiB` |

  > **沙箱体积红线结论**：按 [ops-sandbox-target.md](../runtime/ops-sandbox-target.md)，Daytona 单实例磁盘硬上限 `10 GiB`、Vercel `64 GB`。经 `t3-archive` bind mount 裁剪与 `@opencode/cli` 780 MiB 去重后，完整 `linux/amd64` Runtime 解压体积降至约 **3.7 GB**（压缩约 **1.18 GiB**），低于 D-131 前 `0.1.13`（5.70 GB / 1.90 GiB），在 Daytona 10 GiB 磁盘上保留超过 6 GiB 工作区与缓存余量。

- **产出 3（`--network=none` 隔离容器内三款新增 CLI 网关协议与 `agy` 实测结论）**：
  1. **`opencode 2.4.6`**：加载 OpenGent 生成的 `@ai-sdk/anthropic` 自定义 provider 配置后，成功向回环端点发起 `POST /m/anthropic/v1/messages`（携带 `x-api-key` 占位凭据），流式回合返回 `ok`（`rc=0`）。
  2. **`pi 1.8.0`**：加载 `.pi/agent/models.json`（环境变量引用 `OPENGENT_PI_API_KEY`）后，成功向回环端点发起 `POST /m/anthropic/v1/messages?beta=true`，回合返回 `ok`（`rc=0`）。
  3. **`antigravity`（`agy 1.5.26`）**：
     - **ACP `gemini-api-key` 模式支持自定义 Base URL**：通过 `agy acp` 配合 `$GEMINI_HOME/settings.json`（`{"auth":{"type":"gemini-api-key"}}`）+ `GEMINI_API_KEY=<占位符>` + **`GOOGLE_GEMINI_BASE_URL`**，`authenticate` 成功（`{}`）且 `session/prompt` 完整收口（`stopReason: end_turn`），实测向自定义地址发送 `POST /v1beta/models/{model}:streamGenerateContent?alt=sse` 并携带 `X-Goog-Api-Key`——与 OpenGent Model Gateway 既有的 `/m/gemini` 协议与 `X-Goog-Api-Key` 剥离机制 1:1 对齐；**`GEMINI_BASE_URL` 实测被忽略**，仅 `GOOGLE_GEMINI_BASE_URL` 生效。
     - **官方 OAuth / GCP 出站域名核验**：二进制内置核心认证/API 域名为 `accounts.google.com`、`oauth2.googleapis.com`、`generativelanguage.googleapis.com`、`cloudcode-pa.googleapis.com`（已收录于 `domain.ProviderPersonalLoginEgressDomains`），另含可选预览/企业端点 `daily-cloudcode-pa.googleapis.com`、`aiplatform.googleapis.com`、`aicode.googleapis.com`、`antigravity.google`（企业版按需放行）。

### Phase 1：止痛——Runtime 自动登记 + Agent 目录瘦身（1–2 周，3 个 PR）
- **PR 1.1（Runtime 镜像自描述，已完成）**：`domain.RuntimeManifest` 解析与双向校验（[runtime_manifest.go](../../server/internal/domain/runtime_manifest.go)）、`runtime/Dockerfile`（将 `ARG T3_VERSION` 下移至使用层前保缓存 + OCI Labels + [write-runtime-manifest.py](../../runtime/scripts/write-runtime-manifest.py) 构建期校验并生成 `/opt/opengent/runtime.json`）、`scripts/build-runtime-multiarch.sh` 与 `Makefile` 自动推导并校验 `RUNTIME_VERSION`/`T3_VERSION`/`RUNTIME_FEATURES`、`runtime-agent` 限长读取普通文件并在 `GET /v1/status` 透出 `manifest` / `manifest_error`。
- **PR 1.2（控制面自动登记与引导，已完成）**：新增数据库加法迁移（`runtime_versions.installed_clis` / `manifest_source` 与 `platform_settings.runtime_registration`）、扩展 `server/internal/registry` 以私网默认拒绝的 SSRF 防护（仅对平台内置仓库、`runtime.private_registries`、`runtime.insecure_registries` 放行内网）与 1 MiB 配置上限读取 OCI Config Labels（支持多架构 Index 与平台内置仓库签名拉取）、实现 `POST /api/v1/runtimes:register-from-image` 与 `GET/PUT /api/v1/platform/runtime-registration-settings`（事务级 advisory lock 保证并发与多副本启动幂等）、`ogctl platform runtime register --from-image`（支持 `--manifest-file` / `--version` / `--no-auto-verify` / `--dry-run`）、控制面启动 `runtime.bootstrap_image_ref`（及可选 `runtime.bootstrap_manifest_file`）幂等引导，以及新登记自动触发验证（SAVEPOINT 防并发冲突中止事务）与可选 `auto_promote=on_verified` 仅对更新的 `testing` 版本自动晋升。
- **PR 1.3（Admin Web 收敛与清理死开关，已完成）**：Runtime 页只读展示 `installed_clis` 与 `manifest_source`、新建弹窗默认收敛为「从镜像摘要自动读取（推荐）」（支持离线 `runtime.json` 清单与版本覆盖，老镜像可切换手工登记并保留 `features` 勾选）并接入「自动登记与晋升策略」配置卡；Agent 目录彻底移除 `enabled_by_default` 死开关 UI（含平台总览卡片同步改为按 `kind !== "acp"` 展示）、默认模式下从默认 Runtime 清单只读展示内置 CLI 预装版本并折叠空内置版本表，同时将平台“Agent CLI 来源”8 个开关与租户“Agent 制品策略”默认折叠为「高级（即将废弃）」。
- **验收**：新发一版 Runtime 镜像不再需要手工填版本号、手勾 `features` 或在 Agent 目录手建内置 Agent 版本行；老镜像（无 Labels）仍兼容手工登记。

### Phase 2：核心重构——统一声明式 Provider 策略与双端改写统一（2–3 周，4 个 PR）
- **PR 2.1（核心 CLI 预装与包装脚本，已完成）**：按实测更新 `runtime/Dockerfile`（独立薄层预装 `opencode@2.4.6`、`@earendil-works/pi-coding-agent@1.8.0` 与 `antigravity-cli@1.5.26` 双架构 sha512 校验包，更新 `write-runtime-manifest.py` 多 CLI 校验输出），新增 `runtime/bin/{opencode,opencode2,pi,agy,antigravity}` R8 包装脚本并扩展 `og-init` 订阅凭据清理路径，落实 D-131 对 D-074 的修订。
- **PR 2.2（服务端统一 Provider 能力矩阵与 `tenant_providers`，已完成）**：建立权威 10 驱动矩阵与 T3Code `KNOWN_DRIVERS` 漂移守卫（`domain/provider_catalog.go`）、声明式改写清单构造器（`domain/provider_rewrite.go`，含 OpenCode `@ai-sdk/anthropic` `/v1` 与 Pi `.pi/agent/models.json` 无明文密钥环境变量引用）、`tenant_providers` 加法迁移（`ENABLE` + `FORCE ROW LEVEL SECURITY`）、`GET /providers` / `GET /tenant-providers` / `PATCH /tenant-providers/{driver}` / `GET /me/provider-configs` 端点与 `ogctl` 分类，放开租户禁用内置 `codex`/`claudeAgent`（全禁用保留终端/文件/IDE）、双向同步 `acpRegistry/qwen-code` 与旧表 `tenant_agents`，并在远端 `runtime-agent` 接入 `opencode`/`pi` 适配器与 `DriverPolicies` 策略执行。
- **PR 2.3（Admin Web 合并为「Provider 与模型策略」，已完成）**：将租户 `/t/$tenantSlug/agents` 升级为「Provider 与模型策略」视图（[TenantProvidersSection.tsx](../../admin-web/src/features/agents/components/TenantProvidersSection.tsx)、[AgentsPage.tsx](../../admin-web/src/features/agents/components/AgentsPage.tsx)），按 T3 Driver 统一管理全部网关/ACP Provider 启停（含禁用内置 `codex`/`claudeAgent`、全禁用兜底提示）、多协议驱动协议覆盖（`opencode`/`pi`）、默认模型选择（联动已发布路由组）及缺失路由告警跳转，折叠只读展示非网关驱动并保留下方 ACP 版本固定与旧版制品策略区（与 `tenant_agents` 双向刷新）。
- **PR 2.4（`t3code/` 本地模式 D-098 切换统一改写清单，已完成）**：同步 `@opengent/sdk` 至 `t3code/packages/opengent-sdk/lib`，重构 [localPlatformModels.ts](../../t3code/apps/web/src/opengent/localPlatformModels.ts) 与 [OpengentLocalPlatformModels.tsx](../../t3code/apps/web/src/opengent/OpengentLocalPlatformModels.tsx)，移除硬编码 `PLATFORM_AGENTS = ["claude", "codex"]`，消费 `GET /api/v1/me/provider-configs` 声明式支持全部已开通网关型 Provider（Claude / Codex / OpenCode / Pi / Qwen Code），保留 N-1 旧控制面 404/405 自动降级、全禁用提示与多实例虚拟 Key 吊销回收。
- **验收**：新增一个支持网关改写的 Provider 只需改一处声明式规则，远端实例与桌面本地模式同步可用；租户关闭 Codex 后新建/重启实例不再出现 Codex。

### Phase 3：架构收敛——接入 T3 原生 `ManagedPolicy` + 通道 C 泛化（2–3 周，3 个 PR，已完成并完成跨模型评审闭环）
- **PR 3.1（`og-init` 写只读 `/etc/t3code/policy.json`，已完成）**：
  - `runtime/Dockerfile` 预建 `root:root 0755` `/etc/t3code` 并将 `/etc/t3code/policy.json` 符号链接至每实例独立 `root:root 0755` tmpfs 路径 `/run/opengent/t3code-policy.json`（原生兼容 Docker `ReadonlyRootfs`、K8s `ReadOnlyRootFilesystem`、SSH `ProtectSystem=strict` 与全部沙箱，无需升级节点/Operator；`og-init` 核验父目录属主与无组/其他写权限，并将 `/etc/t3code` 加入自定义镜像受保护路径）；
  - 新增数据库迁移扩展 `runtime_versions.features` 支持 `managed_policy`，同步更新 `write-runtime-manifest.py`、`Makefile`、`scripts/build-runtime-multiarch.sh`、OpenAPI `RuntimeFeature` 与 Admin Web；
  - 新增强类型 `domain.ManagedPolicyDocument`（严格对齐 T3 `onExcessProperty: "error"`，覆盖 `maxRuntimeMode`/`clients`/`updates.feedUrl` 校验，绝不写空 `allowedDrivers`、绝不对 `acpRegistry` 写 `binaryPath`、仅允许回环网关 URL 写入 `ANTHROPIC_BASE_URL`、绝不落盘任何密钥或占位凭据）；
  - `runtime-agent` 在 `putConfig` 内直接向 `og-init` 核对 `ManagedPolicy` 能力（并与 `runtime.json` 的 `managed_policy` feature 交叉校验，瞬时故障或声明冲突均返回 503 fail-closed）；`og-init` 在策略能力可用时拒绝无策略启动，避免任何瞬时故障导致无策略降级运行；`PUT /v1/models` 对比策略摘要触发 `restart_required: true`（同时保留纯模型增删免重启热更新，并修复禁用最后一个驱动时 `trimRemovedProtocols` 未继承 `a.modelSubstituted` 的边界缺陷）。
- **PR 3.2（`t3code/` 补丁瘦身与热重载评估，已完成）**：
  - 纵深防御分工：`ManagedPolicy` 原生锁定 `allowedDrivers`、`binaryPath`、`PIN_BYPASS_FIELDS`（`codex.setupMode`、`opencode.serverUrl`）及回环 `ANTHROPIC_BASE_URL`；`t3code/apps/server/src/opengent/providerPolicy.ts` 补齐 5 驱动 `CANONICAL_PLATFORM_BINARIES`，在每次加载 `settings.json` 时剥离成员直接编辑文件写入的 `launchArgs`、`homePath`、`shadowHomePath` 与全部平台保留模型/配置目录/加载器环境变量（防绕过 API 直接改盘），并保留 `/opt/opengent/bin` `PATH` 前置、`platformAcpRegistryCatalogOptions` 与 N-1 旧版 Runtime 回退；
  - `platformModelSelectionRestriction` 与 `ProviderTurnStartService.ts` 在 `Object.keys(settings.providerInstances).length === 0` 时返回明确提示“No AI providers are enabled by your tenant administrator.”；
  - `serverSettings.ts` 先执行原生 `ManagedPolicy` `vetWrite` 透出原生 `use-disallowed-provider`/`write-managed-setting` 错误，再以 `platformProviderSettingsRestriction` 兜底拦截其余 `providerInstances` 改动（防篡改 `customModels` 与 `acpRegistry` 本地命令），并补齐回归测试验证回传锁定字段与非 Provider 设置写入；
  - **热重载评估结论**：上游 T3Code `ManagedPolicy` 作为启动期单次构造的 `Context.Service` 注入 8+ 个核心服务层，强行在 fork 内改为响应式 `SubscriptionRef` 会大幅放大上游合并冲突面；结合 PR 3.1 的策略摘要对比（`restart_required: true` + `ApplyRemovals` 即时裁剪 + D-126 空闲自动重启/重启横幅），Routine 模型变更已保持免重启，决定按 §2.3.4 推迟至上游或 `plan-client-instance-environment.md` §5.4 统一演进。
- **PR 3.3（通道 C 泛化与通道 B 标弃用，已完成）**：
  - 扩展 `oginit/acpinstall.go` 增加 `CLIRoot = ".opengent/cli"`、`OpInstallCLI` 与 `SyncAll`（已撤回/拉黑条目自动清理并回退镜像 CLI；升级下载瞬时失败保留当前可用覆盖），并在 `runtime-agent` 中置于 `Expand` 与 drain 锁之后执行（默认每次配置同步均清理旧覆盖以防 N-1 控制面回滚残留，仅控制面查库异常时置 `PreserveCLIOverrides` 降级保活）；更新 `runtime/bin/{claude,codex,opencode,pi,agy}` 全部 5 个包装脚本优先解析 `~/.opengent/cli/<key>/current/opengent-entry`（R8 拦截始终前置生效）；
  - 新增平台目录表 `runtime_cli_overrides`、`domain.NormalizeCLIOverride`（复用 SSRF + `npm sha512` / `binary sha256` 校验）、`/platform/cli-overrides` CRUD + `:block` API（写审计、`ogctl` 分类与 `make api-compat` 兼容）、全目标 `CLIOverrideDelivery` 下发（按驱动取最新记录，最新记录拉黑即回退镜像 CLI 不静默复活旧覆盖）以及将活跃覆盖下载域名自动并入 `agent_packages` 出站预设（保障 K8s 与沙箱默认拒绝出站下可用）；
  - 在 OpenAPI（8 个旧版 `agent-packages` 端点标 `deprecated: true`、保留全部 `operationId`）、[arch-platform.md](../runtime/arch-platform.md)（原 [plan-execution-runtime.md](plan-execution-runtime.md) §6.1）与 Admin Web 正式将通道 B 标为废弃。
- **验收**：实例内 `agent` 用户无法修改 `/etc/t3code/policy.json`，直接编辑 `.t3/userdata/settings.json` 注入 `launchArgs`/`homePath`/`shadowHomePath` 或模型环境变量也会在加载期被剥离；K8s 与沙箱目标均可通过通道 C 经出站预设验证应急版本覆盖；旧版 Runtime（无 `managed_policy` feature）无缝回退旧路径。

### Phase 4：自助治理——D-129 开关落地与 Provider 审批申请流（2–3 周，3 个 PR，已完成）
- **PR 4.1（D-129 双层开关与四处联动，已完成）**：
  - 数据库加法迁移（`20261208190000_d129_provider_policy_and_requests.sql`）：新增 `platform_settings.provider_policy` JSONB（默认全关）并扩展 `egress_rules_source_check` 支持 `'provider_preset'`；
  - 领域规则（[provider_policy_d129.go](../../server/internal/domain/provider_policy_d129.go)）：实现 `PlatformProviderPolicy`、`ProviderPolicySwitches`（嵌入 `tenants.security_policy`，`allow_member_provider_requests` 默认 `true`）、`EffectivePersonalLoginDrivers` 下限覆盖、`ProviderPersonalLoginEgressDomains` / `ProviderPersonalLoginEgressRules` 官方 HTTPS 443 出站预设，拒绝 `acpRegistry` 与未知驱动；
  - OpenAPI 新增 `GET/PUT /platform/provider-policy`（超级管理员跨租户审计），扩展 `TenantSecurityPolicy`、`listTenantProviders`、`ProviderDefinition`、`TenantProvider` 与 `GET /me/provider-configs` 并在 `ogctl` 分类与 `make api-compat` 校验通过；
  - 四处受控联动（全部仅对命中的 driver 放行，其余维持 R8 基线）：① `og-init`（[subscriptions.go](../../server/internal/oginit/subscriptions.go)、[handler.go](../../server/internal/oginit/handler.go)、[cmd/og-init/main.go](../../server/cmd/og-init/main.go)）在 `OpStartRuntime` 校验并按白名单跳过对应凭据清理，1 分钟后台巡检待策略就绪后按内存白名单执行（绝不误删唤醒实例已放行凭据，且 `qwen` 永不放行）；② 包装脚本（`runtime/bin/{claude,codex,opencode,pi,agy}`）检查受保护变量 `OPENGENT_PERSONAL_LOGIN_DRIVERS` 仅对命中驱动放行登录命令；③ `runtime-agent`（[config.go](../../server/internal/runtimeagent/config.go)、[models.go](../../server/internal/runtimeagent/models.go)）禁止外部/密钥伪造 `OPENGENT_PERSONAL_LOGIN_DRIVERS`，将命中驱动纳入 `ManagedPolicy` `allowedDrivers` 且始终锁定 `binaryPath` 与该变量；④ `t3code/` 服务端（[providerPolicy.ts](../../t3code/apps/server/src/opengent/providerPolicy.ts)、[ProviderAuthService.ts](../../t3code/apps/server/src/provider/ProviderAuthService.ts)、[ws.ts](../../t3code/apps/server/src/ws.ts)）保留 `OPENGENT_PERSONAL_LOGIN_DRIVERS` 并在命中驱动时仅放行认证操作与空 `customModels` 模型选择，持续拦截安装/卸载、`acpRegistry`、更新与 `binaryPath`/`launchArgs`/`homePath` 篡改。
- **PR 4.2（`provider_enable_requests` 后端与 Admin Web 审批，已完成）**：
  - 建表 `provider_enable_requests`（ID 前缀 `ids.ProviderRequest = "pvq"`，`ENABLE` + `FORCE ROW LEVEL SECURITY`，同一 `(tenant_id, driver, acp_key, requested_mode)` 仅允许一条 `pending` 部分唯一索引防刷单）；
  - 实现 `GET/POST /provider-requests` 与 `POST /provider-requests/{provider_request}:approve` / `:reject`（[provider_request.go](../../server/internal/service/provider_request.go)、[providers.go](../../server/internal/http/handler/providers.go)）：审批通过事务内原子校验平台总闸门、加入租户 `personal_login_drivers`、启用 `tenant_providers`（同步 ACP `tenant_agents`）、去重补充 `source = 'provider_preset'` 出站规则并入队出站同步、写站内信/邮件通知（双语模板）与全量审计，提交后触发租户在线实例配置同步，并通过真实 PG 18 集成测试验证下限覆盖、跨租户 RLS 404 隔离与原子联动；
  - Admin Web 落地平台 D-129 总闸门卡片（[PlatformProviderPolicyCard.tsx](../../admin-web/src/features/platform/components/PlatformProviderPolicyCard.tsx)）、租户 D-129 合规声明与开关卡（[TenantPersonalLoginCard.tsx](../../admin-web/src/features/agents/components/TenantPersonalLoginCard.tsx)）、Provider 申请审批队列（[ProviderRequestsSection.tsx](../../admin-web/src/features/agents/components/ProviderRequestsSection.tsx)，审批弹窗展示官方域名预设与租户/项目级选项）及非网关已放行驱动启停切换，双语 i18n 一致并补齐 Vitest 单元测试。
- **PR 4.3（`t3code/` 客户端设置页三态展示与一键申请，已完成）**：
  - 同步最新 `@opengent/sdk` 至 `t3code/packages/opengent-sdk/lib/`；
  - 新增 [providerCatalog.ts](../../t3code/apps/web/src/opengent/providerCatalog.ts) 与 [OpengentProviderCatalogCard.tsx](../../t3code/apps/web/src/opengent/OpengentProviderCatalogCard.tsx) 并挂载到 [ProviderSettingsPanel.tsx](../../t3code/apps/web/src/components/settings/ProviderSettingsPanel.tsx)：在远端平台模式与已登录 OpenGent 的桌面本地模式中按三态（已开通 / 平台支持待租户开通并支持一键提交申请与待审批状态展示 / 平台未支持或未开放个人登录）展示全部已知 Driver，兼容 N−1 旧控制面 404/405 静默隐藏，独立本地 T3Code 模式完全不可见。
- **验收**：默认基线下 R8 行为与现有集成测试 100% 一致；开启平台+租户 D-129 开关并审批通过某登录型 Provider 后，成员可完成登录且出站仅放行对应域名、仍不可改 `binaryPath`；平台或租户收紧 D-129 白名单时立即扇出同步给活跃租户，由 `og-init`（`OpSyncPersonalLogin`）即刻更新内存白名单并清理已撤销凭据（含 Cursor / Kiro 路径），同时控制面强制安全重启受影响实例（`restartInstanceForSecurityPolicy`）。跨模型评审发现的 B1、H1–H3、M1–M6 已全部闭环修复并通过验证。

---

## 五、与既有文档的衔接及合入前待确认项

### 5.1 与既有设计文档的关系
- **[plan-client-instance-environment.md](../design/plan-client-instance-environment.md)**：两篇方案高度互补。该文负责成员端“实例→云端环境、选 Agent 即开始、被动不唤醒”；本文负责平台/Admin Web/Runtime/本地 D-098 的“Agent 目录→T3 Provider 统一策略与 Runtime 自动化”，同时直接解决其 Q6（凭据热更新前置）与 Q8（创建前获取统一可用 Provider 与模型）。
- **[arch-platform.md](../runtime/arch-platform.md)**（原 [plan-execution-runtime.md](plan-execution-runtime.md) 第 6 节）：Agent Package 分发机制将在 Phase 3 落地后更新状态，明确由通道 A + 通道 C 取代。

### 5.2 已确认事项记录（2026-12-08）
1. **Phase 2 首批扩展预装**：已确认除 `claude-code`、`codex` 外，新增预装 **`opencode`、`pi`、`antigravity`**（`qwen-code` 继续走通道 C；`gemini-cli` 待模型网关补齐 `gemini` 协议后再评估）。
2. **`runtime_registration.auto_promote` 默认值**：已确认默认保持 **`"manual"`**（自动登记 + 自动验证，由管理员确认后发布/设为默认）。
3. **租户全禁用所有 Provider 时的兜底**：已确认允许成员进入实例使用终端、文件与 IDE，仅在发起 AI 对话时明确提示“管理员未启用任何 Provider”。
4. **ADR 与 PRD 同步**：已将 **D-131** 正式追加写入 [decisions.md](../design/decisions.md)、更新 D-074 标题并同步修订 [prd-opengent.md](../design/prd-opengent.md)（v1.51 §9、§18.2 第 10 项），全部分期已完成并归档。
