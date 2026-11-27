# K8s / K3s 执行目标运维

> 状态：有效
> 最后核对：2026-11-27（D-115：Pod 无法调度时等待 `scheduleTimeout`（默认 10 分钟）再失败并撤回 Pod；Operator 上报每个节点已请求的资源与非实例 Pod 的占用）。此前 2026-10-26（Operator 在连接期间每分钟重新读取集群信息，RuntimeClass 增删后 1 分钟内上报；早于该日期的 Operator 只在连接时上报，要重启 Operator）。此前同日（Kata 集群兼作自定义镜像构建机时的两项 Kata 配置，见 ops-image-build.md）。此前 2026-10-24（凭据告警显示在机器详情的凭据卡片中，只在开启构建服务时通知）。此前 2026-10-23（模式 B 隧道组件写入 `og-registry` 拉取 Secret 的权限与凭据检查告警）。此前 2026-10-20（Kata：kata-deploy 安装的 handler 映射与真实验证）
> 关联代码：server/internal/provider/k8s/、server/internal/operator/、server/internal/service/k8s_api.go、server/internal/domain/instance.go、server/internal/operator/clusterinfo.go、deploy/helm/opengent-operator/

接入步骤（模式 A：Operator；模式 B：API 直连）见 `guide-admin-tenant.md`，两种模式的原理与资源映射见 `arch-k8s.md`，Operator Chart 的参数见 `ops-deploy-helm.md`"执行目标集群：Operator"。本文记录集群侧需要管理员完成的配置与排障。

## 集群要求

- **存储**：默认 StorageClass，支持动态供给 ReadWriteOnce 卷。每个实例一个 PVC（容量为规格的磁盘），停止与休眠时保留。
- **网络策略**：CNI 必须执行 NetworkPolicy。实例的出站隔离完全依赖 NetworkPolicy（只放行集群内的出站代理），不执行策略的 CNI 上实例可以直接访问外网。K3s 内置的网络策略控制器默认开启；只装 Flannel、关闭了策略控制器的集群不满足。
- **可达性**：Operator（模式 A）或隧道组件（模式 B）能访问平台的注册服务与 Tunnel Hub；出站代理能访问外网与平台的凭据代换端点、对象存储（快照）；节点能拉取 Runtime 镜像与组件镜像。
- **安全**：实例命名空间的 Pod Security 为 `baseline`（og-init 需要 SETUID / SETGID，`restricted` 不满足）。gVisor 等沙箱等级见下文。
- 已验证：OrbStack Kubernetes（模式 A 与模式 B，`make e2e-m2`）、K3s 1.36 单节点（模式 A 与模式 B，gVisor，§8.3.3 全部条目，2026-10-19）。

产品负责人已认可家用测试机（8C16G / Debian 12 / 单节点 K3s 1.36.1 + gVisor）的既有结果作为 M2 E2 验收（D-069）。各用例的实际环境沿用归档计划 E2 记录；这项确认不改变原记录的测试范围。

## 接入、升级与移除

- 模式 A：机器向导给出的 `helm upgrade --install` 命令（注册令牌经 `--set-file` 从临时文件读取，或预先放进 Secret 用 `registration.existingSecret`）。注册令牌只在首次注册时使用，之后身份保存在 `opengent-operator-identity`；升级时去掉令牌参数重新执行同一命令。内网环境把 `image.registry` 指向镜像仓库的同步副本（Operator 与出站代理共用）。移除：`helm uninstall opengent-operator -n opengent-system` 后删除命名空间；实例命名空间（`og-<租户>-<项目>`）与其中的 PVC 不归 Chart 管理，卸载 Chart 不会删除实例数据；先在平台中删除实例（调和会删除实例资源），再卸载。
- 模式 B：在集群中执行向导给出的 RBAC 清单，再提交 Token 与 CA。隧道组件与出站代理由平台部署和升级，镜像默认与平台同版本；内网环境由平台运维设置 `tunnel.k8s_operator_image` / `tunnel.k8s_egress_image`。平台升级后 RBAC 清单可能增加权限（例如隧道组件停止实例时删除 Pod 的权限；2026-10-23 起隧道组件写入自定义镜像拉取 Secret `og-registry` 的权限，限定为这一个名字的 `create` / `patch`，平台账号核对它用的 `subjectaccessreviews` `create`），从机器详情重新获取并执行清单。新增的这类权限不计入凭据健康检查：缺少时机器保持就绪，凭据检查只给出告警（机器详情的凭据卡片显示，`K8sCredentialCheck.warnings`），平台开启了自定义镜像构建服务时另通知租户管理员。移除机器后平台停止调和，`opengent-system` 中的组件与 RBAC 由管理员删除。

