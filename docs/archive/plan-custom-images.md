# 自定义镜像：实施方案

> 状态：已完成
> 最后核对：2026-11-06（全部完成：沙箱平台上的私有仓库拉取已于 2026-10-28 在 E2B 云与 Daytona 真实账号上验证（`ops-sandbox-target.md`"自定义镜像与出站红线、会话上限"），此前把它记为剩余是遗漏；同日资源池独立构建机验收通过。移入 archive，运行时说明见 `runtime/ops-image-build.md` 与 `runtime/guide-admin-tenant.md`）。此前 2026-11-06（CI7：资源池中的独立 Docker 构建机真实验收通过，只剩沙箱平台上的真实私有仓库拉取）。此前 2026-10-31（CI7 账号无关项：K8s / K3s 构建机支持可选 PVC 跨构建缓存；实例与构建拦截记录写入 `egress_blocks`；剩余为沙箱平台真实私有仓库拉取与独立资源池 Docker 构建机验收）。此前 2026-10-26（CI7 Docker 机器上的成员实例使用发布的自定义镜像通过：gVisor Docker 构建机、单仓库拉取令牌、成员 Web 用例，e2e 开关 `E2E_IMAGE_BUILDS`（#338））。此前同日（CI7 #333 之后的复验：K3s runc / gVisor 构建机与重新扫描通过，Docker 构建机不使用 Kata（#335），成员实例使用发布的自定义镜像，节点能力每分钟重新上报（#336））。此前同日（CI7 Kata 构建机验收通过：K3s + kata-deploy 4.2.0 的 `kata-qemu` 上构建、扫描、发布与重新扫描，修复 #333，所需 Kata 配置见 ops-image-build.md；CI7 只剩沙箱平台上的真实私有仓库拉取）。此前 2026-10-25（只同步进度表状态：CI1–CI5 已完成；CI6 只剩成员客户端在真实 Runtime 上的验收；CI7 只剩 Kata 构建机验收与沙箱平台上的真实私有仓库拉取，其余见 CI7 行"剩余"。PR：CI1 #222、CI2 #225、CI3 #226、CI4 #228、CI5 #230、CI6 #227 / #229 / #232 与子模块更新 #259、CI7a #231、M7-8 #247、管理开关 #257、gVisor 修复 #263）。此前 2026-10-24（CI7 测试机验收：gVisor 下的 Docker 与 K3s 构建机、成员实例使用自定义镜像、Runtime 发布后自动重建并保留数据全部通过，修复 gVisor 中读不到构建产物与构建匿名卷泄漏，见 CI7 行"测试机验收"；同日t3code 子模块更新到 92e397cef：成员客户端的镜像选择与换镜像 t3code#46、实例的 `image_warning` t3code#47、标准镜像选择与 `when_idle` 待生效变更 t3code#51，制品已发布；同日管理开关：第 41、42、50、52、57、64、65、76、77、78、88 项的确认行为改为开关的默认值，可选的替代做法见 ops-image-build.md"管理开关"；同日 CI7 沙箱目标与 M7-8 合并完成：Vercel、Daytona、E2B / CubeSandbox、OpenSandbox 都能以机器人凭据运行自定义镜像，按目标能力调度，构建回收后清理沙箱目标上的副本，见 archive/plan-m7-sandbox-drivers.md"M7-8 实施记录"；同日 CI6 / CI7 接口缺口补齐：实例列表按镜像筛选、`instance.warning` 的 `instance_id` 与实例的 `image_warning`、镜像用量与项目级 `custom_images`、用量报表两项镜像指标、K8s 凭据告警进入接口与机器详情）。此前 2026-10-23（CI7 进行中：K8s 实例修正——模式 B 隧道组件写入 `og-registry` 的权限与凭据检查告警、Pod 的 `kubernetes.io/arch` 选择器；CI7a 完成 K8s / K3s 构建机（模式 A / B 共用调和，一次性构建 Pod，结构检查、冒烟、扫描与存储配额与 CI4 的 Docker 构建机相同）；CI5 完成：创建实例的镜像解析与项目 / 租户默认、`:upgrade` 换镜像、Runtime 发布后自动重建、发布计划 `waiting_image`、拉黑回退标准镜像、架构过滤、节点侧镜像回收；CI6 进行中：CI6c 完成 Admin Web 的项目镜像标签与项目 / 租户默认镜像、使用中的实例、实例的镜像与待生效变更、发布计划等待镜像、审批待办、镜像配额与平台跨租户构建队列（`listPlatformImageBuilds`），成员客户端在 t3code#46 完成、待子模块更新；CI6b 完成 Admin Web 的漏洞报告、豁免与重新扫描、发布与弃用、在线验证设置与结果、租户镜像策略、平台镜像构建设置；CI6a 完成 Admin Web 的镜像列表、新建与规范预览、修订审批、构建与实时日志、构建机设置；CI4 完成：结构检查与规范化、冒烟、Trivy 扫描与策略、豁免与重新扫描、镜像验证、发布与弃用、存储配额与计量、回收；CI3 完成：Docker 构建机上的构建流水线、日志、取消与超时、构建分钟；CI2 完成：内置仓库部署、token 接口与机器人凭据、按目标的拉取凭据、存储用量与回收骨架；CI1 完成：数据模型、规范校验与渲染、镜像 / 修订 / 构建记录接口，D-081；产品负责人 2026-10-23 同意按第 37–45 项的推荐默认值推进）
> 关联代码：server/internal/domain/image_scan.go、server/internal/domain/image_check.go、server/internal/service/custom_image_gate.go、server/internal/nodeagent/image_check.go、server/internal/nodeagent/image_scan.go、server/internal/provider/docker/scan.go、server/internal/store/migrations/20261023190000_custom_image_scan_publish.sql、server/internal/domain/custom_image.go、server/internal/domain/image_build.go、server/internal/service/custom_image_build.go、server/internal/http/handler/custom_image_build.go、server/internal/nodeagent/build.go、server/internal/provider/docker/build.go、server/internal/store/migrations/20261023180000_custom_image_build_pipeline.sql、server/internal/service/custom_image.go、server/internal/http/handler/custom_image.go、server/internal/store/migrations/20261023150000_custom_images.sql、server/internal/store/queries/custom_images.sql、server/internal/domain/registry.go、server/internal/registry/、server/internal/service/registry.go、server/internal/http/handler/registry.go、server/internal/store/migrations/20261023170000_registry_credentials.sql、server/internal/store/queries/registry.sql、deploy/helm/opengent/templates/registry.yaml、runtime/Dockerfile、server/internal/service/instance.go、server/internal/service/instance_upgrade.go、server/internal/service/runtime_verification.go、server/internal/service/runtime_rollout.go、server/internal/store/queries/instances.sql、server/internal/provider/provider.go、server/internal/provider/docker/docker.go、server/internal/provider/systemd/image.go、server/internal/provider/k8s/render.go、server/internal/provider/sandbox/、server/internal/oginit/selfcheck.go、deploy/compose/docker-compose.yml、admin-web/src/features/custom-images/、admin-web/src/features/machines/components/BuilderCard.tsx、server/internal/domain/instance_image.go、server/internal/service/instance_image.go、server/internal/lifecycle/image.go、server/internal/provider/docker/image_cache.go、server/internal/provider/systemd/rootfs_gc.go、server/internal/nodeagent/image_gc.go、server/internal/store/migrations/20261023210000_custom_image_instances.sql、server/internal/imagebuild/、server/internal/operator/build.go、server/internal/provider/k8s/build.go、server/internal/provider/k8s/build_reconcile.go、server/internal/provider/k8s/api/v1alpha1/imagebuild_types.go、deploy/helm/opengent-operator/templates/builds.yaml

本文给出 PRD §9.6"租户可基于平台镜像构建自定义镜像"的落地方案：自定义镜像是什么、谁能建、成员怎么选，构建服务、镜像仓库、安全扫描与验证，数据模型与接口，各执行目标的支持情况，以及 PR 拆分。需求口径以 PRD 为准，工程约定以 `AGENTS.md` 为准。需要产品负责人决定的事项见第十二节（同时记在 `用户待确认下.md`），括号中是推荐的默认值，方案按默认值写。

## 一、现状（2026-10-23 核对）

| 方面 | 现状 | 对本方案的影响 |
| --- | --- | --- |
| Runtime 镜像 | `runtime/Dockerfile`：`node:24-trixie-slim`（index digest 固定）+ apt 工具 + Codex / Claude Code（npm 全局）+ T3（`/opt/t3`，`/usr/local/bin/t3`）+ code-server（`/opt/code-server`）+ 包装脚本 `/opt/opengent/bin` + og-init / runtime-agent（`/opt/opengent/runtime`，`CGO_ENABLED=0` 静态编译）+ CubeSandbox envd（`/usr/bin/envd`）；入口 `tini -- og-init`；用户 agent 10001、og-runtime 10002 | 自定义镜像必须 `FROM` 已登记 Runtime 版本的 digest，并且不得改动上述文件、用户与入口 |
| Runtime 版本 | `runtime_versions`（平台表，无 RLS）：`image_ref` 必须带 `@sha256:`，`features` 声明可选能力，状态 testing → published → deprecated / blocked，唯一默认版本 | 自定义镜像的每次构建绑定一个 Runtime 版本，能力（`features`）沿用该版本 |
| 实例的镜像 | `agent_instances.image` 在创建时取 `rv.image_ref`（`service/instance.go` `createInTx`）；升级经 `pending_runtime_version_id`，控制器在下发 Ensure 前用 `ApplyPendingRuntime` 把 `image` 换成新版本的 `image_ref` | 需要在这两处改为"按 Runtime 版本解析自定义镜像的构建" |
| 升级与发布计划 | `:upgrade`（记录待生效版本或重启生效）、`runtime_rollouts`（on_next_start / when_idle / scheduled / canary） | 新 Runtime 版本发布时要先重建自定义镜像，发布计划对"构建尚未就绪"的实例等待而不是失败 |
| 验证 | D-070：`RuntimeVerificationService` 用候选版本建一个受配额约束的实例，经 og-init `selfcheck` 以 agent 身份检查 T3 / Agent CLI 版本、家目录可写、T3 进程，再清理 | 自定义镜像复用这条链路（实例镜像改为构建产物） |
| 拉取镜像 | Docker：`ImagePull` 不带凭据；SSH：go-containerregistry `DefaultKeychain` 拉取并按 digest 展平为只读 rootfs（去掉 setuid / setgid）；K8s：Pod 无 `imagePullSecrets`；OpenSandbox：`image.uri`；E2B / CubeSandbox：按"镜像 × 规格"构建模板（`TemplateName` 以镜像摘要命名） | 目前所有目标都匿名拉取；租户私有的镜像需要按目标类型下发拉取凭据（第五节） |
| 镜像仓库 | Compose 有 `registry:2`（只在回环发布，用于本机 Runtime 镜像）；Helm 未提供仓库，平台镜像在阿里云公开仓库 | 需要一个支持按租户鉴权的仓库 |
| 能力声明 | `provider.Capabilities.CustomImage` 已存在（沙箱驱动为 true，其余未用） | 改为"能以平台签发的凭据拉取私有仓库镜像"，调度时过滤 |
| 加固 | K8s：只读根文件系统、`drop ALL` + SETUID / SETGID、`allowPrivilegeEscalation=false`；Docker：`drop ALL`、`no-new-privileges`；og-init 以固定 `baseEnv` 启动子进程（不继承镜像 ENV） | setuid 程序在实例中本来无效；镜像 ENV 不会传给 Agent 进程（第二节 2.3 改用 profile.d） |

## 二、自定义镜像是什么

### 2.1 定义

自定义镜像是**租户或项目范围**的镜像定义：以平台已发布的 Runtime 镜像（按 digest）为基础，加上受限规范中声明的系统包、语言包、文件、环境变量与构建命令，由平台构建、扫描、验证后推送到平台仓库，实例以 digest 引用。它只增加内容，不改变 Runtime 的组成与运行方式：og-init、Runtime Agent、T3、Agent CLI、入口、用户与 UID、挂载点都保持平台原样。

- **镜像定义**（`custom_images`）：名称、范围（租户公用 / 项目自用）、可用项目、是否随 Runtime 自动重建、当前发布的修订号。
- **修订**（`custom_image_revisions`）：每次修改规范生成一个不可变修订（规范、规范摘要、渲染出的 Dockerfile、审批状态）。
- **构建**（`custom_image_builds`）：一个修订 × 一个 Runtime 版本 × 一个架构的一次构建，产物是固定 digest 的镜像。实例实际使用的是"已发布修订 × 实例的 Runtime 版本"对应的最近一次可用构建。

