# 沙箱平台目标运维

> 状态：有效
> 最后核对：2026-10-18（M2 U6：OpenSandbox 驱动）
> 关联代码：server/internal/provider/sandbox/、server/internal/service/target_sandbox.go、server/internal/lifecycle/provider.go、server/cmd/og-init/main.go、server/test/provider_conformance_opensandbox_integration_test.go

沙箱平台目标（`type=sandbox`）的模型、调度与生命周期见 `arch-platform.md`"沙箱平台目标"，出站见 `arch-egress.md`"实例主动隧道上的接入"。本文记录接入各平台时平台侧需要的配置与已知限制。驱动只有通过 Provider 一致性测试才注册：目前只有 `opensandbox`（自托管）。

## OpenSandbox（自托管）

平台以 OpenSandbox 的生命周期 API（`/v1/sandboxes`，认证头 `OPEN-SANDBOX-API-KEY`）管理沙箱：

- 创建：镜像为实例的 Runtime 版本，入口与 Runtime 镜像相同（`tini -- og-init`，OpenSandbox 在其前注入 execd，两者共存）；资源上限按实例规格；元数据 `opengent.instance` 标记实例；家目录与 Workspace 是两个命名卷（`og-<实例 ULID>-home` / `-workspace`，随沙箱删除）；不设置自动过期。
- 出站：创建时的网络策略为默认拒绝，只放行平台的注册服务、Tunnel Hub 与凭据代换端点（`tunnel.enroll_public_addr`、`tunnel.hub_public_addr`、`tunnel.credential_public_addr`，按主机与端口）。实例的其他出站经实例主动隧道交给 Gateway。
- 休眠为暂停（`/pause`，进程与数据保留），唤醒为恢复；失败的沙箱在下一次启动时删除并重建（命名卷保留）；清除时删除沙箱与命名卷。

OpenSandbox 服务端的要求（Docker 后端）：

- `[server].api_key` 必须设置（平台以它校验与调用）。
- `[docker].network_mode = "bridge"`（网络策略需要出站 sidecar）；`[docker].host_ip` 设为服务端访问沙箱发布端口的地址（服务端在容器中运行时通常是宿主机在默认网桥上的地址）。
- 沙箱必须能访问平台的 Tunnel Hub 与注册服务（上述公开地址）。

接入：租户管理员创建 `type=sandbox`、`driver=opensandbox`、`hosting=self-hosted` 的目标（Endpoint 为 OpenSandbox 服务地址、并发限额），再填写 API Key；校验通过后目标就绪，自有机器没有容量时实例调度到这里。

### 已知限制

- 实例证书保存在 og-runtime 的 0700 目录 `/var/lib/opengent-runtime`：OpenSandbox 没有 tmpfs 挂载，目录在沙箱的根文件系统上（由 og-init 创建并交给 og-runtime），随沙箱删除，不进入快照。
- OpenSandbox 的出站 sidecar 把实例的 DNS（53 端口）重定向到它自己的解析器，实例内 Runtime Agent 的回环 DNS（`127.0.0.53`，D-061）不会被使用；按域名的出站目前只对显式使用 CONNECT 入口（`127.0.0.1:3128`）的工具生效。
- K8s 后端与 gVisor 运行时尚未验证。

### 验证

`TestOpenSandboxConformance`（`OPENGENT_TEST_OPENSANDBOX=1`，在 Linux 测试容器中运行）：以 Docker 后端的 OpenSandbox release-1.1.1 运行 Provider 一致性测试——创建、幂等、经实例主动隧道访问 Runtime Agent、暂停后数据保留、恢复后家目录与 Workspace 完整、删除后沙箱与命名卷都不存在。
