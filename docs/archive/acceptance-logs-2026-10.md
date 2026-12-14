# 历史真实验收流水记录（2026-10）

> 状态：已完成
> 最后核对：2026-12-14（从 `ops-sandbox-target.md`、`dev-desktop-release.md` 与 `arch-model-gateway.md` 归档迁入 2026-10 历史验收流水）
> 关联代码：`docs/runtime/ops-sandbox-target.md`、`docs/runtime/dev-desktop-release.md`、`docs/runtime/arch-model-gateway.md`

本文归档 2026-10 期间执行过的沙箱平台、公网中继、模型网关外部连接/有状态续接与桌面端跨架构打包的原始验收流水记录，供追溯环境细节与耗时基线；当前有效的部署与排障规范见 [ops-sandbox-target.md](../runtime/ops-sandbox-target.md)、[arch-model-gateway.md](../runtime/arch-model-gateway.md) 与 [dev-desktop-release.md](../runtime/dev-desktop-release.md)。

---

## 公网中继真实环境验收（2026-10-30）

平台以 Compose 部署在办公室测试机（私网地址，没有任何入站映射，Docker 目标的机器不需要），中继部署在公网主机（`deploy/relay/` 的 Compose，中继名 `dz-1`，按 `ops-sandbox-target.md`「中继主机部署」签发），沙箱平台为 **E2B 云**（`hosting=saas`，平台入口 `relay`），Runtime 为阿里云公开仓库中的 amd64 镜像（E2B 只能匿名拉取，Runtime 版本没有仓库凭据）。成员 Web 经本机 SSH 隧道访问平台。全部通过：

- **连接**：Gateway 对中继保持 2 条连接器会话，中继 `/healthz` 为 `ok`；实例的注册与 Hub 连接都经中继（`opengent_relay_connections_total{result="forwarded"}`），实例记录 `platform_entry=relay`；从创建到运行约 2 分 30 秒（含模板）。
- **成员 Web**：进入实例约 10 秒；Claude Code 一轮对话（经凭据代换端口 8446）写文件并执行命令，流式输出正常。
- **出站**：npm、git 允许；未放行的公网域名被出站代理拒绝（CONNECT 403），平台私网地址不可达；`169.254.169.254` 返回 401（E2B 自带 MMDS，见 D-088）。PyPI 未测（Runtime 镜像没有 pip）。
- **休眠与恢复**：休眠 10 秒、唤醒 15 秒，之后文件完整、同一线程继续；重启中继约 15 秒、重启 Gateway 约 18 秒后实例的 Hub 连接自动恢复，之后模型回合正常。
- **抓包**：验收期间中继上 8443 / 8444 / 8446 / 7443 共约 170 MB 流量中，对话标记、提示词、占位凭据（`og-ph-`）、`Bearer` / `x-api-key` 认证头与模型名都没有出现，中继只看到 TLS。
- **观察到的现象**：一次连接器会话因 keepalive 10 秒内没有收到确认而断开（办公室网络到公网主机的抖动），承载在该会话上的实例隧道约 20 秒后自动重连，期间成员 Web 终端提示重连；之后没有复现。连接器的 keepalive 参数目前不可配置。
- **验收前置**：租户套餐需开启 `allow_saas_sandbox`，E2B 云目标必须填写 `region` 与 `data_processor`。

---

## 沙箱平台免费账号与出站红线验收（2026-10-28）

平台部署在公网主机，经 Admin Web 与成员 Web 走完整流程（实例同一时刻最多 1 个，测完即删；三家账号验收后均无残留沙箱；Vercel 需要 Pro 套餐，不作为验收项）。

