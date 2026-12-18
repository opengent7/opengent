# K8s / K3s 执行目标运维

> 状态：有效
> 最后核对：2026-12-18（补充 K8s 容器显式 `IfNotPresent` 拉取策略与 L3 Kata 宿主机调优与冷启动基准指南）
> 关联代码：`server/internal/provider/k8s/`、`server/internal/operator/`、`server/internal/service/`、`deploy/helm/opengent-operator/`、`deploy/k8s/admission-policies.yaml`、`deploy/k8s/admission-policies.static.yaml`

接入步骤（模式 A：Operator；模式 B：API 直连）见 `guide-admin-tenant.md`，两种模式的原理与资源映射见 `arch-k8s.md`，Operator Chart 的参数见 `ops-deploy-helm.md`"执行目标集群：Operator"。本文记录集群侧需要管理员完成的配置与排障。

## 集群要求

- **存储**：默认 StorageClass，支持动态供给 ReadWriteOnce 卷。每个实例一个 PVC（容量为规格的磁盘），停止与休眠时保留。
- **网络策略**：CNI 必须执行 NetworkPolicy。实例的出站隔离完全依赖 NetworkPolicy（只放行集群内的出站代理），不执行策略的 CNI 上实例可以直接访问外网。K3s 内置的网络策略控制器默认开启；只装 Flannel、关闭了策略控制器的集群不满足。
- **可达性**：Operator（模式 A）或隧道组件（模式 B）能访问平台的注册服务与 Tunnel Hub；出站代理能访问外网与平台的凭据代换端点、对象存储（快照）；节点能拉取 Runtime 镜像与组件镜像。
- **安全**：实例命名空间的 Pod Security 为 `baseline`（og-init 需要 SETUID / SETGID，`restricted` 不满足）。gVisor 等沙箱等级见下文。
- **PID 上限（强烈建议）**：Docker 目标已默认对每个实例强制 `--pids-limit 4096`，而 K8s 在 v1.38 `PerPodPIDLimit`（KEP-6063）稳定前依赖节点 kubelet 的 `podPidsLimit` 防止模型生成代码触发 fork bomb。请在每个工作节点显式配置 `podPidsLimit: 4096`（K3s 在 `/etc/rancher/k3s/config.yaml` 中加入 `kubelet-arg: ["pod-pids-limit=4096"]` 后重启节点；标准 kubelet 在 `KubeletConfiguration` 中设置 `podPidsLimit: 4096`），可用 `kubectl get --raw /api/v1/nodes/<节点名>/proxy/configz | jq .kubeletconfig.podPidsLimit` 核验。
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
| 节点 `kubectl drain` 长期阻塞 | Operator 多副本启用了 `PodDisruptionBudget`（`minAvailable: 1`）：确认至少存在 2 个 Ready 副本或先检查备副本事件后再驱逐 |
| Operator 或 `opengent-egress` Pod 因安全策略启动被拒 | 两者均要求非 root、只读根文件系统、`seccompProfile: RuntimeDefault`、`drop: [ALL]`；检查集群 Admission / OPA / Kyverno 策略是否拦截 |
| 临时（`ephemeral`）实例启动失败，提示无权限创建裸 Pod | 集群 RBAC 早于 `ephemeral` 轻量裸 Pod 路径：模式 A 升级 Operator Chart，模式 B 从机器详情重新获取并执行 RBAC 清单 |

## 安全准入护栏（ValidatingAdmissionPolicy）

为满足企业安全评审对集群级 RBAC 最小爆炸半径与实例底线的硬性约束，仓库提供 `ValidatingAdmissionPolicy` 护栏（需 K8s ≥ 1.30），包含两条互补策略：

1. **实例安全底线**（`opengent-instance-guardrails` / Helm 版 `opengent-operator-instance-guardrails` / 静态版 `opengent-instance-guardrails.static.k8s.io`）：通过不可篡改的 `matchConditions`（`request.namespace.startsWith('og-')`）锁定所有实例命名空间的 Pod `CREATE` 与 `pods/ephemeralcontainers` `UPDATE`，拒绝 `hostNetwork` / `hostPID` / `hostIPC`、`hostPath`、projected `serviceAccountToken` 卷、`hostPort`、`privileged: true`、`Unconfined` seccomp、`Unmasked` procMount、`automountServiceAccountToken != false`、`allowPrivilegeEscalation != false`、非只读根文件系统及白名单之外的 capabilities（容器须 `drop: [ALL]` 且仅允许 `SETUID`/`SETGID`/`CHOWN`/`FOWNER`）。
2. **账号作用范围**（`opengent-scope` / Helm 版 `opengent-operator-scope` / 静态版 `opengent-scope.static.k8s.io`）：把 `opengent-operator`、`opengent-platform`、`opengent-tunnel` 三个 ServiceAccount 的写权限在准入层死锁在 `og-*`、`opengent-system` 与 `opengent-builds` 命名空间内；强制 `og-*` 命名空间创建时携带 `managed-by=opengent`、`tenant-id`、`project-id` 与 `pod-security.kubernetes.io/enforce=baseline`，禁止更新时篡改或降级上述标签与任意 `pod-security.kubernetes.io/*` 标签；并在 `og-*` 中仅允许写入 `og-registry` 与 `*-bootstrap` Secret（关闭构建时可省略 `opengent-builds`）。

