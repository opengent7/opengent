# M0 技术验证：T3 Code 改造可行性

> 状态：有效
> 最后核对：2026-12-12（基线提交 978e594c；M0 历史验证快照，其中 §3.4 部分自研门控已由上游原生 `ManagedPolicy` 与 D-131 替代）
> 关联代码：t3code/、scripts/sync-t3code-upstream.sh

> **历史快照注记**：本文记录 M0 阶段（PRD v1.18）技术验证过程与结论，结论已回写 PRD。后续演进中上游 T3 Code 已原生支持统一 i18n 与企业级 `ManagedPolicy`（见 D-131），现行客户端与 Runtime 实现以 [arch-client.md](../runtime/arch-client.md) 与 [arch-capabilities.md](../runtime/arch-capabilities.md) 为准。

本文记录当前需求文档（`prd-opengent.md` v1.18；M0 期间曾经历 v1.16–v1.18）§17.1 阶段的验证过程与结论。上游代码：`pingdotgg/t3code`，本地检出于 `/tmp/og-m0/t3code`（可用 `git clone https://github.com/pingdotgg/t3code.git` 重建）。

## 一、验证项进度

| # | 验证项（PRD §17.1 M0） | 状态 | 结论摘要 |
| --- | --- | --- | --- |
| 1 | 容器内以 `agent` 用户运行 `t3 serve`（只监听 127.0.0.1）+ Claude Code / Codex | **通过**（Codex 与 Claude Code） | 去掉全部 capabilities 后运行正常；Codex 经 T3 完成真实任务（见第四节）。Claude Code 需要 Anthropic 接口，本次未提供 |
| 2 | Web 与桌面端经子域名反向代理访问容器内 Runtime | **通过**（Web 与桌面端） | 经 Caddy 子域名代理完成配对、WebSocket、建项目、对话；环境地址按访问地址识别（见第四节） |
| 3 | 独立用户进程签发带权限范围的配对凭据，不含 `access:write` | **通过**（方案需调整） | 可签发 12 项成员权限，成员会话签发配对返回 403，凭据一次性；但 `og-runtime` 无法直接访问 T3 home，且成员本人可在终端签发管理员会话（见第四节） |
| 4 | 停止 / 启动容器、打包卷再恢复后状态可恢复 | **通过** | 重启与"打包 → 销毁 → 恢复"后环境 ID、线程、会话、文件不变，浏览器无需重新配对，Codex 凭记忆接上上下文 |
| 5 | gVisor 下 T3 Runtime、无头 Chrome、Agent CLI 可用 | **通过**（有两处需调整） | T3、Codex、无头 Chrome（含 Chrome 自身沙箱）均可用；冷启动 +0.8 秒；构建合计 +37%，略超 30% 目标；Codex 自带沙箱需允许联网；Gateway 入口必须放进沙箱内（见 4.5） |
| 6 | 出站代理（DNS + SNI）与 Agent CLI 兼容 | **通过** | "内部网络 + DNS 引流 + SNI 判定"方案在 runc 与 gVisor 下均有效，Codex / npm / git 正常，白名单外、直连 IP、云元数据、伪造 SNI 均被拦截；gVisor 下需直接挂载 resolv.conf（见 4.6） |
| 7 | 桌面端双模式切换与数据分区 | **核心假设已运行验证** | 不依赖 `localEnvironmentEnabled`；连接存储整组可替换，可按模式分区；切换只改变界面上的环境分组，不需要重启（见 4.7） |
| 8 | 确认扩展点、端口与配置项 | 基本完成 | 见第三节 |

## 二、基线版本：不能锁定 v0.0.45

PRD §4.3.3、§9.1 写的是"锁定 v0.0.45"。源码调研发现：

- v0.0.45（2026-10-02 发布，提交 `6c8fed35d`）**不包含** PRD 依赖的若干能力：环境内浏览器标签页（`t3 browser`、`T3CODE_SERVER_BROWSER_SANDBOX`）、细分的权限范围（`filesystem:*`、`source-control:write` 等）、`t3 auth pairing create --scopes`。
- 这些能力都在 main 上。截至 2026-10-10，main 比 v0.0.45 多 629 个提交；尚无 v0.0.46 正式版，只有 preview / nightly 标签。
- PRD 的描述实际上与 main 一致（PRD 编写时参考的是 main 上的文档）。

