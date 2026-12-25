# 能力中心、Runtime 镜像目录与 Provider 策略架构

> 状态：有效
> 最后核对：2026-12-19（基线提交 e2906517；修正能力作用域与存储、OCI 标签名及 Runtime features 清单）
> 关联代码：`server/internal/domain/`、`server/internal/service/`、`server/internal/eval/`、`server/internal/runtimeagent/`、`server/internal/gateway/`、`server/internal/oginit/`

本文沉淀 OpenGent 两套紧密耦合的能力治理子系统：
1. **能力中心（Capability Center，D-126 / D-133 / D-134）**：5 类托管能力的发布、安全扫描、跨 7 个 Coding Agent 下发、以及远程 MCP 网关代理与工具级治理；
2. **Runtime 镜像目录与 Provider 策略（D-131）**：OCI Labels 自动登记、三通道 CLI 交付收敛、10 驱动统一 Provider 目录、`ManagedPolicy` 与个人订阅登录门控。

---

## 1. 能力中心（5 类能力 × 7 个 Agent 适配器）

### 1.1 五类托管能力

| 能力类型 | 作用域 | 存储与交付形式 | 安全门控 |
|---|---|---|---|
| **Skill** | 租户 / 项目 | ZIP 包（`SKILL.md` + 附件）存控制面 PostgreSQL（大包对象存储迁移见规划）；`runtime-agent` 解压至各 Agent Skills 目录并写托管标记 | 发布前与下发前静态安全扫描（`skillscan`）；命中 `high` 风险按 `skill_scan_high_action`（默认 `warn`，可设为 `block` 阻断发布与下发） |
| **MCP Server** | 租户 / 项目 | 支持 `stdio`（实例内进程）与 `remote`（`http` / `sse`）；远程 MCP 支持 `delivery_mode="gateway"`（推荐）或 `direct` | `stdio` 静态安全扫描按 `mcp_stdio_scan_high_action`（默认 `warn`，可设为 `block` 阻断保存与下发）；`remote` 校验外网出口与非私有网段；`headers`/`env` 密钥统一以环境变量引用，永不落盘明文 |
| **Agent Plugin** | 租户 | 审批通过的插件包；由 `runtime-agent` 在实例内构建本地受管 Marketplace 并启用 | 未审批版本不分发；托管模式（`allow_member_capabilities=false`）下禁用成员自定义及项目级未受管插件 |
| **Instructions** | 租户 / 项目 | 规则文本（`CLAUDE.md` / `AGENTS.md` / `GEMINI.md` / `QWEN.md` / `.mdc`）；按租户→项目顺序合并 | 受管块使用起止标记维护，不破坏成员自有段落 |
| **Subagents** | 租户 / 项目 | 角色定义文件（Markdown + frontmatter） | 托管模式下自动清理未受管 Subagent 文件 |

### 1.2 7-Agent 适配器能力矩阵

`server/internal/runtimeagent/adapter/` 当前内置 7 个 Coding Agent 适配器，配置写入实例工作区/HOME 时一律以环境变量占位符（`${VAR}` / `{env:VAR}` / `${env:VAR}` / `env_vars`）引用密钥，明文密钥仅保存在 `tmpfs` 进程环境：

| Agent 标识 (`agent`) | Skills 目录 | MCP 配置文件与传输支持 | `disabled_tools` 客户端下发 | Instructions 文件 | Subagents 目录 | Agent Plugin |
|---|---|---|---|---|---|---|
| `claude-code` | `.claude/skills` | `.claude.json`（`stdio` + `http` + `sse`） | `.claude/settings.json` `permissions.deny`（`mcp__<srv>__<tool>`） | `.claude/CLAUDE.md` | `.claude/agents` | 支持（受管 Marketplace） |
| `codex` | `.codex/skills`（托管清理 `.agents/skills`） | `.codex/config.toml`（`stdio` + `http`；**跳过 `sse`**） | `mcp_servers.<name>.disabled_tools` | `.codex/AGENTS.md` | `.codex/agents` | 支持（受管 Marketplace） |
| `opencode` | `.config/opencode/skills`（托管清理 `.agents/skills`） | `.config/opencode/opencode.json`（`stdio` + `http` + `sse`） | `permission` 工具禁用项（覆盖用户 `true`） | `.config/opencode/AGENTS.md` | `.config/opencode/agents` | 不适用 |
| `pi` | `.pi/agent/skills`（托管清理 `.agents/skills`） | `.pi/agent/mcp.json`（`stdio` + `http`；**跳过 `sse`**） | 不支持客户端字段（依赖 Gateway 代理拦截） | `.pi/agent/AGENTS.md` | `.pi/agent/agents` | 不适用 |
| `antigravity` | `.gemini/config/skills`（托管清理 `.gemini/antigravity-cli/skills`） | `.gemini/config/mcp_config.json`（`stdio` + `http` + `sse`） | 不支持客户端字段（依赖 Gateway 代理拦截） | `.gemini/config/GEMINI.md` | `.gemini/agents` | 不适用 |
| `cursor` | `.cursor/skills`（托管清理 `.agents/skills`） | `.cursor/mcp.json`（`stdio` + `http` + `sse`） | 不支持客户端字段（依赖 Gateway 代理拦截） | `.cursor/rules/opengent-managed.mdc` | `.cursor/agents` | 不适用 |
| `qwen-code` | `.qwen/skills`（托管清理 `.agents/skills`） | `.qwen/settings.json`（`stdio` + `http` + `sse`） | `mcpServers.<name>.excludeTools` | `.qwen/QWEN.md` | `.qwen/agents` | 不适用 |

