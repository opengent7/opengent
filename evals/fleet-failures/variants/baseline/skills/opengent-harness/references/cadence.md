# 周期巡检与跨环境可执行配方（Cadence Recipes）

核心原则：**定时调度只是触发壳，逻辑永远住在仓库脚本与 Skill 里**。无论在开发者本机、GitHub Actions、T3 Code 定时任务还是 OpenGent 远端实例中，执行的都是完全相同的仓库命令。

---

## 1. 四级执行节奏

| 节奏 | 推荐命令 | 目标预算 | 阻断策略 |
| --- | --- | --- | --- |
| **每个 PR / 开发内循环** | `make harness-fast` + `make harness-changed BASE=origin/main` + 定向单测 | ≤ 15s（热缓存） | 确定性门禁阻断；诊断项仅汇报 |
| **高风险变更本地集成** | `make harness-int PROFILE=security`（或 `provider`/`recovery`/`runtime`） | 1–3m / profile | 逐项校验 `go test -json` 终态，防零匹配假绿 |
| **每周周期深度巡检** | `make harness-inventory` + `make fuzz FUZZTIME=20s` + 死代码/定向 mutation 报告 | 10–15m（隔离 runner） | 输出巡检报告，不自动改代码、不自动刷新基线 |
| **发布前全量验收** | `make lint && make test && make test-race && make api-compat` + `make sdk` + 真实环境 `e2e-m1b` / Provider 验收 | 按 CI 完整周期 | 全绿且区分 Fake 与真实云验收 |

---

## 2. GitHub Actions 周期任务参考片段（可选接入 `.github/workflows/`）

> 注意：在 OpenGent 中新增或修改 `.github/workflows/*.yml` 时，必须通过 `cd server && go test . -run TestGitHubWorkflowsStaticValidity` 与 `actionlint`；切勿将非阻断的周期巡检直接塞进阻塞 PR 的 `ci-ok`。

```yaml
# .github/workflows/harness-weekly.yml（示例，按需启用）
name: Harness Weekly Sweep
on:
  schedule:
    - cron: "0 2 * * 1" # 每周一 UTC 02:00
  workflow_dispatch:
permissions:
  contents: read
jobs:
  harness-sweep:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
      - uses: actions/setup-node@v7
        with:
          node-version: 26
      - uses: actions/setup-go@v6
        with:
          go-version-file: server/go.mod
      - name: fast harness audit
        run: node scripts/harness-audit.mjs --mode fast --json
      - name: dual-track inventory snapshot
        run: node scripts/harness-audit.mjs --mode inventory
      - name: bounded go fuzz sweep
        run: make fuzz FUZZTIME=10s
```

---

## 3. T3 Code / 任意 Agent 客户端周期巡检 Prompt 模板

若在 T3 Code 中使用定时任务（`schedule_task`）或任意 Agent 客户端执行每周巡检，直接复用以下仓库绑定指令：

```text
请严格遵循仓库内 .agents/skills/opengent-harness/SKILL.md 执行本周 OpenGent 双轨可靠性与产品演进巡检（只读，不修改源码、不刷新任何基线）：
1. 运行 `node scripts/harness-audit.mjs --mode fast --json` 与 `node scripts/harness-audit.mjs --mode inventory --json`。
2. 汇总 Code Track（L1–L6 事实、service 大文件变化、migrations.sum/proptest/fuzz/doccontract 状态）与 Product Track（Sandbox 驱动、D-129 开关、Replay/Gate-B 就绪度、PRD §18.2 未决项状态）。
3. 严格标注每项检查的 PASS / FAIL / BLOCKED / NOT RUN 状态，给出本周最值得下沉的 1–2 个 L7→L1–L6 候选与 1 个 Product Track 推进建议。
```

---

## 4. OpenGent 平台能力中心 Dogfooding

在 OpenGent 生产或演示环境中，可将 `.agents/skills/opengent-harness/` 打包登记为租户级 Skill 下发给开发实例：
- 验证平台 `skill_scan_high_action` 安全扫描与多驱动适配（Claude Code / Codex / OpenCode / Antigravity 等）；
- 让平台内运行的编码 Agent 自动遵守同一套 7 层下推方法论与三裁决边界。
