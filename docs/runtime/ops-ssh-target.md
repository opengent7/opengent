# SSH 主机目标运维

> 状态：有效
> 最后核对：2026-11-05（第 392 项：成员机器上删除宽限期内的实例保持现状）。此前 2026-11-05（成员机器接入新节点时通知租户管理员；成员客户端"我的机器"经本机 SSH 安装与卸载）。此前 2026-11-04（D-093：平台代装只限管理员机器；同日 D-092：成员机器的连接信息不落库、所有者停用时冻结、删除账号即清理、规格开关 `allow_member_ssh_targets`，D-092）。此前 2026-11-02（成员自助 SSH 目标：所有者隔离、开关冻结与成员凭据强制删除）。此前 2026-10-26（SSH 安装输出在运行期间即限制为脱敏后的末尾 16 KiB，跨块令牌不会因滚动截断泄漏）。此前 2026-10-25（Agent 制品：镜像结构不合规时可让启动失败（平台开关，确认事项 262），节点缓存复用时可重新校验（`--agent-package-reverify`，确认事项 266）；同日 Agent 制品的节点缓存与只读挂载，挂载点经 os.Root 创建；同日基线提交 03bd57ec；M4 计划收尾：展平 rootfs 的回收记录、卸载与 `--purge`；Rocky 9 在 2026-10-24 回归通过）。此前 2026-10-20（SELinux 主机：Runtime 目录标为 bin_t；Rocky 9 验收）
> 关联代码：server/internal/provider/systemd/、server/internal/service/target_ssh_install.go、server/internal/pkg/netns/、server/internal/app/node.go、server/cmd/node/、server/cmd/og-init/main.go、deploy/scripts/install-node.sh、deploy/scripts/uninstall-node.sh

SSH 主机目标（`type=ssh`，PRD §8.5）用于没有 Docker 的 Linux 主机（包括装不了 Docker 的 VPS）。实例与 Docker 目标运行同一个 Runtime 镜像、og-init 与 Runtime Agent，快照、重建、凭据代换与 Skill / MCP 同步的行为相同。实现决策见 D-065。

## 隔离等级

- 每个实例使用两个独立的主机 UID：实例用户 `og-<短 ID>`，以及 Runtime Agent 使用的 `og-<短 ID>-rt`，从 200000 起分配。
- 家目录与工作区为 0700，实例之间互相不可读。
- 每个实例有自己的挂载命名空间：`RootDirectory=` 指向共享 rootfs，`ProtectSystem=strict` 将文件系统设为只读；只有绑定的 `/home/agent`、`/workspace` 与私有 tmpfs 可写。`/run/opengent`、`/var/lib/opengent-runtime`、`/tmp`、`/var/tmp` 均为实例私有 tmpfs，临时文件不在实例间共享。
- 每个实例有自己的网络命名空间，只有回环接口。实例之间、实例与主机的回环服务互不可见。
- 实例与主机共用内核，没有容器边界，属于 L1 隔离。Admin Web 会把这类机器标注为"可信主机"。
- 这类目标只支持 standard 沙箱等级：允许 ssh 的实例规格不能要求 gVisor 或 Kata，要求这些等级的实例不会调度到这里。

## 主机要求

- Linux（x86_64 或 arm64），systemd ≥ 245，cgroup v2。
- 能创建网络命名空间（`unshare --net true` 成功）。
- 数据目录（默认 `/var/lib/opengent`）至少有 20 GiB 空闲空间。每个 Runtime 版本展平后约占 1–2 GB。
- 能访问平台的注册服务与 Tunnel Hub，以及 Runtime 镜像所在的仓库：回环与私有地址上的仓库使用明文 HTTP，其他仓库用 `--insecure-registries` 声明。
- 不需要 Docker 和 nftables。主机上已装 Docker 时，安装脚本会提示改用 Docker 模式以获得更强的隔离。
- 启用 SELinux 的主机（Rocky / RHEL / Alma）需要 `semanage`（`policycoreutils-python-utils`）。
  - 安装脚本会添加持久的文件上下文规则，把 `<数据目录>/runtimes` 标为 `bin_t` 并执行 `restorecon`。否则 `/var/lib` 下默认的 `var_lib_t` 不允许 systemd 执行，实例单元会以 `203/EXEC` 失败。
  - 新展平的镜像继承这个标签；由它启动的实例单元与普通系统服务一样不受 SELinux 限制。
  - `uninstall-node.sh --purge` 会删除这条规则。

