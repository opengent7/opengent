# 沙箱平台目标运维

> 状态：有效
> 最后核对：2026-10-19（M2 U6：OpenSandbox Kubernetes 后端 + gVisor，`egress_policy=cluster`）
> 关联代码：server/internal/provider/sandbox/、server/internal/service/target_sandbox.go、server/internal/lifecycle/provider.go、server/cmd/og-init/main.go、server/test/provider_conformance_opensandbox_integration_test.go、server/test/provider_conformance_e2b_integration_test.go、server/internal/service/sandbox_renew.go

沙箱平台目标（`type=sandbox`）的模型、调度与生命周期见 `arch-provider.md`"沙箱平台目标"，出站见 `arch-egress.md`"实例主动隧道上的接入"。本文记录接入各平台时平台侧需要的配置与已知限制。驱动只有通过 Provider 一致性测试才注册：目前为 `opensandbox`（自托管）与 `e2b`（E2B Embed 与 CubeSandbox 上通过）。

## OpenSandbox（自托管）

平台以 OpenSandbox 的生命周期 API（`/v1/sandboxes`，认证头 `OPEN-SANDBOX-API-KEY`）管理沙箱：

- 创建：镜像为实例的 Runtime 版本，入口与 Runtime 镜像相同（`tini -- og-init`，OpenSandbox 在其前注入 execd，两者共存）；资源上限按实例规格；元数据 `opengent.instance` 标记实例；家目录与 Workspace 是两个命名卷（`og-<实例 ULID>-home` / `-workspace`，随沙箱删除）；不设置自动过期。
- 出站：创建时的网络策略为默认拒绝，只放行平台的注册服务、Tunnel Hub 与凭据代换端点（`tunnel.enroll_public_addr`、`tunnel.hub_public_addr`、`tunnel.credential_public_addr`，按主机与端口）；目标的 `egress_policy=cluster` 时不下发网络策略，由管理员在集群中限制（见下文"Kubernetes 后端与 gVisor"）。实例的其他出站经实例主动隧道交给 Gateway：OpenSandbox 的出站组件会截走实例的 DNS，Agent 进程经 `HTTPS_PROXY`（Runtime Agent 的 CONNECT 入口）出站，明文 HTTP 的转发代理请求不可用（`arch-egress.md`）。
- 休眠为暂停（`/pause`；Docker 后端保留进程，Kubernetes 后端把容器提交为镜像后删除 Pod，数据在 PVC 中），唤醒为恢复；暂停后平台又报告运行（Kubernetes 后端提交镜像失败）时休眠操作立即失败；失败的沙箱在下一次启动时删除并重建（卷由创建它的沙箱带走，重建后是空卷，见"已知限制"）；清除时删除沙箱与命名卷。

OpenSandbox 服务端的要求（Docker 后端）：

- `[server].api_key` 必须设置（平台以它校验与调用）。
- `[docker].network_mode = "bridge"`（网络策略需要出站 sidecar）；`[docker].host_ip` 设为服务端访问沙箱发布端口的地址（服务端在容器中运行时通常是宿主机在默认网桥上的地址）。
- 沙箱必须能访问平台的 Tunnel Hub 与注册服务（上述公开地址）。

接入：租户管理员创建 `type=sandbox`、`driver=opensandbox`、`hosting=self-hosted` 的目标（Endpoint 为 OpenSandbox 服务地址、并发限额），再填写 API Key；校验通过后目标就绪，自有机器没有容量时实例调度到这里。

### Kubernetes 后端与 gVisor

以 OpenSandbox 1.1.1 的 Helm Chart（`manifests/charts/opensandbox`，控制器 + 服务端）安装在集群中，`[runtime].type = "kubernetes"`、`workload_provider = "batchsandbox"`，`[secure_runtime]` 为 `type = "gvisor"`、`k8s_runtime_class = "gvisor"`。服务端版本必须与控制器 Chart 同一个发布（旧版 Chart 缺少新版服务端需要的 RBAC，凭据校验返回 503）。

- 网络策略：OpenSandbox 的出站 sidecar 需要 iptables nat 表，gVisor 不支持，服务端拒绝带 `networkPolicy` 的创建请求（400）。这种部署创建目标时选择 `egress_policy=cluster`（只用于 OpenSandbox），平台不下发网络策略；管理员在沙箱命名空间中用 NetworkPolicy 只放行平台的注册服务、Tunnel Hub 与凭据代换端点。实例的元数据会成为 Pod 标签，按 `opengent.instance` 选择 Pod，避免影响 OpenSandbox 自己的任务（例如提交镜像的 Pod 要访问镜像仓库）。平台地址经 DNAT 发布时（Docker 发布端口、NodePort），网络策略看到的是 DNAT 之后的地址与端口，两者都要放行：

  ```yaml
  apiVersion: networking.k8s.io/v1
  kind: NetworkPolicy
  metadata:
    name: opengent-sandbox-egress
    namespace: opensandbox-dataplane        # [kubernetes].namespace
  spec:
    podSelector:
      matchExpressions: [{key: opengent.instance, operator: Exists}]
    policyTypes: [Egress]
    egress:
      - to: [{ipBlock: {cidr: 203.0.113.10/32}}]   # 平台公开地址
        ports: [{protocol: TCP, port: 8443}, {protocol: TCP, port: 8444}, {protocol: TCP, port: 8446}]
  ```

  实例的出站规则仍由 Gateway 执行（Agent 进程经 CONNECT 入口）；集群的网络策略保证绕过 CONNECT 入口的连接（包括 DNS）到不了平台以外的地址。