**已决定**（最初在 PRD v1.16 中确定，当前仍适用）：私有镜像基线改为"上游 main 的固定提交"，M0 期间使用 nightly 标签 `v0.0.46-nightly.20261010.2922`（提交 `bd2346eda`，比最初调研的 `c77a7b7ee` 早一个仅涉及 Web 样式的提交；npm 上有同名版本 `t3@0.0.46-nightly.20261010.2922`，可直接安装）；v0.0.46 正式版发布后切换到该标签，此后按 PRD §11.6 每月合并一次。PRD §4.3.3、§9.1、§11.6 已同步修改。

以下结论在 `c77a7b7ee` 上调研，已确认同样适用于 `bd2346eda`。

## 三、源码调研结论（验证项 8）

### 3.1 与 PRD 一致的假设

| PRD 假设 | 源码位置 | 结论 |
| --- | --- | --- |
| 默认端口 3773 | `apps/server/src/config.ts` `DEFAULT_PORT` | 一致 |
| 可指定监听地址 | `--host` / `T3CODE_HOST` | 一致；非 desktop 模式默认不限定地址，部署时必须显式设 `127.0.0.1` |
| T3 home 可指定 | `--base-dir` / `T3CODE_HOME` | 一致 |
| 权限范围模型 | `packages/contracts/src/auth.ts` | 一致，见 3.3 |
| Provider CLI 路径可配置（R7） | `packages/contracts/src/settings.ts`：`providers.<id>.binaryPath`、`homePath`、`launchArgs` | 一致 |
| 无头浏览器沙箱开关 | `apps/server/src/preview/PreviewBrowserHost.ts`：`T3CODE_SERVER_BROWSER_SANDBOX=0` | 一致；`t3 browser setup` 安装 AppArmor 配置 |
| 桌面端自动更新基于 electron-updater（§11.9） | `apps/desktop/package.json` | 一致 |
| 上游没有 i18n（§11.8） | `apps/web` 无 i18n 依赖 | 一致 |
| 客户端按环境描述符的能力协商 | `docs/internals/remote.md` | 一致 |
| Skill 由 T3 发现并展示（C18 可复用） | `apps/server/src/provider/Layers/ClaudeProvider.ts` `discoverClaudeSkills`；Provider 快照含 `skills` 字段 | 一致，T3 已有展示入口 |

### 3.2 启动 Runtime 的方式（验证项 1 的输入）

```bash
T3CODE_HOME=/home/agent/.t3 \
t3 serve --host 127.0.0.1 --port 3773 --no-browser
```

- `--bootstrap-fd` 可从文件描述符读取一次性引导密钥，可用于 R2（管理会话引导），避免把密钥放进命令行或环境变量。
- 需要关闭的对外暴露功能：Tailscale Serve（`--tailscale-serve` 默认关闭即可）、T3 Connect（relay）。具体开关在验证项 1 中逐项确认。

### 3.3 凭据签发（验证项 3）

- 权限范围（`AuthEnvironmentScope`）：`orchestration:read`、`orchestration:operate`、`settings:write`、`providers:manage`、`environment:maintain`、`preview:operate`、`diagnostics:read`、`terminal:read`、`terminal:operate`、`source-control:write`、`filesystem:read`、`filesystem:write`、`access:read`、`access:write`、`relay:read`、`relay:write`。
- `AuthStandardClientScopes`（普通配对默认值）**不含** `access:write`，但包含 `relay:read`。
- `t3 auth pairing create --scopes <...> --json` 与 `t3 auth session issue --scopes <...>` 直接操作 T3 home 中的数据库，**不需要服务端在运行，也不需要管理会话**。

对设计的影响：

- R2"管理会话引导"可以简化：Runtime Agent 不必持有一个长期的 `access:write` 管理会话，改为在需要时调用 `t3 auth pairing create --scopes` 签发。
- 前提是 Runtime Agent 能访问 T3 home。T3 home 归 `agent` 用户所有，而 Runtime Agent 以 `og-runtime` 用户运行，需要在验证项 3 中确定方案：给 `og-runtime` 加入 T3 home 的属组并只开放数据库读写，或者由一个以 `agent` 身份运行、只接受 Runtime Agent 调用的极小签发助手代劳。还要确认服务端运行时 CLI 并发写数据库是否安全（SQLite WAL）。
- 成员默认签发范围建议为：`AuthStandardClientScopes` 去掉 `relay:read`。