启用方式（**三选一**，三套策略对象名互相隔离，不会触发 Helm 所有权冲突，但切勿重复安装导致同一请求被多套策略重复评估）：
- **模式 A（Helm Chart，K8s ≥ 1.30）**：安装或升级时加 `--set admissionPolicies.enabled=true`（先灰度演练可配 `--set admissionPolicies.validationActions[0]=Warn`）；Chart 会随 `builds.enabled=false` 自动收掉 `opengent-builds` 豁免。
- **模式 B 或独立 API 安装（K8s ≥ 1.30）**：执行 `kubectl apply -f deploy/k8s/admission-policies.yaml`（推荐在模式 B 集群默认安装，以在准入层收口平台账号的集群级 `pods create` / `statefulsets create` 作用范围）。
- **K8s ≥ 1.37 防篡改静态清单（KEP-5793）**：将带保留后缀 `.static.k8s.io` 的 [admission-policies.static.yaml](../../deploy/k8s/admission-policies.static.yaml) 放入 kube-apiserver 的 `staticManifestsDir`（通过 `--admission-control-config-file` 配置 `ManifestBasedAdmissionControlConfig`）；策略在 API Server 接受任何 API 请求前加载生效，无法通过 Kubernetes API 删除或篡改（不可用 `kubectl apply -f` 安装）。

> 注意：若集群启用了 Istio / Linkerd / Vault 等会自动向 `og-*` 注入边车容器的 MutatingWebhook，且边车未设置 `readOnlyRootFilesystem: true`、`allowPrivilegeEscalation: false` 及 `capabilities.drop: [ALL]`，实例 Pod 将被 `instance-guardrails` 拦截；请排除 `og-*` 命名空间的边车注入或先以 `Warn` 模式验证。

## L1 User Namespaces（`hostUsers: false`，K8s v1.36 GA）

未启用 gVisor / Kata 的 L1（`runc`）实例中，`og-init` 需在容器内以 UID 0 切换至 `og-runtime` / `agent`。在满足以下条件的集群上，可为 L1 实例启用 Kubernetes User Namespaces（`hostUsers: false`），将容器内 UID 0 与宿主机 root 彻底脱钩：

- **节点与内核前提**：K8s ≥ 1.33（Beta 默认开启，v1.36 起 GA）、**Linux 内核 ≥ 6.3**、containerd ≥ 2.0（或 CRI-O ≥ 1.25）。由于 OpenGent 实例固定挂载 4 个内存 `emptyDir`（tmpfs），内核低于 6.3 的节点（例如 Debian 12 的 6.1、Ubuntu 22.04 的 5.15、RHEL 9 的 5.14）不支持 tmpfs idmapped mounts，开启后所有 L1 Pod 都会启动失败。
- **存储前提（集群级生效）**：该开关为集群级设置，节点上所有由 L1 实例使用的默认 StorageClass 底层文件系统都必须支持 idmapped mounts（如 ext4 / xfs / btrfs / tmpfs）；若集群混用不支持 idmapped mounts 的 CSI（如传统 NFS、CephFS、EFS），请勿开启此开关。
- **启用方式（仅模式 A）**：先确保 `AgentInstance` CRD 已更新至包含 `spec.hostUsers` 的版本（`kubectl apply -f deploy/helm/opengent-operator/crds/`；Helm 升级不会更新 `crds/`，若 CRD 缺失 `spec.hostUsers`，Operator 会 fail-closed 直接报错拒绝启动实例，绝不静默退回宿主机用户命名空间），再在模式 A 升级 Operator Chart 时传入 `--set security.l1UserNamespaces=true`（注入 `OPENGENT_OPERATOR_L1_USER_NAMESPACES=1`）。模式 B（API 直连）暂不支持此开关。
- **影响范围**：仅对未设置 `runtimeClassName` 的 L1（`runc`）实例生效；gVisor / Kata 实例自动忽略此配置，保持自身独立内核边界。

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
- **用作镜像构建机：** rootless BuildKit 在 Kata 中还需要 virtiofsd `--xattr` 与 `emptydir_mode = "block-plain"`（影响落盘的 emptyDir：`durable` 实例不受影响，`ephemeral` 临时实例同样受益），见 `ops-image-build.md`"准备 K8s / K3s 构建机"第 4 步；2026-10-26 在同一测试机上验收通过。