### 2.2 规范（spec v1）

不开放自由 Dockerfile，使用结构化规范，平台确定性地渲染 Dockerfile（界面只读预览）。PRD 写的是"附加 Dockerfile 片段"，结构化规范中的 `run` 等价于若干条 `RUN`，覆盖片段的常见用途，同时让平台能校验每一项（见第十二节第 38 项）。

```json
{
  "version": 1,
  "apt": ["postgresql-client", "openjdk-21-jdk-headless"],
  "npm": ["pnpm@9.15.0"],
  "pip": ["poetry==1.8.3"],
  "env": {"JAVA_HOME": "/usr/lib/jvm/java-21-openjdk-amd64"},
  "path_prepend": ["/opt/tools/bin"],
  "files": [{"path": "/etc/pip.conf", "mode": "0644", "content": "[global]\nindex-url = https://mirrors.example.com/pypi/simple\n"}],
  "run": ["curl -fsSL https://example.com/tool-1.2.3.tar.gz | tar -xz -C /opt/tools"]
}
```

渲染结果（`domain.RenderCustomImage`，平台附加的"封口"部分不可编辑；CI1 实现，相同规范逐字节相同）：

```dockerfile
# Rendered by OpenGent from custom image spec v1 (sha256:<规范摘要>). Do not edit.
FROM base                       # buildctl 以命名上下文把 base 指向 oci-layout://…@<Runtime digest>
USER root
COPY files/ /                   # 只在 files 非空时出现；prepare 步骤按 files 生成构建上下文（父目录 0755）
COPY opengent-image.sh /etc/profile.d/50-opengent-image.sh            # env 与 path_prepend
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends '<apt>'… && rm -rf /var/lib/apt/lists/*
RUN npm install -g '<npm>'… && npm cache clean --force
RUN apt-get update && … python3-pip && rm -rf /var/lib/apt/lists/* && pip install --break-system-packages --no-cache-dir '<pip>'…
RUN ["/bin/bash", "-eo", "pipefail", "-c", "<run[0]>"]
RUN ["/bin/bash", "-eo", "pipefail", "-c", "<run[1]>"]
# OpenGent platform seal (not editable).
USER root
ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]
```

与初稿的差别（CI1 实施时确定）：files 与环境变量脚本放在包安装之前（`/etc/apt/sources.list.d/`、`pip.conf`、`npmrc` 等换源配置要先于安装生效）；`run` 用 exec 形式交给 bash（JSON 转义，命令中的换行、`USER` / `ENTRYPOINT` 字样与 `$VAR` 都不会被 Dockerfile 解释）；包名一律加单引号；封口不设置 `WORKDIR` 与 `CMD`，使镜像配置与 Runtime 镜像一致（Runtime 镜像没有 WORKDIR，重新设置 ENTRYPOINT 会清空继承的 CMD，与 Runtime 镜像相同）。profile 脚本中 PATH 为 `/opt/opengent/bin:<path_prepend>:$PATH`，平台包装脚本（R8）始终在最前。

校验（领域层，表驱动测试）：

| 项 | 规则 |
| --- | --- |
| apt | 包名 `^[a-z0-9][a-z0-9+.-]*(=[A-Za-z0-9.+~:-]+)?$`，≤ 100 个；不允许改源（换源只能用 `files` 写 `/etc/apt/sources.list.d/`，经出站规则放行） |
| npm | `name@version` 或 `@scope/name@version`，不接受 git、URL、本地路径；≤ 50 个 |
| pip | `name==version` 或 `name`，不接受 URL 与 `--` 参数；≤ 50 个 |
| env | 名称 `^[A-Z_][A-Z0-9_]{0,63}$`；拒绝保留名：`PATH`、`HOME`、`USER`、`SHELL`、`LD_*`、`OPENGENT_*`、`T3_*`、`HTTP(S)_PROXY`、`NO_PROXY`、`NODE_OPTIONS`、og-init `deniedEnv` 中的名称，以及模型供应商相关变量（`ANTHROPIC_*`、`OPENAI_*` 等，凭据代换依赖它们）；值 ≤ 4 KiB，≤ 50 个 |
| path_prepend | 绝对路径，不得位于家目录、`/workspace`、`/tmp`、`/run` |
| files | 绝对路径（只含安全字符，不含 `$`、空格、引号与冒号）；不得写入受保护路径（2.3，另含 `/etc/shadow`、`/etc/sudoers*`、`/etc/hosts`、`/etc/resolv.conf` 与平台的 profile 脚本）与挂载点（`/home`、`/workspace`、`/tmp`、`/run`、`/var/lib/opengent-runtime`、`/proc`、`/sys`、`/dev`）；模式为八进制、不得带 setuid / setgid / sticky；合计 ≤ 1 MiB、≤ 100 个；不得包含疑似密钥（`domain.LooksLikeSecret`：私钥、云厂商与代码托管令牌、模型供应商 Key、`_authToken=`、URL 中的密码；同样用于 env 值与 run 命令。Skill 上传目前没有这项检测，CI1 新增），命中时拒绝并提示用平台密钥在运行时注入 |
| run | ≤ 30 条，每条 ≤ 4 KiB；以 root 执行，网络按构建出站策略（第四节） |

环境变量：og-init 以固定 `baseEnv` 启动 T3 与 Agent 进程，镜像配置里的 `ENV` 不会传到它们，因此 `env` 与 `path_prepend` 写入 `/etc/profile.d/50-opengent-image.sh`（T3 按 §9.2 从非交互登录 shell 取 PATH，终端也是登录 shell）。验证阶段用 `bash -lc` 检查变量可见。若之后需要让非登录 shell 的进程也看到，再给 og-init 增加读取 `/etc/opengent/image-env.json` 的能力（新 Runtime 能力 `image_env`），不在本方案范围。

### 2.3 必须保持不变的部分（发布前由受信步骤检查）

1. **基础层**：构建产物的前 N 层与 Runtime 镜像的层 digest 逐一相同（只允许追加）。
2. **镜像配置**：`Entrypoint`、`Cmd`、`User`（空 / root）、`WorkingDir`、`StopSignal`、`Volumes`、`ExposedPorts`、`Healthcheck` 与基础镜像一致；`Env` 只允许与基础镜像相同（规范中的 env 走 profile.d）。
3. **受保护路径**：基础镜像中已存在的以下文件不得被修改、删除或经 whiteout 覆盖（新增文件允许，例如 `npm install -g` 新包）：`/opt/opengent/**`、`/opt/t3/**`、`/opt/code-server/**`、`/usr/local/bin/**`、`/usr/local/lib/node_modules/**`、`/usr/bin/tini`、`/usr/bin/envd`、`/etc/qwen-code/**`；`/etc/ld.so.preload` 不得存在。
4. **用户**：`/etc/passwd`、`/etc/group` 中 root、agent（10001）、og-runtime（10002）的条目不变（apt 包新增系统用户允许）。
5. **规范化**：新增层中的 setuid / setgid 位与 `security.capability` 扩展属性一律去掉（与 SSH 展平一致；实例本来是 `no_new_privs`），去掉的文件列在构建报告中。
6. **冒烟**：在产物上以 `--network none` 运行固定检查：`og-init --version`、`runtime-agent --version`、`t3 --version`、`node --version`、`codex --version`、`claude --version`、`bash -lc 'command -v t3'`，以及规范中声明的 env 可见。

这些检查保证的是"平台组件完整、按平台预期运行"，不是对恶意作者的硬边界：镜像作者能让成员实例以 root 运行自己的代码（apt 包的维护脚本、`run`），信任等级等同于 Agent 插件作者（PRD §9.8）。因此创建与发布权限按第三节收紧，全部操作写审计，成员能看到实例使用的镜像与修订。

## 三、权限、选择与 Runtime 升级

### 3.1 谁能做什么

| 角色 | 租户公用镜像 | 项目自用镜像 | 构建 / 日志 / 扫描报告 | 选择镜像 |
| --- | --- | --- | --- | --- |
| 超级管理员 | 只读（不进入租户内容；跨租户只看构建队列与用量） | 只读 | 平台构建队列、取消任何构建 | — |
| 租户管理员 | 创建、修改、发布、弃用、删除；设置可用项目 | 审批发布；可停用 | 全部；豁免扫描阻断（必须填写原因） | 设置租户默认镜像 |
| 项目管理员 | 只读 | 创建、修改、提交发布（默认需要租户管理员审批，见第 37 项） | 本项目镜像 | 设置项目默认镜像、是否允许成员选择 |
| 项目成员 | 看到本项目可选的镜像（名称、描述、修订、包清单摘要） | 同左 | 不可见 | 项目允许时，创建实例或 `:upgrade` 时选择 |

授权封装在 `authz`（`custom_image.manage`、`custom_image.approve`、`custom_image.read`、`custom_image.select`），不在 handler 中手写。

### 3.2 成员如何使用

解析顺序：创建实例请求中的 `custom_image_id`（项目允许成员选择时）→ 项目默认镜像 → 租户默认镜像 → 平台标准镜像（不使用自定义镜像）。实例规格只管资源与沙箱等级，不绑定镜像（避免"规格 × 镜像"组合爆炸）；有"GPU 规格配 CUDA 镜像"这类需求时再在规格上增加可用镜像列表。

- 可选范围：租户公用镜像（`allowed_project_ids` 为空或包含该项目）+ 本项目的项目自用镜像；状态为已发布且未弃用。
- 已有实例换镜像：`:upgrade` 增加可选字段 `custom_image_id`（`null` 表示换回标准镜像），与 `runtime_version_id` 一样记为待生效，在下次启动或重启时生效；持久卷不变。
- 镜像被弃用：已有实例继续使用；不能再被新选择。镜像删除：仍有实例引用时返回 `409 IMAGE_IN_USE`（`details.instances` 为数量）。

### 3.3 跟随 Runtime 升级

- 基础按 digest 固定：每次构建记录 `runtime_version_id` 与 `base_image_ref`（即该版本的 `image_ref`），构建只从该 digest 开始。
- **Runtime 版本发布时**（`:publish`）：为所有 `auto_rebuild=true` 的已发布修订排队构建该版本（`trigger=runtime_published`），平台按构建机容量限速、租户间轮转。超级管理员通常在发布与设为默认之间留出时间，构建在设为默认前完成。
- **新建实例**：取租户默认 Runtime 版本对应的构建；还没有可用构建时，取最新一个仍为 published、且有可用构建的 Runtime 版本；都没有时返回 `409 IMAGE_NOT_READY`（`details.build_status`）。
- **升级与发布计划**：`ApplyPendingRuntime` 改为同时解析"自定义镜像 × 待生效 Runtime 版本"的构建；没有可用构建时保留当前版本与镜像、待生效标记不清除，并触发构建；发布计划把这类实例记为 `waiting_image`（新状态，不计入失败率），构建完成后继续。构建失败时通知租户管理员。
- **Runtime 被拉黑**（§9.5 强制升级）：先尝试为推荐版本构建；构建失败或 24 小时内未就绪时，实例在下次空闲时改用推荐版本的**标准镜像**，并发出实例警告 `custom_image_unavailable` 与所有者通知（见第 41 项）。
- 修订变更：新修订在租户默认 Runtime 版本上构建、扫描、验证通过后才能发布；发布后对实例的生效方式与 Runtime 升级相同（默认 on-next-start，可选 when-idle）。

## 四、构建服务

### 4.1 方案比较

| 方案 | 做法 | 优点 | 缺点 |
| --- | --- | --- | --- |
| A 平台常驻 BuildKit | Compose / Helm 部署一个 rootless `buildkitd`，控制面经 gRPC 提交构建 | 部署简单，本地缓存快 | 多租户共用一个守护进程与缓存（缓存污染、构建之间无隔离）；构建容器持有推送凭据；出站只能按整个守护进程限制；不能用 gVisor / Kata |
| B 构建机上的一次性构建任务（推荐） | 超级管理员登记"构建机"（Docker 机器由 Node Agent、K8s 集群由 Operator / 模式 B 管理），每次构建在其上起一个新的容器 / Pod，结束即销毁 | 复用实例的网络隔离、出站代理、防火墙、隧道与沙箱等级；每次构建状态独立；不可信步骤不接触任何凭据 | 需要在 Node Agent / Operator 增加构建指令；构建机要单独准备 |
| C 在租户自己的机器上构建 | 构建任务调度到租户的执行目标 | 不占平台资源 | SSH / 沙箱目标无法构建；推送凭据要下发到租户机器；PRD 要求 Docker / SSH 目标的构建仍在平台侧 |