### 3.4 需要我们自己实现的部分

| 能力 | 上游现状 | 对应改造点 |
| --- | --- | --- |
| 排空（拒绝新回合、等待在途事件落库） | 没有；只有进程级 SIGTERM 处理 | R6 |
| 活跃度上报（终端前台进程、浏览器标签页使用） | 未提供只读汇总接口 | R5 |
| 反向代理感知 | `X-Forwarded-*` 只在 T3 Connect 代码中使用；主服务如何生成签发方与资源地址待验证项 2 确认 | 可能影响 §7.2 的子域名方案 |
| 平台模式禁止订阅登录 | 无 | R8 |

### 3.5 桌面端双模式（验证项 7，初步）

- 上游桌面设置 `localEnvironmentEnabled` 关闭后不启动本地服务端；**修改该设置会重启应用**（`apps/desktop/src/ipc/methods/localEnvironment.ts` 调用 `lifecycle.relaunch`）。
- PRD v1.7 要求"切换不重启"。初步方案：双模式**不依赖**这个开关。本地服务端在桌面端常驻（本地模式需要它），"模式"只是渲染层上的环境分组与数据分区：
  - 平台模式只显示平台实例，本地模式只显示本地与自行添加的环境；
  - 上游客户端本来就支持同时连接多个环境（`packages/client-runtime` 的 registry 按环境隔离），切换不需要断开另一组连接，因此另一模式的后台回合不受影响。
- 需要在验证项 7 中实测：存储分区的实现位置、通知来源标注、首次启动向导。
- PRD C4 中"`localEnvironmentEnabled` 随模式切换"的描述需要改为上述方案。

## 四、实测记录（验证项 1–7）

**环境**：测试主机 Debian 13 x86_64（VMware 虚拟机，4 核 6G，Docker 26，cgroup v2，有 `/dev/kvm`）；Runtime 镜像基于 `node:24-trixie-slim` + `t3@0.0.46-nightly.20261010.2922` + `@openai/codex`；模型使用 OpenAI 兼容接口。PoC 文件在仓库 `poc/m0/`（`runtime/`、`gateway/`），截图在 `poc/m0/out/`。

**容器参数**：`--cap-drop ALL --cap-add SETUID --cap-add SETGID --security-opt no-new-privileges --pids-limit 512 --memory 2g --cpus 2`；Gateway 为 Caddy 边车容器，共享实例网络命名空间，监听 `:8080` 转发到 `127.0.0.1:3773`，并剥离 `X-OpenGent-Authorization`、`og_ticket`、`og_gw`。

### 4.1 验证项 1：Runtime 启动与 Codex 对话

- 监听情况：T3 只监听 `127.0.0.1:3773`，对外只有 Gateway 的 8080。T3 主进程、资源监控进程、`codex app-server` 均以 `agent` 身份运行。
- 经 T3 Web 让 Codex 创建文件并执行 `cat`，Codex 修改 1 个文件、执行 2 条命令，`/workspace/hello.txt` 属主为 `agent`。耗时约 3 分钟，主要是模型时间；期间出现一次"Provider recovered (1/5 retries)"，是模型接口偶发失败后自动重试。
- **发现 1**：npm 发布的 `t3` 是编译好的原生二进制（`@t3code/t3-linux-x64`），依赖 `libatomic1`。基础镜像依赖清单（PRD §9.6）需要加上。
- **发现 2**：去掉全部 capabilities 后，root 无法进入 `agent` 的 0700 家目录。入口脚本中凡是 `agent` 目录下的初始化都必须以 `agent` 身份执行。这正是加固基线希望的效果，不应为此加回 `CAP_DAC_OVERRIDE`。
- **发现 3**：入口脚本若用 `env KEY=...` 传递密钥，密钥会出现在 `ps` 的进程参数中。改为 `runuser -w` 环境变量白名单后，密钥只存在于 `agent` 进程的环境变量里（Codex 需要从这里读取）。
- **发现 4（需要私有镜像改造）**：`t3 serve` 启动时会签发一个一次性配对凭据并把 `Token` 与 `Pairing URL` 打印到标准输出；`t3 start` 在 web 模式下也会把配对地址写入 info 日志。这违反 R12，需要在平台模式下跳过启动配对签发（位置：`apps/server/src/serverRuntimeStartup.ts`）。