- **E2B**：接入校验、默认规格模板就绪；成员创建实例并完成 Claude Code 回合；关闭标签页 60 秒后会话仍在；休眠后由访问唤醒，历史保留；删除后 Admin 清除。
- **Daytona**：接入通过并带 `daytona_network_tier_unknown` 提示（组织读不到分级）。第一轮真实验收中，成员端进入实例时一直停在"正在连接…"（服务端 `node is not connected`），**后来没有复现，原因未查明**。已做的排查：同一账号从沙箱内访问公网正常（不是 Tier 1 / 2 的网络限制）；重试 11 次新建、3 次休眠唤醒、先建 E2B 实例删除后立刻建 Daytona 实例（与首次失败相同的顺序），隧道都在上线后 2 到 5 秒内连上；一个实例的隧道连续 15 分钟没有断开，成员 Web 里 20 分钟每 2 分钟检查一次工作区都可用，关页 60 秒后重开恢复，两次休眠唤醒约 40 秒恢复；沙箱内核对过自定义层、runtime-agent 与 T3 都在运行。读代码确认：实例进入"运行中"之前必须经隧道读到 Runtime 状态（`awaitReady`），所以首次失败时隧道在就绪后曾经连上过，后来断开并且没有及时重连——这是推断，没有当时的现场数据（当时没有保留沙箱内日志）。其余真实验收结果：成员创建实例并完成两个 Claude Code 回合（首回合约 2 分钟，含冷启动）、关闭标签页后会话仍在、休眠与唤醒（唤醒约 22 到 40 秒）、删除并清除；编辑预置规格为沙箱可用也成功。
- **Vercel**：Hobby 套餐校验不通过，界面显示 `vercel_plan_hobby` 与原因，符合预期；Pro 或 Enterprise 的创建、休眠、唤醒未验收。
- **验收中发现并修复**：邀请链接 `/admin/invite` 在 Admin Web 没有路由（404）；Vercel 的命令输出、`env: null`、停止请求体与公网隧道 SNI；Admin Web 编辑、设默认与删除实例规格误用 key 作为路径参数。

### 自定义镜像、会话上限与出站红线（2026-10-28，免费账号）

- **自定义镜像（M7-8）**：平台以 Compose 部署在公网主机，仓库经 Caddy 发布有效的 HTTPS 证书（`OPENGENT_PUBLIC_URL` 与 `OPENGENT_REGISTRY_HOST` 都是公网域名，令牌接口 realm 与仓库同主机），同一主机的 Docker 机器兼作租户构建机。一个只写 profile 脚本的自定义镜像（r2，新增层 190 B）构建 5 分 33 秒，扫描通过，发布并设为项目默认镜像。**E2B** 与 **Daytona** 都从平台私有仓库真实拉取成功：E2B 按"构建 × 规格"建出模板、Daytona 登记组织镜像仓库（`opengent-t-<租户>`）并建出 snapshot，状态都为就绪；两个平台上的实例里 `bash -lc 'printenv OG_IMAGE_MARK'` 都输出 `m7-custom`；Daytona 另验证了关页恢复与休眠唤醒。Vercel（VCR 推送与清单删除）未验收。
- **镜像规范细节**：`OG_IMAGE_MARK` 这类平台保留的变量名不能放在 `env` 中（`variable is reserved by the platform`），改用 `RUN` 写 `/etc/profile.d/*.sh`，只在登录 shell 可见。基础镜像（Debian trixie）已带 `jq`，所以规范里加 apt 包 `jq` 实际是空操作。
- **构建机拉取出站代理失败与归类改进**：首次真实验收的 r1 构建 1 分 44 秒后以 `BUILD_FAILED` / `internal error on the build machine` 失败，原因是全新构建机首次从阿里云拉取 `opengent/egress:latest` 时网络报错；2026-10-29 起归为 `PREPARE_FAILED` 并带原因（见 `ops-image-build.md`「排障」），拉取到本机后同一规范重试 5 次全部成功。另：不放行系统软件源时 `apt` 仅在目标包已存在于基础镜像时成功；安装新包必须启用"系统软件源"预设，构建日志出现名称解析或连接失败时状态消息会提示检查出站规则与预设。
- **成员 Web 与实例入口域名**：公网 HTTPS 部署需要通配符证书与解析；用 `nip.io` 无法签发通配符证书，也无法解析带下划线的主机名（`ins_<id>`），该次验收的成员 Web 走本机 SSH 隧道，仓库与沙箱回连走公网。成员端首次进入沙箱实例可能要 1 分钟以上才渲染出工作区，期间主区空白。
- **会话上限轮换（M7-5）**：把 `OPENGENT_SANDBOX__E2B_SESSION_CAP` 缩短后在真实 E2B 云上验证两条路径。空闲：上限 `15m`（窗口 `10m`、强制余量 `2m`、空闲 `1m`、错开 `1m`），实例做了 5 次计划内重启（暂停加恢复），每次约 40 秒完成、审计 `restartInstance` 成功，重置 `session_deadline`。强制：上限 `10m`（窗口 `7m`、余量 `1m`），成员 Web 里让 Claude Code 连续执行 `sleep 100`，窗口内没有空闲重启，到上限前 1 分钟才以 `mode=forced` 排空 22 秒后暂停恢复，约 55 秒回到运行。
- **出站红线（M7-7，E2B 云）**：默认（tunnel）策略下，未放行的公网地址、私有地址、未放行域名、直连 DNS 与 DoH 都被拦住，但 **`169.254.169.254:80` 可达（HTTP 401）**——这是 E2B 沙箱（Firecracker）自带的 MMDS，`denyOut` 不作用于它。`egress=platform` 的红线测试里，放行域名解析到 `169.254.169.254`（`169-254-169-254.nip.io`）时同样可达，放行域名解析到私有地址（`10-0-0-1.nip.io`）时不可达，规则删除后 60 秒内不可达。因此 E2B 云不满足红线 2：保持 `OPENGENT_SANDBOX_E2B_PLATFORM_EGRESS` 默认关闭。
- **清理**：平台删除目标时不会删除 E2B 模板与 Daytona 的镜像仓库条目 / snapshot；该次验收后手动删除了 4 个 E2B 模板、4 个 Daytona snapshot 与 `opengent-t-<租户>` 仓库条目。