### 1.3 MCP 网关代理、工具发现与 `disabled_tools` 执行边界

1. **Gateway 代理模式（`delivery_mode="gateway"`，D-126）**：
   - 真实远程 MCP 凭据（Bearer Token / API Key / 自定义 Headers）停留在 Gateway 内存，**永不下发至实例沙箱**；未声明 `mcp_gateway` 的旧版 Runtime 自动跳过 `gateway` 条目并发出告警，绝不回退明文直连。
   - 实例侧仅拿到 Gateway 代理地址（`/mcp/{mcp_server_id}`）与受保护占位凭证（`OG_GATEWAY_MCP_AUTH`），经实例回环代理与 mTLS 证书流式转发至 Gateway 代换监听。
   - **按次鉴权、SSRF 防护与安全 SSE 改写**：Gateway 每次请求实时校验实例证书/运行态、MCP `active` 状态、项目可见性与密钥可用性，本地限流 `429` 使用独立有界上下文落审计；转发上游使用 `egress.GuardPublicTransport`（禁环境代理、禁重定向、禁私网/回环/云元数据与 DNS 重绑定）；SSE 仅接受无编码 / 单一 `identity` / 单一 `gzip`，仅对 `event: endpoint` 做同源校验并改写为绑定 `(instanceID, mcpID, upstreamOrigin, configVersion, rawEscapedPath, query)` 的 HMAC 端点 `/mcp/{mcp_id}/__ep/{sig}...`，普通 `event: message` 零缓冲直通。
   - **元数据审计账本（遵守 D-076）**：`mcp_proxy_requests`（`FORCE RLS`，保留 30 天）仅记录归属、传输方式、HTTP 方法、结果分类、状态码、耗时与字节数，绝不保存请求/响应正文、工具参数、URL 或请求头明文。
   - 控制面提供只读探测 `POST /api/v1/mcp-servers/{mcp_server}:test`（租户经 `X-OpenGent-Tenant` 请求头），通过标准 JSON-RPC `initialize` → `notifications/initialized` → `tools/list` 发现工具列表（最多返回 `256` 个工具，单条描述清洗截断至 `240` 字符）。
2. **`disabled_tools` 的强制与尽力边界**：
   - 每个 MCP Server 最多配置 `256` 个禁用工具名（单名 `1..128` 可打印字符）。
   - **Gateway 代理模式（强制生效）**：Gateway 在转发 `tools/list` 响应（JSON / SSE / gzip）时自动过滤被禁用工具，并在 `tools/call` 请求阶段直接拦截被禁用工具调用，返回 JSON-RPC 错误（`tool disabled by tenant policy`），不发往上游 MCP Server。
   - **直连模式（`direct`）与 `stdio` 模式（尽力生效 / best-effort）**：Gateway 不在调用链路上，仅由支持的 Agent 适配器写入客户端配置（`claude-code`、`codex`、`opencode`、`qwen-code`）；对于不支持客户端禁用字段的 Agent（`pi`、`antigravity`、`cursor`）或成员自行发起的进程调用，**不构成硬隔离边界**。有强拦截要求的远程 MCP 必须采用 `delivery_mode="gateway"`。
3. **能力变更生效机制**：
   - `runtime-agent` 以非破坏方式热合并配置文件与目录；仅当需要更新环境变量或安全策略收紧（如撤回 `personal_login_drivers`）时，通过实例排空重启流程生效，不打断已持久化工作区。

---

## 2. Runtime 镜像目录与自动登记（D-131）

### 2.1 镜像契约与自发现