## 排障

```bash
kubectl get agentinstances -A                                   # 期望状态与阶段（Running / Stopped / Failed）
kubectl get pods -A -l app.kubernetes.io/managed-by=opengent -o wide
kubectl -n opengent-system logs deploy/opengent-operator        # 模式 A；模式 B 为 deploy/opengent-tunnel
kubectl -n opengent-system logs ds/opengent-egress              # 出站代理：被拦截的请求
kubectl -n og-<租户>-<项目> describe pod ins-<实例 ULID>-0
```

| 现象 | 原因与处理 |
| --- | --- |
| 实例失败，原因为镜像拉取失败 | 节点不能拉取 Runtime 镜像：检查镜像仓库可达性与凭据 |
| 实例一直在启动中，PVC 为 Pending | 没有默认 StorageClass 或供给失败 |
| 实例一直在启动中，操作显示"等待调度"（`UNSCHEDULABLE`） | Pod 暂时不能被调度：集群剩余资源被其他负载占用、单个节点放不下规格，或沙箱等级要求的 RuntimeClass 不存在。`describe pod` 的事件给出调度器的说明；等待期间释放资源或扩容后自动继续，也可以在操作详情中取消 |
| 实例失败，原因 `NO_CAPACITY`，消息为调度器的说明 | Pod 在调度等待时间内（模式 A 为 Chart 的 `scheduleTimeout`，即 `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT`；模式 B 为控制面的 `lifecycle.schedule_timeout`；默认都是 10 分钟）没有被调度，Pod 已撤回、PVC 保留：处理上一行的原因后重新启动。节点自动扩缩器加节点较慢时调大等待时间 |
| 机器一直未就绪（模式 A） | Operator 不能访问注册服务 / Tunnel Hub，或注册令牌已过期（24 小时）：重新生成安装命令 |
| 机器变为未就绪（模式 B） | 凭据校验失败（Token 吊销、权限收回）：按机器详情列出的缺少权限补齐后重新校验 |
| 使用自定义镜像的实例失败，原因 `REGISTRY_SECRET_FORBIDDEN`（模式 B） | RBAC 清单早于 2026-10-23，隧道组件不能写入 `og-registry`：重新获取并执行清单后重新启动实例；标准镜像的实例不受影响 |
| 隧道组件缩容为 0 后又恢复（模式 B） | 凭据健康且平台仍在调和时，后续约 30 秒的调和周期会重新部署组件；这是已认可的自愈行为（D-069）。缩容不能维持断开，不能用该现象作为持续网络中断恢复的实测证据 |
| 实例能直接访问外网 | CNI 没有执行 NetworkPolicy（见"集群要求"） |

## gVisor（沙箱等级 L2）

实例规格的沙箱等级为 `gvisor` 时，实例 Pod 使用 handler 为 `runsc` 的 RuntimeClass（名称不限）。Operator / 平台从集群读取 RuntimeClass，把各 handler 上报为节点的沙箱运行时；集群没有 `runsc` 的 RuntimeClass 时，`gvisor` 规格的实例不会调度到该集群。集群中的每个可调度节点都必须安装 gVisor：RuntimeClass 只声明 handler，没有安装的节点上 Pod 会创建失败。

### K3s

1. 在每个节点安装 `runsc` 与 `containerd-shim-runsc-v1`（gVisor 发布页的二进制，放到 `/usr/local/bin`）。
2. 写 gVisor 配置 `/etc/containerd/runsc.toml`（systrap 平台不需要 KVM）：

   ```toml
   [runsc_config]
     platform = "systrap"
   ```