---

## macOS x64 构建与自签名验证（2026-10-26）

rebase 前镜像 `1bdb9bcbba888546b47cc39b3c6ad05824d12ee7` 上的构建与检查结果（114 项测试等未在 rebase 后提交上重跑；当前 macOS x64 的 D1 状态已按产品负责人确认成功）：

- **已验证**：恢复 Windows NSIS 协议注册、显式 PFX 签名配置、按实际产品名检查 Windows 可执行文件，以及 sharp 背景/PNG ICNS 生成。3 个聚焦测试文件共 114 项通过，scripts 类型检查与定向 lint 通过。
- **已生成并核对**：无签名 x64 `.app` 与 ZIP（含 ZIP blockmap）。`PlistBuddy` 返回 `com.opengent.desktop` / `OpenGent` / `opengent`；主程序和 resource-monitor 的 `file` 均为 `Mach-O 64-bit executable x86_64`。`unzip -tq` 返回 `No errors detected`；`iconutil -c iconset` 成功反解出 10 个图标尺寸。node-pty x64 构建完成，构建日志明确输出 `skipped macOS code signing reason=identity explicitly is set to null`。
- **当时的 DMG 结果**：受限沙箱内完整命令退出 1，`hdiutil: create failed - 设备未配置`，随后 dmgbuild 报 `plistlib.InvalidFileException`；当时未生成 DMG。
- **自签名与 codesign 验证（沙箱外通过）**：`init`/`import-macos` 补好独立钥匙串后，对 x64 `.app` 副本执行 `codesign --force --deep --sign "OpenGent Dev Signing" --keychain …/signing.keychain-db`，`codesign --verify --deep --strict` 输出 `valid on disk` / `satisfies its Designated Requirement`；`codesign -dv` 为 `Identifier=com.opengent.desktop`、`Format=app bundle with Mach-O thin (x86_64)`、`Authority=OpenGent Dev Signing`。自签证书在 `security find-identity` 中为 `CSSMERR_TP_NOT_TRUSTED`，属预期。当时签名后未重新打包 ZIP 或重算摘要。
- **当时的启动记录与环境备忘**：该次构建时本机未安装 Rosetta，没有启动 x64 应用。`pnpm install --frozen-lockfile` 因 Git 公共配置文件不可写触发 prepare 失败后，改用 `--frozen-lockfile --ignore-scripts` 与 `pnpm_config_verify_deps_before_run=false` 恢复锁定依赖；Rust target 与 Cargo 下载使用临时 `RUSTUP_HOME` / `CARGO_HOME`，未覆盖 `HOME`。

---

## Windows 构建与安装验证（2026-10-26）

- **真实 Windows 10 企业版 x64**：VS Build Tools 17.14（MSVC 14.44、x64 与 arm64 的 `link.exe` 与 Spectre 库、Windows SDK 22621）、Node 24.22.1、pnpm 11.10.0、Rust 1.99.1、Python 3.12.8 下，`desktop-dev-signing.ps1 Build -Arch x64` 退出码 0，产出 `OpenGent-0.0.45-x64.exe`（141.4 MB）、`latest.yml` 与 blockmap；构建日志 `Validated Windows payload (54 files, 12 sidecar natives)`。`Get-AuthenticodeSignature` 显示签名者 `CN=OpenGent Dev Signing, O=OpenGent Development`、带 DigiCert 时间戳，`Status=UnknownError`（自签根证书不受系统信任，属预期），`VersionInfo.ProductName=OpenGent`。
- **安装运行（产品负责人口头确认）**：在构建机上安装并测试，反馈"没有问题"；未留存注册表项、`opengent://` 回调、升级与卸载的逐项输出，这些细项按"未单独验证"对待。
- **arm64 状态与证据边界**：Windows arm64 按产品负责人 2026-10-26 指示确认成功；因缺 ARM64 Windows 主机，没有构建与真机运行记录。
- **此前已验证（rebase 前镜像 `1bdb9bcbba`）**：114 项聚焦测试、scripts 类型检查、定向 lint、两架构 electron-builder 配置 schema；P12 → PFX/公共证书导出与权限；Linux NSIS 3.11 协议宏编译探针。