- 休眠：控制器把容器提交为镜像并推送到 `controller.snapshot.registry`，恢复时从那里拉取；K3s 上 `controller.snapshot.containerdSocketPath` 必须设为 `/run/k3s/containerd/containerd.sock`（默认路径在装有 Docker 的主机上会连到 Docker 的 containerd），节点必须能以镜像仓库要求的方式（HTTP 时在 `registries.yaml` 中声明）拉取快照镜像。
- 家目录与 Workspace 是自动创建的 PVC（默认存储类），随沙箱删除。

### 已知限制

- 卷以 `deleteOnSandboxTermination=true` 创建，OpenSandbox 删除创建它的沙箱时一并删除：沙箱进入 Failed 后删除重建会丢失家目录与 Workspace（平台的重建走快照恢复，不受影响）。OpenSandbox 没有单独删除卷的接口，暂不改为保留。
- Kubernetes 后端的暂停把容器提交为镜像：用 runc 时根文件系统上的实例证书会进入快照镜像（恢复后由新证书取代）；用 gVisor 时根文件系统的改动不会被提交。恢复后驱动经服务端代理调用沙箱内的 execd，把这次启动签发的引导令牌写入 `/var/lib/opengent-runtime/identity/bootstrap-token`（og-runtime 所有，0600），Runtime Agent 没有证书时优先使用它。 注册前将文件原子移为同目录的 `bootstrap-token.pending`，注册取消、失败或证书保存失败时保留该文件供重启继续使用；证书保存成功后只删除本次使用的 pending 文件，注册期间新补发的 `bootstrap-token` 保留。

- 实例证书保存在 og-runtime 的 0700 目录 `/var/lib/opengent-runtime`：OpenSandbox 没有 tmpfs 挂载，目录在沙箱的根文件系统上（由 og-init 创建并交给 og-runtime），随沙箱删除，不进入快照。
- OpenSandbox 的出站 sidecar 把实例的 DNS（53 端口）重定向到它自己的解析器，实例内 Runtime Agent 的回环 DNS（`127.0.0.53`，D-061）不会被使用；按域名的出站目前只对显式使用 CONNECT 入口（`127.0.0.1:3128`）的工具生效。

### 验证

`scripts/e2e-m1a.sh` 的 `E2E_TARGET=opensandbox`：不设置 `E2E_OPENSANDBOX_ENDPOINT` 时在本机启动 Docker 后端；设置 `E2E_OPENSANDBOX_ENDPOINT`、`E2E_OPENSANDBOX_KEY_FILE`（与 `E2E_OPENSANDBOX_EGRESS_POLICY=cluster`、`E2E_OPENSANDBOX_EXEC=opensandbox-k8s`）时使用已部署的 OpenSandbox。2026-10-19 在家用测试机上 Docker 后端通过成员 Web 用例与 M2 检查，K3s 1.36 上的 Kubernetes 后端 + gVisor 通过 M2 检查。

`TestOpenSandboxConformance`（`OPENGENT_TEST_OPENSANDBOX=1`，在 Linux 测试容器中运行）：以 Docker 后端的 OpenSandbox release-1.1.1 运行 Provider 一致性测试——创建、幂等、经实例主动隧道访问 Runtime Agent、暂停后数据保留、恢复后家目录与 Workspace 完整、删除后沙箱与命名卷都不存在。

## E2B 协议（E2B 云、E2B Embed、CubeSandbox）

平台以 E2B API（认证头 `X-API-KEY`）管理沙箱，按 E2B 官方行为实现，兼容实现的差异在驱动内处理：