推荐 B。K8s 的 Job 方式（kaniko 已停止维护，用 rootless BuildKit 的 daemonless 模式）是 B 在 K8s 构建机上的实现，不是另一套服务。

### 4.2 构建机

- 构建机是登记在保留系统租户（D-072 的 `platform-pool` 同一机制，或新的系统租户 `platform-build`）名下、`execution_targets.role='builder'` 的 Docker 或 K8s 目标，不运行实例，也不加入资源池。
- 多租户部署要求构建机支持 gVisor 或 Kata，构建容器以其运行（第 39 项）；只支持 L1 的构建机只能在 `single_tenant_mode` 下使用。单租户部署（含 Compose 单机）允许超级管理员把一台租户机器同时标记为构建机（`build_enabled`），因为同一主机不能运行两套 Node Agent（`ops-deploy-compose.md`）。
- 架构：构建在与目标架构相同的构建机上进行，不用 QEMU 模拟（不可信步骤在模拟下慢且难以限制）。默认只构建 `linux/amd64`；有 arm64 构建机时同时构建并合成 index。调度器对使用自定义镜像的实例按节点 `arch` 过滤（`nodes.arch` 已有）。

### 4.3 一次构建的四个步骤

每次构建在构建机上依次运行四个容器（K8s 上是一个 Pod 的三个 init 容器 + 一个主容器），只共享一个工作目录卷：

| 步骤 | 镜像 | 受信 | 网络 | 做什么 |
| --- | --- | --- | --- | --- |
| prepare | `opengent/builder`（新组件 `server/cmd/og-build`） | 是 | 只到平台仓库 | 以只读拉取令牌把 Runtime 镜像下载为 OCI layout；按规范生成构建上下文（Dockerfile、`files/`、profile.d 脚本） |
| build | `moby/buildkit:rootless`（digest 固定） | **否** | 每次构建一个独立网络，只能到出站代理 | `buildctl-daemonless.sh build --frontend dockerfile.v0`（内置前端，不从 Docker Hub 拉取 `docker/dockerfile`），`--opt context:base=oci-layout://…`，`--output type=oci,dest=/work/out/image.tar`，`--progress plain`；`--oci-worker-no-process-sandbox`（构建容器本身是隔离边界）；不持有任何凭据 |
| scan | `aquasec/trivy`（digest 固定） | 是 | 只到 Trivy 漏洞库镜像源（或平台内 Trivy server） | `trivy image --input /work/out/image.tar --format json`，另输出 CycloneDX SBOM |
| publish | `opengent/builder` | 是 | 只到平台仓库 | 执行 2.3 的检查与规范化，按扫描策略判定；通过后以本次构建专用的推送令牌（只能推送该租户的该镜像仓库，有效期 = 构建超时）推送镜像与 SBOM（OCI referrer），把 digest、层大小、扫描摘要写入结果文件 |

Node Agent / Operator 收集结果文件与每步退出码，经隧道上报控制面；控制面只信任受信步骤的输出。构建容器能伪造的只有它自己的产物内容，而产物会被 publish 重新检查。

### 4.4 隔离与出站

- 构建容器：非特权、rootless BuildKit 所需的 seccomp / AppArmor 放宽只用于该容器（PR 3 先在测试机上确认 gVisor 与 Kata 下的最小配置），`drop ALL` 之外只保留 rootless 所需能力；不挂载 Docker 套接字、不挂载主机路径；不注入任何平台密钥或租户密钥（第 44 项）。
- 出站：构建网络与实例一样只能连到出站代理（Docker 由 nftables + 每构建路由网络，K8s 由 NetworkPolicy），DNS 指向代理。策略 = 启用的预设（包管理器、Debian 源、Git 托管）+ 租户级规则（项目自用镜像再加该项目的规则），拒绝优先；私有地址段默认拒绝，云元数据地址不可放行。策略以 `instance_id=<build id>` 写入代理的策略文件（代理按来源地址识别）。被拦截的连接写入 `egress_blocks`（`build_id` 维度），构建日志中给出"某域名被出站规则拦截"的提示。
- 平台内部服务（控制面、Gateway、PostgreSQL、对象存储、仓库）对 build 步骤一律不可达；K8s 上同一 Pod 的网络是共享的，prepare / publish 需要的仓库地址对 build 也可达，但仓库拒绝匿名访问，build 拿不到令牌。

### 4.5 限额（平台设置，租户不能提高）

| 项 | 默认 |
| --- | --- |
| CPU / 内存 | 2 vCPU / 4 GiB（构建容器）；prepare / scan / publish 各 1 vCPU / 1 GiB |
| 时长 | 构建步骤 30 分钟，整次构建 45 分钟；超时即终止并标记 `failed`（`BUILD_TIMEOUT`） |
| 临时磁盘 | 20 GiB（工作卷 + BuildKit 状态） |
| 产物 | 新增层合计（压缩后）≤ 4 GiB |
| 并发 | 每租户 1 个进行中构建（排队），平台并发 = 构建机容量 |
| 日志 | 每次构建 10 MiB，超出截断并标记 |

### 4.6 构建日志

- 构建与扫描步骤的标准输出由 Node Agent / Operator 按 64 KiB 分块经隧道上报，控制面写入 `custom_image_build_logs`（PostgreSQL，按 `seq` 递增）并 `NOTIFY`，Admin Web 经 `GET …/logs?follow=true`（SSE，按 `seq` 续传，与 D-026 相同）实时查看，结束后可下载全文。
- 日志属于租户数据（构建命令输出，不是会话内容，不受 §13.2 "不保存会话正文"的约束），只对能管理该镜像的角色可见；保留 30 天（平台设置），到期由清扫任务删除。
- Node Agent 侧对日志做与密钥相同的掩码（平台签发的令牌不应出现在 build 步骤，prepare / publish 的输出由我们控制，不打印令牌）。

### 4.7 缓存

v1 不做跨构建的层缓存：Runtime 版本变化时基础 digest 改变，所有 `RUN` 层都要重算，缓存只对"同一 Runtime 上改规范"有用。基础镜像由 prepare 从平台仓库拉取（同机房，速度可接受）；构建机本地按 digest 缓存 OCI layout（只读、平台内容，跨租户共享无风险）。后续若需要，按"租户 × 镜像"隔离的 BuildKit 本地缓存目录导出到平台仓库（由 publish 推送、prepare 拉取），绝不跨租户共享。

### 4.8 编排

- 控制面 River 任务 `image_build`：排队 → 选择构建机（同架构、有容量、满足沙箱等级）→ 经 `NodeControlService` 下发 `RunImageBuild`（Docker）或由 Operator / 模式 B 控制面创建构建 Pod（K8s）→ 轮询状态 → 收集结果 → 写库。与实例操作相同：幂等（以 build ID 命名容器 / Pod）、可取消（`:cancel` 终止并清理）、构建机失联时超时失败并清理。
- 构建状态：`queued → preparing → building → scanning → publishing → verifying → succeeded`；终态 `failed`、`rejected`（检查或扫描策略不通过）、`cancelled`、`pruned`（产物已回收）。

## 五、镜像仓库

### 5.1 存放位置

- **内置仓库（推荐，默认）**：CNCF Distribution（`registry` v3，digest 固定），开启 token 鉴权，控制面作为 token 签发方。Compose 复用并改造现有 `registry` 服务；Helm 增加可选的 `registry.enabled`（S3 存储后端，复用平台对象存储配置）。仓库经 Gateway 对外提供（`registry.{domain}` 或平台域名下 `/v2/`，复用 Gateway 的 TLS），节点、集群与沙箱平台都用这个地址拉取。
- **外部仓库**（Harbor / ACR 等）：只支持静态推送 / 拉取凭据，所有租户共用拉取凭据，不能做到按租户隔离。只在 `single_tenant_mode` 下开放，或多租户部署由超级管理员显式确认风险后开放（第 40 项）。租户自带仓库不在本方案范围。
- 命名：`<registry>/<namespace>/t-<租户 ULID 小写>/<镜像 key>@sha256:…`；SBOM 作为 OCI referrer 存同一仓库。实例只用 digest，不用标签；仓库中的标签（`<修订>-<Runtime 版本>-<架构>`）只为排查。

### 5.2 鉴权与按目标类型的拉取凭据

控制面实现 Docker Registry v2 token 接口（`GET /registry/token`，写入 `openapi.yaml`，标签 `registry`）：签发 JWT，`access` 只含 `repository:<namespace>/t-<租户>/*:pull`（拉取）或单个仓库的 `push,pull`（构建推送）。基础 Runtime 镜像所在仓库对已认证主体只读。

| 目标 | 凭据形式 | 下发方式 |
| --- | --- | --- |
| Docker | 每次拉取一个短期 bearer token（10 分钟） | Ensure 请求中带上，Node Agent 填入 `ImagePullOptions.RegistryAuth`（`registrytoken`），不落盘 |
| SSH | 同上 | Node Agent `pullRootfs` 使用 `authn.FromConfig{RegistryToken}` 代替 `DefaultKeychain` |
| K8s / K3s | 每个实例命名空间（`og-<租户>-<项目>`，天然按租户隔离）一个 `kubernetes.io/dockerconfigjson` Secret `og-registry`：用户名为机器人身份、密码为控制面签发的长期凭据（只存哈希），token 接口用它换取该租户的拉取 JWT | Operator / 模式 B 调和时写入并按 30 天轮换；Pod 设置 `imagePullSecrets` |
| OpenSandbox | 同 K8s 的机器人凭据（按"目标 × 租户"） | 创建请求的 `image.auth`（M7-8 已核对并实现） |
| E2B / CubeSandbox | 同上 | 模板构建请求的私有仓库凭据（E2B `fromImageRegistry`；CubeSandbox `registryUsername` / `registryPassword`，M7-8 已核对并实现），平台仓库必须能被沙箱平台访问 |
| Vercel | 同上，只在控制面使用 | 控制面拉取后推送到租户 VCR（M7-8） |
| Daytona | 同上 | 登记为组织的镜像仓库（URL 为租户仓库前缀），轮换后更新（M7-8） |

机器人凭据按"执行目标 × 租户"签发，记在新表 `registry_robot_credentials`（租户表，RLS），目标删除或租户停用时吊销。未认证请求一律拒绝，跨租户 token 访问返回 `denied`（集成测试覆盖）。

### 5.3 配额、计量与回收

- **存储口径**：只计新增层（基础层归平台）。每次构建记录层列表与压缩大小，租户占用 = 其保留构建引用的新增层按 digest 去重后的总和，在推送前预估、推送后确认；超出 `image_storage_gib` 时 publish 前拒绝（`QUOTA_EXCEEDED`，`details.limit`）。
- **保留**：以下构建保留——任一实例当前或待生效引用的；已发布修订在仍为 published / deprecated 的 Runtime 版本上的最新可用构建；每个镜像最近 3 次成功构建。其余构建在不再被引用 7 天后标记 `pruned`，由回收任务经仓库 API 删除 manifest；仓库的 blob 回收由仓库自身完成（Distribution 定期以只读模式执行 `garbage-collect`，Harbor 用其自带的 GC 计划，写入运维文档）。
- 归档实例不固定构建：恢复时按当前已发布修订与 Runtime 重新解析。
- 节点侧：Node Agent 增加对带 OpenGent 标签、且没有容器使用的镜像的 LRU 清理；SSH 目标的展平 rootfs 改为引用计数（单元引用的 digest），未引用超过 24 小时才删除，仍保持"绝不删除被单元引用的 rootfs"；E2B 模板随构建回收删除。

## 六、安全

### 6.1 漏洞扫描

- 扫描器：Trivy（Apache-2.0），在构建流水线的 scan 步骤运行；漏洞库来自可配置的镜像源（默认官方 `ghcr.io/aquasecurity/trivy-db`，内网 / 离线部署镜像到内置仓库，离线包附带一份库并在库过期 7 天后在界面提示）。
- 报告区分**基础层**与**新增层**的漏洞：基础层漏洞属于平台（Runtime 版本发布时处理），只展示不阻断；新增层按租户策略判定。
- 策略（默认，见第 43 项）：新增层中存在**有修复版本的 CRITICAL** 漏洞时阻断（构建 `rejected`，`scan_status=blocked`）；租户管理员可以对该构建豁免（必须填写原因，写审计，豁免只对该构建有效）；扫描失败或漏洞库不可用时阻断（`scan_status=failed`），可重新扫描。超级管理员可以设置平台下限（例如禁止豁免）。
- 已发布的构建每日用新漏洞库重扫（只读产物，不重建），新出现的阻断级漏洞只通知租户管理员，不自动下线。

