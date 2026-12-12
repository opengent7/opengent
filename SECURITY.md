# 安全策略

## 报告漏洞

请**不要**通过公开 Issue、讨论区或 PR 报告安全问题。

使用 GitHub 的私密漏洞报告：在仓库页面进入 **Security → Report a vulnerability**。报告中请尽量包含：

- 受影响的组件（控制面、Gateway、Node Agent、Operator、Runtime Agent、`og-init`、出站代理、公网中继 `relay`、Admin Web、SDK）与版本或提交；
- 复现步骤或概念验证，以及所需的前提（角色、租户配置、执行目标类型）；
- 影响评估：例如跨租户读取、绕过成员私有、密钥泄露、沙箱或出站逃逸。

我们会在收到后确认，并在修复发布前与你协调披露时间。

## 支持范围

安全修复只发布在最新的版本线上。版本规则见 [`docs/runtime/dev-release.md`](docs/runtime/dev-release.md)。

## 重点关注的边界

以下是平台承诺的安全边界，突破任意一项都按漏洞处理（规则见 [`AGENTS.md`](AGENTS.md)「Non-Enforceable Security & Isolation Red Lines」、[`docs/runtime/spec-access-control.md`](docs/runtime/spec-access-control.md) 与 [`docs/runtime/spec-opt-in-switches.md`](docs/runtime/spec-opt-in-switches.md)）：

- 租户隔离：跨租户读写任何资源，或通过错误码、时延区分他租户资源是否存在；
- 成员私有：管理员或其他成员在非 Break-glass 情况下进入他人实例；
- 密钥：从 API、日志、审计、错误信息或实例外取得密钥明文或模型供应商的真实 Key（`/p/` 直通路径原样转发，任何开关下均严禁密钥明文落盘或回显）；
- 会话数据：默认配置下（D-129 平台与租户留存/外发开关均为关闭）控制面或模型网关出现会话正文、提示词或上游原始错误落盘/外发，或开启后未按开关撤销即时禁读并物理清除，或平台侧出现 Workspace 明文；
- 出站：访问云元数据地址，或在未放行的情况下访问私有地址段；
- Gateway：平台凭据（`X-OpenGent-Authorization`、`og_ticket`、`og_gw`）被转发进实例，或票据可跨实例复用。