Runtime 镜像构建时写入双份自描述清单：
- **OCI Labels**：`io.opengent.runtime.schema`、`io.opengent.runtime.version`、`io.opengent.runtime.t3_version`、`io.opengent.runtime.min_client_version`、`io.opengent.runtime.features`、`io.opengent.runtime.variant`、`io.opengent.runtime.cli_order`、`io.opengent.runtime.cli.<name>`。
- **容器内清单元数据**：`/opt/opengent/runtime.json`。

控制面支持两种自动化登记路径：
1. `POST /api/v1/runtimes:register-from-image`（或 `ogctl platform runtime register --from-image <ref@sha256> [--manifest-file]`）：拉取镜像 OCI Labels 或读取离线 `--manifest-file`，要求镜像引用必须固定为 `@sha256:<64 hex>` digest，自动生成或更新 `runtimes` 记录（`manifest_source` 为 `image_labels` / `manifest` / `bootstrap` / `manual`）。
2. **平台登记策略（`platform_settings.runtime_registration`）**：
   - `auto_verify_on_register`：默认 `true`，登记后自动触发验证流水线。
   - `auto_promote`：默认 `manual`（可设为 `on_verified`），防止未经人工确认自动切换全平台默认 Runtime。

已登记 Runtime 的有效 `features` 集合由 `domain.NormalizeRuntimeFeatures` 校验，当前包括：`trusted_issuer`、`mcp_assertion`、`ide:code-server`、`agent-packages`（旧通道兼容）、`managed_policy`（启用 `/etc/t3code/policy.json`）、`run_verify`、`hermetic_egress`、`pre_pr_gate`、`provider_hot_reload`（D-147 运行期模型/协议热同步），以及 `acp:*`（如 `acp:qwen-code`）。

### 2.2 三通道 Agent CLI 交付收敛

- **Channel A（基础镜像预装）**：默认 Runtime 镜像预装 **5 个核心 CLI**（`claude-code`、`codex`、`opencode`、`pi`、`antigravity`），包装路径统一位于 `/opt/opengent/bin/`，随实例零等待就绪；镜像构建期对 `@opencode/cli` 去重仅保留单份平台二进制（`amd64` 固定 `x64-baseline` 防无 AVX2 沙箱 `SIGILL`，较全量 optionalDependencies 节省 ~780 MiB），实测体积与回环验收记录见 [plan-runtime-provider-catalog.md](../archive/plan-runtime-provider-catalog.md)。
- **Channel B（`agent-packages` 独立分发）**：已标记兼容废弃，不再作为新 Agent 接入路径。
- **Channel C（`og-init` 摘要校验扩展安装）**：适用于未预装的额外驱动/ACP Agent（如 `qwen-code` 等），在实例初始化阶段按 SHA-256 摘要校验拉取并安装，跨 K8s / Docker / Sandbox Target 行为一致。

---

## 3. 11 驱动统一 Provider 目录与策略下发（D-131）

### 3.1 官方 11 驱动权威清单

控制面 `server/internal/domain/provider_catalog.go` 与 T3 Code `t3code/apps/server/src/policy/managedProviders.ts` 保持 1:1 对齐，定义以下 **11 个** `ProviderDriverKind`：

<!-- doccontract:providers:start -->
| 驱动键 (`driver`) | 显示名 | 分类 (`category`) | 默认预装 | 默认启用 | 支持模型网关协议 | 包装路径 (`wrapper_path`) | 支持个人订阅登录 |
|---|---|---|---|---|---|---|---|
| `claudeAgent` | Claude Code | `gateway` | 是 | 是 | `anthropic` | `/opt/opengent/bin/claude` | 是 |
| `codex` | Codex | `gateway` | 是 | 是 | `responses` | `/opt/opengent/bin/codex` | 是 |
| `opencode` | OpenCode | `gateway` | 是 | 否 | `anthropic`, `chat` | `/opt/opengent/bin/opencode` | 是 |
| `pi` | Pi | `gateway` | 是 | 否 | `anthropic`, `chat` | `/opt/opengent/bin/pi` | 是 |
| `acpRegistry` | ACP Registry | `acp` | 否 | 否 | `chat`, `anthropic` | — | 否 |
| `antigravity` | Antigravity | `hybrid` | 是 | 否 | — | `/opt/opengent/bin/agy` | 是 |
| `cursor` | Cursor | `account_only` | 否 | 否 | — | — | 是 |
| `githubCopilot` | GitHub Copilot | `account_only` | 否 | 否 | — | — | 是 |
| `kiro` | Kiro | `account_only` | 否 | 否 | — | — | 是 |
| `fx` | FX | `account_only` | 否 | 否 | — | — | 是 |
| `muse` | Muse | `account_only` | 否 | 否 | — | — | 是 |
<!-- doccontract:providers:end -->