### 6.2 来源与签名

- 实例与构建机只使用控制面记录的 digest；成员与管理员都不能填写任意镜像引用，所以"镜像来自平台构建"由数据库记录与 digest 固定保证。
- BuildKit 的 SLSA provenance 与 SBOM 作为 OCI referrer 推送，供审计与下载。
- 镜像签名（cosign + 平台密钥、节点侧校验）不在 v1：节点只从平台仓库按 digest 拉取，签名带来的额外保证有限；需要对接外部仓库或合规要求时再做。

### 6.3 验证

- **结构检查与冒烟**（必做，publish 步骤，2.3）：不通过即 `rejected`，报告列出违反的条目。
- **在线自检**（复用 D-070）：把 `RuntimeVerificationService` 泛化为"镜像验证"：用构建产物建一个正常受配额约束的实例，经 og-init `selfcheck` 检查，再清理。验证用的项目、所有者与规格由租户管理员在镜像设置中指定（所有者必须是该项目可以创建实例的活跃成员，例如管理员本人）；项目自用镜像默认用该项目与提交人。默认对每个修订在租户默认 Runtime 上的首个构建执行一次，自动重建的构建只做结构检查（第 42 项）。清理遵循 D-068（OpenSandbox 返回 `DATA_CLEANUP_REQUIRED` 时保留数据并提示人工确认）。

### 6.4 威胁与对策（补充 PRD §13.1）

| 威胁 | 对策 |
| --- | --- |
| 构建中的恶意命令逃逸到构建机，影响其他租户的构建 | 构建机专用、不运行实例；多租户部署要求 gVisor / Kata；每次构建一个新容器 / Pod，结束销毁；不可信步骤不持有任何凭据 |
| 构建经网络访问平台内部或云元数据 | 构建网络只到出站代理，按租户出站规则；私有地址段默认拒绝，元数据地址不可放行 |
| 镜像破坏 og-init / Runtime Agent / T3，或篡改用户与入口 | 2.3 受信检查：基础层前缀、配置、受保护路径、用户条目、`ld.so.preload`；setuid 与文件能力去除 |
| 镜像作者（项目管理员）借镜像在成员实例中以 root 执行代码 | 信任等级等同 Agent 插件作者：项目自用镜像发布需租户管理员审批（默认），全部操作写审计，成员可见镜像来源与修订 |
| 租户 A 拉取租户 B 的镜像 | 内置仓库按租户签发 token；K8s 机器人凭据按命名空间（租户 × 项目）；跨租户访问集成测试 |
| 推送凭据泄露 | 推送令牌只在 publish 步骤、只对单个仓库、有效期 = 构建超时 |
| 镜像中夹带密钥 | `files` 疑似密钥检测；不支持构建期密钥（第 44 项）；日志掩码 |

## 七、数据模型

全部租户表带 `tenant_id`，项目作用域表同时带 `project_id`，FORCE RLS，策略与 `(tenant_id, …)` 索引同迁移创建。ID 前缀登记到 `internal/pkg/ids`：`cim_`（自定义镜像）、`cib_`（构建）、`rrc_`（仓库机器人凭据）。

| 表 / 列 | 主要字段 |
| --- | --- |
| `custom_images` | `id`、`tenant_id`、`project_id`（空 = 租户公用）、`key`（`UNIQUE (tenant_id, key)`）、`name`、`description`、`status`（`active` / `deprecated`）、`published_revision`、`auto_rebuild`、`allowed_project_ids text[]`、`verification jsonb`（验证项目、所有者、规格）、`created_by`、时间戳 |
| `custom_image_revisions` | `tenant_id`、`project_id`、`custom_image_id`、`revision`（PK 与镜像组合）、`spec jsonb`、`spec_hash`、`dockerfile text`、`approval_status`（`not_required` / `pending` / `approved` / `rejected`）、`reviewed_by`、`reviewed_at`（批准或驳回的审批人与时间）、`reject_reason`、`created_by`、时间戳 |
| `custom_image_builds` | `id`、`tenant_id`、`project_id`、`custom_image_id`、`revision`、`runtime_version_id`、`base_image_ref`、`platform`、`trigger`（`manual` / `revision` / `runtime_published` / `runtime_blocked` / `rescan`）、`status`、`error_code`、`error`（固定文案，不含日志）、`image_ref`、`layers jsonb`、`added_bytes`、`scan_status`、`scan_summary jsonb`、`scan_db_version`、`scan_waiver jsonb`（人、原因、时间）、`verification_status`、`verification_id`、`stripped_files jsonb`、`builder_target_id`、`builder_node_id`、`log_bytes`、`log_truncated`、`started_at`、`finished_at`、`created_by`；部分唯一索引：同一（镜像、修订、Runtime、架构）最多一个进行中构建 |
| `custom_image_build_logs` | `tenant_id`、`build_id`、`seq`、`chunk bytea`（≤ 64 KiB）、`created_at`；PK `(build_id, seq)` |
| `registry_robot_credentials` | `id`、`tenant_id`、`target_id`、`username`、`secret_hash`、`expires_at`、`revoked_at` |
| `agent_instances` 新列 | `custom_image_id`（FK，默认 NO ACTION 而不是 RESTRICT：仍被引用的镜像不能删除，但删除租户 / 项目时的级联不受顺序影响）、`custom_image_build_id`、`pending_image jsonb`（`{"custom_image_id": "cim_…" 或 null}`，非空表示有待生效的镜像变更） |
| `projects` 新列 | `default_custom_image_id`、`member_image_choice boolean default true` |
| 租户设置 | `default_custom_image_id`；`image_policy jsonb`（扫描阈值、项目镜像是否需审批） |
| `platform_settings` | `image_build jsonb`（开关、限额、扫描下限、日志保留） |
| `execution_targets` | `role text CHECK (role IN ('instances', 'builder')) default 'instances'`、`build_enabled boolean`（单租户模式） |
| 配额（套餐 / 租户覆盖，租户级） | `custom_images`（默认 10）、`image_storage_gib`（20）、`image_build_minutes`（每月 600），写入默认套餐；项目级只限制 `custom_images`（CI6 随项目配额界面实现，CI1 只做租户级检查） |
| 用量 | `usage_events.kind` 增加 `image_build`、`image_storage`；`usage_records.metric` 增加 `image_build_seconds`、`image_build_vcpu_seconds`、`image_storage_gib_hours`（维度：租户、项目、镜像、构建机） |

sqlc 查询凡涉及上述租户表都带 `tenant_id = $1`；构建机侧的上报按构建所属租户逐个处理（与资源池节点相同）。

## 八、接口（`openapi.yaml`，租户内资源用 `X-OpenGent-Tenant`）

| 接口 | operationId | 说明 |
| --- | --- | --- |
| `GET/POST /custom-images` | `listCustomImages` / `createCustomImage` | 列表支持 `project_id`、`scope`、`status` 筛选；创建时带首个修订的规范 |
| `GET/PATCH/DELETE /custom-images/{custom_image}` | `getCustomImage` / `updateCustomImage` / `deleteCustomImage` | PATCH 改名称、描述、可用项目、自动重建、验证设置；删除被引用时 409 `IMAGE_IN_USE` |
| `POST /custom-images:render` | `renderCustomImageSpec` | 校验规范并返回渲染后的 Dockerfile 与校验错误（不保存） |
| `GET/POST /custom-images/{custom_image}/revisions` | `listCustomImageRevisions` / `createCustomImageRevision` | 新修订自动在租户默认 Runtime 上排队构建 |
| `POST /custom-images/{custom_image}/revisions/{revision}:approve` / `:reject` | `approveCustomImageRevision` / `rejectCustomImageRevision` | 租户管理员审批项目自用镜像 |
| `POST /custom-images/{custom_image}:publish` | `publishCustomImage` | 发布指定修订（要求可用构建与验证通过）；body 可选生效策略 |
| `POST /custom-images/{custom_image}:deprecate` | `deprecateCustomImage` | 停止新选择 |
| `POST /custom-images/{custom_image}:build` | `buildCustomImage` | 手动构建（修订、Runtime 版本可选），返回 `202` + 构建；构建服务未开启时 503 `BUILD_SERVICE_UNAVAILABLE` |
| `GET /custom-images/{custom_image}/builds`、`GET /custom-image-builds/{build}` | `listCustomImageBuilds` / `getCustomImageBuild` | 构建详情含步骤、扫描摘要、去除的 setuid 文件、验证结果 |
| `POST /custom-image-builds/{build}:cancel` | `cancelCustomImageBuild` | |
| `GET /custom-image-builds/{build}/logs` | `getCustomImageBuildLogs` | `text/plain`；`follow=true` 时为 SSE，`after_seq` 续传 |
| `GET /custom-image-builds/{build}/scan` | `getCustomImageBuildScan` | 漏洞明细（包、版本、CVE、严重级别、修复版本、所在层：基础 / 新增） |
| `POST /custom-image-builds/{build}:waive-scan` / `:rescan` | `waiveCustomImageBuildScan` / `rescanCustomImageBuild` | 豁免必须带 `reason` |
| `GET /projects/{project}/images` | `listProjectImages` | 成员可见：本项目可选镜像与默认镜像 |
| 已有接口扩展 | `createInstance`、`upgradeInstance`、`getInstance`、`updateProject`、租户设置、配额、用量 | `custom_image_id`；实例响应增加 `image: {custom_image_id, name, revision, build_id}` 与待生效变更 |
| `GET/PUT /platform/image-build-settings`、`GET /platform/image-builds` | `getImageBuildSettings` / `updateImageBuildSettings` / `listPlatformImageBuilds` | 超级管理员：开关、限额、扫描下限、跨租户构建队列（只含元数据） |
| `GET /registry/token` | `issueRegistryToken` | Docker Registry v2 token 协议，供仓库与节点使用（标签 `registry`） |

新错误码（`internal/pkg/errs`，中英文文案）：`IMAGE_NOT_READY`、`IMAGE_SPEC_INVALID`、`IMAGE_IN_USE`、`IMAGE_SCAN_BLOCKED`、`IMAGE_APPROVAL_REQUIRED`、`BUILD_SERVICE_UNAVAILABLE`、`BUILD_TIMEOUT`；配额超限沿用 `QUOTA_EXCEEDED`。所有写操作与日志、扫描报告的读取写审计（`custom_image.create/update/delete/publish/deprecate/approve/reject`、`custom_image_build.start/cancel/waive_scan/rescan`、`custom_image_build_log.read`）。三种 SDK 随 `make gen` 更新。

## 九、界面与客户端

- **Admin Web 租户区**："配置"分组新增"自定义镜像"：列表（名称、范围、已发布修订、各 Runtime 版本上的构建状态、新增大小、使用实例数）；详情页标签——规范（表单编辑 apt / npm / pip / env / 文件 / 命令，右侧只读 Dockerfile 预览与校验错误）、构建（列表、实时日志、步骤耗时）、漏洞（按严重级别筛选，区分基础 / 新增层，豁免对话框要求原因）、使用中的实例、设置（可用项目、自动重建、验证设置）；审批待办（项目自用镜像）。租户设置中选择默认镜像；配额页增加三项配额；用量页增加构建分钟与镜像存储。
- **项目详情**：新增"镜像"标签：项目自用镜像（项目管理员管理，提交审批）、项目默认镜像、是否允许成员选择。
- **平台区**：系统设置中的"镜像构建"：开关、仓库模式、限额、扫描下限、漏洞库状态；构建机在机器列表中以"构建机"角色接入；跨租户构建队列。
- 列表三态、`StatusBadge` 映射（构建状态、扫描状态）、文案 i18n 中英齐全，遵循 AGENTS.md §4。
- **成员客户端（t3code，`packages/opengent-*`）**：创建实例对话框在项目允许且可选镜像多于一个时显示镜像选择（默认选中项目默认）；实例详情显示镜像名称与修订、"有待生效的镜像变更"提示，以及换镜像入口（调用 `:upgrade`）。错误 `IMAGE_NOT_READY` 显示"镜像正在为新 Runtime 构建"。改动在 t3code 仓库提交，主仓库更新子模块指针。

## 十、各执行目标的支持

