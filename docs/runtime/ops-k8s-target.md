# K8s / K3s 执行目标运维

> 状态：有效
> 最后核对：2026-10-18（M2 N2：K3s 上启用 gVisor）
> 关联代码：server/internal/provider/k8s/、server/internal/operator/clusterinfo.go、server/internal/domain/instance.go、deploy/helm/opengent-operator/

接入方式（模式 A：Operator；模式 B：API 直连）见 `guide-admin-tenant.md`，平台侧原理见 `arch-platform.md`。本文记录集群侧需要管理员完成的配置；资源映射、两种模式的完整运维说明随 M2 E3 补充。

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

5. 验证：以 `runtimeClassName: gvisor` 运行一个 busybox Pod，`uname -r` 输出 `4.19.0-gvisor`、`dmesg` 第一行为 `Starting gVisor...`。Operator 在下一次集群信息上报（1 分钟内）后，机器详情的 RuntimeClass 列表出现 `gvisor (runsc)`。

### 已知限制

- Codex 在 `workspaceWrite` 沙箱中执行命令使用 bubblewrap，gVisor 中无法配置其网络命名空间（`bwrap: loopback: Failed RTM_NEWADDR`），这类命令失败；T3 的"完全访问"模式与逐条审批后执行的命令不受影响。降级方式待决定（`plan-m2-k8s-reliability.md` 第六节事项 13）。
- T3、Claude Code、git、Python、Node、无头 Chrome（浏览器预览）在 gVisor 中可用（2026-10-18，gVisor release-20260727，systrap）。