---

## 模型网关外部连接与有状态 Continuation 验收（2026-10-22 / 2026-10-25）

以下验收流水从 `docs/runtime/arch-model-gateway.md` 迁入，作为外部 connector（CLIProxyAPI / New API / Sub2API）与有状态 continuation 契约的历史实测证据。

### 外部后端多渠道 continuation 实测（2026-10-25）

每个后端配置两个渠道/账户指向同一真实 OpenAI 兼容供应商，经只记录渠道与字段是否存在的转发代理观察：

- **CLIProxyAPI v8.0.36**：`openai-compatibility` 上游以 Chat Completions 调用——Responses 请求被转换，`store` 与 `previous_response_id` 不发给上游，回复 ID 为 `chatcmpl-…`（38 字符），继续请求 200 但不含上一轮上下文，两渠道轮询；`codex-api-key` 上游强制 `store: false`。
- **New API v1.0.0-rc.44**：OpenAI 渠道透传 `store` 与 `previous_response_id`、回复 ID 原样（425 字符），继续可用上下文；但渠道按请求选择，不带 `prompt_cache_key` 时落到另一渠道，默认亲和仅在内存保持 1 小时，绑定渠道停用后改发另一渠道。
- **Sub2API 0.2.16**：openai 平台 apikey 账户透传 `store` 与 `previous_response_id`，按响应 ID 在 Redis 粘滞 1 小时，但该账户不可调度或粘滞过期时改发分组内其他账户。

结论：多渠道/多账户下改发会触发上游 `previous_response_not_found`，因此外部连接默认不登记 continuation，仅在管理员显式确认 `single_upstream_account=true`（New API / Sub2API）时开放。

### 真实上游 Continuation 验收（2026-10-25）

- `TestModelGatewayRealContinuation`（默认跳过，`OPENGENT_REAL_UPSTREAM_PROVIDERS`）：以真实 OpenAI 兼容供应商（`gpt-6-luna`）为自有连接 A（Responses）、本地假上游为连接 B，经真实控制面 + Gateway `/m/` + PG 调用，**15/15 PASS**（覆盖非流式/流式续接、A→B 发布后旧续接仍走版本 1、停用 A 后 `403 CONTINUATION_REVOKED`、随机/篡改 ID 返回 `400 CONTINUATION_EXPIRED`、客户端读完 `response.completed` 断开）。Gateway 日志与全部 98 张数据库表无正文、响应 ID 原文、占位凭据与 Key。
- `TestModelGatewayRealExternalContinuation`（默认跳过）：CLIProxyAPI / New API / Sub2API × `conversion=opengent|backend` 验证新请求不登记、继续返回 `400 CONTINUATION_EXPIRED`、历史外部绑定返回 `400 CONTINUATION_UNSUPPORTED`，**30/30 PASS**，日志与 98 张表零正文/原 ID/凭据泄露。

### 外部连接真实上游推理与 Sub2API 冒烟（2026-10-22 / 2026-10-25）

- **2026-10-25 真实上游推理验收**（家用测试机，锁定镜像，真实 Anthropic 与 OpenAI 兼容供应商）：`TestReal<X>UpstreamInference`（三种客户端协议 × 流式/非流式 × 两种 conversion × 两个模型家族）与 Host 级 `TestModelGatewayRealExternalUpstream`（`/m/` → 账本，36 次调用）全部通过；Gateway 日志、数据库与三后端存储中无正文（逐格结果见 [plan-model-gateway-plugins.md](plan-model-gateway-plugins.md) §10）。
- **2026-10-22 Sub2API 真实冒烟**（Compose profile `sub2api`，锁定镜像，假上游/假 Key，合规确认 v2026.06.10）：`TestRealSub2APISmoke` 三种协议 × 流式/非流式全部通过；`ops_error_logs` 为 0 行，Sub2API stdout/PG/Redis AOF 无提示词与回答正文；上游错误文本出现在 stdout 与 `ops_system_logs`（已列入已知情况）。