已验收的发行版：Ubuntu 22.04、Ubuntu 24.04、Debian 12、Debian 13、Rocky Linux 9（9.8，SELinux enforcing）。

## 接入

1. 租户管理员在接入向导中选择"SSH 主机"（或调用 `POST /targets`，`type=ssh`），再签发注册令牌。租户开启 `allow_member_ssh_targets` 后，成员也可以创建自己的 SSH 目标；服务端把它固定为 `visibility=owner`，机器只对所有者可见可用。
2. 二选一：在主机上以 root 执行安装命令；或让平台经 SSH 代为安装（见下文）。手动执行时，安装命令会以 `--mode ssh` 调用 `install-node.sh`，脚本依次：
   - 检查上述主机要求；
   - 下载并校验 `opengent-node`（离线安装时用 `--binary`）；
   - 用一次性令牌注册：`opengent-node register --mode ssh --data-dir …`；
   - 安装 systemd 服务 `opengent-node.service`，执行 `opengent-node run --mode ssh`，`KillMode=process`，Node Agent 重启不影响实例。

### 平台经 SSH 代为安装

`POST /targets/{id}/ssh-installs` 只由租户管理员发起，只用于管理员机器，需要提供主机、端口、用户以及私钥或密码中的一个；登录用户须是 root 或有免密 sudo。平台不为成员代为连接 SSH 主机（D-093）：成员机器由桌面端经成员本机的 SSH 安装，或成员在主机上自行执行安装命令，连接信息只在成员本机。安装异步执行，`GET /targets/{id}/ssh-installs/{install}` 查看状态与输出：

- **凭据：** 以主密钥信封加密，只在安装期间保存，结束后删除；`keep_credential=true` 时保留，供重装与升级使用。
- **主机密钥：** 给出 `host_key_fingerprint`（`SHA256:...`）时必须一致；省略时信任首次连接的主机密钥并记录，之后对同一主机的安装必须一致。
- **执行内容：** 先做预检（发行版、架构、内核、systemd、cgroup、磁盘、能否提权、curl），再执行与安装命令相同的脚本。一次性注册令牌经 SSH 会话的标准输入传给远端 shell，不出现在命令行；输出先跨块脱敏，再滚动保留末尾 16 KiB，运行期间的缓冲与最终保存的输出均受限；尚未接收完整的令牌前缀在输出快照中同样隐藏。
- **主机网络：** 主机需要能访问平台地址，用于下载安装脚本与 Node Agent。
- **连接与超时：** TCP 连接、SSH 握手和认证合计最多 20 秒；任务取消时立即关闭尚未完成握手的连接。握手成功后解除连接阶段的超时，安装会话受整体 15 分钟任务超时约束。
- **限制：** 同一目标同时只能有一个进行中的安装；超过 30 分钟仍未结束（例如控制面重启）的安装会被标记为失败。

成员机器的移除顺序是先删除自己的实例，再删除节点，最后删除目标；目标仍有节点或节点仍有未清除的实例（包括删除宽限期内的实例）时接口会拒绝。成员不能 `force` 立即清除，要等宽限期结束或由管理员立即清除（产品负责人 2026-11-05 确认，原待确认第 392 项）。租户管理员可以查看成员机器、节点状态与审计记录，但不能修改、封锁、排空、签发令牌、安装或删除成员机器。成员机器接入新节点时，租户管理员收到站内通知（类型 `member_target.node_registered`）；成员在桌面端经本机 SSH 安装（D-093），平台看不到安装失败，只有节点注册这一个可观察的事件。