> **注意**：`acpRegistry` 通过 `acp_key` 标识具体 ACP Agent（当前目录已包含 `qwen-code`；Gemini CLI ACP 为待验证规划项，见 `arch-platform.md`），不支持个人订阅登录。`antigravity`（`agy 1.5.26`）经实测在 `agy acp` 的 `gemini-api-key` 模式下原生支持 `GOOGLE_GEMINI_BASE_URL` 并向 `/v1beta/models/{model}:streamGenerateContent?alt=sse` 发送 `X-Goog-Api-Key`（与 Model Gateway `/m/gemini` 协议匹配，当前目录先按 `hybrid` / D-129 个人登录治理，后续可直接扩展声明式网关改写）；D-129 个人登录默认自动放行 4 个核心 Google 域名，使用 Gemini Enterprise / Vertex / Preview 端点时可按需补充 `daily-cloudcode-pa.googleapis.com`、`aiplatform.googleapis.com`、`aicode.googleapis.com`、`antigravity.google`。

### 3.2 `ManagedPolicy` 与 `ProviderRewriteSpec` 双轨架构

1. **受管策略文件（`/etc/t3code/policy.json`）**：
   - 当 Runtime 声明 `managed_policy` 特性时，`og-init` 与 `runtime-agent` 将租户/项目的 Provider 启停、允许模式（`gateway` / `personal_login` / `disabled`）、锁定字段（`lock_fields`）及网关路由重写规格渲染至实例内受管策略文件。
   - T3 Server 启动时加载策略，隐藏被禁用驱动、锁定受控配置字段（如 `binaryPath`、`ANTHROPIC_BASE_URL`、`OPENAI_BASE_URL` 等），防止绕过企业模型网关。
2. **双轨 `ProviderRewriteSpec`**：
   - **远端平台模式实例**：网关凭据走实例内 loopback 代理与占位环境变量，实例内不持有真实上游 API Key。
   - **本机环境（桌面端直连企业模型网关，D-147）**：声明式 `ProviderRewriteSpec` 统一适配所有支持模型网关的驱动（`claudeAgent`、`codex`、`opencode`、`pi`、`acpRegistry`），复用成员已签发的项目级模型虚拟 Key。
3. **成员自助开通审批流（`provider_enable_requests`）**：
   - 当租户 `allow_member_provider_requests=true`（默认）时，成员可在客户端 Provider 目录卡片一键发起开通申请（`requested_mode`: `gateway` 或 `personal_login`，附带 ≤1000 字申请理由）。
   - 租户管理员在 Admin Web 审批通过后自动更新对应租户/项目 Provider 策略并记录审计日志；若申请 `personal_login`，仍受 [spec-opt-in-switches.md](spec-opt-in-switches.md) 的平台总闸门与驱动白名单约束。

## 4. Runtime Gate B 验证、`run_verify` 与 `AgentEval` 隔离（D-144）

- **Gate B 四态覆盖与统一必过门禁评估器**：`RuntimeVerificationReport` 报告 `coverage.{selfcheck,gate_b} ∈ {passed, failed, not_run, blocked}`，自动晋升、手动设默认与灰度发布统一调用 `domain.EvaluateRuntimePromotionGates`；默认 `manual` 模式与 `promotion_requires=["selfcheck", "gate_b"]`（经 3 节点 k3s + Docker `full`/`base` 连续 5 次验收通过后切换；显式配置 `["selfcheck"]` 仍兼容历史 D-070 报告与未内置 `og-gate-b-step` 的旧镜像），Gate B 绑定 34 套 D-143 合成 Replay 夹具覆盖 PRD §9.4 全部 8 项协议步骤（含显式 `restart_t3`）并断言零正文写入。
- **沙箱内确定性验证（`og-init run_verify`）**：通过 `POST /v1/run-verify` 以非特权 `agent` 用户执行声明式验证配方（支持 `hermetic` 断网出站配置与默认关闭的 `PrePRGate` 环境变量），仅向控制面回传元数据（退出码、计数、耗时、配方摘要、实例内日志路径），原始 stdout/stderr 留在实例卷内。
- **`AgentEval` 双向硬隔离（`server/internal/eval/`）**：通过 `server/.golangci.yml` 的 `runtime-verification-no-eval` 与 `eval-no-fleet-or-infra` 两条 `depguard` 规则保证发布验证不依赖随机 Eval、且 Eval 不调用 Compute Fleet 供给/删盘（仅复用现有租户目标与配额，默认 `advisory` 裁决态与元数据级 OTLP 导出）。租户私有录制夹具仅限来自三层开启的 `eval_trial`（MVP 拒绝成员交互会话），经密钥扫描 + 人工审批 + SHA-256 摘要锁定后仅限本租户使用，严禁进入平台 `RuntimeVerification`。