### 4.2 验证项 2：经子域名代理访问

- 浏览器打开 `http://ins1.localhost:8080/pair#token=…`（经 SSH 端口转发到测试主机的 Gateway），完成配对后进入主界面。T3 把环境识别为 `ins1`，环境地址就是 Gateway 子域名 `http://ins1.localhost:8080/`，说明 T3 按访问地址生成环境地址，PRD §7.2 的子域名方案可行，不需要改写路径。
- WebSocket 连接、建项目、对话、刷新后恢复都正常。
- **发现 5（C12）**：T3 Web 会访问 `clerk.t3.codes`（T3 Connect 的第三方登录服务），首次设置向导显示"匿名使用数据收集"提示，T3 home 中有 `anonymous-id` 文件。平台模式下这些都要去掉。
- **发现 6（C1、C7、R8）**：设置向导与 Provider 界面中有"Add a computer"（添加电脑）、Claude"Install"（安装 CLI）、"Connect another ChatGPT account"（订阅登录）入口，平台模式下必须隐藏。
- **发现 7（移动端）**：nightly 提示"使用新的编排器，App Store / Google Play 上的 T3 Code 移动端无法连接"。移动端（P1）需要使用上游 beta 版移动端，或等正式版发布后再评估。
- 桌面端经代理访问尚未测试。

### 4.3 验证项 3：凭据签发与权限

| 测试 | 结果 |
| --- | --- |
| 以 `og-runtime` 身份执行 `t3 auth pairing create` | 失败：`EACCES`，T3 home 是 `agent` 的 0700 目录 |
| 以 `agent` 身份签发（服务端同时运行） | 成功，SQLite 并发写入正常 |
| 签发的权限 | 12 项：标准权限去掉 `relay:read`，不含 `access:write` |
| 经 Gateway 用 `POST /oauth/token` 兑换 | 200，得到 Bearer 会话，有效期 30 天 |
| 用会话申请 WebSocket 票据 | 200 |
| 用成员会话调用 `POST /api/auth/pairing-token` | 403 `insufficient_scope`（要求 `access:write`） |
| 同一配对凭据第二次兑换 | 401，确认一次性 |

**发现 8（安全边界）**：T3 home 归 `agent` 所有，成员在自己的终端里同样可以执行 `t3 auth session issue`，给自己签发含 `access:write` 的管理员会话。因此 T3 自身的权限范围对成员本人不构成边界，**实例访问的安全边界只有 Gateway 的平台层鉴权**。这与 PRD §6.5"实例内成员能读到一切"的定位一致，但带来两个设计调整：

1. R2 中由 `og-runtime` 保管"管理会话"的设计没有安全意义，取消。
2. 配对凭据改由容器内以 root 运行的极小 init 进程（tini 之后的 `og-init`）以 `agent` 身份执行 `t3 auth pairing create --scopes …` 代签。`og-init` 通过只有 `og-runtime` 能访问的本地套接字，只开放"签发固定权限的配对凭据"与"吊销会话"两个操作。`og-runtime` 自己不执行任何受 `agent` 控制的文件，避免成员借此提权拿到平台凭据（隧道证书等）。

另：一次因 SSH 转发中断导致的失败表明，配对兑换请求到达服务端后即使客户端没收到响应，凭据也已被消耗。平台代签流程需要允许客户端在兑换失败时重新调用 `:connect` 获取新凭据。

### 4.4 验证项 4：持久化与恢复

| 检查项 | 基准 | 重启后 | 打包 → 销毁 → 恢复后 |
| --- | --- | --- | --- |
| 环境 ID | `6e442ea2…` | 不变 | 不变 |
| 线程数 | 1 | 1 | 1 |
| 有效会话数 | 2 | 2 | 2 |
| `/workspace/hello.txt` | 存在 | 存在 | 存在 |
| 浏览器是否需要重新配对 | — | 否 | 否 |
| Codex 是否接上上下文 | — | — | 是：不读文件，约 10 秒答出 `[hi from opengent.]` |

