# Helm 部署

> 状态：有效
> 最后核对：2026-10-17（M2 H3：镜像与 Chart 发布；本地 OrbStack Kubernetes 1.36 验证）
> 关联代码：deploy/helm/opengent/、deploy/helm/opengent-operator/、.github/workflows/images.yml、server/internal/gateway/gateway.go、deploy/docker/Dockerfile、server/internal/store/store.go、server/internal/pki/pki.go

平台 Chart `deploy/helm/opengent` 部署控制面（server）、Gateway（含 Tunnel Hub 与 NodeControlService、Admin Web、用户 Web），以及可选的自带 PostgreSQL 与对象存储。执行目标集群的 Operator Chart 是 `deploy/helm/opengent-operator`（见下文"执行目标集群：Operator"）；多副本 Gateway 的隧道路由随 H2 提供。

## 安装

```bash
helm install opengent deploy/helm/opengent -n opengent --create-namespace \
  --set publicURL=https://opengent.example.com \
  --set envDomain=opengent-env.example.net \
  --set tunnel.enrollPublicAddr=tunnel.example.com:8443 \
  --set tunnel.hubPublicAddr=tunnel.example.com:8444 \
  --set tunnel.serverName=tunnel.example.com
```

- **HTTP 入口**：平台域名与实例泛域名（`*.{envDomain}`）都指向 Service `<release>-gateway`。可用 `ingress.enabled` + `ingress.hosts`，或把 `service.http.type` 设为 LoadBalancer；TLS 在 Ingress 终止时 `envScheme` 仍为 `https`。
- **节点接入**：注册（8443，`<release>-enroll`，指向 server）与隧道（8444，`<release>-hub`，指向 Gateway）是 TCP，默认 `service.tunnel.type=LoadBalancer`；节点访问到的地址写入 `tunnel.enrollPublicAddr` / `tunnel.hubPublicAddr`，`tunnel.serverName` 为节点校验的证书名。
- **数据库**：默认带一个单实例 PostgreSQL（`postgresql.enabled`）；生产建议外部高可用 PostgreSQL ≥ 15，设置 `database.url`（或放进 `secrets.existingSecret` 的 `database-url`）。server 启动时迁移，迁移由 PostgreSQL advisory lock 串行化，`server.replicas` 可以大于 1；server 与 Gateway 的 initContainer 分别等待数据库可连接、迁移创建应用角色，避免启动顺序导致的重启。
- **对象存储**：`objectstore.endpoint` 指向任意 S3 兼容服务（D-047），或 `objectstore.silo.enabled` 启用自带的 PGSTY Silo（AGPL-3.0，独立服务，D-049）。

## 执行目标集群：Operator

把 K8s / K3s 集群接入为执行目标（模式 A）：用 API 创建 `kubernetes` 类型的机器并生成注册令牌（Admin Web 的接入向导在 M2 K5 提供），在能访问该集群、装有 `curl` 与 `helm` 的终端执行响应中的安装命令：它把令牌写入临时目录，用 `curl` 从平台下载 Operator Chart（`{publicURL}/install/opengent-operator.tgz`，打包在 Gateway 镜像中，版本与平台相同；生产环境只允许 HTTPS），再执行 `helm upgrade --install opengent-operator <下载的 Chart> --namespace opengent-system --create-namespace --set-string platform.* … --set-file registration.token=…`。先下载再安装是因为 helm 直接安装 URL 时会先遍历本机配置的 Chart 仓库，任一仓库缺少索引缓存就会失败。内网环境可用控制面配置 `tunnel.operator_chart` 改为自己的 Chart 仓库或 OCI 地址，此时由 helm 获取并带 `--version` 固定为控制面的版本。

