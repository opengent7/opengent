# M5 执行计划：P1 增强功能

> 状态：进行中
> 最后核对：2026-10-19（基线提交 f659f3f；M2 已完成，M4 只剩 Rocky 9 安装验收，M3 只剩桌面端正式签名）
> 关联代码：server/、admin-web/、sdk/、t3code/

本文把需求文档（`prd-opengent.md`）§17.1 中的 M5 阶段拆成可执行的任务。M5 的完成标准是"按功能逐项验收"；前置阶段为 M0–M3。M3 只剩桌面端正式签名（D1 / D2），需要产品负责人提供证书，不阻塞服务端与 Admin Web 的功能，因此并行推进（记录在 `用户待确认下.md`）。需求与验收口径以 PRD 为准，工程约定以 `AGENTS.md` 为准。

## 〇、进度

| 编号 | 状态 | PR | 说明 |
| --- | --- | --- | --- |
| B1 | 已完成 | #128 | 受控访问控制面：授权、审批、吊销、到期回收、审批方式与全员通知、Gateway 放行；B2 的 og-init / Runtime Agent 只读配对与按标签吊销一并完成（真实 Runtime 验证随 B4） |
| K4 | 已完成 | #127 | `make sdk-contract`（`E2E_SDK_ONLY=1`）：起 Compose 平台、准备账号后运行三种 SDK 的契约用例，本地 7/7 × 3 通过；`E2E_SDK=1` 与 CI 中的 e2e 也运行三种 |
| K2 | 已完成 | #126 | Python SDK（`sdk/python`）：openapi-python-client 生成层 + `scripts/generate.py` 生成同步 / 异步资源命名空间与错误码 + 封装层；Python 3.10+；二进制上传接口暂未收录 |
| A4 | 已完成 | #125 | Admin Web：用户菜单中的个人 API Token、租户的服务账号页面（Key 生成 / 轮换 / 吊销、接入示例）；由 Codex 实现、我审核 |
| K3 | 已完成 | #123 | TypeScript SDK 封装层原已具备刷新、重试、分页、等待操作与事件流重连；补上为 POST / PATCH 自动生成 `Idempotency-Key` |
| K1 | 已完成 | #123 | Go SDK（`sdk/go`）：oapi-codegen 客户端 + `gensdk` 生成资源命名空间与错误码 + 封装层；契约测试随 K4 对真实环境运行 |
| A3 | 已完成 | — | 核对：M1b 已实现（审计员只看到审计日志，shell 与 governance 的 Playwright 用例覆盖） |
| A2 | 已完成 | #122 | 服务账号：复用用户记录（D-066）；Key 前缀 `ogsa_`，可轮换（重叠期）；不能 `:connect`；创建实例必须给 `owner_id`；按服务账号限流 |
| A1 | 已完成 | #121 | 个人 API Token：scope 为 read / write（实例操作并入 write），过期必填（≤ 365 天），Token 不能访问实例与管理会话 |

## 一、范围与完成标准

| 线 | 功能（PRD） | 完成标准 |
| --- | --- | --- |
| A 身份 | 个人 API Token、服务账号（§6.2、§10.2.16）、审计员角色（§3.2） | Token 与 Key 只显示一次、可设 scope 与过期；服务账号受角色与项目范围限制，不能 `:connect`、不能读会话，以服务账号创建的实例必须指定归属成员；审计主体为 `service_account`，按服务账号单独限流；审计员在租户内只读审计日志 |
| K SDK | Go / Python / TypeScript SDK（§15.5） | 三种 SDK 从 `openapi.yaml` 生成并带封装层（认证、重试与幂等、分页迭代、等待操作、事件流重连），共用 `sdk/testdata` 契约用例；Python 3.10+ |
| B 受控访问 | Break-glass（§3.2、§7.3） | 填写原因、限时、全程审计；默认仅通知所有者，租户可改为需所有者审批（超时拒绝），修改该设置时通知全体成员；授权期间 Gateway 放行，到期即失效 |
| P 策略与数据 | 定时快照（§5.3.7）、Skill / MCP "仅允许托管条目"策略（§9.8）、用量报表（§10.2） | 按策略定期快照并按保留份数回收；开启"仅托管"后成员不能添加个人条目、已有个人条目按规则处理；租户 / 项目 / 成员维度的用量报表与导出 |
| G 隔离 | Docker 目标的 gVisor（§8.6） | Docker 节点上报 runsc，实例规格要求 gVisor 时 Docker 目标可以调度并以 runsc 运行；成员 Web 用例通过 |
| V 版本 | 版本自动验证门禁、`scheduled` / `canary` 升级策略（§9） | 新 Runtime / Agent 版本先自动验证（起实例跑冒烟）再允许发布；按计划时间或灰度比例升级，观察错误率后全量 |
| T 租户 | 自助注册与多套餐、域名验证、租户删除与数据导出（§6.8）、国内 IdP（§6.2） | 自助注册（邮箱验证、可选平台审批）；DNS TXT 域名验证、自动加入与强制 SSO；删除宽限期与导出；企业微信 / 钉钉 / 飞书登录 |
| D 部署 | 离线部署包（§12.4） | 一个包含镜像、Chart、安装脚本与三种 SDK 的离线包，在无外网环境安装成功 |
| C 客户端 | 受信签发方 R9（§7.3）、移动端、客户端 i18n（§11.8） | 平台签名的短期令牌经 Token Exchange 直接换取 T3 会话；移动端按 PRD 范围；客户端 OpenGent 界面中英文 |