- 快照方式：停止容器后用 `tar` 打包两个卷，家目录 52MB（多为 Codex 临时目录与日志），Workspace 151 字节。
- **发现 9**：T3 状态库 `statev2.sqlite` 使用 WAL，运行中 WAL 文件达 4MB 未合并。快照前必须先排空并停止服务，不能对运行中的实例直接打包，印证 PRD §5.3.7 的要求。
- 正式实现中家目录快照可排除 `~/.codex/.tmp`、日志等可再生目录以减小体积。

### 4.5 验证项 5：gVisor（L2）

**环境**：runsc `release-20261005.0`，`runsc install` 注册为 Docker 运行时；容器参数与 4.1 相同。

**启动耗时**（全新卷冷启动到 T3 输出"Listening on"，各 3 次）：runc 约 2.27 秒，runsc 约 3.07 秒，**+0.8 秒**，满足 PRD §8.6.6"不超过 3 秒"。

**构建耗时**（全新容器，Vite 7 React TS 模板，2 核 2G，各 2 轮取平均）：

| | runc | runsc（systrap，默认） | runsc（KVM 平台） |
| --- | --- | --- | --- |
| `npm install` | 21.3 秒 | 29.5 秒（+38%） | 29.8 秒（+40%） |
| `npm run build` | 2.76 秒 | 3.56 秒（+29%） | 6.50 秒（+135%） |
| 合计 | 24.1 秒 | 33.1 秒（**+37%**） | 36.3 秒（+51%） |

- 合计增幅 37%，略超 PRD §8.6.6 的 30% 目标，主要来自 `npm install`（网络与大量小文件读写）。
- 测试主机是 VMware 虚拟机，KVM 平台属于嵌套虚拟化，构建反而慢一倍、冷启动 5.7 秒。云主机 / VPS 上应使用默认的 systrap 平台；裸金属上的 KVM 平台需另行测量。
- 建议把 PRD 的目标改为"构建类任务增幅不超过 40%，冷启动增加不超过 3 秒"，或保留 30% 但注明以裸金属为准；同时把依赖缓存（npm / pip 缓存目录放在持久卷）列为缓解手段。

**兼容性**：

| 组件 | runc（L1，Docker 默认 seccomp） | runsc（L2） |
| --- | --- | --- |
| T3 Runtime | 正常 | 正常 |
| Codex，完全访问模式 | 正常 | 正常 |
| Codex，workspace-write（自带 bubblewrap 沙箱，默认禁网） | 失败：不允许创建用户命名空间 | 失败：bubblewrap 无法在 gVisor 中建立独立网络命名空间（`RTM_NEWADDR`） |
| Codex，workspace-write + `sandbox_workspace_write.network_access=true` | 未测（同样会因用户命名空间失败） | **正常** |
| 无头 Chrome，开启 Chrome 沙箱 | 失败："No usable sandbox" | **正常** |
| 无头 Chrome，`--no-sandbox` | 正常 | 正常 |

结论与建议（回写 PRD §8.3.2、§8.6.5）：

- **L2**：Chrome 保留自身沙箱；Codex 自带沙箱开启，但设置 `network_access=true`，网络统一由平台出站白名单（§8.6.7）管控。
- **L1**：无头 Chrome 默认 `T3CODE_SERVER_BROWSER_SANDBOX=0`，Agent 自带沙箱默认关闭，依赖容器边界。定制允许用户命名空间的 seccomp 配置会扩大宿主内核攻击面，不作为默认。
- PRD §8.6.5 中"Codex 的 Landlock / seccomp 沙箱"应改为"Codex 在 Linux 上使用 bubblewrap"。

**两处架构发现**：

1. **Gateway 入口必须在沙箱内部。** gVisor 在沙箱内运行用户态网络栈，与实例共享网络命名空间的 runc 边车容器访问不到沙箱内的 `127.0.0.1:3773`（连接被拒绝），宿主机上的 Node Agent 同样不行。验证方式：在实例容器内以 `og-runtime` 身份运行一个转发器（`poc/m0/runtime/og-forward.mjs`），监听 `0.0.0.0:8080` 转发到沙箱内 `127.0.0.1:3773`，宿主机经发布端口访问成功。正式实现中由 Runtime Agent 在实例内监听容器网卡地址（必须带 mTLS），T3 仍只监听回环。PRD §8.6.4 中 Docker 入站"仅 Node Agent 经本机回环访问"需要改写。
2. **不能对运行中的 gVisor 容器使用 `docker cp`。** gVisor 默认把根文件系统可写层放在沙箱内存中，宿主机写入的文件沙箱内看不到。Node Agent 不能依赖 `docker cp` 向实例放文件，所需文件应打进镜像，或经挂载卷 / 隧道传递。