| 目标 | 运行自定义镜像 | 拉取凭据 | 作为构建机 | 说明 |
| --- | --- | --- | --- | --- |
| Docker | 支持（v1） | 每次拉取的短期 token | 支持（v1，推荐 gVisor / Kata） | Node Agent 增加 `RunImageBuild` 与镜像 LRU 清理 |
| K8s / K3s（模式 A / B） | 支持（v1） | 命名空间内 `og-registry` Secret | 支持（CI7a） | 构建 Pod 在 `opengent-builds` 命名空间，NetworkPolicy 只放行出站代理（仓库经代理访问），可选 RuntimeClass `gvisor` / `kata` |
| SSH | 支持（v1） | 每次拉取的短期 token | 不支持 | 每个构建按 digest 展平为一个只读 rootfs（每个约 1–2 GB），需要 rootfs 引用计数回收；setuid 本来就去掉 |
| OpenSandbox | 支持（M7-8，`image.auth`） | 机器人凭据 | 不支持 | 沙箱平台必须能访问平台仓库 |
| E2B（自托管 / 云） | 支持（M7-8，`fromImageRegistry`） | 机器人凭据 | 不支持 | 每个"构建 × 规格"一个模板，模板数会增加，随构建回收删除（仍被沙箱使用时保留）；E2B 云要求仓库可从公网访问 |
| CubeSandbox | 支持（M7-8，`registryUsername` / `registryPassword`，v0.7.3 起） | 机器人凭据 | 不支持 | 同 E2B |
| Vercel / Daytona | 支持（M7-8） | 机器人凭据（Vercel 只在控制面） | 不支持 | 见 plan-m7-sandbox-drivers.md"M7-8 实施记录" |
| 平台资源池 | 同所在目标类型 | 同上 | 不作为构建机 | 强制 gVisor 不变 |

`Capabilities.CustomImage` 改为"能以平台签发的凭据拉取平台仓库中的租户镜像"，调度器与机器列表对使用自定义镜像的实例过滤不支持的目标（沙箱目标按驱动声明与 linux/amd64，M7-8）；实例创建时没有可用目标返回现有的无可用目标错误，`details.reason=custom_image_unsupported`。

## 十一、PR 拆分与验收

| PR | 范围 | 测试与验收 |
| --- | --- | --- |
| CI1 数据模型与规范 | 决策 D-081（构建方案、仓库、规范形式）；迁移（第七节全部表与列、RLS）、ids、`domain` 中的规范校验与 Dockerfile 渲染、配额字段；`openapi.yaml` 的镜像 / 修订 / 构建只读 / 渲染接口与 `make gen`；service、handler、authz、审计；开关 `image_build.enabled`（默认关闭，`:build` 返回 503） | 规范校验与渲染表驱动测试（每条规则的正反例、确定性输出）；每个接口覆盖成功、无权限（403）、跨租户（404）；RLS 跨租户读写被拒的集成测试；审批状态机单元测试 |
| CI2 仓库与拉取凭据 | Compose 仓库改为 Distribution + token 鉴权并经 Gateway 发布；Helm 可选内置仓库；控制面 token 接口与机器人凭据；Docker / SSH / K8s 拉取凭据下发；`Capabilities.CustomImage` 语义与调度过滤 | 集成测试：匿名拉取被拒、租户 A 的 token 拉不到租户 B、推送令牌只能推送单个仓库、过期令牌被拒；Docker 与 SSH Provider 一致性测试用私有仓库镜像通过；K8s 渲染 golden 文件含 `imagePullSecrets` |
| CI3 构建流水线（Docker 构建机） | `server/cmd/og-build`（prepare / publish、2.3 检查与规范化）、`opengent/builder` 镜像；Node Agent `RunImageBuild`（四步容器、每构建网络与出站策略、限额、取消、日志分块上报）；构建机角色；River 编排、清扫与超时；日志表与 SSE；构建用量事件 | Linux Docker 集成测试：apt + npm + 文件的规范构建成功并推送；负向：改写 `/opt/opengent/runtime/og-init`、删除 `/usr/local/bin/t3`、改 `ENTRYPOINT` / 用户条目、写 `/etc/ld.so.preload` 均 `rejected`；setuid 被去除并列出；白名单外域名在 `run` 中失败且出现拦截记录；超时与取消清理干净；构建容器内看不到任何令牌 |
| CI4 扫描、验证、发布与回收 | Trivy 步骤与策略、豁免、重扫；镜像验证（泛化 D-070）；修订发布；存储计量与配额；保留与回收任务；仓库 GC 运维说明 | 策略单元测试（阻断 / 豁免 / 扫描失败 / 平台下限）；含已知 CRITICAL 包的规范被阻断、豁免后可发布；验证实例创建、自检、清理；超出存储配额在推送前拒绝；未引用构建 7 天后回收、被引用构建不回收 |
| CI5 实例接入与 Runtime 升级 | 创建实例的解析顺序、项目 / 租户默认与成员选择；`ApplyPendingRuntime` 解析构建、`pending_image`、`:upgrade` 换镜像；Runtime 发布触发重建、发布计划 `waiting_image`、拉黑回退标准镜像；架构过滤；Node Agent 镜像 LRU 与 SSH rootfs 引用计数回收 | 表驱动测试覆盖解析顺序与全部回退分支；发布计划在构建未就绪时等待、就绪后继续；拉黑场景回退并发出警告；升级后持久卷数据保持（Docker 集成测试） |
| CI6 Admin Web 与成员客户端 | 第九节全部页面、i18n、Playwright（创建镜像 → 构建日志 → 扫描 → 发布 → 设为项目默认）；t3code 镜像选择与实例详情（t3code PR + 子模块更新） | 组件测试与 Playwright；`make gen` 无 diff；成员客户端在真实 Runtime 上创建带自定义镜像的实例 |
| CI7 K8s 构建机、沙箱目标与真实验收 | K8s 构建 Pod（模式 A / B）；OpenSandbox / E2B / CubeSandbox 私有仓库拉取核对与开放；测试机端到端验收；把有效内容沉淀到 `runtime/`（`arch-platform.md` 新增一节、`ops-deploy-*`、`guide-admin-tenant.md`），本方案删除 | 测试机：租户管理员建镜像（`postgresql-client`、`pnpm`），10 分钟内构建完成，成员实例终端 `psql --version`、`pnpm --version` 可用；新 Runtime 发布后自动重建，实例下次启动换到新构建且数据保持；K8s 与 Docker 构建机各一次；gVisor 构建机上构建通过 |

进度：

