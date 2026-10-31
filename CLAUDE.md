@AGENTS.md

# Claude Code 补充说明

- 工程约定的唯一来源是上面导入的 `AGENTS.md`。要修改约定，请改 `AGENTS.md`，不要在本文件中重复或分叉。
- 文档入口是 `docs/README.md`。需求文档 `docs/design/prd-opengent.md` 约 2000 行，按章节读取即可：
  - 角色与租户 / 项目模型 §3、§6.8；实例状态机与操作矩阵 §5.2；Gateway 与鉴权 §7；执行目标与沙箱 §8；Admin Web §10；客户端与双模式 §11；推进计划与 P0 清单 §17；SDK 需求 §15.5（工程约定见 AGENTS.md §7）。
  - 接口清单、内部协议、数据模型在 `docs/design/plan-api-and-data-model.md`；Provider 接口、实例布局、资源映射、关键时序在 `docs/design/plan-execution-runtime.md`。
- 开始一项任务前，先确认它属于 PRD §17.1 的哪个阶段，以及前置阶段是否完成。
- 修改 `t3code/` 子模块之前，先阅读其中自带的 `AGENTS.md` / `CLAUDE.md`，并遵循上游工具链。
- 写前端 UI 时以 t3code `apps/web` 的现有组件和令牌为基准，保持 SaaS 控制台风格（AGENTS.md §4.3），不要引入新的视觉体系。
- 测试机访问（产品负责人 2026-10-19 指定，临时安排，裸金属测试机就绪前有效）：周一至周五 9:00–18:30（北京时间）只能连接 `root@10.1.7.232`；其他时间连接家用测试机 `root@192.168.31.234`。开始需要测试机的工作前先看时间选择主机。两台机器都授予最高权限，可以删除已有的容器与数据（例如 `cloud-agents-*`）；唯一的限制是不能修改 root 密码。
- 开发完成后，对于的worktree 和 /tmp下对应的log 要删除，不要遗留一大堆worktree 目录 ，注意，目标未完成不要删除