## 二、推进顺序（建议）

A（SDK 与对接的前提）→ K → B → P → G → V → T → D → C。理由：服务账号与 API Token 是 SDK 与外部对接的前提；Break-glass 与定时快照是运维常用能力；客户端改动集中在 t3code 子模块，放在最后批量做。每条线开始前先写清该线的接口与数据模型（在本文对应小节补充），再实现。

## 三、任务清单

### A：身份

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| A1 | 个人 API Token：`/me/api-tokens`（创建只显示一次、列表只显示前缀与末 4 位、吊销），scope（读 / 写 / 实例操作）与过期时间，权限不超过本人角色；Token 认证走同一个中间件（`Authorization: Bearer ogt_...`），审计记录 Token ID | 成功 / 403 / 跨租户 404；过期、吊销后 401；scope 不足 403 | — |
| A2 | 服务账号：`/service-accounts`（租户管理员；角色、项目范围、scope、过期），Key 生成 / 轮换 / 吊销 / 停用；不能 `:connect`，以服务账号创建实例时必须给出 `owner_id`；审计主体 `service_account`；按服务账号限流 | 同上；`:connect` 403；缺少 owner 400 | A1 |
| A3 | 审计员角色补齐：租户内只读审计日志（与现有 AuditRead 一致），菜单与按钮按角色隐藏 | Admin Web Playwright | — |
| A4 | Admin Web：个人设置中的 API Token、租户的服务账号页面（§10.2.16） | 组件测试 + Playwright | A1、A2 |

### K：SDK（§15.5）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| K1 | Go SDK（`sdk/go`，独立 module，oapi-codegen client + 封装层） | 契约用例通过；封装层离线单元测试 | A2 |
| K2 | Python SDK（`sdk/python`，openapi-python-client，同步 + 异步，3.10+） | 同上 | A2 |
| K3 | TypeScript SDK 封装层补齐（重试与幂等、分页迭代、等待操作、事件流重连） | 同上 | A2 |
| K4 | 契约测试对 `make dev` 起的环境运行（CI 中三种 SDK 都跑） | CI 任务（本地复现） | K1–K3 |

### B：受控访问（Break-glass，PRD §3.2、§7.3）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| B1 | 控制面：授权记录、申请 / 审批 / 拒绝 / 吊销、到期回收、租户审批方式与变更通知、Gateway 放行 | 集成测试：仅通知 / 需审批两种方式；所有者以外的人拿不到；到期与吊销后 Gateway 拒绝；跨租户 404 | — |
| B2 | （并入 B1）实例侧：og-init 按受限范围签发配对凭据（`orchestration:read`，可选 `filesystem:read`），按标签吊销受控访问会话 | 单元测试；真实 Runtime 上只读会话不能操作 | B1 |
| B3 | Admin Web：实例详情中的受控访问申请与授权列表、所有者审批页、租户安全策略中的审批方式 | 组件测试 + Playwright | B1 |
| B4 | 端到端：真实 Runtime 上申请、只读查看、到期断开 | e2e 脚本 | B1–B3 |

**数据模型：** `break_glass_grants`（前缀 `bkg_`，租户表，带 `project_id`）。主要字段：
- 实例、所有者（申请时快照）、申请人；
- 原因（10–500 字）、时长（15–240 分钟）、是否包含 `filesystem:read`；
- 审批方式（申请时快照）、状态（`pending` / `active` / `denied` / `expired` / `revoked`）；
- 审批截止时间（等待审批时）、生效时间与到期时间、处理人与处理时间。

**审批方式：** 租户安全策略新增 `break_glass_approval`，取值：
- `notify`（默认）：申请后立即生效，通知所有者；
- `owner_approval`：所有者在 30 分钟内批准后生效，超时自动拒绝。

修改审批方式时通知租户全体成员（站内信 + 邮件）并写审计。

**接口：**
- `POST /instances/{instance}/break-glass-grants`：租户管理员或该项目的项目管理员发起，所有者本人不需要。同一申请人对同一实例同时只能有一个待审批或生效中的授权。
- `GET /break-glass-grants`：申请人看自己的，所有者看自己实例上的，租户管理员看全部，项目管理员看所管理项目的；可按实例、状态筛选。
- `GET /break-glass-grants/{grant}`。
- `POST /break-glass-grants/{grant}:approve`、`:deny`：所有者，仅限待审批。
- `POST /break-glass-grants/{grant}:revoke`：所有者、申请人或租户管理员。
- `POST /break-glass-grants/{grant}:connect`：申请人在授权生效期间调用，返回与 `connectInstance` 相同的连接信息，但配对凭据只含只读范围。只能以登录会话调用，服务账号不能申请。

**Gateway：** 实例访问在"所有者"之外，接受"持有该实例生效中授权的申请人"；授权到期或吊销后，下一次请求以及已建立连接的定期重验都会拒绝。控制面同时请求实例吊销带受控访问标签的 T3 会话（尽力而为，Gateway 拒绝才是保证）。

**审计：** 申请、审批、拒绝、吊销、连接、到期都写审计。

### 其余线

P、G、V、T、D、C 的任务在开始该线时在这里细化（接口、数据模型、验收用例）。

## 四、待确认事项

按"推荐方案先推进、记录待审核"的方式处理，记录在仓库根目录的 `用户待确认下.md`。