另：Kata（L3，P2）未测；测试主机有 `/dev/kvm`，后续可在此验证。

### 4.6 验证项 6：出站代理

**方案**（原型：`poc/m0/egress/og-egress.mjs`，约 120 行）：

- 实例只接入 Docker 内部网络（`--internal`，无外网路由），因此任何直连 IP 都失败。
- 出站代理容器同时接入内部网络与外网，固定内部地址。实例的 DNS 指向代理：白名单域名应答为代理自身地址，其余返回 NXDOMAIN，AAAA 返回空结果以强制 IPv4。
- 实例连接代理的 443 / 80 后，代理从 TLS ClientHello 的 SNI 或 HTTP Host 头取目标域名，再次核对白名单，通过后转发到真实地址。
- 代理容器 `--cap-drop ALL --cap-add NET_BIND_SERVICE --read-only`。
- 这种"DNS 引流"方式不需要在实例网络命名空间里配置 iptables，因此对 gVisor 同样有效。

**测试结果**（runc 与 runsc 结果一致）：

| 测试 | 结果 |
| --- | --- |
| 模型接口（白名单） | 可达 |
| `npm view react version`（白名单） | 正常 |
| `git ls-remote https://github.com/…`（白名单） | 正常 |
| Codex 经 T3 / `codex exec` 完成任务 | 正常 |
| 白名单外域名 `example.com` | DNS 失败（curl rc=6） |
| 直连 IP `1.1.1.1` | 无路由（rc=7） |
| 云元数据 `169.254.169.254` | 无路由（rc=7） |
| 伪造 SNI（声称白名单域名，实际连 `example.com`） | 失败：真实目标无法解析，直连 IP 无路由 |
| 非白名单域名指向代理地址 | 代理按 SNI 拒绝（rc=35） |

**发现**：

1. **gVisor 下 Docker 内置 DNS 不可用。** Docker 的内置 DNS（`127.0.0.11`）依赖容器网络命名空间里的 iptables 转发，gVisor 的用户态网络栈绕过了它，导致所有域名都解析失败。解决方法是直接挂载一个 `nameserver <代理地址>` 的 `resolv.conf`。正式实现中由 Node Agent / Operator 为实例生成 resolv.conf，L1 与 L2 统一使用这种方式。
2. **代理日志能摸清各组件实际访问的域名。** 本次被拦截的真实请求：
   - `us.i.posthog.com`：T3 的 PostHog 使用统计（C12，需要去掉）；
   - `chatgpt.com`：ChatGPT 账号相关请求，平台模式下本就不应放行。

   被放行的：`raw.githubusercontent.com`、`github.com`（T3 启动时访问）、`registry.npmjs.org`、模型接口。PRD §8.6.7 的"Agent 服务端点"预设应以这种实测记录为准，并纳入版本验证门禁（§9.4）：Agent 升级后检查是否出现新的必需域名。
3. 本原型只覆盖 HTTP(S)。Git over SSH（22 端口）等非 HTTP 协议按 PRD 设计走 IP / CIDR 规则，需要代理按目标 IP 转发，留到正式实现。

### 4.7 验证项 7：桌面端双模式（源码分析）

**上游客户端的连接与存储结构**（`packages/client-runtime/src/connection/`、`apps/web/src/connection/storage.ts`，桌面端渲染层复用同一套代码）：

- 本地环境是一类单独的注册（`PrimaryConnectionRegistration`）；远程环境是环境目录（catalog）中的条目，每个条目有 `enabled` 字段，可以单独停用而不删除。上游本来就支持本地与多个远程环境同时连接，连接按环境隔离（registry 的 scope）。
- 连接相关的存储全部通过依赖注入提供：`ConnectionTargetStore`、`ConnectionRegistrationStore`、`ConnectionProfileStore`、`ConnectionCredentialStore`、`RemoteDpopAccessTokenStore`、`EnvironmentCacheStore`，在 `storage.ts` 中整组组装（`Context.add(...)`）。
- 存储后端是一个 IndexedDB 数据库 `t3code:connection-runtime`：环境目录是 `catalog` 表中键为 `document` 的一个文档，凭据（T3 会话的 Bearer Token）也以明文存在这个文档里；线程、shell、服务端配置等缓存按环境 ID 分键存放。