- 模板：E2B 的沙箱由模板创建，CPU 与内存由模板决定。平台按"Runtime 镜像 × 规格"命名模板（`opengent-<镜像摘要>-c<vCPU>-m<MiB>`），用目标自己的 API Key 构建（平台不持有各沙箱平台的构建凭据）：凭据校验通过后后台构建默认 Runtime 版本 × 租户默认规格；其他组合在实例首次启动时构建，构建期间实例停在启动中，失败按启动失败处理。构建状态显示在机器详情中。Runtime 镜像必须能被平台拉取。
- 启动：沙箱以 `autoPause` 创建（单次运行到期时暂停而不是销毁），元数据 `opengent.instance` 标记实例。模板的启动命令在构建期执行并随快照保存，看不到创建时的变量，因此平台在创建或恢复后经 envd（沙箱内 49983 端口，经平台的沙箱流量入口）以 root 启动 og-init，已在运行时不重复启动。
- 沙箱流量入口：E2B 云按官方约定推导（`https://sandbox.<域名>`）；自托管平台必须在目标上填写 `sandbox_url`（E2B Embed 为 client-proxy 的 `http://<主机>:3002`）。
- 传输安全：E2B Embed 只提供 HTTP。`e2b` 目标的 Endpoint 与沙箱流量地址只允许 https，或私有 / 回环 IP 上的 http（平台 API Key 与 envd 令牌不经公网明文传输）。
- 出站：`denyOut 0.0.0.0/0`，只放行平台的注册服务、Tunnel Hub 与凭据代换端点的主机（E2B 的出站规则不区分端口）。主机名同时按创建时解析出的 IPv4 地址放行：E2B 按 SNI / Host 匹配域名规则，而实例连接平台时 TLS 的服务名是平台证书名（`tunnel.server_name`），不一定等于主机名。
- **平台地址必须是公网地址**：E2B 固定拒绝沙箱访问私有与本地地址段（`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`100.64.0.0/10`、回环、链路本地），放行规则不能覆盖。`tunnel.enroll_public_addr`、`tunnel.hub_public_addr`、`tunnel.credential_public_addr` 解析到私有地址时，E2B 上的实例连不上平台、一直停在启动中。
- 休眠为暂停（保留文件系统与内存），唤醒为恢复；删除即删除沙箱与数据，没有独立的数据卷。
- 续期：控制面每 5 分钟把运行中实例的剩余时长重置为 1 小时；续期失败时平台到期自动暂停，下一次进入实例时唤醒。

### CubeSandbox（E2B 兼容实现）

驱动自动识别 CubeSandbox 的方言，目标的驱动仍是 `e2b`：

- 模板：CubeSandbox 没有 E2B 的 `/v3/templates`；返回 404 时改用它的 `POST /templates`（CPU 毫核、内存 MiB、可写层按磁盘规格，主进程为镜像中的 envd，探针 `49983 /health`），模板详情只有 `status`。CubeSandbox 不会为镜像注入 envd，Runtime 镜像自带一份（`/usr/bin/envd`，取自 `cubesandbox-base`，E2B 上会被 E2B 自己的 envd 覆盖）。明文仓库在 CubeSandbox 中需要 `http://` 前缀，驱动只对回环地址上的仓库自动加（开发与测试用）。
- 沙箱流量：目标的 `sandbox_url` 填 CubeProxy 的明文入口（单机版为宿主机的 80 端口，例如 `http://<主机>:80`）。CubeProxy 当前版本对 `E2b-Sandbox-*` 请求头路由返回 400，驱动在 400 且平台返回了沙箱域名时改按 `Host: 49983-<沙箱>.<域名>` 重试。
- 出站：CubeSandbox 同样默认拒绝私有地址段，但显式的放行规则可以覆盖，因此平台地址可以是内网地址（与 E2B 不同）。
- 鉴权：CubeSandbox 默认不启用鉴权，任何 Key 都能通过；生产环境用 `AUTH_CALLBACK_URL` 接入鉴权回调后再填写 API Key。
- 单机版的 `cube-dev` 网卡占用 `192.168.0.0/18`，与使用该网段的局域网冲突（宿主机访问不到这些地址）；部署前确认网段。

E2B Embed 的主机要求见其文档（KVM、`/dev/net/tun`、内核 ≥ 6.8：模板构建使用 overlayfs 的 `lowerdir+`，6.1 内核上构建失败）。

### 验证

2026-10-18：在家用测试机上的 Ubuntu 24.04 虚拟机（内核 6.8，嵌套 KVM，6 vCPU / 10 GiB）中部署 E2B Embed（v0.14 API、编排器 v0.16），`TestE2BConformance` 全部通过（快照步骤同其他目标跳过）：由 Runtime 镜像构建模板（首次约数分钟）、创建（之后约 0.5 秒）、幂等、经实例主动隧道访问 Runtime Agent、暂停后数据保留、恢复后数据完整、删除与续期。测试平台以 E2B 不拒绝的地址（虚拟机上的 `198.18.0.1`）公布。2026-10-19：同一台虚拟机中部署 CubeSandbox 单机版（v0.7.3，`/data/cubelet` 为 80 GB XFS 数据盘，启用鉴权回调），`TestE2BConformance` 全部通过（模板经 CubeSandbox 的模板接口由 Runtime 镜像构建，约 1 分钟；平台地址为虚拟机的内网地址并显式放行）；随后 E2B Embed 用同一份驱动与镜像重跑，仍全部通过。

`TestE2BConformance`：环境变量 `OPENGENT_TEST_E2B_ENDPOINT`、`OPENGENT_TEST_E2B_SANDBOX_URL`、`OPENGENT_TEST_E2B_API_KEY`、`OPENGENT_TEST_E2B_IMAGE`（平台能拉取的 Runtime 镜像）与 `OPENGENT_TEST_E2B_PLATFORM_HOST`（沙箱访问测试平台用的宿主机地址）指定平台时运行，覆盖创建（含模板构建）、幂等、经实例主动隧道访问、暂停后数据保留、恢复后数据完整、删除与续期。
