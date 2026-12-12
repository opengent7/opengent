# 版本与发布

> 状态：有效
> 最后核对：2026-12-12（升级全链路按改动增量推送与发布：新增 `scripts/detect-publish-targets.sh` / `scripts/publish-changed.sh` 与 `make publish-plan` / `make publish-changed`，`deploy/docker/Dockerfile` 按组件拆分二进制阶段与独立 `egress-caps`，`scripts/build-image-binaries.sh` 与 `make platform-images` 支持 `TARGETS` 按需编译构建，`.github/workflows/images.yml` 改为 `plan` + 增量构建 + `imagetools create` 零上传复用未改动组件标签，`.github/workflows/ci.yml` 在 `main` 推送与 `e2e` 过滤上同样按改动范围跳过无关任务；同时优化 `runtime/Dockerfile` 层顺序使 `t3code`/`og-init` 改动复用 1.86 GB CLI 层缓存，补充 `make pr-prep`）。此前 2026-12-10（补齐 Runtime 多架构镜像随发布自动构建、启动引导摘要回填与 `ogctl` 自动登记闭环，D-131）。此前 2026-12-06（D-126：补充 `gateway_v1` 远程 MCP 回滚切流前跨租户检查及 `instance_capability_restart_v1` / `capability_drain_holders` 排空要求）。此前 2026-12-03（基线提交 13de2009；补充 Go SDK 参数演进检查与 v0.1.12 发布说明不兼容变更勘误）。此前 2026-12-02（同步环境 ID 三种 SDK 可选兼容与 `environmentIdApplied` 判定、滚动升级顺序及 `instance_operation_v2` 回滚排空要求）。此前 2026-12-01（增加环境 ID 发布命令）。此前 2026-11-19（发布前检查加入 `make test-race`，`govulncheck` 改为 `make vuln`，D-105）。此前 2026-11-13（v0.1.7 已完成发布与发布后 SSH 节点复核；GitHub Actions 当前不可用，按"手动发布"执行）
> 关联代码：.github/workflows/ci.yml、.github/workflows/images.yml、.github/workflows/charts.yml、deploy/docker/Dockerfile、deploy/docker/docker-bake.hcl、deploy/helm/opengent/values.yaml、deploy/compose/.env.example、scripts/detect-publish-targets.sh、scripts/publish-changed.sh、scripts/pr-prep.sh、scripts/build-image-binaries.sh、scripts/package-charts.sh、scripts/build-t3-runtime.sh、scripts/publish-t3-runtime.sh、scripts/fetch-t3-runtime.sh、scripts/build-runtime-multiarch.sh、server/cmd/ogctl/ops_runtime.go、server/internal/service/environment_id_rollout.go、server/internal/lifecycle/queue.go、server/internal/tools/apicompat/main.go、server/internal/tools/gensdk/main.go、sdk/go/resources.gen.go、sdk/go/version.go、sdk/python/pyproject.toml、sdk/typescript/package.json、deploy/helm/*/Chart.yaml

## 版本号

OpenGent 的版本号跟随 t3code 子模块的基线版本（D-101）：发布时 `t3code/apps/server/package.json` 的 `version` 是多少，平台就发 `v<该版本>`。所有组件使用同一个版本：

| 组件 | 版本从哪里来 |
| --- | --- |
| 平台镜像（server、gateway、node、egress、operator、relay） | 发布标签：`registry.cn-hangzhou.aliyuncs.com/opengent/<组件>:v0.1.7`；二进制内的版本同为标签（`scripts/build-image-binaries.sh` 的 `VERSION`） |
| Helm Chart（`opengent`、`opengent-operator`） | 打包时由标签决定：Chart `0.1.7`、`appVersion` `v0.1.7`（与镜像标签一致，`scripts/package-charts.sh`）；`Chart.yaml` 中的版本同步改为同一个值，便于从源码安装 |
| 桌面端 | t3code 基线版本（`apps/desktop/package.json`），与平台相同；需要时用 `T3CODE_DESKTOP_VERSION` 覆盖 |
| 实例 Runtime（t3 制品） | `scripts/build-t3-runtime.sh` 按 `scripts/t3-version.sh` 推导版本（精确匹配标签 `v<基线版本>` 时为 `<基线版本>`，基线已含预发布段时为 `<基线版本>.og-<t3code 10 位提交号>`，其余提交为 `<基线版本>-og-<t3code 10 位提交号>`），制品镜像标签是 t3code 10 位提交号；在 Admin Web 中登记为 Runtime 版本，不随平台版本改名 |
| SDK（Go、Python、TypeScript） | `sdk/go/version.go`、`sdk/python/pyproject.toml` 与 `opengent/_version.py`、`sdk/typescript/package.json` 与 `src/version.ts` 中的同一个值；Go SDK 另打子模块标签 `sdk/go/v0.1.7` |

1.0 之前接口路径仍为 `/api/v1`，次版本可能包含不兼容变更，在发布说明中标注。数据库迁移保证向前兼容一个版本（AGENTS.md §3.8）。

## 发布前检查

在发布提交上全部通过后才打标签：

1. 工作区干净，`make gen` 之后没有 diff，`make api-compat` 通过，并执行 `git diff sdk/go/v<上一发布版本>..HEAD -- sdk/go/resources.gen.go server/internal/config/` 核对源码级与配置校验的不兼容变更（`make api-compat` 只检查 HTTP `operationId`、方法与路径未删除或移动；已有接口首次新增查询参数或非内置请求头时，`gensdk` 会在 `sdk/go/resources.gen.go` 的对应方法上增加 `params *gen.XxxParams` 形参，必须在发布说明"不兼容变更"中列出迁移写法）。
2. `make lint`、`make test`、`make test-race`、`make test-int`（需要 Docker 的集成测试在 Linux 上运行）、`make sdk`、`make e2e`。
3. 两种架构的镜像都能构建（`docker buildx bake -f deploy/docker/docker-bake.hcl`）；t3code 子模块提交的 Runtime 制品已发布（`make t3-fetch` 能取到）。
4. 干净环境验收：Compose 部署跑通 `scripts/e2e-m1a.sh` 的主流程与 `admin-web` 的 `e2e:live`；Helm 部署（K3s）跑通主流程；SSH 机器与一个沙箱平台目标各创建一个实例并完成真实回合。
5. 安全检查：`make vuln`（`govulncheck`，server 与 sdk/go；CI 的 `go-vuln` 任务同样运行，D-105）、前端依赖审计（`pnpm audit --prod`）、仓库密钥扫描，没有未处理的高危项。

## 发布

GitHub Actions 可用时：

```bash
git tag -a v0.1.7 -m "OpenGent v0.1.7" <发布提交>
git tag sdk/go/v0.1.7 <发布提交>
git push origin v0.1.7 sdk/go/v0.1.7
```

`images` 工作流先由 `plan` 任务运行 `scripts/detect-publish-targets.sh` 按相对上一个 `v*` 标签的改动范围推导受影响组件：只重新编译/构建/推送改动过的平台组件镜像，未改动组件经 `docker buildx imagetools create` 服务端零上传复用上一标签（缺失时自动回退构建）；`runtime` 仅在改动了 `runtime/`、`t3code`、`og-init`、`runtime-agent`（或首个标签、或 `workflow_dispatch` 显式指定 `targets=all/runtime`）时构建推送（配置 `OPENGENT_BASE_URL` / `OPENGENT_PLATFORM_TOKEN` 时同步调用 `ogctl platform runtime register --from-image` 幂等登记）；`charts` 工作流打包两个 Chart 并创建 GitHub Release `v0.1.7`。日常推送 `main` 时同样按改动增量发布，0 镜像改动（仅改文档、单测、Helm values、Python/Go SDK 等）直接跳过 `publish` 与 `runtime`。

### 增量推送与按需发布（日常 PR 与手动发布）

日常提 PR 与本地手动发布均基于同一依赖分析脚本 `scripts/detect-publish-targets.sh`（自动解析 Go 包导入图、`//go:embed` 与 `internal/domain` / `internal/config` 文件级符号闭包），只构建与推送本次真正受影响的组件：

```bash
make pr-prep                                                            # 提 PR 前：展示增量发布计划，仅在 t3code 变更且远端缺失时推 t3code:<rev>（0 平台/Runtime 镜像构建）
make publish-plan                                                       # 预览相对基线实际受影响的组件及触发文件（可传 BASE=<ref> INCLUDE_UNTRACKED=1）
make publish-changed DRY_RUN=1                                          # 预览增量发布命令（不执行构建或推送）
make publish-changed BASE=origin/main PUSH=1 TAG_LATEST=1               # 合并后增量发布：只构建推送受影响组件并更新其 latest（其余组件 0 构建 0 上传）
make publish-changed BASE=v0.1.15 VERSION=v0.1.16 ALIAS_FROM=v0.1.15 PUSH=1 CHARTS=1  # 增量发版：只重编改动组件，未改动组件秒级零上传别称复用 v0.1.15
make platform-images TARGETS="gateway" VERSION=v0.1.16 PUSH=1           # 手动定向只重打单个/部分平台组件（如仅改 admin-web 时只推 gateway）
```

> 常见改动对应发布范围：仅改 `admin-web/` → 仅 `gateway`；仅改 `server/internal/http/` → 仅 `server`；仅改 `server/internal/domain/` 控制面模型或 `internal/service/` → 仅 `server` + `gateway`；仅改 `runtime/` → 仅 `runtime`；仅改 `t3code` → `t3-artifact` + `gateway` + `runtime`；仅改文档、单测、Helm `values.yaml` 或 `sdk/{go,python}` → **0 镜像构建推送**。

### 手动发布（Actions 不可用时）

在一台能访问镜像仓库的机器上，优先使用 `make publish-changed` 按改动增量发布；如需全量重建可传 `TARGETS=all` 或按以下步骤分步执行：

1. Runtime 镜像与启动引导回填（D-131，仅当 `make publish-plan` 包含 `runtime` 时需要）：`make t3-fetch`（命中已校验本地缓存时秒级复用）拉取当前 `t3code` 提交的双架构归档后，执行 `make runtime-image-multiarch VERSION=v0.1.7 PUSH=1 UPDATE_BOOTSTRAP=1`（需要直接向线上平台登记时追加 `REGISTER=1`，需配置 `OPENGENT_BASE_URL` 与 `OPENGENT_PLATFORM_TOKEN` / `OGCTL_TOKEN_FILE`）；确认 `deploy/helm/opengent/values.yaml` 的 `runtime.bootstrapImageRef` 与 `deploy/compose/.env.example` 已更新为新 digest 后并入发布提交并打标签。
2. 平台镜像：增量发版直接执行 `make publish-changed BASE=v<上一版本> VERSION=v0.1.7 ALIAS_FROM=v<上一版本> SKIP_RUNTIME=1 PUSH=1`（仅交叉编译并推送受影响组件，未改动组件经 `imagetools create` 零上传补齐同版本标签）；需全量重建 6 个组件时执行 `make platform-images VERSION=v0.1.7 PUSH=1`（或传 `TARGETS="server gateway"` 定向构建，自动关闭 OCI 证明清单）。登录凭据不写入文件。
3. Chart：`scripts/package-charts.sh v0.1.7 .build/charts`，`gh release create v0.1.7 --title "OpenGent v0.1.7" --notes-file <发布说明>`，`gh release upload v0.1.7 .build/charts/*`。
4. 桌面端：仅在 `t3code` 或桌面签名脚本变更时按 `ops-desktop-release.md` 构建与签名，上传到发布页或下载地址，再经 `POST /api/v1/desktop-releases` 在平台登记。

Python 与 TypeScript SDK 发布到 PyPI / npm 只在 CI 中进行（AGENTS.md §7），Actions 不可用时这一步顺延，源码与 Go SDK 标签照常发布。

v0.1.7 的实际发布、验收和交付物清单已归档到 [release-v0.1.7.md](../archive/release-v0.1.7.md)。

## 一次性发布闸门

### 环境 ID（`environment_id_rollout`）

平台为每个实例分配 T3 环境 ID（plan-client-instance-environment §6.2）。升级后闸门默认为 `pending`：`Instance` 响应一律返回
`environment_id_status: confirming`、`environment_id_pending: true`，控制面读取描述符的结果不写回，补采扫描暂停。

所有 worker、Gateway 与配对 API 副本都已升级到支持"被动访问不唤醒"的版本、旧请求与在途操作已排空后，执行一次：

```bash
opengent-server rollout environment-id complete [--config FILE]   # 重置所有实例为 confirming 并更换运行标识
opengent-server rollout environment-id pending  [--config FILE]   # 仅用于在兼容版本之间暂停
```

两条命令幂等（重复执行输出 `noop`），在 `platform_settings` 行锁下执行，并写审计 `setEnvironmentIdRollout`（来源 `cli:用户@主机`、
切换前后状态、`changed` / `noop`、受影响实例数）。`complete` 之后不支持回滚到不含本功能的版本承接流量或作业。

**SDK 兼容与升级顺序**：
- `Instance` 新增的 `environment_id`、`environment_id_status`、`environment_id_pending` 在 OpenAPI 与三种 SDK（Go / Python / TypeScript）中均为**可选字段**，新版 SDK 连接尚未升级的旧版平台（省略这三个字段）时均可正常反序列化，不会报错（Go 得到 `nil` 指针、Python 得到 `UNSET`、TypeScript 得到 `undefined`）。调用方判断能否按环境 ID 自动连接时一律使用 SDK 的辅助函数（Go `opengent.EnvironmentIDApplied`、Python `environment_id_applied`、TypeScript `environmentIdApplied`）：必须**同时满足** `environment_id` 非空、`environment_id_status == "applied"` 且显式收到 `environment_id_pending == false`（缺省或 `true` 一律按未采用处理）。
- 滚动升级顺序：先升级控制面（`server`）与 `gateway`，再升级 `operator` 与 `node` Agent，最后在旧副本与在途请求排空后执行 `opengent-server rollout environment-id complete`。即使混部期间新 `operator` 先与旧 `server` 通信，内联撤回失败的未调度 Pod 也会由集群调和器锁存失败终态、并由 `operator` 在重连对账与心跳轮询中按期望尝试与资源版本前置条件自愈收敛为 `Running=false`。
- **完整回滚排空要求（`gateway_v1` MCP 配置、`instance_operation_v2`、`instance_capability_restart_v1` 与 `capability_drain_holders`）**：无论 `environment_id_rollout` 是否仍为 `pending`，新版 `server` 创建或从 `default` 队列原子交接的实例操作都会在专用队列 `instance_operation_v2` 上推进，携带条件排空的自动能力重启及其释放补偿任务在专用队列 `instance_capability_restart_v1` 上推进（`lifecycle.workers >= 3` 时总上限在 `default`、`instance_operation_v2` 与 `instance_capability_restart_v1` 之间切分，三队列之和严格等于 `workers`；`lifecycle.workers <= 2` 时各队列保留 1 个最小槽位），而上一版本（N−1）只消费 `default`（或 `default` + `instance_operation_v2`）队列，且无法解码 `gateway_v1` 格式的远程 MCP 配置。若需要把全部 `server` 副本完整回滚到 N−1，按以下四步执行：
  1. **冻结 Gateway MCP 新写入、排空在途写事务并跨租户核验清零**：在把流量切回 N−1 之前，必须先阻断所有新的 Gateway MCP 创建与直连→Gateway 转换（同时保留删除与切回 `delivery_mode=direct` 能力），再在排空在途写事务后核验归零，消除"计数为 0 后在途写入才提交"的竞态：
     - 先在入口网关 / 负载均衡屏蔽 `POST /api/v1/mcp-proxy/servers` 与 `PATCH /api/v1/mcp-proxy/servers/*`（返回 `503`），并保持该屏蔽直至完整切流到 N−1 完成；
     - 在 PostgreSQL 中按两步连续提交：先提交数据库级写入冻结（`platform_settings.mcp_gateway_writes_frozen = true`，触发器 `og_mcp_servers_guard_gateway_downgrade_trg` 对写入 `gateway_v1` 的行先以 `FOR SHARE` 锁 `platform_settings` 默认行再校验冻结位，既使 `READ COMMITTED` 写入立刻被拒并由控制面返回 `503 UNAVAILABLE`，也使冻结前开启的 `REPEATABLE READ`/`SERIALIZABLE` 旧快照写事务在触发器处直接因并发更新 `40001` 中止，同时不阻止 `DELETE` 或显式 `delivery_mode=direct` 降级）；随后在独立事务中获取 `LOCK TABLE mcp_servers IN SHARE MODE`（与第一步分事务执行，彻底避免和在途触发器的 `FOR SHARE` 互锁死锁）等待冻结前已获取表写锁的在途事务提交或回滚后再统计：
       ```sql
       -- 第一步：开启数据库级冻结并提交（立即生效，阻断所有新写与旧快照 REPEATABLE READ 写入）
       UPDATE platform_settings SET mcp_gateway_writes_frozen = true WHERE id = 'default';

       -- 第二步：排空冻结前已开始写 mcp_servers 的在途事务并做跨租户最终计数
       BEGIN;
       SET LOCAL app.platform_scope = 'on';
       LOCK TABLE mcp_servers IN SHARE MODE;
       SELECT count(*) AS gateway_mcp_servers
       FROM mcp_servers
       WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text)
          OR config ? 'remote_gateway';
       COMMIT;
       ```
     - 若 `gateway_mcp_servers > 0`，**不得切流回 N−1**（N−1 读取含 `gateway_v1` 的 MCP 列表会解码失败返回 500，且 `goose Down` 会按该条件拒绝回滚）：必须保持写入冻结并保留新版控制面继续对外服务，直到租户管理员删除这些 Gateway MCP 条目或在新版控制面显式切换为 `delivery_mode=direct`，再重新执行上述带 `LOCK TABLE mcp_servers IN SHARE MODE` 的事务确认 `gateway_mcp_servers = 0`；整个切流至 N−1 期间必须保持 `mcp_gateway_writes_frozen = true` 与入口屏蔽不解除（若中途取消回滚并留在新版，再执行 `UPDATE platform_settings SET mcp_gateway_writes_frozen = false WHERE id = 'default';` 并恢复入口路由）。
  2. **切断新增与交接，仅排空新版专用队列**：在确认冻结生效且 `gateway_mcp_servers = 0` 后，将外部与内部 API 流量切回 N−1 `server` 副本，仅保留至少 1 个开启 `OPENGENT_LIFECYCLE__DRAIN_V2_ONLY=true`（`lifecycle.drain_v2_only: true`）的新版 `server` 副本——该模式下新版副本不注册普通周期清扫任务，也不消费 `default` 队列，专门推进存量 `instance_operation_v2` 与 `instance_capability_restart_v1`（含 `capability_drain_release` 释放补偿，并持续监控 `capability_drain_holders` 在启动后到期的滞留预写记录上准时补调度释放）直至终态。
  3. **在显式平台作用域内核验跨租户归零**：`operations`、`capability_drain_holders` 与 `mcp_servers` 表均启用了 `FORCE ROW LEVEL SECURITY`（策略按 `app.platform_scope = 'on'` 或当前事务的 `app.tenant_id` 过滤），非超级用户角色（含表所有者与 `opengent_app`）未设置作用域时返回 `0` 行，仅设置 `app.tenant_id` 时也只能看到该租户的行；完整回滚排空必须在同一事务内显式开启 `app.platform_scope = 'on'` 跨全部租户复核四项计数同时归零：
     ```sql
     BEGIN;
     SET LOCAL app.platform_scope = 'on';
     SELECT
       (SELECT count(*) FROM river_job
        WHERE queue IN ('instance_operation_v2', 'instance_capability_restart_v1')
          AND state IN ('available', 'pending', 'running', 'retryable', 'scheduled')) AS v2_jobs,
       (SELECT count(*) FROM operations
        WHERE worker_version >= 2 AND status IN ('pending', 'running')) AS v2_active_ops,
       (SELECT count(*) FROM capability_drain_holders) AS cap_drain_holders,
       (SELECT count(*) FROM mcp_servers
        WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text)
           OR config ? 'remote_gateway') AS gateway_mcp_servers;
     COMMIT;
     ```
  4. **停止排空副本**：确认同一事务返回的 `v2_jobs = 0`、`v2_active_ops = 0`、`cap_drain_holders = 0` 且 `gateway_mcp_servers = 0` 后，再停止最后一个 `OPENGENT_LIFECYCLE__DRAIN_V2_ONLY=true` 的新版 `server` 副本，避免未完成操作留在专用队列中占用实例的唯一活动操作位，或残留排空持有者 / Gateway MCP 条目导致 N−1 列表解码失败或阻断迁移回滚。

## 发布说明

发布说明写在 GitHub Release 中：新功能、不兼容变更（接口、SDK 调用签名、配置项与生产模式校验、迁移）、升级步骤与已知问题。不另建 CHANGELOG 文件。

### 已发布版本勘误

- **`v0.1.12`（相对 `v0.1.7`）**：GitHub Release `v0.1.12` 的"不兼容变更"栏原写"无接口、配置项或数据库迁移变更"，遗漏了以下两项升级要求（更新远端 Release 说明时应同步补入）：
  - **Go SDK 调用签名（`sdk/go/v0.1.12`，PR #460）**：`GET /projects/{project}/members`（`listProjectMembers`）新增可选分页参数 `page_size`、`page_token` 后，`(*opengent.ProjectsResource).ListMembers` 由 `ListMembers(ctx, project, reqEditors...)` 变为 `ListMembers(ctx, project, params, reqEditors...)`，返回结构同步增加 `NextPageToken *string`。从 `sdk/go/v0.1.7` 升级的 Go 调用方需改为 `client.Projects.ListMembers(ctx, project, nil)`（读取默认首页）或配合 `opengent.Paginate` 遍历全部成员；Python 与 TypeScript SDK 因使用可选命名参数 / 可选 `query` 字段保持调用兼容。
  - **生产模式配置校验（PR #469、#470）**：`mode=production`（默认）下，`server` 与 `gateway` 拒绝空的 `database.app_role`（防止绕过 PostgreSQL RLS）；开启 `image_build.enabled=true` 时，仅当同时设置 `image_build.allow_tenant_builders=true`（单租户部署）才允许关闭 `image_build.require_sandboxed_builders`，且资源池构建机始终强制沙箱运行时。