| PR | 状态 | 说明 |
| --- | --- | --- |
| CI1 | 已完成（2026-10-23） | 迁移 `20261023150000_custom_images`（第七节全部表与列，五张租户表 FORCE RLS，构建日志撤销 UPDATE）、ids `cim_` / `cib_` / `rrc_`、`domain/custom_image.go`（规范 v1 校验与渲染、审批状态机、租户镜像策略、平台构建设置）、配额字段、接口 `listCustomImages` / `createCustomImage` / `getCustomImage` / `updateCustomImage` / `deleteCustomImage` / `renderCustomImageSpec` / `listCustomImageRevisions` / `createCustomImageRevision` / `getCustomImageRevision` / `approveCustomImageRevision` / `rejectCustomImageRevision` / `buildCustomImage` / `listCustomImageBuilds` / `getCustomImageBuild`、开关 `image_build.enabled`（开启时 `:build` 只写入 queued 构建记录，执行在 CI3）。新修订自动排队构建、发布与弃用（`:publish` / `:deprecate`）、日志与扫描接口留到 CI3 / CI4 |
| CI2 | 已完成（2026-10-23） | 部署：Compose 新增 profile `images` 的 `image-registry`（Distribution v3，digest 固定，token 鉴权，不发布端口，经 Gateway `/v2/` 转发；与本机 Runtime 镜像用的匿名 `registry` 分开，因为 token 鉴权对整个仓库生效）；Helm `registry.enabled`（S3 复用对象存储或 PVC，令牌签名 Secret 由 Chart 生成并沿用）。控制面：`internal/registry`（ES256 / RS256 令牌，头部 x5c 为独立的自签名证书，与平台 CA 无关）、`GET /registry/token`（`issueRegistryToken`，机器人 Basic 认证，只授予本租户仓库与 `<namespace>/platform/` 的 pull，push / delete / 目录 / 其他租户一律省略；租户停用后拒绝）、`IssuePushToken`（单仓库 push，只供 CI3 / CI4 内部调用）。拉取凭据：`EnsureRequest.RegistryAuth` → 隧道 `EnsureInstance.registry_auth`；Docker 以 `registrytoken` 填 `ImagePullOptions.RegistryAuth`，SSH 以 `authn.FromConfig{RegistryToken}` 代替 DefaultKeychain（单仓库、10 分钟）；K8s 由 Operator / 模式 B 写命名空间 `og-registry` Secret，AgentInstance 只带 `imagePullSecret` 名称（凭据不写入 CR）；机器人凭据按"目标 × 租户"签发，`registry_robot_credentials` 存哈希与 Secret Box 密文（purpose 绑定租户、目标、凭据 ID），60 天有效、剩余 30 天时签发新凭据（旧凭据不吊销、保留到自身过期，因为同一租户在该目标上的其他命名空间只在下次 Ensure 时更新 Secret；签发按（租户、目标）advisory lock 串行化）。`Capabilities.CustomImage`：节点型 true、沙箱 false；调度器对带 `custom_image_id` 的实例过滤沙箱目标。迁移 `20261023170000`：机器人密文列与按过期时间的索引、构建 `unreferenced_since`。存储：`TenantImageStorageBytes` + `CheckImageStorageQuota`（按成功构建的 `added_bytes` 求和；按层 digest 去重留 TODO 到 CI4，需要 publish 写入 layers）。回收骨架：River 周期任务 `image_gc`（只在 `image_build.enabled` 且仓库启用时注入），按 5.3 的保留规则维护 `unreferenced_since`，满 7 天先标 `pruned` 再经仓库 API 删除 manifest |
| CI3 | 已完成（2026-10-23） | 迁移 `20261023180000`：构建状态增加 `built`（产物已推送到 staging 标签、按 digest 记录，扫描与验证后才是 succeeded），`deadline_at` / `cancel_requested_at` / `last_report_at` / `build_seconds` / `image_repository`。构建机：`PATCH /targets/{target}` 的 `role` / `build_enabled`（只限超级管理员；`builder` 只用于资源池中的 Docker 机器，调度排除）；部署配置 `image_build.require_sandboxed_builders`（默认 true：只选上报 runsc / Kata 的节点并以该运行时启动构建容器）与 `allow_tenant_builders`（默认 false）；构建服务开启需要平台仓库。编排：River 周期任务 `image_build_sweep`（15 秒，新构建排队后立即一次）按租户并发上限与 `domain.SelectBuilder` 派发（同架构、沙箱运行时、按 CPU / 内存的容量、负载最少），经隧道下发 `RunImageBuild`（规范、Dockerfile 摘要、基础镜像与拉取令牌、限额、出站规则、单仓库推送令牌）；清扫整次构建超时（`BUILD_TIMEOUT`）、取消宽限（2 分钟）、构建机失联（3 分钟无回报，`BUILDER_LOST`）与 30 天前的日志。Node Agent：prepare（同一渲染函数 + 摘要核对、按 digest 拉取基础镜像为 OCI layout 并缓存）→ 一次性 rootless BuildKit 容器（`moby/buildkit:v0.25.1-rootless` digest 固定，`--oci-worker-no-process-sandbox`，cap-drop ALL + SETUID/SETGID，seccomp / AppArmor 只对该容器放宽，每构建独立网络与固定地址，出站规则先写入代理再启动，不挂载主机路径与 Docker 套接字，不持有凭据）→ publish（基础层前缀检查 `IMAGE_BASE_MODIFIED`、新增层上限 `IMAGE_TOO_LARGE`、推送到 `staging-<构建 ID>`）；日志按行 ≤ 64 KiB 分块、令牌掩码、超限截断，经隧道上报，心跳带进行中的构建。接口：`cancelCustomImageBuild`、`getCustomImageBuildLogs`（JSON 分页 / `follow=true` SSE），`:build` 检查每月构建分钟（`QUOTA_EXCEEDED`，只计手动与修订触发）；计量 `usage_events.kind = image_build` → `image_build_seconds` / `image_build_vcpu_seconds`。运维见 `docs/runtime/ops-image-build.md`。与 4.3 的差别：prepare 与 publish 在 Node Agent 进程内执行（受信代码，令牌不进入容器），没有单独的 `og-build` 组件与镜像；2.3 只做了基础层前缀检查，其余结构检查、setuid 规范化与冒烟随扫描放在 CI4；临时磁盘上限未执行（Docker 需要 xfs pquota，`disk_gib` 只限制产物解包大小）；构建被拦截的出站连接不写 `egress_blocks`。已验证：本机 Docker（runc）真实 rootless BuildKit 构建；gVisor（2026-10-24，#263）与 Kata（2026-10-26，#333，K8s 构建机）下的 rootless BuildKit 见 CI7 行 |
| CI4 | 已完成（2026-10-23） | 迁移 `20261023190000`：构建增加 `scan_findings`（漏洞明细，最多 3000 条）、`scanned_at`、`source_build_id`（重新扫描的源构建）、`image_tag`；进行中阶段增加 `scanning`；`runtime_verifications.custom_image_build_id`（镜像验证复用 Runtime 验证，进行中唯一约束拆成 Runtime / 构建两个）。构建机（Node Agent，与 CI3 相同的受信进程内步骤 + 一次性容器）：`building` 之后的 `scanning` 阶段依次执行 2.3 的结构检查（配置、受保护路径与上级目录、用户条目、`ld.so.preload`；基础镜像索引按 digest 缓存）与规范化（重写新增层，去掉 setuid / setgid 与 `security.capability`，列入 `stripped_files`）→ 冒烟（产物 `docker load` 后以 agent、无网络、沙箱运行时运行固定检查）→ Trivy 扫描（`aquasec/trivy:0.76.1` digest 固定，无网络，漏洞库以只读卷挂载；Node Agent 按 `NextUpdate` 下载并缓存库，来源由控制面配置 `image_build.trivy_db_repository` / `trivy_java_db_repository` 下发，可指向平台仓库中的同步副本或设为空串只用本机库）→ `publishing`：存储配额（按 digest 去重，超出在推送前拒绝）与推送。控制面在 `built` 的同一事务中确认存储配额、按"租户策略叠加平台下限"判定扫描（`domain.EffectiveScanPolicy` / `EvaluateScan`；扫描失败阻断），需要在线验证时写验证记录进入 `verifying`，由 Runtime 验证的周期任务以产物建验证实例、自检、清理，结果写回构建。接口：`publishCustomImage` / `deprecateCustomImage`、`getCustomImageBuildScan`、`waiveCustomImageBuildScan`、`rescanCustomImageBuild`、`getTenantImagePolicy` / `setTenantImagePolicy`、`getImageBuildSettings` / `updateImageBuildSettings`；错误码 `IMAGE_NOT_READY` / `IMAGE_SCAN_BLOCKED` / `IMAGE_APPROVAL_REQUIRED`；验证设置增加 `instance_class`。成功的构建由清扫任务再打 `r<修订>-<Runtime 版本>-<架构>` 标签（"staging → 最终标签"，staging 标签保留）。存储计量 `image_storage` → `image_storage_gib_hours`（报表在 CI6）。回收扩展到被拒绝 / 失败但已推送的构建，共用产物（重新扫描）时只标记不删除 manifest。构建派发时，指令送达失败的构建机在本轮排除并改选其他构建机。与方案的差别：①scan 在 publish 之前且扫描的是规范化后的产物（方案表中 scan 在 build 之后、规范化在 publish）；扫描失败不在构建机上结束构建，而是推送后由控制面阻断，以便重新扫描时不必重建；②重新扫描建新的构建记录（`trigger = rescan`，复用派发、超时、日志与计量），不是在原记录上重扫；③冒烟中 og-init / runtime-agent 没有 `--version`，改为可执行检查加 `og-init selfcheck`（不改 Runtime，兼容已发布的版本）；④冒烟与 Trivy 容器为 1 vCPU / 1 GiB 与 1 vCPU / 2 GiB（Trivy 的库约 1.6 GB，1 GiB 不够）；⑤租户公用镜像没有设置验证项目时跳过在线验证（见待确认清单）；⑥扫描失败不能豁免；⑦SBOM / provenance 作为 OCI referrer 推送、已发布构建的每日自动重扫与新漏洞通知未做（留到 CI5 / CI7）；⑧发布的生效策略（on-next-start / when-idle）随实例接入在 CI5。已验证：单元测试（策略、结构检查、规范化、报告解析）、集成测试（真实 Distribution + River + fake 构建步骤与 Trivy：阻断 → 豁免 → 发布、扫描失败 → 重新扫描、验证实例创建 / 自检 / 清理、超配额推送前拒绝、7 天回收与共用产物保留）、本机真实 Trivy 对 lodash 4.17.11 产物的扫描与阻断（`OPENGENT_TEST_TRIVY=1`） |
| CI6 | 已完成（2026-10-26 成员 Web 用例在真实 Runtime 上创建带自定义镜像的实例，见 CI7 行 #338；CI6a、CI6b、CI6c 2026-10-23；成员客户端 t3code#46、#47、#51 已合并，2026-10-24 子模块更新到 92e397cef 并发布制品；剩余成员客户端在真实 Runtime 上创建带自定义镜像实例的验收） | **CI6a（Admin Web，已完成）**：租户区"配置 → 自定义镜像"（`custom_images.view`：租户管理员与项目管理员）；列表（名称、key、范围、状态、已发布 / 最新修订、待审批数；项目筛选走服务端 `project_id`，范围、状态、名称在页面筛选，筛选同步到 URL）；新建页（范围与项目、可用项目、自动重建；规范 v1 表单：apt / npm / pip / PATH 按行，env / 文件 / 命令按行编辑，zod 校验与服务端格式和上限一致；右侧经 `renderCustomImageSpec` 去抖实时预览 Dockerfile、环境变量脚本与逐项违规；`IMAGE_SPEC_INVALID` 逐项列出）；详情（规范只读 + 以最新修订为起点"保存为新修订"、修订列表与查看 Dockerfile、租户管理员批准 / 驳回（原因必填）、被驳回修订不可构建；构建列表（游标分页、进行中轮询）；构建对话框选择修订与已发布 Runtime，503 `BUILD_SERVICE_UNAVAILABLE`、422 `QUOTA_EXCEEDED`、409 冲突附进行中构建链接；设置：名称、说明、自动重建、可用项目；删除需输入名称，`IMAGE_IN_USE` 显示实例数）；构建详情（状态含 `built`、产物与失败原因、去除的 setuid 文件、取消确认；日志先分页读取，进行中改用 SSE 跟随，断线按 seq 续传并退避重连，等宽、自动滚动开关、结束后下载）；平台区资源池 Docker 机器的"构建机"角色与租户 Docker 机器的 `build_enabled`（只对超级管理员显示）；`StatusBadge` 增加 `customImage` / `imageRevision` / `imageBuild`；中英文案；Vitest（表单与规范转换、预览、日志查看器、构建与取消、审批、构建机）与 Playwright（创建 → 预览 → 构建 → 列表 → 日志）。**接口缺口**（客户端已绕过）：`listCustomImages` 不分页且只有 `project_id` 筛选（按每租户 10 个的配额在页面筛选）；镜像列表没有各 Runtime 上的构建状态、新增大小与使用实例数，第九节列表的这几列未做。**CI6b（Admin Web，已完成）**：构建详情分"概览 / 漏洞"两个标签页（`?tab=scan`，明细筛选同步到 URL）。漏洞：扫描状态、新增层 / 基础层按严重级别的汇总、扫描时间、漏洞库时间与扫描时的库龄、`db_stale` 与缺少 Java 库的提示、判定策略；明细表（严重级别、编号链接到 NVD / GitHub Advisory / AVD、包与标题、已安装 / 修复版本、所在层、触发阻断标记）在页面中按严重级别 / 层 / 有无修复版本 / 文本筛选、按严重级别 / 包名 / 编号排序、每页 50 条，`truncated` 时说明总数；重新扫描（确认后跳到新构建）；豁免对话框（原因 1–500 字必填；只对租户管理员、`rejected` + `blocked` 的构建可用；平台下限或租户策略禁止时按钮禁用并说明是谁禁止；扫描失败只能重新扫描；已豁免显示原因、人与时间）。概览：漏洞扫描状态、源构建链接（rescan）、排查标签、在线验证状态与验证记录 ID、去除的 setuid 文件；扫描判定的错误附"查看漏洞报告"。构建列表增加扫描列（链接到漏洞标签页）。修订：发布（已批准 / 无需审批的修订，确认后发布；已弃用镜像可再次发布）与 `IMAGE_APPROVAL_REQUIRED` / `IMAGE_NOT_READY` / `IMAGE_SCAN_BLOCKED` 文案，后者链接到被阻断构建的漏洞标签页；"已发布修订（未发布时为最新修订）在各已发布 Runtime 版本 × 架构上的构建"表（最近一次构建状态与可用的成功构建，默认版本在前，未构建的版本也列出）；标题栏"弃用"（确认，`INVALID_STATE` 文案）。设置：在线验证设置（项目、所有者从项目成员中选、规格缺省为项目默认，可清除）。租户设置新增"镜像"标签页：镜像策略（审批、阻断阈值、无修复版本、允许豁免），显示平台下限与实际执行的策略，比下限宽松的选项禁用；下限后来提高时表单以收紧后的值为起点。平台区新增"镜像构建"页（超级管理员）：限额、架构、扫描下限（阈值 / 阻断无修复版本 / 允许豁免）与客户端校验；总开关、仓库与漏洞库来源是部署配置，页面只说明。`StatusBadge` 增加 `imageScan` / `imageVerification` / `vulnSeverity`；中英文案与错误码；Vitest（扫描页、豁免规则、发布 / 弃用、各 Runtime 构建、策略下限、平台设置、纯函数）与 Playwright（扫描阻断 → 发布被拒并跳到漏洞页 → 豁免 → 发布 → 弃用 → 再发布；租户策略下限；平台设置）。**接口缺口**（客户端已绕过或未做）：没有跨租户的构建列表接口，平台区"跨租户构建队列"未做；构建列表没有按修订 / Runtime 的筛选与各 Runtime 构建汇总，"各 Runtime 版本上的构建"取最近 200 条构建在页面计算；`ImageBuildSettings` 不含总开关与漏洞库状态（部署配置），平台页只说明；验证记录只返回 ID，没有租户可读的验证报告接口；豁免人只返回用户 ID。**CI6c（Admin Web 与平台构建队列，已完成）**：接口 `listPlatformImageBuilds`（`GET /platform/image-builds`，超级管理员，平台作用域并写审计；按状态（可重复）、租户、构建机筛选，新的在前、游标分页；只含元数据，失败只有 `error_code`），迁移 `20261023230000` 增加 `(created_at DESC, id DESC)` 索引。Admin Web：项目详情"镜像"标签（实际生效的默认镜像与来源、可选镜像并标出项目 / 租户默认、本项目的项目自用镜像与新建入口；项目默认镜像与"允许成员选择"，只提交改动的字段，配置的默认镜像不可用时提示；`details.reason` 文案）；租户设置"镜像"标签增加租户默认镜像（只列已发布的租户公用镜像，限定项目的标注项目数）；镜像详情"使用中的实例"标签（当前使用或待生效换到该镜像的实例与构建）；实例列表"镜像"列与实例详情的镜像、构建与待生效变更，换回标准镜像时的提示（能读审计的角色据 `fallbackCustomImage` 审计显示 `custom_image_unavailable` 回退原因）；发布计划进度增加"等待镜像"；镜像列表的审批待办提示与"只看待审批"筛选；配额页"自定义镜像配额"（三项上限，镜像数附用量）；平台区"镜像构建"改为"设置 / 构建队列"两个标签页（筛选同步到 URL，有进行中的构建时轮询）。中英文案；Vitest（项目镜像标签、租户默认镜像、实例镜像与回退提示、构建队列、纯函数）与 Playwright（发布后设为项目默认 → 弃用后提示不可用、租户默认对无默认的项目生效、平台构建队列与状态筛选）。**接口缺口**（客户端已绕过或未做）：实例列表没有按镜像筛选，"使用中的实例"在页面中最多检查 800 个实例；镜像存储与本月构建分钟没有用量接口（用量报表的 `UsageMetrics` 不含 `image_build_seconds` / `image_storage_gib_hours`），配额页只显示上限、用量页未增加这两项；项目配额（`QuotaLimits`）不含 `custom_images`，项目级镜像数配额未做；实例警告只经事件流推送，Admin Web 改读审计记录（以上已补上，见下方"接口缺口补齐"）。**接口缺口补齐（2026-10-24，待确认第 81–83、86 项）**：①`listInstances` 增加 `custom_image_id`（当前使用或待生效换到该镜像；其他租户或不存在的镜像 404），Admin Web"使用中的实例"改为服务端筛选与游标分页（去掉 800 个的页面扫描）；②`instance.warning` 的 `data` 总是带 `instance_id`（其余字段不变）；`custom_image_unavailable` 回退同时保存在实例的 `image_warning`（迁移 `20261024000000_instance_image_warning.sql`，`{code, custom_image_id, runtime_version_id, reason, occurred_at}`，记录换到自定义镜像的待生效变更或启动时换上自定义镜像时清除），实例详情改读它，项目管理员与成员也能看到原因，回退已生效时提示"已回退到平台标准镜像"；③`GET /quotas` 增加 `images`（镜像数、镜像存储字节数与本月计入配额的构建秒数及三项上限），`QuotaLimits` / `QuotaUsage` 增加 `custom_images`（租户与项目；成员配额与成员默认配额拒绝该项），项目自用镜像在创建时同时检查项目配额（`QUOTA_EXCEEDED`，`details.scope = project`），用量报表与 CSV 增加 `image_build_seconds` / `image_storage_gib_hours`（按实例分组时以镜像名称为标签）；Admin Web 配额页显示三项用量 / 上限、项目配额的"自定义镜像"、用量页的镜像构建分钟与镜像存储；④K8s 凭据检查的告警进入 `K8sCredentialCheck.warnings`（`{code, message, detail?}`，`message` 按 `Accept-Language` 本地化），机器详情凭据卡片与接入向导显示；`custom_image_pull_secret` 的通知只在平台开启构建服务时发送（未开启时只写审计）。验证：单元测试（配额项与成员拒绝、镜像警告编解码、报表指标、告警本地化）、集成测试 `TestCustomImageQuotaUsage`、`TestTargetK8sCredentialWarnings`、`TestCustomImageInstanceResolution`（按镜像筛选、分页、跨租户 404）、`TestCustomImageBlockedRuntimeFallback`（`instance_id`、`image_warning` 与清除）、Vitest 与 Playwright。t3code 成员客户端尚未改用 `instance_id` / `image_warning`（另一任务）。**剩余**：t3code 成员客户端的镜像选择与实例详情（`IMAGE_NOT_READY` 提示，另一任务）。（2026-10-24：成员客户端由 t3code#46、#47、#51 完成，子模块已更新到 92e397cef） |
| CI5 | 已完成（2026-10-23） | 迁移 `20261023210000`：发布计划进度增加 `waiting_image`，构建增加 `failure_notified_at`，解析用索引。`domain/instance_image.go`：解析顺序与回退（`SelectInstanceImage`：显式选择必须可选且允许成员选择；默认镜像弃用、未发布或不再对项目可用时跳过并记入审计）、构建选择（`PickNewInstanceBuild`：默认 Runtime 优先，否则最新的 published 版本；`PickImageBuild`：已有实例按版本与架构）、待生效变更合并、升级就绪判断（`DecideImageUpgrade`：就绪 / 排队 / 等待 / 拉黑回退）。创建实例：`custom_image_id` → 项目默认 → 租户默认 → 标准镜像，构建决定实例的 Runtime 版本，没有构建时 `IMAGE_NOT_READY`；`authz.CanChooseCustomImage`（项目 `member_image_choice` 关闭时只有项目管理员与租户管理员能选）；指定沙箱目标时 `custom_image_unsupported`。接口：`updateProject` 的 `default_custom_image_id` / `member_image_choice`、`updateTenant` 的 `default_custom_image_id`（只能是已发布的租户公用镜像）、`listProjectImages`、`createInstance` / `upgradeInstance` 的 `custom_image_id`（后者可为 null 换回标准镜像）、实例响应的 `custom_image_id` / `custom_image_build_id` / `pending_image`、发布计划进度 `waiting_image`。升级：控制器下发 Ensure 前 `lifecycle.ApplyPending` 合并待生效版本与镜像（替代 SQL `ApplyPendingRuntime`），没有可用构建时保留当前版本与镜像、标记不清除；`:upgrade` 要求目标版本上已有构建（否则 `IMAGE_NOT_READY`）；修订发布时给使用该镜像的实例记 `pending_image`（on-next-start）；归档恢复与指定版本的 `:rebuild` 重新解析。Runtime `:publish` 后为 `auto_rebuild` 镜像排队构建（`runtime_published`）；发布计划对未就绪的实例记 `waiting_image` 并按需排队，就绪后继续；拉黑时先排队 `runtime_blocked` 构建，失败 / 构建服务不可用 / 24 小时未就绪时回退到推荐版本的标准镜像（实例警告 `custom_image_unavailable`、所有者站内信、审计 `fallbackCustomImage`）；自动重建失败时给租户管理员站内信（每个构建一次）。调度器对使用自定义镜像的实例按构建架构过滤节点。节点：Docker 租户镜像 LRU（`PruneImages`，没有容器使用、1 小时内未用的才删除；未用 7 天或超过 20 GiB 时从最旧的删除），SSH 展平 rootfs 按实例单元引用计数、未引用 24 小时删除（与拉取互斥），Node Agent 每小时执行。与方案的差别：①实例响应只有 `custom_image_id` / `custom_image_build_id` / `pending_image`，没有 `image: {name, revision}`（名称经 `listProjectImages` 或 `getCustomImage`）；②`:upgrade` 在构建未就绪时直接 `IMAGE_NOT_READY`，不记待生效后触发构建（第 76 项）；③成员不能在创建时显式选择标准镜像（第 77 项）；④修订发布只有 on-next-start，when-idle 未做（第 78 项）；⑤Runtime 发布后的自动重建在发布事务提交后排队（失败只记日志；发布计划对等待的实例会再次按需排队）；⑥站内信只有站内通知，没有邮件；⑦K8s 目标按 Operator 上报的节点架构过滤，Pod 未设置 `kubernetes.io/arch` 选择器（随 CI7）（已补上，见 CI7 行"K8s 实例修正"）；⑧归档实例引用的构建仍被回收任务保留（恢复时重新解析到当前修订）。已验证：领域表驱动测试（解析顺序与全部回退分支、构建选择、待生效合并、就绪判断）、authz 矩阵、Docker 镜像 LRU 与 SSH rootfs 引用计数单元测试；集成测试 `TestCustomImageInstanceResolution`（解析顺序、成员选择开关、跨租户 404、默认镜像回退、`IMAGE_NOT_READY`、`:upgrade` 换镜像与换回标准镜像、修订发布后重启换构建）、`TestCustomImageRolloutWaitsForBuild`（`waiting_image`、自动排队一次、构建成功后继续并应用）、`TestCustomImageBlockedRuntimeFallback`（拉黑重建失败回退、警告、通知、审计，不重复）、`TestCustomImageUpgradeKeepsVolumes`（真实 Docker：换镜像后家目录与工作区数据保留，旧镜像按 LRU 回收） |
| CI7 | 已完成（2026-11-06）（CI7a 2026-10-23；沙箱目标与 M7-8 合并 2026-10-24，离线完成；家用测试机验收 2026-10-24 通过，#263；Kata 构建机验收 2026-10-26 通过，#333；Docker 机器上的成员实例 2026-10-26 通过，#338；剩余沙箱平台上的真实私有仓库拉取，见本行末"剩余"） | **CI7a（K8s / K3s 构建机，已完成）**：`PATCH /targets/{target}` 的 `role` / `build_enabled` 接受 `kubernetes` 目标（规则与 Docker 相同，只限超级管理员）；`ListImageBuilderNodes` 包含 K8s 集群（集群作为一个节点，模式 B 凭据不健康时排除），派发、清扫、失联判定、日志与计量沿用 CI3，隧道协议不变。新 CRD `ImageBuild`（`opengent.io/v1alpha1`，命名空间 `opengent-builds`）：集群内隧道组件（两种模式都有）受理 `RunImageBuild`，写入 `ImageBuild` 与构建 Secret（规范、拉取 / 推送令牌、结果随机数）；共用的 `k8s.BuildReconciler`（模式 A 在 Operator、模式 B 在控制面 `RunPlatformReconciler` 中运行，集群没有 CRD 时不注册、安装后自动重启加载）渲染一次性 Pod：init `prepare`（受信，Operator 镜像的 `build-step`）→ init `build`（rootless BuildKit，与 CI3 同一 digest）→ 主容器 `publish`（受信），按容器状态回写阶段与错误码，build 步骤超时删除 Pod（`BUILD_TIMEOUT`），镜像不可用 / 无法调度时 `PREPARE_FAILED`，Pod 只创建一次，结束 1 小时后清理遗留对象；隧道组件按容器顺序跟随日志（与 CI3 相同的分块、掩码与截断），从 publish 的结果行（随机数防伪造）读取产物，结束后删除 `ImageBuild`（级联删除 Pod 与 Secret），重启或换主时删除遗留构建（控制面按 `BUILDER_LOST` 结束）。Pod：不挂载 ServiceAccount 令牌与主机路径、uid 1000 非 root、受信容器只读根文件系统与 `drop ALL`、build 容器与 Docker 构建机相同的放宽（只对该容器）、requests = limits、临时存储与 emptyDir 上限 = `disk_gib`（Docker 构建机未实现的临时磁盘上限在 K8s 上由 kubelet 执行）、`activeDeadlineSeconds`、`REQUIRE_SANDBOXED_BUILDERS` 时 RuntimeClass 为 runsc / Kata；命名空间 Pod Security privileged（seccomp Unconfined 不满足 baseline），NetworkPolicy 只到出站代理；出站规则 = 租户规则（不含平台端点）+ 推送与基础镜像仓库（及匿名拉取时的令牌服务）。**prepare / publish 的位置**：与 4.3 一致放在 Pod 的受信容器中（不是 Operator 进程），镜像复用 Operator 镜像（新增 `opengent-operator build-step`，没有单独的 `opengent/builder` 镜像），令牌只挂载进这两个容器；代价是 Pod 网络共享，仓库对 build 也可达（4.4 已接受），受信步骤经代理 CONNECT 访问仓库。受信步骤的实现在新包 `internal/imagebuild`（与 Node Agent 共用，见下方"CI7a 后续"）。部署：Operator Chart `builds.enabled`（命名空间与 Role）、`builds.buildkitImage`、`OPENGENT_OPERATOR_IMAGE`；模式 B RBAC 清单增加 CRD、命名空间与两组权限（不计入凭据健康检查）；Admin Web 的构建机设置对 K8s / K3s 集群显示（附安装说明，中英文）。已验证：单元与 fake client 测试（Pod 渲染、观察、调和、构建客户端、隧道侧受理、出站规则）、集成测试 `TestCustomImageBuildOnKubernetesBuilder`（真实 Tunnel Hub + operator.Agent 派发，受信步骤按渲染出的 Pod 参数真实执行并推送到 Distribution）、OrbStack Kubernetes 1.36 上的真实构建 `TestCustomImageBuildOnKubernetesRealBuildKit`（集群内出站代理与 NetworkPolicy 生效，见 `ops-image-build.md`）、K8s 模式 A / B 一致性测试在有无 CRD 时都通过。**CI7a 后续（与 CI4 对齐，2026-10-23）**：K8s 构建 Pod 改为 prepare → build → check → smoke → scan → publish（重新扫描为 prepare → scan → publish）：结构检查与规范化（`stripped_files`）、冒烟、Trivy 扫描（同一 digest 的镜像、离线参数）、存储配额（按 digest 去重）与推送前检查都与 Docker 构建机相同，回报相同的 `ImageScanResult` / 状态字段，由控制面门禁判定；共用代码移入 `internal/imagebuild`（结构检查、报告解析、冒烟脚本、漏洞库下载、存储配额计算），Node Agent 改为调用它。冒烟在 smoke 容器（rootless BuildKit）中以 `RUN --network=none`、agent 用户执行；漏洞库每次构建由 prepare 经出站代理下载（K8s 上不缓存），Java 索引库默认不下载（`builds.javaDB`）；结果改为分行的 protojson（扫描结果可达数百 KB）。见 `ops-image-build.md` 与待确认第 79–80 项。**K8s 实例修正（2026-10-23）**：①模式 B 中 `og-registry` 由隧道组件（不是平台账号）写入，而清单中隧道组件的 ClusterRole 没有任何 `secrets` 权限，CI2 的写入在真实模式 B 集群上会被拒绝（模式 A 的 Operator 有集群级 `secrets` `create` / `patch`，不受影响）。清单给隧道组件加 `resourceNames: [og-registry]` 的 `create` / `patch`（server-side apply 的 create 也按名字鉴权，因此两者都能按名字限定；不能读取 / 列举 / 删除），给平台账号加 `subjectaccessreviews` `create`；凭据检查以 SubjectAccessReview 核对隧道组件的这项权限，缺少时（含旧清单）只记告警 `custom_image_pull_secret`（`check_result.warnings`，不影响健康与目标状态），告警出现时审计并通知租户管理员；写入被拒绝时实例以 `REGISTRY_SECRET_FORBIDDEN` 直接失败（不重试，消息带修复方法）。告警尚未加入 `K8sCredentialCheck` 接口与 Admin Web（本次不改 `openapi.yaml`，见待确认清单）（已补上，见 CI6 行"接口缺口补齐"：`check.warnings` 与机器详情显示，通知只在开启构建服务时发送）。②EnsureInstance 增加 `arch`（自定义镜像构建的架构），`Cluster.Ensure` 写成 `AgentInstance.spec.nodeSelector`（`kubernetes.io/arch`），共用渲染写入 Pod 模板，两种模式都生效（沿用已有的 CRD 字段，不改 CRD）。已验证：单元测试（清单内容、检查告警、Ensure 的架构选择器与被拒错误、Operator 错误码）、集成测试 `TestCustomImageInstanceResolution`（Ensure 的架构）、`TestCustomImageRegistrySecretForbidden`（不重试、原因与消息）、`TestKubernetesAPIMode`（OrbStack：受限隧道账号写入 `og-registry`、Pod 的架构选择器与 `imagePullSecrets`、隧道账号不能读取或创建其他 Secret；去掉两条规则模拟旧清单后凭据仍健康、目标 Ready、告警与通知、写入以 `ErrRegistrySecretForbidden` 失败，重新执行清单后告警消失）。**沙箱目标（与 M7-8 合并，2026-10-24，离线完成）**：OpenSandbox `image.auth`、E2B `fromImageRegistry`、CubeSandbox `registryUsername` / `registryPassword` 按接口文档与源码核对后开放，Vercel（控制面推送到租户 VCR）与 Daytona（组织镜像仓库条目，随机器人凭据轮换更新）一并开放；调度按目标驱动的 `CustomImage` 与 linux/amd64 过滤，准备失败为 `IMAGE_PREPARE_FAILED`，构建回收后清理沙箱目标上的副本；只在替身上验证（见 plan-m7-sandbox-drivers.md"M7-8 实施记录"，待确认第 140–147 项）。**测试机验收（2026-10-24，家用测试机）**：Debian 12 / 内核 6.1 / Docker 29.6 / gVisor runsc release-20260727（systrap）/ K3s v1.36.1，amd64；平台以 Compose 部署在同一主机上（`scripts/e2e-m1a.sh` 准备租户、项目、成员与 Docker 机器），基础镜像是 t3code 92e397cef 的真实 Runtime；同一主机只能运行一套 Node Agent，Docker 构建机用租户机器 + 超级管理员设置的 `build_enabled`（`allow_tenant_builders`），`require_sandboxed_builders=true`。①gVisor Docker 构建机：租户管理员建项目自用镜像（apt `postgresql-client`、npm `pnpm@12.15.0`），构建容器以 runsc 运行；首次构建在 BuildKit 导出成功后以 `BUILD_FAILED` 结束——gVisor 把根文件系统的写入放在沙箱内覆盖层中，容器退出后 `docker cp` 读不到 `/home/user/out/image.tar`（扫描报告 `/scan/report.json` 同理），同时发现每次构建在主机上留下 BuildKit 缓存的匿名卷（3.6 GB）；修复为产物目录与 `/scan` 改用匿名卷、删除构建 / 冒烟 / 扫描容器时连同匿名卷删除（`internal/provider/docker`，单元测试 + `TestCustomImageBuildRealBuildKit` 的 `OPENGENT_TEST_BUILDKIT_RUNTIME=runsc`）。修复后排队到 `succeeded` 6 分 47 秒（构建、结构检查、冒烟、含首次下载 1.6 GB 漏洞库的 Trivy 扫描、推送、在线验证；587 个漏洞全部在基础层），满足 10 分钟。②发布并设为项目默认镜像，成员新建实例（Docker、runc）自动使用该镜像，终端（agent 登录 shell）`psql --version` 为 17.11、`pnpm --version` 为 12.15.0。③发布新 Runtime 后同一秒排队 `runtime_published` 重建，4 分 19 秒成功；设为默认后成员 `:upgrade`，实例重启换到新构建，工作区与家目录中的文件保留。④K3s 构建机（模式 A，`builds.enabled=true`，RuntimeClass `gvisor`）：Runtime 发布触发的重建派发到集群，构建 Pod 以 `runtimeClassName: gvisor` 运行，六个步骤全部通过（漏洞库同步到平台主机的本地仓库），6 分 40 秒成功，`ImageBuild` 与 Pod 清理干净（K8s 产物在 emptyDir 中，不受上述问题影响）。待确认第 60 项结论：rootless BuildKit 以现有加固参数（drop ALL + SETUID / SETGID、seccomp / AppArmor Unconfined、`--oci-worker-no-process-sandbox`）在 gVisor 下的 Docker 与 K8s 构建机上都能运行，不需要 rootful BuildKit 等退路。**Kata 构建机验收（2026-10-26，办公室测试机，K3s + kata-deploy 4.2.0，`kata-qemu`）**：通过，构建 4 分 47 秒、重新扫描 59 秒，build 容器中为客户机内核，元数据、主机、API Server 与平台地址都不可达；需要 Kata 配置 virtiofsd `--xattr` 与 `emptydir_mode = "block-plain"`，并修复了扫描容器的 subPath 挂载与重新扫描时 CRD 要求推送目标（#333），详见 `ops-image-build.md`"已验证"。**#333 之后的复验（2026-10-26，办公室测试机）**：K3s 构建机 runc 与 gVisor（RuntimeClass `gvisor`）的完整构建（4 分 48 秒含在线验证 / 5 分 40 秒）与 `:rescan`（40 / 100 秒）通过；Docker 构建机以 Kata 为 Docker 运行时不可用（virtio-fs 上的卷读不了子 UID 文件，`--xattr` 之后仍失败），改为 Docker 构建机不使用 Kata（#335）；成员实例（K3s）以项目默认镜像使用发布的自定义镜像，成员 Web 用例通过，`psql` / `pnpm` 与规范环境变量可用；修复节点能力只在连接时上报（#336）。**Docker 机器上的成员实例（2026-10-26，办公室测试机）**：`scripts/e2e-m1a.sh` 新增 `E2E_IMAGE_BUILDS`（#338：平台内置仓库在 `localhost:<Gateway 端口>`、构建服务与 `allow_tenant_builders`，`prepare --tenant-builder` 让本机 Docker 机器兼作构建机）；gVisor Docker 构建机上同一规范从排队到 `succeeded` 21 分 39 秒（构建约 12 分钟受测试机到 registry.npmjs.org 的带宽限制，首次下载漏洞库约 5 分钟，在线验证在同一 Docker 机器上 1 分 47 秒），设为项目默认镜像后成员 Web 用例通过，成员的 Docker 实例运行发布的 digest，`psql` 17.11 / `pnpm` 12.15.0 / 规范环境变量在 agent 登录 shell 中可用；Docker 节点按单仓库拉取令牌拉取（删除本机镜像后重新拉取成功，匿名 401），不使用机器人凭据；仓库地址为回环地址时 Docker 不需要 `insecure-registries`，没有改动守护进程配置。**完成（2026-11-06）**：沙箱平台上的私有仓库拉取 2026-10-28 已在 E2B 云与 Daytona 真实账号上验证（`ops-sandbox-target.md`）；Vercel、CubeSandbox 与 OpenSandbox 只在替身上验证，记为已知限制。资源池中 `role = builder` 的独立 Docker 构建机 2026-11-06 真实验收通过（`E2E_IMAGE_BUILDS=pool`，构建、扫描、SSH 主机上的在线验证与成员实例，见 `ops-image-build.md`"已验证"）。K8s 漏洞库与基础镜像的跨构建缓存已实现为可选预置 PVC，构建与实例的拦截记录链路已写入 `egress_blocks`，运维说明见 `docs/runtime/ops-image-build.md`。本方案移入 `archive/`。 |