**双模式实现方案**（满足 PRD v1.7"随时切换、不重启、设置共享、数据隔离"）：

1. 桌面端始终启用本地服务端（本地模式需要它），不再通过 `localEnvironmentEnabled` 切换，因此不会触发重启。
2. 环境目录按模式分成多个文档：本地模式用现有的 `document` 键，平台模式用 `platform:<平台账号 ID>` 键。线程等缓存本就按环境 ID 分开，不需要改。
3. 连接层同时加载两组目录的环境，保持两种模式的连接都在线，因此另一模式的回合完成、等待审批等通知仍能送达（PRD §11.4.6）；界面只显示当前模式的环境组，切换模式就是切换这个过滤条件。
4. 平台登出时删除对应 `platform:<账号 ID>` 文档及其环境缓存，不影响本地模式。
5. 平台模式的 Refresh Token 按 PRD §6.2 放在系统钥匙串（经桌面主进程），不放进上述 IndexedDB。

**改动范围**：主要在 `apps/web/src/connection/storage.ts`（目录按键分区）与侧边栏环境列表的过滤逻辑，以及桌面端设置中固定启用本地服务端。`storage.ts` 有 921 行且上游改动频繁，建议把分区逻辑写成独立适配层，减少合并冲突。

**历史记录（已由 4.8 补充验证关闭）**：本节最初记录时尚未从源码构建桌面端，也未实测桌面端经 Gateway 子域名连接远程环境；4.8 已补充完成这两项验证，当前以 4.8 和顶部验证项进度为准。

### 4.8 补充验证：Claude Code、桌面端、双模式运行验证

**Claude Code**（Anthropic 兼容接口，模型 `glm-5.3-flash`；Claude Code 2.1.296）：

- 在 gVisor 实例中经出站代理，以 `agent` 身份执行 `claude -p` 完成写文件与 `cat`，约 20 秒。
- 经 T3 界面使用 Claude：链路为浏览器 → Gateway → 实例内转发端口 → gVisor 内 T3 → Claude Agent SDK → `claude` → 出站代理 → 模型接口，与正式架构一致。
  - 选择 T3 内置的官方模型（如 Claude Sonnet 5.5）时报错 `400 This model is not allowed for this token`：T3 只内置官方模型 ID，而租户的模型供应商可能只提供其他模型。
  - 在 T3 Provider 设置中添加自定义模型 `glm-5.3-flash` 后，经 T3 完成任务（约 34 秒）。
  - 自定义模型保存在实例的 `~/.t3/userdata/settings.json`：`providerInstances.claudeAgent.config.customModels`。同一位置还可配置每个 Provider 的二进制路径、启动参数与环境变量。
- **对设计的影响**：平台需要把租户模型供应商提供的模型列表写入 T3 设置（`providerInstances.<driver>.config.customModels`），并在平台模式下隐藏供应商不提供的官方模型，否则成员会选到不可用的模型。这是 R7 的具体落地方式：Runtime Agent 在启动 T3 前写入 `settings.json`。
- 其他：Claude Code 对未知模型名会提示按 200k 上下文处理，可用 `CLAUDE_CODE_MAX_CONTEXT_TOKENS` 指定真实窗口；出站代理记录到 `api.anthropic.com` 的请求被拦截（使用自有供应商时属于预期）。

**桌面端从源码构建**（macOS arm64，Node 24.21.0，pnpm 11.10.0，nightly 提交 `bd2346eda`）：

- `pnpm install --frozen-lockfile` 约 46 秒；`pnpm dev:desktop` 首次构建约 3 分钟，之后正常启动。启动时用 `T3CODE_HOME` 指定独立数据目录，`T3CODE_DESKTOP_REMOTE_DEBUGGING_PORT` 打开远程调试端口用于自动化验证。
- **发现**：Web 构建插件 `t3code:third-party-licenses` 在构建时从 `raw.githubusercontent.com` 下载 SPDX 许可证数据。Node 内置 `fetch` 默认不读代理环境变量，在需要代理的网络中会超时导致构建失败，需设置 `NODE_USE_ENV_PROXY=1`。离线 / 内网构建（PRD §12.4）需要预先填充该插件的 SPDX 缓存。
- 桌面端（页面来源为自定义协议 `t3code-dev://`）经 Gateway 子域名配对并连接远程实例成功，跨域请求正常；远程实例的线程、模型与新建线程均可用。**验证项 2 的桌面部分通过。**

