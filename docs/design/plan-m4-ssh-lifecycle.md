# M4 执行计划：SSH 主机目标与生命周期完善

> 状态：进行中
> 最后核对：2026-10-25（进度表补 S4 的 PR #118、#119、#157、#267 与漏记的 S5 #113、E1 #116、E2 行；全部任务已完成）。此前 2026-10-24（S4 Rocky 9 回归，main ef89946c）
> 关联代码：server/internal/lifecycle/、server/internal/domain/instance.go、server/internal/domain/lifecycle_policy.go、server/internal/service/、server/internal/snapshot/、server/cmd/node/、server/internal/provider/、deploy/scripts/、runtime/

本文把需求文档（`prd-opengent.md`）§17.1 中的 M4 阶段拆成可执行的任务。需求与验收口径以 PRD 为准（§5.2 状态机与操作矩阵、§5.3.4 长期未用回收、§5.3.5 删除与成员离职、§5.3.7 快照与恢复、§8.5 SSH Host 目标、§8.6 沙箱隔离、§10.2 Admin Web），工程约定以 `AGENTS.md` 为准。前置 M1b 已完成；M2 的快照与重建（S1–S6）、统一 Provider 接口（U1、U2）是本阶段的基础。

## 〇、进度

| 编号 | 状态 | PR | 说明 |
| --- | --- | --- | --- |
| R1 | 已完成 | 本项 | `ReclaimService`（River 周期任务，每 10 分钟）：休眠或停止、未钉住的实例按生效策略判定（`domain.PlanReclaim`：到期前各提醒点只发一次、同时越过多个点只发最近的一次；最后一次提醒发出后至少经过该天数才回收；再次活跃后已发提醒作废），提醒写站内信并发邮件；到期后开始 `reclaim` 操作，策略要求快照但平台没有对象存储时不回收 |
| R2 | 已完成 | 本项 | 控制器的 `reclaim` 操作：回收快照（类型 `reclaim`，沿用快照打包阶段：先启动容器）→ 删除计算资源与卷 → `Archived`（记录回收快照与保留期截止时间）；不快照时删除后 `Purged`；快照失败时回到原状态、操作失败。归档实例不计入实例数配额。`TestInstanceReclaim`（模拟节点与 Runtime Agent）覆盖提醒时间点、钉住豁免、归档、快照失败、不快照清除 |
| R3 | 已完成 | 本项 | `POST /instances/{id}:restore`（所有者、项目管理员、租户管理员；可选 `target_id`）：配额按新建校验，`restore` 操作重新调度、创建并从回收快照恢复（与重建共用后半段），开始后不再适用保留期，回收快照保留为普通快照 |
| R4 | 已完成 | 本项 | 回收检查先清除保留期已过的归档（`purgeInstance`，系统审计）并删除回收快照（对象存储暂时不可用时保留为 deleting，下次重试）；删除归档的实例直接清除。实例响应增加 `reclaim_at`、`archive_expires_at` |
| O1 | 已完成 | 本项 | `POST /instances/{id}:archive`（项目管理员、租户管理员；`hibernated` / `stopped`；必须填写原因）：立即开始回收，总是先保存回收快照，保留期按生效策略 |
| O2 | 已完成 | 本项 | `POST /instances/{id}:transfer`（租户管理员；只允许 `stopped` / `hibernated` / `failed` / `archived`）：新所有者必须是项目成员且账号未停用；原所有者立即失去访问，T3 会话在下次启动前清除，个人密钥绑定解除，快照随实例转移；同名冲突 409。`TestInstanceArchiveAndTransfer` |
| R5 / O3 | 已完成（Admin Web） | 本项 | 实例操作增加恢复、归档（填写原因的确认对话框）、转移所有权（选择项目内其他成员）；实例列表与详情显示预计回收时间与归档保留期（Codex 实现、审核后合入）。客户端（t3code）的显示随下一次 t3code 更新 |
| S2 | 已完成 | [#110](https://github.com/opengent7/opengent/pull/110)、本项 | `provider/systemd`：拉取 Runtime 镜像并展平为共用 rootfs（go-containerregistry，经 `os.Root` 写入防止符号链接越界），每个实例分配主机 UID 与 `og-<短 ID>` 用户、独立的网络命名空间，写入单元、账户文件、resolv.conf 与环境文件（0600）后启动；停止 / 删除 / 状态 / 用量；Node Agent `--mode ssh`。家用测试机的 Ubuntu 24.04 虚拟机：成员 Web、member-recovery、member-rebuild 通过（真实 T3 与模型） |
| S3 | 已完成 | 本项 | 实例命名空间中的出站入口（`HostEgress`：DNS、透明 80 / 443、CONNECT），规则来自控制面下发的策略，拦截记录上报；`ogctl e2e-m1a m2 --exec systemd`（经 ssh 进入实例单元的命名空间执行）在虚拟机上通过：租户规则放行、白名单外域名 / 直连 IP / 元数据地址被拒、不经入口直连 IP 没有路由、重建往返、休眠唤醒 |
| S4 | 已完成 | [#112](https://github.com/opengent7/opengent/pull/112)、[#114](https://github.com/opengent7/opengent/pull/114)、#118、#119（平台经 SSH 安装与界面）、#157（Rocky 9 / SELinux）、#267（Rocky 9 回归） | 平台接受 `type=ssh` 的目标（只允许 standard 沙箱等级；实例规格允许 ssh 时不能要求 gVisor / Kata），安装命令以 `--mode ssh` 调用安装脚本；`install-node.sh --mode ssh` 检查 systemd ≥ 245、cgroup v2、能否创建网络命名空间与磁盘空间。安装验收（用安装脚本接入后跑 M2 检查）：Ubuntu 22.04、Debian 12（家用测试机的虚拟机）、Debian 13（办公测试机自身）通过，Ubuntu 24.04 在 S2 / S3 中通过；Rocky 9（9.8，SELinux enforcing，办公测试机上的虚拟机）在 2026-10-20 通过：成员 Web 12 项与 M2 检查（出站负向、重建往返、休眠唤醒）。2026-10-24 在家用测试机的 Rocky 9.8 虚拟机（SELinux enforcing）上对 main（ef89946c）回归通过：安装脚本 `--mode ssh` 接入，成员 Web 12 项（桌面端与长时间空闲用例未启用）与 M2 检查，无 AVC 拒绝；回归中修复两处：`member-rebuild` 重建后偶发打不开终端（T3 在环境会话加载完成前忽略终端开关，用例在抽屉仍为关闭时重按），`uninstall-node.sh --purge` 漏删 rootfs 回收记录 `runtimes-unreferenced.json`。验收中修复了两处 SELinux 问题：安装脚本把 Runtime 展平目录标为 `bin_t`，Node Agent 展平镜像时预先创建单元的挂载点。平台经 SSH 代为预检与安装：`POST /targets/{id}/ssh-installs`（凭据加密、默认装完删除，主机密钥首次信任后固定，令牌经标准输入传入、输出中替换），`TestSSHInstall`（进程内 SSH 服务端）覆盖 |
| S5 | 已完成 | #113 | Admin Web：接入向导增加 SSH 主机（要求说明、L1 隔离提示、只允许 standard 沙箱等级），列表与详情的"可信主机"标识，实例规格允许 ssh 时强制 standard（服务端拒绝 gVisor / Kata） |
| E1 / E2 | 已完成 | #116、`docs: M4 runtime docs` 提交 | `make e2e-m4` 与运行时文档，见第三节 E 线 |

## 一、目标与完成标准

**目标**：长期不用的实例在通知所有者后自动回收（先快照、再释放计算与存储），保留期内可以一键恢复；成员被移出项目或停用后，管理员可以把其实例归档或删除；租户管理员可以把没有 Docker 的 Linux 主机作为 SSH 目标接入，每个实例是独立的 Linux 用户与 systemd 单元。

**完成标准**（PRD §17.1）：

1. 长期未用回收（§5.3.4）：`Hibernated` / `Stopped` 实例自 `last_active_at` 起超过 `reclaim_after` 后进入 `Reclaiming`，提前 `reclaim_notice`（默认 7 天、1 天）以站内信与邮件通知所有者；`snapshot_on_reclaim` 开启时先快照，快照完成且资源删除后进入 `Archived`；被钉住（`pinned`）的实例豁免。
2. 归档恢复：`Archived` 实例在 `archive_retention` 内可以恢复（重新调度、创建、恢复快照），恢复后满足 §5.3.7 的验收（线程与历史、检查点、Workspace、Agent CLI 会话）；保留期到期或手动删除后 `Purged`，快照与对象一并删除。
3. 成员离职处理（§5.3.5）：成员被移出项目、账号停用后其实例转 `Stopped`（已实现）；租户管理员可以对这些实例执行"归档"（立即回收）或"删除"；转移所有权为 P1，本阶段一并交付（见第二节第 3 项）。
4. SSH 目标（§8.5.4）：在 Ubuntu 22.04 / 24.04、Debian 12、Rocky 9 上安装成功；实例用户之间无法读取对方目录；休眠 = 停止 systemd 单元，唤醒后会话与文件恢复；通过 Provider 一致性测试；实例经隧道进入 T3 Web 对话，出站白名单生效。

以上流程固化为 `make e2e-m4`（Compose 平台 + 本机或测试主机上的虚拟机），需要真实 T3 与模型的部分在测试主机验收。

## 二、范围边界与待确认事项

| 能力 | PRD 中的要求 | M4 的处理方式（建议） |
| --- | --- | --- |
| 回收快照 | P1，随回收交付 | 复用 S4 的快照流程（实例必须能启动以打包数据：`Stopped` 实例回收时先以无会话方式启动、快照、再删除；`Hibernated` 同理） |
| 不快照的回收 | `snapshot_on_reclaim=false` | 直接删除资源与数据，进入 `Purged`（没有快照就没有可恢复的归档）；通知文案写明数据将被删除 |
| 恢复 | 保留期内一键恢复 | 与重建相同：重新调度（可选机器）、创建、恢复最近的回收快照；状态 `Archived → Provisioning → Running` |
| 配额 | 三级配额（§6.6） | `Archived` 实例不计入运行中与实例数配额（资源已释放）；恢复时按新建校验 |
| 转移所有权 | P1 | 本阶段交付：租户管理员把实例转给同项目的其他成员；吊销原所有者的全部 T3 会话与平台访问，密钥绑定解除（新所有者重新绑定） |
| SSH 接入 | 平台经 SSH 安装（P1）与手动脚本 | 先做手动安装脚本（复用 `install-node.sh`，`--mode ssh`），再做平台经 SSH 预检与安装（凭据默认装完即删） |
| SSH 实例 | 每实例一个 Linux 用户 + systemd 单元 | `plan-execution-runtime.md` 第 5 节；Runtime 以 tarball 分发（从 Runtime 镜像导出），og-init 的职责由 Node Agent 与 systemd 承担 |
| SSH 出站 | P1（§8.6.7） | 每实例用户的 nftables `skuid` 规则把出站导向本机出站代理（复用 Docker 目标的代理与策略下发） |
| SSH 隔离等级 | L1（弱化） | Admin Web 标注"可信主机"；租户最低沙箱等级为 gvisor / kata 时不调度 |

**待确认事项**：按"推荐方案先推进、记录待审核"的方式处理，记录在仓库根目录的 `用户待确认下.md`（第 16 项起）。

## 三、任务清单

任务编号用于提交信息与 PR 标题。每项任务都要求有对应的测试；新接口同时覆盖成功、无权限（403）与跨租户（404）。

### R：长期未用回收与归档（§5.3.4、§5.3.7）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| R1 | 回收调度：生命周期控制器按生效策略（六级合并）找出到期的 `Hibernated` / `Stopped` 实例（排除钉住的），到期前按 `reclaim_notice_days` 发通知（每个提醒点只发一次，记录在实例上），到期后创建 `reclaim` 操作 | 用 `pkg/clock` 的表驱动测试覆盖：通知时间点、钉住豁免、策略修改后重新计算、活跃后清除提醒记录 | — |
| R2 | 回收执行：`Reclaiming` 中启动（不放行成员访问）→ 快照（类型 `reclaim`）→ 删除计算与持久卷 → `Archived`（记录快照与到期时间）；不快照时删除后 `Purged`；失败时回到原状态并通知管理员 | Docker 与 K8s 目标的集成测试：归档后没有容器 / Pod / 卷，快照在对象存储 | R1、S4 |
| R3 | 恢复：`POST /instances/{id}:restore`（所有者与管理员；可选机器），按新建校验配额与可见范围，重新创建并恢复回收快照 | 恢复后标记文件完整；保留期外 409；跨租户 404 | R2 |
| R4 | 清除：保留期到期或删除 `Archived` 实例时删除快照与对象，进入 `Purged` | 对象存储中不再有该实例的 pack 与索引 | R2 |
| R5 | Admin Web 与客户端：实例列表与详情显示即将回收、已归档、到期时间；恢复与钉住入口；策略页回收参数（已有表单核对） | 组件测试 + Playwright | R1–R4 |

### O：成员离职处理（§5.3.5）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| O1 | 管理员"归档"：对 `Stopped` / `Hibernated` 实例立即执行回收（R2），需要填写原因并写审计 | 成员被移出项目后，管理员归档其实例，所有者无法访问 | R2 |
| O2 | 转移所有权：`POST /instances/{id}:transfer`（租户管理员；目标必须是同项目成员），吊销原所有者的平台访问与 T3 会话，解除个人密钥绑定 | 原所有者访问 404，新所有者可以进入；审计记录双方 | — |
| O3 | Admin Web：成员移出 / 停用后显示其实例与可选操作（归档 / 删除 / 转移） | Playwright | O1、O2 |

### S：SSH Host 目标（§8.5）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| S1 | ~~Runtime tarball~~ 取消：Node Agent 直接拉取 Runtime 镜像并展平为 rootfs（第四节，D-065） | — | — |
| S2 | Node Agent `--mode ssh`：每实例 Linux 用户 `og-{shortId}`、目录 0700、systemd 模板单元（cgroup 限制与沙箱选项）、Runtime Agent 由 Node Agent 代为承担（平台凭据不落入实例用户可读的位置） | Provider 一致性测试（SSH 目标，在虚拟机中运行）；实例用户之间互读失败 | S1 |
| S3 | 出站：每实例用户的 nftables 规则导向本机出站代理，复用策略下发 | 白名单外域名、直连 IP、元数据地址被拒 | S2 |
| S4 | 接入：手动安装脚本 `--mode ssh`；平台经 SSH 预检（发行版、systemd、cgroup v2、磁盘、架构）与安装，默认装完删除凭据；已装 Docker 时提示改用 Docker 模式 | 四个发行版的虚拟机上安装成功 | S2 |
| S5 | 调度与界面：SSH 目标标注"可信主机"、最低沙箱等级高于 standard 时不调度；Admin Web 接入向导 | 组件测试 + Playwright | S4 |

### E：验收与文档

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| E1 | `make e2e-m4`（已完成，[#116](https://github.com/opengent7/opengent/pull/116)）：SSH 主机经安装脚本接入，M2 检查与成员 Web 用例；回收、归档、恢复、转移由集成测试 `TestInstanceReclaim`、`TestInstanceArchiveAndTransfer` 覆盖。办公测试机（Debian 13）上 M2 检查通过；成员 Web、member-recovery、member-rebuild 全部通过（三项首次失败后单独重跑通过：两项是模型没有按提示回复或首次启动较慢，重建用例单独运行通过） | 测试主机通过 | R、O、S |
| E2 | 运行时文档：回收与归档写入 `spec-lifecycle-policy.md`、`spec-instance-state-machine.md`；`ops-ssh-target.md`、`arch-provider.md`、管理员指南（已完成） | 与代码一致 | 全部 |

## 四、SSH 目标的实现方案（S 线，D-065）

目标：在没有 Docker 的 Linux 主机上提供与 Docker 目标相同的实例语义（同一个 Runtime 镜像、og-init、Runtime Agent、快照与凭据代换），隔离等级为 L1（可信主机）。

- **Runtime**：Node Agent（`--mode ssh`，root 的 systemd 服务）用 go-containerregistry 按 digest 拉取实例的 Runtime 镜像（与 Docker 目标相同的镜像与仓库凭据），展平为只读的 `/var/lib/opengent/runtimes/<digest>/rootfs`，多个实例共用。不另做 tarball：镜像已经包含 Node.js、T3、Agent CLI、无头 Chrome 的依赖库，主机只需要 systemd（cgroup v2）与 nftables。原计划的 S1（导出 tarball）因此取消。
- **实例**：每个实例一个 systemd 单元 `opengent-instance-<实例 ULID>.service`，`RootDirectory=` 指向共用 rootfs，`BindPaths=` 把 `/var/lib/opengent/instances/<id>/{home,workspace}` 挂到 `/home/agent`、`/workspace`，`/run/opengent`、`/var/lib/opengent-runtime`、`/tmp` 为单元私有的 tmpfs；资源限制用 `CPUQuota`、`MemoryMax`、`TasksMax`；`NoNewPrivileges`、`ProtectKernel*`、`ProtectSystem` 等沙箱选项，能力集只保留 og-init 需要的 `CAP_SETUID`、`CAP_SETGID`、`CAP_CHOWN`。单元内照常以 root 运行 og-init。
- **身份**：每个实例分配两个主机 UID（实例用户 `og-<短 ID>` 与对应的 runtime 用户，从 `200000` 起的保留区间分配并记录在 Node Agent 的状态文件中），og-init 的 agent / og-runtime UID 改为可经环境变量配置（默认仍为 10001 / 10002）；每个实例生成自己的 `/etc/passwd`、`/etc/group` 只读挂进 rootfs。不同实例的 UID 不同，家目录与工作区 0700，满足"实例用户之间无法读取对方目录"。
- **网络**（实现时调整）：每个实例一个只有回环接口的网络命名空间（Node Agent 创建 `/run/netns/opengent-<短 ID>`，单元用 `NetworkNamespacePath=`），实例之间、实例与主机的回环服务互不可见，Runtime Agent 与 T3 使用默认端口。Node Agent 进入该命名空间发起到 Runtime Agent 的连接（mTLS 与其他目标相同）。原方案的"共享主机网络 + 每实例端口段"放弃：实例能连到其他实例在主机回环上的 T3 端口。
- **出站**（S3）：Node Agent 在每个实例的命名空间中创建出站入口（DNS `127.0.0.53`、透明入口 `127.0.0.2:80/443`、CONNECT `127.0.0.1:3128`，与实例主动隧道的入口约定相同），连接在主机命名空间中按控制面规则转发（与 Docker 目标的出站代理同一份代码，策略文件中以 `127.77.x.y` 标识实例）；命名空间中没有其他接口，绕过入口的连接没有路由，不需要 nftables。拦截记录经内存中的日志由 BlockCollector 上报。
- **生命周期**：创建 = 拉取镜像、建用户与目录、创建网络命名空间与出站入口、写单元与环境文件（0600，含引导令牌）、启动单元；休眠 / 停止 = 停止单元（数据保留）；删除 = 停止并删除单元、目录与用户。快照经 Runtime Agent（与其他目标相同）。
- **接入**（S4）：手动安装脚本（`install-node.sh --mode ssh`，检查 systemd、cgroup v2、nftables、架构，已装 Docker 时提示改用 Docker 模式）；平台经 SSH 预检与安装放在其后。

## 五、推进顺序

R1 → R2 → R3 / R4 → O1 → O2 → R5 / O3 → S2 → S3 → S4 → S5 → E1 / E2。回收与归档依赖已有的快照能力、改动集中在控制面，先做；SSH 目标需要虚拟机环境（家用测试机的 libvirt），放在后面。