**管理开关（2026-10-24）**：产品负责人确认待确认第 29–89 项，要求有合理替代做法的做成管理员开关、确认的行为作为默认值。镜像相关的开关：租户镜像策略增加 `build_before_approval`（第 50 项）、`secret_scan_scope`（第 52 项）、`verification_mode`（第 42 项，平台下限 `verification_min_mode`）、`require_tenant_image_verification`（第 65 项）、`blocked_runtime_action` / `blocked_runtime_grace_hours`（第 41 项，平台限制 `allow_blocked_runtime_stay` / `blocked_runtime_max_grace_hours`）、`upgrade_when_image_not_ready`（第 76 项，上方 CI5 差别②可选按方案等待）、`revision_rollout`（第 78 项，CI5 差别④的 when-idle 已实现，`:publish` 的 `rollout` 可覆盖）；项目 `standard_image_choice` 与 `createInstance` 的 `use_standard_image`（第 77 项，CI5 差别③）；平台镜像构建设置增加 `super_admin_tenant_image_access`（第 64 项，3.1 表中"超级管理员只读"可选）、`audit_registry_tokens`（第 57 项）、`notify_existing_k8s_warnings`（第 88 项）、`node_image_gc`（第 78 项，经新的隧道控制消息 `NodeSettings` 下发）。迁移 `20261024140000_image_switches`（项目列、节点设置摘要、构建服务状态）。实现与默认值见 `ops-image-build.md`"管理开关"。