**双模式运行验证**：

- 桌面端同时连接本地环境（`127.0.0.1:13773`）与远程实例 `ins1`，两者同时处于已连接状态。
- 在"连接"设置中单独关闭、再打开 `ins1`：页面上的标记变量始终保留，说明**应用没有重启、页面没有重新加载**；重新连接约 2.3 秒，远程线程随即恢复。
- 结论：4.7 的方案所依赖的两个前提（本地与远程同时在线、按环境开关不需要重启）均成立。剩余的"按模式过滤界面 + 环境目录按模式分区"属于 M3 的界面与存储改动。
- **发现（C1）**：桌面端"连接"设置页提供 Local environment 开关、Network access、Tailscale HTTPS、Create link、Add environment 等入口，平台模式下需要隐藏或只读；Provider 设置页的 Binary path、Launch arguments、Environment variables、Add provider 同样需要只读（C7）。

## 五、回写 PRD 的修订（已完成，PRD v1.17 / v1.18）

以下修订已写入 `prd-opengent.md` v1.17、v1.18 与两份 plan 文档：

| # | 修订 | 位置 |
| --- | --- | --- |
| 1 | 私有镜像基线改为 main 固定提交（v1.16 已完成） | §4.3.3、§9.1、§11.6 |
| 2 | 安全边界明确为 Gateway 平台层，T3 权限范围对成员本人不构成边界 | §6.5、§13.1 |
| 3 | 配对凭据由实例内 `og-init` 以 `agent` 身份代签，取消 Runtime Agent 保管管理会话；成员默认 12 项权限 | §7.3、R2、§3.1、§8.2 |
| 4 | 配对凭据兑换失败时客户端重新调用 `:connect` | §7.3 |
| 5 | 入站改为实例内 Runtime Agent 的 mTLS 转发端口，不假设宿主侧可访问实例回环 | §8.6.4、plan-execution-runtime 第 2–4 节 |
| 6 | 无头 Chrome：L1 关闭 Chrome 沙箱，L2 保留；镜像预装 Chrome | §8.3.2、§9.6 |
| 7 | Agent 自带沙箱为 bubblewrap：L2 开启并允许联网，L1 默认关闭 | §8.6.5 |
| 8 | 构建开销目标 30% → 40%，附实测数据与测量环境 | §8.6.6 |
| 9 | 出站代理：内部网络 + DNS 引流 + SNI / Host 判定；resolv.conf / dnsConfig 直接指向代理 | §8.6.7、plan-execution-runtime 第 3–4 节 |
| 10 | Agent 服务端点预设以实测拦截记录为准 | §8.6.7 |
| 11 | 基础镜像补充 `libatomic1`、bubblewrap、Chrome 依赖与 `og-init` | §9.6 |
| 12 | Node Agent 不对运行中的实例使用 `docker cp` | §8.4.3、plan-execution-runtime 第 4 节 |
| 13 | C12 遥测清单：PostHog、Clerk、匿名统计、`anonymous-id` | §11.2 C12 |
| 14 | R12：平台模式跳过启动配对签发与打印 | §11.3 R12 |
| 15 | 双模式：始终启用本地服务端，环境目录按模式分区，界面按模式过滤 | §11.2 C4、§11.7 |
| 16 | 移动端：nightly 需上游 beta 版移动端，P1 启动前重新评估 | §11.1 |
| 17 | 模型列表由 Runtime Agent 写入 T3 `settings.json`，平台模式隐藏供应商不提供的官方模型（v1.18） | §6.5、R7、§10.2.9 |
| 18 | C1 / C7 补充平台模式下需隐藏或只读的设置项（v1.18） | §11.2 |
| 19 | 客户端离线构建需预置 SPDX 许可证缓存，代理网络中设置 `NODE_USE_ENV_PROXY=1`（v1.18） | §12.4 |

## 六、下一步

1. Kata（L3，P2）待后续验证。
2. 测试主机与 `poc/m0/` 保留，供 M3 使用。
