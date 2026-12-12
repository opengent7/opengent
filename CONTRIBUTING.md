# 参与贡献

感谢你愿意改进 OpenGent。本文件只说明"怎么提交一次改动"；工程约定的唯一来源是 [`AGENTS.md`](AGENTS.md)，这里不重复其中的规则。

## 开始之前

1. 阅读 [`AGENTS.md`](AGENTS.md)（安全隔离红线、契约与卫生约定）与 [`server/README.md`](server/README.md)（Go 包分层与生成代码目录清单）。
2. 按 [`docs/runtime/dev-local-dev.md`](docs/runtime/dev-local-dev.md) 准备工具链。Go 生成工具（sqlc、goose、oapi-codegen、golangci-lint、buf）由 `server/go.mod` 的 `tool` 指令固定版本，不需要单独安装。
3. 较大的改动（新领域、新依赖、改变分层、新的执行目标）先开 Issue 讨论；涉及选型或分层的结论记入 [`docs/design/decisions.md`](docs/design/decisions.md)。

`make help` 列出全部 Make 目标。

## 改动流程

| 改动类型 | 顺序 |
| --- | --- |
| 接口 | 先改 `server/api/openapi.yaml` → `make gen`（同时更新服务端代码与三种 SDK）→ 再写实现 |
| 数据模型 | 新增 goose 迁移（带 down，向前兼容一个版本）+ sqlc 查询 → `make gen`；租户表同一迁移内写 RLS 策略 |
| 新的执行目标 | 只在 `server/internal/provider/<name>/` 内实现 Provider 接口，并通过 `providertest` 一致性测试；沙箱平台驱动按 [`arch-provider.md`](docs/runtime/arch-provider.md)"新增沙箱驱动"的清单修改 |
| 新的 Agent（ACP Agent，或 Skill / MCP / 插件适配） | 差异只在 `server/internal/runtimeagent/adapter/<agent>/` 与 Runtime 镜像中处理，清单见 [`arch-capabilities.md`](docs/runtime/arch-capabilities.md) |
| Admin Web 文案 | `zh-CN` 与 `en-US` 两份 locale 同时补齐 |
| 运行时行为 | 同一个 PR 更新 `docs/runtime/` 中对应文档及其"最后核对"日期 |

生成代码一律提交入库且不手改，完整目录列表见 [`server/README.md`](server/README.md)。

## 提交前检查

```bash
make pr-prep                       # 一键汇总变动范围、增量验证命令与跨仓检查建议
make gen && git diff --exit-code   # 生成代码与 spec 一致
make api-compat                    # 已发布的 operationId 没有被删除、改名或移动（对比最近的 v* 标签）
make lint
make test
make test-int                      # 涉及 store、service、provider 时（需要 Docker）
make test-race                     # 涉及并发代码（隧道、Gateway、中继等）时；CI 的 go-race 任务同样运行
make fuzz                          # 涉及解析外部输入的代码（出站代理、模型网关协议转换）时；发现的失败输入连同修复一起提交
```

只改文档时不需要运行测试。

## 分支、提交与 PR

- 分支：`feat/<scope>-<描述>`、`fix/<scope>-<描述>`、`docs/<描述>`。
- 提交信息遵循 [Conventional Commits](https://www.conventionalcommits.org/)：`feat(server): …`、`fix(admin-web): …`、`docs: …`。代码标识符、日志与提交信息用英文。
- PR 保持小而单一；涉及接口的 PR 附接口变更摘要，破坏性变更单独标注。提交前对照 [`.github/pull_request_template.md`](.github/pull_request_template.md) 与 [`AGENTS.md`](AGENTS.md) 完成自查。

## `t3code/` 子模块

`t3code/` 是 T3 Code 的私有镜像，有自己的 `AGENTS.md` 与工具链。修改在该仓库内提交，主仓库只更新子模块指针；同步上游见 [`docs/runtime/dev-t3code-sync.md`](docs/runtime/dev-t3code-sync.md)。

## 行为准则

参与本项目（Issue、PR、讨论）请遵守[行为准则](CODE_OF_CONDUCT.md)；不当行为可向 support@opengent.com 报告。

## 安全问题

请不要在公开 Issue 中报告安全漏洞，流程见 [`SECURITY.md`](SECURITY.md)。

不要提交任何凭据。`security` 工作流用 gitleaks 扫描提交历史（规则与放行路径见 [`.gitleaks.toml`](.gitleaks.toml)），本地可以先运行 `gitleaks git .`；测试里需要的凭据写成明显的假值并放在测试文件或 `testdata/` 中。

## 许可证

提交到本仓库的贡献以与项目相同的 [AGPL-3.0-only](LICENSE) 授权；`sdk/` 下的贡献以 SDK 的 [Apache-2.0](sdk/go/LICENSE) 授权。`t3code/` 子模块的修改遵循其自身的 MIT 许可证。