关闭 `allow_member_ssh_targets` 只冻结成员新建目标、注册令牌、SSH 安装和新实例放置；已有节点与已经放置的实例继续连接、休眠、唤醒和重启。所有者仍可以在关闭期间清理自己的机器。

成员机器只用于实例规格开启了 `allow_member_ssh_targets` 的实例（只放所有者自己的实例），不受规格 `allowed_target_types` 限制。所有者在租户中被停用时机器冻结、不接纳新放置，恢复后照常；所有者账号被删除时平台删除其机器与节点记录，主机上的 Node Agent 需要自行卸载。

## 运行时布局

| 路径 | 内容 |
| --- | --- |
| `/var/lib/opengent/runtimes/<digest>/rootfs` | Runtime 镜像按 digest 展平后的只读 rootfs，多个实例共用。展平时经 `os.Root` 写入，镜像中的符号链接不能把写入引到目录之外；设备文件跳过，setuid / setgid 位去掉。下载完成后原子发布；并发发布复用已经完成的目录。不再被任何实例引用的目录按回收规则删除（见下一行） |
| `/var/lib/opengent/runtimes-unreferenced.json` | 展平 rootfs 的回收记录：各目录开始不被引用的时间。没有实例单元（含保留卷、尚未彻底删除的实例）引用超过平台设置 `node_image_gc` 的保留时间（默认 24 小时）后删除，被引用的 rootfs 永不删除（`ops-image-build.md`"节点侧镜像回收"） |
| `/var/lib/opengent/runtimes/.agent-packages/<sha256>/` | Agent 制品的节点缓存（平台开关"Agent CLI 来源"为"制品"时使用，`arch-platform.md`"Agent 制品"）：Node Agent 下载、校验 SHA-256 后解压，单元以 `BindReadOnlyPaths=` 只读挂到 `/opt/opengent/agents/<agent>/<version>`（挂载点经 `os.Root` 预先建在 rootfs 中；镜像中的链接指向 rootfs 之外时该制品不挂载；平台开关"镜像结构不合规时启动失败"打开时改为启动失败）。`--agent-package-reverify` / `OPENGENT_NODE_AGENT_PACKAGE_REVERIFY=1`（默认关）让 Node Agent 每次复用前按 `<sha256>.tree` 重新校验目录内容，不一致时重新下载。与 rootfs 同为 SELinux `bin_t`，rootfs 回收跳过它；没有实例单元引用且 7 天未使用的目录每小时回收。`--agent-package-dir` 可改位置（SELinux 主机上需要同样标为 `bin_t`） |
| `/var/lib/opengent/instances/<实例 ID>/` | 实例自己的文件：`home/`、`workspace/`（0700，属实例用户），`passwd`、`group`（把 agent / og-runtime 改为实例的 UID），`resolv.conf`（`127.0.0.53`），`hosts`，`env`（0600，平台下发的环境与身份，含引导令牌） |
| `/var/lib/opengent/systemd-instances.json` | 实例到 UID 槽位的分配记录 |
| `/etc/systemd/system/opengent-instance-<实例 ID>.service` | 实例单元。主要配置：`RootDirectory=`、`BindPaths=`（家目录与工作区）、`NetworkNamespacePath=`、资源限制（`CPUQuota`、`MemoryMax`、`TasksMax`）、`NoNewPrivileges` 与内核保护选项；能力集只保留 og-init 需要的几项 |
| `/run/netns/opengent-<短 ID>` | 实例的网络命名空间。主机重启后丢失，Node Agent 启动时重建 |
| `/var/lib/opengent-egress/policy.json` | 控制面下发的出站策略。实例以 `127.77.x.y` 标识 |

