# Helm 部署

> 状态：有效
> 最后核对：2026-10-17（M2 H1；本地 OrbStack Kubernetes 1.36 安装与升级验证）
> 关联代码：deploy/helm/opengent/、deploy/docker/Dockerfile、server/internal/store/store.go、server/internal/pki/pki.go

平台 Chart `deploy/helm/opengent` 部署控制面（server）、Gateway（含 Tunnel Hub 与 NodeControlService、Admin Web、用户 Web），以及可选的自带 PostgreSQL 与对象存储。执行目标集群的 Operator Chart 随 M2 H3 提供；多副本 Gateway 的隧道路由随 H2 提供。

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