- 必须装在 `opengent-system`：实例的 NetworkPolicy 只放行该命名空间的入站，Chart 在其他命名空间安装时直接失败。
- CRD `AgentInstance` 位于 Chart 的 `crds/`，由 Helm 在首次安装时创建（升级不修改 CRD，CRD 变更时需先 `kubectl apply -f crds/`）。卸载 Chart 不删除 CRD 与实例命名空间。
- 默认两个副本以 Lease 选主；只有主副本调和实例并连接 Tunnel Hub。Operator 需要能访问 `platform.enrollAddr`（首次注册）与 `platform.hubAddr`，地址与证书名同 Node Agent 的安装参数。
- 身份保存在 Secret `opengent-operator-identity`（注册后令牌即失效）。迁移到另一个平台：卸载 Chart、删除该 Secret，用新令牌重新安装。
- Operator 镜像仓库 `opengent/operator` 必须是公开的（与其他平台镜像一致），否则集群匿名拉取失败（`ImagePullBackOff`）；私有仓库需要通过 `image.pullSecrets` 提供凭据。
- 本地验证：OrbStack Kubernetes 1.36 上平台 Chart + Operator Chart，安装后 5 秒内机器 `Ready`；在其上创建实例（真实 Runtime 镜像）约 12 秒 `running`，停止、启动、休眠、唤醒、删除与到期清除均正常；删除主副本 Pod 后新的主副本接管，实例 Pod 不变、资源无重复。

## 发布

CI 工作流 `images` 在 main 与 `v*` 标签上把多架构镜像 `{server,gateway,node,egress,operator}:{版本}` 推送到 `registry.cn-hangzhou.aliyuncs.com/opengent`（D-047）。镜像标签即二进制版本：标签构建为 `v0.2.0`，main 上的构建为短提交号（另有 `latest`）。

- **Operator Chart** 在构建 Gateway 镜像时打包进 `/opt/opengent/install/opengent-operator.tgz`（由 `/install/opengent-operator.tgz` 提供）：Chart 版本 `v0.2.0` → `0.2.0`、提交号 → `0.0.0-g{提交号}`，appVersion 为镜像标签，因此 Operator 总是使用与平台同版本的镜像（D-052）。
- **平台 Chart** 目前从仓库的 `deploy/helm/opengent` 安装，默认镜像标签为 Chart 的 appVersion，安装时用 `--set image.tag=<版本>` 指定已发布的镜像。阿里云个人版仓库不接受 Helm 的 OCI 制品，平台 Chart 的发布渠道待定（D-052）。

## 密钥与 CA

未指定 `secrets.existingSecret` 时，Chart 首次安装生成签名密钥、主密钥、初始管理员密码与数据库密码（Secret `<release>-secrets`）；未指定 `ca.existingSecret` 时生成平台内部 CA（Secret `<release>-ca`，PKCS#1 RSA）。两者带 `helm.sh/resource-policy: keep`，升级时用 `lookup` 沿用原值：**签名密钥变化会使令牌失效，主密钥变化会使已加密的密钥无法解密，CA 变化会使已注册节点失效**。生产环境建议自行管理这些 Secret：

| Secret | 键 |
| --- | --- |
| `secrets.existingSecret` | `signing-key`、`master-key`（各为 32 字节的 Base64）、`admin-password`、外部数据库时 `database-url` |
| `ca.existingSecret` | `ca.pem`、`ca-key.pem`（PKCS#8、PKCS#1 RSA 或 SEC1 EC 私钥） |

初始管理员密码：`kubectl -n <ns> get secret <release>-secrets -o jsonpath='{.data.admin-password}' | base64 -d`。

## 安全设置

server 与 Gateway 以 distroless nonroot 镜像运行：`runAsNonRoot`、只读根文件系统、`drop: [ALL]`、禁止提权、seccomp RuntimeDefault、不挂载 ServiceAccount 令牌。

## 限制（当前）

- `gateway.replicas` 保持 1：多副本需要 H2 的隧道归属路由（Redis）。
- 桌面安装包目录是 emptyDir，S5 起改为对象存储。
- 本地 / 测试验证：OrbStack Kubernetes 1.36 上 server 2 副本 + 自带 PostgreSQL + Silo 安装 0 重启，健康检查与登录通过，`helm upgrade` 后 CA 与密钥不变、原令牌仍有效。