3. 在 K3s 的 containerd 配置模板中增加 `runsc` 运行时。K3s 2.x 的 containerd 使用 `config-v3.toml.tmpl`，路径为 `<data-dir>/agent/etc/containerd/config-v3.toml.tmpl`（默认 data-dir 为 `/var/lib/rancher/k3s`）：

   ```toml
   {{ template "base" . }}

   [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc]
     runtime_type = "io.containerd.runsc.v1"

   [plugins.'io.containerd.cri.v1.runtime'.containerd.runtimes.runsc.options]
     TypeUrl = "io.containerd.runsc.v1.options"
     ConfigPath = "/etc/containerd/runsc.toml"
   ```

4. 重启 K3s（`systemctl restart k3s` 或 `k3s-agent`），创建 RuntimeClass：

   ```yaml
   apiVersion: node.k8s.io/v1
   kind: RuntimeClass
   metadata:
     name: gvisor
   handler: runsc
   ```

5. 验证：以 `runtimeClassName: gvisor` 运行一个 busybox Pod，`uname -r` 输出 `4.19.0-gvisor`、`dmesg` 第一行为 `Starting gVisor...`。Operator 每分钟重新读取集群信息，有变化时重新上报（1 分钟内），之后机器详情的 RuntimeClass 列表出现 `gvisor (runsc)`。

### 验证情况

- T3、Claude Code、Codex、git、Python、Node、无头 Chrome（浏览器预览）在 gVisor 中可用（2026-10-18，gVisor release-20260727，systrap）；成员 Web、断线恢复、休眠唤醒、Runtime 同步的真实端到端用例在 gVisor 实例上通过。
- 平台模式下 T3 不启用 Agent 自带的内层沙箱（Codex 的 bubblewrap 在容器与 gVisor 中都无法创建所需的命名空间），隔离由实例边界提供，因此不受 gVisor 影响；T3 的审批模式照常生效。

## Kata（沙箱等级 L3）

实例规格的沙箱等级为 `kata` 时，实例 Pod 运行在 Kata Containers 的轻量虚拟机中（独立内核）。Kata 只用于 Kubernetes 目标，Docker 规格不能选 `kata`。

- **节点要求：** 每个可调度节点都要有硬件虚拟化（`/dev/kvm`）与 `/dev/vhost-vsock`。
- **安装：** 用上游的 kata-deploy Chart（K3s 示例）：
  ```
  helm install kata-deploy oci://ghcr.io/kata-containers/kata-deploy-charts/kata-deploy --version 4.2.0 \
    -n kube-system --set k8sDistribution=k3s --wait
  ```
  安装后有 `kata-qemu`、`kata-clh` 等 RuntimeClass。
- **调度：** 平台按以下顺序选择 handler：`kata-runtime`、`kata`、`kata-qemu`、`kata-clh`、`kata-qemu-runtime-rs`、`kata-clh-runtime-rs`、`kata-dragonball`。只要集群有其中之一，Operator 就把 `kata-runtime` 上报为节点的沙箱运行时，创建实例时映射到优先级最高的 RuntimeClass。机密计算（TDX / SNP / SE）、GPU 与 Firecracker 变体需要专门的硬件或快照器，不会自动选用。
- **验证：**
  - 以 `runtimeClassName: kata-qemu` 运行一个 busybox Pod，`uname -r` 显示 Kata 客户机内核，与主机内核不同。
  - 2026-10-20 在办公测试机（Debian 13、K3s 1.36、Kata 4.2.0）上验证：实例 Pod 以 `kata-qemu` 运行，`ogctl e2e-m1a m5` 的真实 Runtime 检查（成员凭据兑换、受控访问只读与吊销）通过。
- **用作镜像构建机：** rootless BuildKit 在 Kata 中还需要 virtiofsd `--xattr` 与 `emptydir_mode = "block-plain"`（只影响落盘的 emptyDir，实例不受影响），见 `ops-image-build.md`"准备 K8s / K3s 构建机"第 4 步；2026-10-26 在同一测试机上验收通过。