### 宿主机调优与冷启动基准（L3 实例工作节点）

默认 `overlayfs` + `virtio-fs` 下，T3 Runtime 启动阶段对 `/opt/t3/node_modules` 的大量小文件冷读会放大 FUSE 往返开销。对于专用或高频调度 L3（`kata`）实例的工作节点，可按以下宿主机侧配置优化 I/O 与冷启动延迟（均位于节点 containerd 与 Kata `config.d/` 片段，无需改动平台代码）：

- **containerd `devmapper` thin-pool 快照器**：将容器根文件系统以块设备直接透传进 Kata 客户机，避开 `virtio-fs` 对只读镜像层的逐文件元数据往返。
  - **强制开启块清零（多租户安全红线）**：创建 LVM thin-pool 与配置 containerd `devmapper` 插件时，**严禁设置 `skip_block_zeroing`**（即保持 LVM 默认块清零开启），防止释放后的 thin 块残留旧租户/旧实例数据。
  - **空间耗尽快速失败**：在 LVM thin-pool 开启 `--errorwhenfull y`（`lvchange --errorwhenfull y <vg>/<thinpool>`），并在 containerd `devmapper` 插件中设置 `error_if_no_space = true`（若使用 containerd 对应选项/内核 dm-thin 策略），避免 thin-pool 写满时 IO 静默挂起拖垮节点。
- **`block_device_cache_direct = true`（`O_DIRECT`）**：在所选 Kata handler 的 `config.d/` 片段中为 hypervisor 开启直通块设备 `O_DIRECT`，避免同一镜像块同时在客户机页缓存与宿主机页缓存双重记账，防止节点 cgroup 内存压力下 OOM 杀掉 Kata shim。
- **`emptydir_mode = "block-plain"`**：在 `[runtime]` 段启用块设备模式挂载落盘 `emptyDir`。OpenGent 的 `ephemeral` 临时实例将 `/home/agent` 与 `/workspace` 渲染为无 `subPath` 的独立磁盘 `emptyDir`，可直接受益于块设备 I/O 加速；内存型 `emptyDir`（tmpfs）与 PVC 不受此项影响。

Kata `config.d/` 示例（以 `kata-qemu` 为例，文件路径 `/opt/kata/share/defaults/kata-containers/runtimes/qemu/config.d/50-opengent-kata-tuning.toml`；新 Pod 生效，无需重启节点）：

```toml
[hypervisor.qemu]
# 对 devmapper 直通块设备启用 O_DIRECT，防止宿主机与客户机双重页缓存记账导致 shim OOM
block_device_cache_direct = true

[runtime]
# 加速 ephemeral 实例的落盘 emptyDir（/home/agent、/workspace 均不使用 subPath）
emptydir_mode = "block-plain"
```

> **警告：切勿在调度 `durable` 实例的工作节点上设置 `shared_fs = "none"`。** OpenGent 的 `durable` 实例 Pod 通过 `subPath`（`home` / `workspace`）挂载 `volumeMode: Filesystem` 的 PVC，该挂载路径依赖 `virtio-fs`；设置 `shared_fs = "none"` 会导致 `durable` 实例 Pod 启动失败。

#### L3 冷启动基准对比步骤

在将上述调优推广到生产 L3 节点池前，建议在同一硬件节点（或同规格对照节点）按以下步骤做前后基准对比：

1. **控制变量与预拉镜像**：在待测节点预先拉取同一 digest 固定的 Runtime 镜像（实例 Pod 已显式配置 `imagePullPolicy: IfNotPresent`，消除镜像拉取耗时干扰），并在每轮测试前执行 `sync && echo 3 > /proc/sys/vm/drop_caches` 清空宿主机页缓存，确保测量真实冷读。
2. **采集对照组（默认 `virtio-fs`）与实验组（`devmapper` + `O_DIRECT` + `block-plain`）**：使用同一 L3（`kata`）实例规格，各连续执行 ≥ 10 次**冷创建**（`POST /instances` → `Ready`）与**休眠唤醒**（`stop` → `start` → `Ready`）；同时记录实例内 `t3 serve` 启动到 `/.well-known/t3/desktop-readiness` 返回 HTTP `200`–`499`（就绪后常见为 `200`/`404`，非 `5xx`）的耗时（直接反映 T3 `node_modules` 冷读与 V8 加载开销）。
3. **汇总指标与功能核验**：对比两组样本的冷创建与唤醒 **P50 / P95** 延迟，以及启动期间宿主机 `containerd-shim-kata-v2` 进程 RSS 峰值（确认开启 `block_device_cache_direct = true` 后无双重页缓存膨胀）；最后各验证一个 `durable`（PVC `subPath`）与一个 `ephemeral`（`emptyDir`）实例均可正常读写 `/home/agent` 与 `/workspace` 并通过就绪探测。
