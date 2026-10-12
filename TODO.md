# OpenGent TODO

> 来源：2026-10-11 Go 代码审查
> 依据：[ECC golang-patterns](https://github.com/affaan-m/ECC/blob/main/skills/golang-patterns/SKILL.md) 与仓库 `AGENTS.md`

以下事项完成后需补充回归测试，并更新状态。

| 优先级 | 待办 | 关联任务 | 验收标准 | 状态 |
| --- | --- | --- | --- | --- |
| P1 | 修复隧道连接 `Write` / `Close` 在阻塞发送时的锁等待，并让关闭、deadline 与 context 取消能够中断发送 | B1、C1 | 阻塞底层发送时 `Close` 有界返回、执行清理回调；取消和 deadline 测试通过 | 已修复 |
| P1 | 修复 Agent 断线后 `Send` 使用旧 channel 的问题，增加会话结束通知和有界退出 | B1、B2 | 断线期间发送返回明确错误，不丢消息、不永久阻塞 | 已修复 |
| P1 | 为租户管理员降级 / 停用增加租户级并发保护，保持至少一个有效管理员 | A5、A7 | 并发更新测试始终保留管理员，事务失败可回滚 | 已修复 |
| P1 | 修复 `NodeConnected` 的删除后竞态，并检查状态更新影响行数 | B2 | 节点删除与连接并发时连接被拒绝，已删除节点不会重新上线 | 已修复 |
| P1 | 将注册 gRPC `Serve` 错误纳入主服务生命周期，避免注册端点失效但 HTTP 仍报告健康 | B1、B2、E1 | 注册服务退出或监听失败时主进程感知并退出 / 重启 | 已修复 |
| P1 | 修复邀请邮件测试的随机语言断言，消除 CI flaky | A8、E2 | 重复运行测试不受 map 遍历顺序影响 | 已修复 |
| P2 | 让 `NodeDisconnected` 使用调用链 context 或有界超时，避免阻塞隧道清理 | B2、C1 | 数据库不可用时连接清理仍能在超时内完成 | 已修复 |
| P2 | 将目标删除的“节点检查 → 删除”改为原子约束或锁定流程 | B2、B5 | 并发注册节点时不会被删除目标级联清除 | 已修复 |
| P2 | 优化目标详情查询，避免 `Get` 全量扫描和逐目标 N+1 查询 | B2 | 单目标查询只访问目标及其关联数据，不扫描整个租户 | 已修复 |
| P2 | 为项目分页、节点字符串和运行时列表增加边界限制，并使用 rune 安全截断 | B2 | 超过上限时明确分页 / 拒绝，所有持久化字符串保持合法 UTF-8 | 已修复 |
| P2 | 修复 SMTP context 取消、模板错误传播和 CA / 初始密码文件的原子清理 | A3、A8、E1 | 取消可中断邮件发送；模板失败返回错误；文件失败不留下残缺凭据 | 已修复 |
| P2 | 对空 DNS 列表返回校验错误，禁止 `IssueServer` 因输入异常 panic | B1、B2 | 空输入走可判定错误路径并有单元测试 | 已修复 |
| P1 | 修复模型供应商配置文件的覆盖与清理：`Expand` 只生成 `providerInstances` 会覆盖 T3 其他设置，供应商为空时又不会清理旧的 `settings.json` / `.codex/config.toml` | B6、R7 | 只更新平台托管字段并保留其他 T3 设置；删除或替换供应商后旧配置不会继续生效，空列表也能完成清理 | 已修复 |
| P2 | 避免生命周期重试重复解密模型供应商密钥并重复写 `useModelProviderKeys` 审计 | B6、E1 | Runtime Agent 未就绪的重试复用同一份配置或去重审计，不因重试窗口产生大量重复密钥使用记录 | 已修复 |
| P2 | 修复模型供应商 API Key 末 4 位按字节截断的问题；当前允许 Unicode Key，`secret.Last4` 可能生成非法 UTF-8 或错误展示 | B6、C1 | 末 4 位按 rune 安全截断，或明确拒绝非 ASCII；多字节 Key 的创建、更新和返回值测试通过 | 已修复 |

本轮三项修复验证：相关包单元测试与 race、`go vet ./...`、gofmt、`git diff --check` 通过。
全量单元测试最终通过；此前 `TestControlClientThroughGateway` 曾出现离线节点超时，单独运行与最终全量运行均通过。本轮未运行 Docker / PostgreSQL 集成测试。
生命周期配置快照只在当前进程内复用，并在阶段完成或就绪超时后释放；进程重启或切换 worker 进程会重新生成配置并记录密钥使用审计。

## 2026-10-11 C1–C3 Gateway 新 Go 代码审查

依据：[ECC golang-patterns](https://github.com/affaan-m/ECC/blob/main/skills/golang-patterns/SKILL.md) 与仓库 `AGENTS.md`。以下问题已修复。

| 优先级 | 待办 | 关联文件 | 验收标准 | 状态 |
| --- | --- | --- | --- | --- |
| P1 | Gateway 未清理 Runtime 返回的 CORS 响应头；不在 `AllowedOrigins` 的来源仍可能继承上游允许来源与凭据头，导致实例跨站响应读取绕过白名单 | [`instance.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/gateway/instance.go:372) | 先删除上游 `Access-Control-Allow-*`，再按白名单生成 CORS；恶意来源携带 `og_gw` 时不能读取或修改实例响应 | 已修复 |
| P2 | Runtime 可通过 `Set-Cookie` 注入父域 `og_gw`，影响其他实例的 Gateway 会话并造成会话拒绝服务 | [`instance.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/gateway/instance.go:399) | 转发响应不接受 Runtime 设置的 `og_gw`（至少拒绝带 `Domain` 的同名 Cookie），并有 Cookie 注入回归测试 | 已修复 |
| P2 | 一次性票据在校验实例 ID 前就被消费；把实例 A 的票据发到实例 B 会先标记已使用，随后对 A 的合法连接也失败 | [`instance_access.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/service/instance_access.go:67)、[`gateway_tickets.sql`](/Users/huang/devel/project/huang/business/opengent/server/internal/store/queries/gateway_tickets.sql:11) | 消费条件同时绑定目标实例；错误实例请求不能烧毁票据，正确实例仍能兑换 | 已修复 |
| P2 | Server 默认返回 `*.env.localhost`，Gateway 却没有对应 `http.env_domain` 默认值或一致性校验；只启用 Gateway HTTP 时，`:connect` 返回的实例地址不会被 Gateway 路由 | [`config.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/config/config.go:186)、[`config.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/config/config.go:279)、[`instance_connect.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/service/instance_connect.go:115) | 两端共享或校验同一 `env_domain` / scheme；不一致时启动失败而不是返回不可用地址 | 已修复 |
| P2 | Gateway `http.shutdown_timeout` 没有默认值或正数校验；未配置时关闭上下文立即过期，现有 HTTP/WebSocket 连接不会优雅排空 | [`config.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/config/config.go:279)、[`gateway.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/app/gateway.go:213) | 配置默认正数超时并拒绝非正值；关闭测试验证连接在期限内完成 | 已修复 |
| P2 | 控制面反向代理使用默认 Transport，没有上游响应头期限；控制面可长时间不返回，持续占用 Gateway 请求与连接 | [`gateway.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/gateway/gateway.go:93) | 为上游设置有界的连接/响应头超时，同时保留 SSE 已建立连接的持续传输语义 | 已修复 |
| P2 | `ConsumeGatewayTicket` 更新租户表时只按全局 token hash 过滤，没有 `tenant_id` 条件，违反租户 SQL 纵深防御约定 | [`gateway_tickets.sql`](/Users/huang/devel/project/huang/business/opengent/server/internal/store/queries/gateway_tickets.sql:11) | 查询参数和 `WHERE` 带租户作用域；跨租户票据兑换测试返回未认证且不改变其他租户数据 | 已修复 |

审查时验证：`go test -count=1 ./...`、相关包 `go test -race`、`go vet ./...` 均通过；当时未运行 Docker/PostgreSQL 集成测试。

本轮修复验证：全量单元测试、相关包 race、`go vet ./...`、完整 `server/test` Docker 集成测试、`gofmt` 与 `git diff --check` 均通过。

## 2026-10-12 新增 Go 代码审查

依据：[ECC golang-patterns](https://github.com/affaan-m/ECC/blob/main/skills/golang-patterns/SKILL.md) 与仓库 `AGENTS.md`。本轮审查覆盖 M1b N1 出站代理、K2 实例事件流、G3 配额，以及当前 `ogctl` 客户端改动。以下问题已修复。

| 优先级 | 待办 | 关联文件 | 验收标准 | 状态 |
| --- | --- | --- | --- | --- |
| P1 | 出站代理镜像以 `nonroot` 运行，却默认绑定 DNS `53`、透明代理 `80/443`，没有 `NET_BIND_SERVICE` 或部署侧的低端口配置；在保持默认 `ip_unprivileged_port_start=1024` 的容器运行时会启动失败 | [`Dockerfile`](/Users/huang/devel/project/huang/business/opengent/deploy/docker/Dockerfile:35)、[`main.go`](/Users/huang/devel/project/huang/business/opengent/server/cmd/egress/main.go:31) | 构建阶段只给 egress 可执行文件授予 `CAP_NET_BIND_SERVICE`，镜像继续以非 root 运行 | 已修复 |
| P2 | 出站代理取消 context 时只关闭监听 socket，`pipe` 中的活动连接仍会阻塞在 `io.Copy`，`wg.Wait` 因而可能永久阻塞，进程无法有界关闭 | [`proxy.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/egress/proxy.go:49)、[`proxy.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/egress/proxy.go:249) | 取消 context 会关闭活动客户端和 upstream 连接，CONNECT/透明连接在有界时间内退出；空闲连接测试通过 | 已修复 |
| P2 | SSE 事件流只在 `Open` 时快照项目成员与角色，实时事件只使用这个快照；项目成员、项目管理员或租户管理员被撤销后，已有长连接仍可继续收到原范围内事件 | [`event.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/service/event.go:99)、[`event.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/service/event.go:226) | 每次事件/心跳前在有界 context 内重新校验用户、租户、成员和项目管理员范围；撤销后关闭或 resync，集成测试通过 | 已修复 |
| P2 | 配额检查把 `int64` 限额乘以 `1000` 或 `1<<30` 后再比较，`Limits.Validate` 没有限制上限；大合法 JSON 值会整数溢出，导致错误拒绝或放行 | [`quota.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/domain/quota.go:101)、[`quota.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/domain/quota.go:211) | 使用无溢出的 128 位比较和无溢出累加；CPU、内存、存储边界回归测试通过 | 已修复 |
| P2 | `RunEgress` 在 UDP/TCP/透明监听逐个创建后，后续任一监听失败都会直接返回；此前创建的 listener、策略 watcher 和 goroutine 没有统一取消清理。`Validate` 也未拒绝 0、重复或冲突端口 | [`egress.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/app/egress.go:37)、[`egress.go`](/Users/huang/devel/project/huang/business/opengent/server/internal/app/egress.go:96) | 启动前完整校验端口；任一启动失败都关闭已创建资源并停止 watcher；清理和端口校验测试通过 | 已修复 |
| P2 | `ogctl` 忽略响应体 `ReadAll` 和 JSON 解码错误；HTTP 200 返回损坏 JSON 时仍返回空响应，登录可能以空 token 成功，掩盖网关/协议错误 | [`client.go`](/Users/huang/devel/project/huang/business/opengent/server/cmd/ogctl/client.go:101) | 控制面 JSON 解码、读取、响应体上限和 `access_token` 均显式校验；Runtime HTML/纯文本和 204 兼容测试通过 | 已修复 |

本轮修复验证：定向单测、`go test -race`、`go vet ./...`、完整 `go test -count=1 ./...`、事件流集成测试、`git diff --check` 与 `gofmt` 均通过；备用代理下 Docker egress 镜像构建及非 root 绑定 53/80/443 smoke test 通过。完整集成套件当前被并发新增的生命周期策略测试 `TestLifecyclePolicies` 审计断言失败阻断，失败不在本轮六项修复范围内。`golangci-lint` 未运行。

修复说明：出站代理镜像为可执行文件授予 `cap_net_bind_service`，已在 `net.ipv4.ip_unprivileged_port_start=1024` 的容器中验证以 UID 65532 绑定 53 / 80 / 443；`serve` 退出时关闭全部活动连接；`RunEgress` 启动前校验端口冲突、任一监听失败时清理已创建的资源；配额比较改为无溢出的 128 位比较；`ogctl` 读取与解码失败返回错误。SSE 访问权：成员关系、项目成员、用户状态、租户状态变化时由触发器在事件频道发送 `access.changed`（迁移 00022），事件流收到涉及自己的通知或心跳时重新计算可见范围，可见范围变化先推送 `resync`、失去访问权时结束；自己的实例另要求仍是该项目成员。集成测试覆盖项目管理员降级、租户管理员降级与所有者被移出项目。