生命周期：

- **启动：** 拉取镜像，准备 UID、目录与账户文件，创建网络命名空间与出站入口，写入单元与环境文件，然后 `systemctl start`。已在运行的实例只更新文件，不重启。
- **休眠 / 停止：** `systemctl stop`，数据保留。
- **删除：** 先停止单元，停止失败则保留单元、出站入口、命名空间、实例目录、主机用户与 UID 分配，返回失败供重试；停止成功后才清理资源。

升级 Node Agent 后，已有运行中实例的挂载不会自动改变。需要通过平台停止并重新启动实例，使新生成单元的只读设置和私有 `/var/tmp` 生效。镜像缓存目录若存在但没有 `.opengent-complete` 标记，启动会安全报错；先确认该目录未被任何实例使用，再由管理员处理，不会自动递归删除。

## 出站

Node Agent 在每个实例的网络命名空间里创建出站入口，与实例主动隧道的约定相同（D-061）：

| 入口 | 地址 |
| --- | --- |
| DNS | `127.0.0.53:53`（UDP / TCP） |
| 透明转发 | `127.0.0.2:80` / `:443`，按 SNI / Host 转发 |
| CONNECT | `127.0.0.1:3128`，即实例的 `OPENGENT_EGRESS_PROXY` |

规则判定、私有地址与云元数据拒绝都用 Docker 目标出站代理的同一份代码；连接从主机命名空间发起。命名空间里没有其他接口，不经入口的连接没有路由。拦截记录保存在 Node Agent 内存中的日志里，由 BlockCollector 上报控制面。收到第一份策略之前，所有出站都被拒绝。

## 排障

- 实例日志：`journalctl -u opengent-instance-<实例 ID>`；Node Agent 日志：`journalctl -u opengent-node`。
- 实例单元反复以 `status=203/EXEC` 重启：多半是 SELinux 拒绝执行（`ausearch -m AVC` 中有 `init_t` 对 `var_lib_t` 的 `execute` 拒绝）。检查 `ls -Z <数据目录>/runtimes` 是否为 `bin_t`，不是时重新运行安装脚本，或手动执行 `semanage fcontext -a -t bin_t '<数据目录>/runtimes(/.*)?' && restorecon -R <数据目录>/runtimes`。
- 在实例中执行命令（以实例用户身份）：
  ```
  sudo nsenter -t $(systemctl show -p MainPID --value <单元>) -m -n -r -w -S <UID> -G <UID> sh
  ```
  UID 可以用 `stat -c %u /var/lib/opengent/instances/<id>/home` 查看。
- `ogctl e2e-m1a ssh-target` 创建 SSH 机器并输出注册参数；`ogctl e2e-m1a m2 --exec systemd --exec-host user@host` 在 SSH 实例上运行 M2 检查，覆盖出站负向、重建往返与休眠唤醒。

## 卸载

`uninstall-node.sh`（以 root 执行）停止并删除 `opengent-node` 服务与二进制，默认保留实例单元、实例数据与节点身份。加 `--purge` 时同时删除本机全部 OpenGent 实例，不可恢复：实例单元、`/run/netns/opengent-*`、实例用户（UID ≥ 200000 的 `og-<短 ID>` 与 `og-<短 ID>-rt`）、数据目录下的 `instances/`、`runtimes/`、`systemd-instances.json`、`runtimes-unreferenced.json`、出站策略目录（`/var/lib/opengent-egress`）、节点身份（`/var/lib/opengent-node`），以及安装时添加的 SELinux 文件上下文规则。数据目录或状态目录不是默认值时用 `--data-dir`、`--state-dir` 指定。

## 已知限制

- 经 SSH 代为安装由控制面进程执行，控制面重启会中断进行中的安装，需要重新发起。
- 实例与主机共用内核：内核漏洞的影响范围是整台主机。只接入可信主机。