顺序：CI1 → CI2 → CI3 → CI4 → CI5 → CI6；CI7 中的 K8s 构建机可在 CI3 之后并行。CI3 开始前先在测试机上用 rootless BuildKit 做一次 gVisor / Kata 下的最小权限试验，结论写进 CI3 的 PR 描述。

需要的环境与材料：

- 一台构建机：办公室或家用测试机上的 Docker（已装 gVisor `runsc`；Kata 需要 KVM，可选）与 K3s；
- 仓库存储：Compose 用本地卷；Helm 验收用 S3 兼容存储（可复用 Silo，D-049）；仓库的对外地址与 TLS（`registry.{domain}` 证书，或复用 Gateway 域名下 `/v2/`）；
- 能访问 Trivy 漏洞库（`ghcr.io` 在国内较慢时需要镜像源）、Debian / npm / PyPI 源；
- 核对沙箱平台私有仓库拉取时需要 OpenSandbox 与 E2B 测试环境（已有自托管环境可复用）。

## 十二、需要产品负责人决定的事项

同时记在 `用户待确认下.md`（第 37–45 项），括号中为推荐默认值：

37. 谁能创建与发布（租户管理员管理租户公用镜像；项目管理员可创建项目自用镜像，但发布需租户管理员审批）。
38. 规范形式（结构化规范 + `run` 命令，不开放自由 Dockerfile 指令）。
39. 构建隔离（平台专用构建机、每次构建一次性容器；多租户部署要求构建机支持 gVisor / Kata；单租户部署可把租户机器兼作构建机）。
40. 镜像仓库（默认内置仓库 + 按租户 token 鉴权；外部仓库只在单租户模式或超级管理员确认风险后开放）。
41. Runtime 被拉黑而自定义镜像重建失败时（通知后在下次空闲时回退到推荐版本的标准镜像）。
42. 在线验证是否必做（结构检查与冒烟必做；在线自检对每个修订的首个构建执行一次，自动重建只做结构检查）。
43. 漏洞策略（新增层有修复版本的 CRITICAL 阻断，可由租户管理员带原因豁免；扫描失败阻断；基础层漏洞不阻断）。
44. 构建期私有源凭据（v1 不支持；以后用租户密钥 + BuildKit secret 挂载）。
45. 配额默认值与计量（每租户 10 个镜像、20 GiB、每月 600 构建分钟、并发 1；Runtime 发布触发的自动重建计量但不占构建分钟配额；只构建 amd64）。

确认后：在 PRD §9.6 自定义镜像一句加注"见决策 D-081"（规范形式与 PRD"附加 Dockerfile 片段"的差别），PRD 版本表升版本号；本方案状态改为"进行中"。
