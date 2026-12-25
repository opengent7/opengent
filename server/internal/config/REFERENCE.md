# 配置参考

> 由 `reference_test.go` 从配置结构、默认值与入口代码生成，不要手改；`make gen` 或
> `go test ./internal/config -run TestReference -update` 更新。各项的完整语义见 `config.go` 等源文件中的注释。

控制面、Gateway 与公网中继的配置来源优先级为：环境变量 > YAML 配置文件（`--config`）> 默认值。环境变量名由前缀加
YAML 键得到：键全部大写，层级用双下划线分隔（`http.addr` → `OPENGENT_HTTP__ADDR`）。类型为列表的项在环境变量中用逗号分隔。
其余组件只读取环境变量，同名命令行参数优先。

## 控制面（server）

| 环境变量 | YAML 键 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `OPENGENT_MODE` | `mode` | 字符串 | `production` | Mode 是运行模式，默认 production；本地开发显式设置 OPENGENT_MODE=development。 |
| `OPENGENT_HTTP__INSTANCE_CLIENT_VERSION_HEADER` | `http.instance_client_version_header` | 布尔 | — | 仅在所有实例 Gateway 已允许跨源的 X-OpenGent-Client-Version 头后启用，向已授权的客户端声明该能力。 |
| `OPENGENT_HTTP__ADDR` | `http.addr` | 字符串 | `127.0.0.1:8081` | Addr 是 API 的监听地址；对外入口是 Gateway，控制面默认只监听回环。 |
| `OPENGENT_HTTP__READ_TIMEOUT` | `http.read_timeout` | 时长 | `30s` | ReadTimeout 是读取整个请求（含请求体）的上限。 |
| `OPENGENT_HTTP__SHUTDOWN_TIMEOUT` | `http.shutdown_timeout` | 时长 | `20s` | ShutdownTimeout 是收到停止信号后等待进行中请求结束的上限。 |
| `OPENGENT_HTTP__PUBLIC_URL` | `http.public_url` | 字符串 | `http://localhost:8080` | PublicURL 是用户访问平台的地址（不带结尾斜杠），用于邮件中的链接。 |
| `OPENGENT_HTTP__TRUSTED_PROXIES` | `http.trusted_proxies` | 列表 | — | TrustedProxies 是可信反向代理（如 Gateway）的 IP 或 CIDR，逗号分隔；只采信它们给出的 X-Forwarded-For。 |
| `OPENGENT_HTTP__ENV_DOMAIN` | `http.env_domain` | 字符串 | `env.localhost` | EnvDomain 与 EnvScheme 组成实例地址 {scheme}://{instanceId}.{env_domain}，由 :connect 返回给客户端（与 Gateway 的 http.env_domain 一致，需求文档 §7.7）。 |
| `OPENGENT_HTTP__REQUIRE_DISTINCT_ENV_DOMAIN` | `http.require_distinct_env_domain` | 布尔 | `false` | RequireDistinctEnvDomain 为 true 时，要求 http.env_domain 与 http.public_url 使用不同的可注册站点（SaaS 多租户生产强约束，需求文档 §7.7 / §18.1）；私有化同域降级可保持 false。 |
| `OPENGENT_HTTP__PREVIEW_DOMAIN` | `http.preview_domain` | 字符串 | — | PreviewDomain 与 EnvScheme 组成端口预览地址 {scheme}://{port}-{instanceId}.{preview_domain}（M6 P）；为空表示不提供。 |
| `OPENGENT_HTTP__ENV_SCHEME` | `http.env_scheme` | 字符串 | `https` | PreviewDomain 与 EnvScheme 组成端口预览地址 {scheme}://{port}-{instanceId}.{preview_domain}（M6 P）；为空表示不提供。 |
| `OPENGENT_HTTP__ENV_PORT` | `http.env_port` | 数字 | — | EnvPort 是实例地址中的端口；0 表示协议默认端口（本地部署 Gateway 监听 8080 时设置）。 |
| `OPENGENT_HTTP__MAX_BODY_BYTES` | `http.max_body_bytes` | 数字 | `1048576` | MaxBodyBytes 是 API 请求体大小上限（字节）。 |
| `OPENGENT_DATABASE__URL` | `database.url` | 字符串 | — | URL 是 PostgreSQL 连接串（postgres://…）；迁移以该账号（表所有者）执行，查询切换到 AppRole。 |
| `OPENGENT_DATABASE__MAX_CONNS` | `database.max_conns` | 数字 | `20` | MaxConns 是连接池的最大连接数。 |
| `OPENGENT_DATABASE__MIGRATE_ON_START` | `database.migrate_on_start` | 布尔 | `true` | MigrateOnStart 为 true 时启动时先执行数据库迁移（goose up）再打开连接池。 |
| `OPENGENT_DATABASE__APP_ROLE` | `database.app_role` | 字符串 | `opengent_app` | AppRole 是应用查询时切换到的数据库角色，使行级安全生效；为空则不切换（仅限开发与测试，生产模式拒绝为空）。 |
| `OPENGENT_LOG__LEVEL` | `log.level` | 字符串 | `info` | Level 取 debug / info / warn / error。 |
| `OPENGENT_LOG__FORMAT` | `log.format` | 字符串 | `json` | Format 取 json（默认）或 text。 |
| `OPENGENT_AUTH__SIGNING_KEY` | `auth.signing_key` | 字符串 | — | SigningKey 是 Access Token 的 Ed25519 私钥种子（32 字节，标准 Base64）。 |
| `OPENGENT_AUTH__ACCESS_TOKEN_TTL` | `auth.access_token_ttl` | 时长 | `15m` | AccessTokenTTL / RefreshTokenTTL 是 Access Token 与 Refresh Token 的有效期。 |
| `OPENGENT_AUTH__REFRESH_TOKEN_TTL` | `auth.refresh_token_ttl` | 时长 | `720h` | AccessTokenTTL / RefreshTokenTTL 是 Access Token 与 Refresh Token 的有效期。 |
| `OPENGENT_AUTH__REFRESH_REUSE_GRACE` | `auth.refresh_reuse_grace` | 时长 | `30s` | RefreshReuseGrace 内重放已轮换的 Refresh Token 视为并发刷新，不吊销整次登录。 |
| `OPENGENT_AUTH__LOCKOUT_THRESHOLD` | `auth.lockout_threshold` | 数字 | `5` | LockoutThreshold 次连续密码错误后锁定 (IP, 邮箱) 或已认证改密账号 LockoutDuration。 |
| `OPENGENT_AUTH__LOCKOUT_DURATION` | `auth.lockout_duration` | 时长 | `15m` | LockoutThreshold 次连续密码错误后锁定 (IP, 邮箱) 或已认证改密账号 LockoutDuration。 |
| `OPENGENT_AUTH__LOGIN_RATE_LIMIT` | `auth.login_rate_limit` | 数字 | `20` | LoginRateLimit 是每个来源 IP 在 LoginRateWindow 内允许的登录请求数。 |
| `OPENGENT_AUTH__LOGIN_RATE_WINDOW` | `auth.login_rate_window` | 时长 | `1m` | LoginRateLimit 是每个来源 IP 在 LoginRateWindow 内允许的登录请求数。 |
| `OPENGENT_AUTH__LOGIN_EMAIL_RATE_LIMIT` | `auth.login_email_rate_limit` | 数字 | `20` | LoginEmailRateLimit 是每个归一化邮箱在 LockoutDuration 内跨全网允许的最大登录失败次数（默认 20，对存在与不存在邮箱一致，超限返回 429）。 |
| `OPENGENT_AUTH__SERVICE_ACCOUNT_RATE_LIMIT` | `auth.service_account_rate_limit` | 数字 | `600` | ServiceAccountRateLimit 是每个服务账号每分钟允许的 API 请求数（需求文档 §6.2：按服务账号单独限流）。 |
| `OPENGENT_AUTH__NATIVE_REDIRECT_URIS` | `auth.native_redirect_uris` | 列表 | `[opengent://auth/callback]` | NativeRedirectURIs 是桌面端登录（授权码 + PKCE）允许跳回的地址，按完整字符串匹配。 |
| `OPENGENT_AUTH__SSO_FLOW_V2` | `auth.sso_flow_v2` | 布尔 | — | SSOFlowV2 开启 SSO 浏览器绑定（__Host-og_sso）与两段完成提交（plan-client-instance-environment.md §6.4），默认关闭。 |
| `OPENGENT_BOOTSTRAP__ADMIN_EMAIL` | `bootstrap.admin_email` | 字符串 | `admin@opengent.local` | AdminEmail / AdminName 是首次启动时创建的超级管理员的邮箱与显示名；已有超级管理员时不使用。 |
| `OPENGENT_BOOTSTRAP__ADMIN_NAME` | `bootstrap.admin_name` | 字符串 | `Super Admin` | AdminEmail / AdminName 是首次启动时创建的超级管理员的邮箱与显示名；已有超级管理员时不使用。 |
| `OPENGENT_BOOTSTRAP__ADMIN_PASSWORD` | `bootstrap.admin_password` | 字符串 | — | AdminPassword 是初始密码；为空时生成随机密码，首次登录后必须修改。 |
| `OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE` | `bootstrap.initial_password_file` | 字符串 | — | InitialPasswordFile 是生成的初始密码写入的文件（权限 0600，文件已存在则拒绝覆盖）。 |
| `OPENGENT_MAIL__SMTP_ADDR` | `mail.smtp_addr` | 字符串 | — | SMTPAddr 是 SMTP 服务器的 host:port；为空表示不发送邮件。 |
| `OPENGENT_MAIL__FROM` | `mail.from` | 字符串 | `OpenGent <noreply@opengent.local>` | From 是发件人（可带显示名，例如 OpenGent <noreply@example.com>）。 |
| `OPENGENT_MAIL__USERNAME` | `mail.username` | 字符串 | — | Username / Password 是 SMTP 认证凭据；为空时不认证。 |
| `OPENGENT_MAIL__PASSWORD` | `mail.password` | 字符串 | — | Username / Password 是 SMTP 认证凭据；为空时不认证。 |
| `OPENGENT_MAIL__REQUIRE_TLS` | `mail.require_tls` | 布尔 | `true` | RequireTLS 为 true 时服务器不支持 STARTTLS 即失败；本地开发（Mailpit）设为 false。 |
| `OPENGENT_MAIL__TIMEOUT` | `mail.timeout` | 时长 | `15s` | Timeout 是一次发送（连接到完成）的上限。 |
| `OPENGENT_SECRETS__MASTER_KEY` | `secrets.master_key` | 字符串 | — | MasterKey 是信封加密的主密钥（32 字节，标准 Base64），控制面与 Gateway 使用同一个值；丢失后已保存的密钥无法解密。 |
| `OPENGENT_SECRETS__LEGACY_AAD_WRITE` | `secrets.legacy_aad_write` | 布尔 | — | LegacyAADWrite 用于从 D-150 之前版本滚动升级期间保持旧副本兼容：设为 true 时仍持久化 bound_destination 并兼容读取 v0/v1，但新写与轮换密文暂按 aad_version=0 封装；全部副本升级完毕后恢复默认 false 即自动写入 aad_version=1。 |
| `OPENGENT_TUNNEL__ENROLL_LISTEN_ADDR` | `tunnel.enroll_listen_addr` | 字符串 | — | EnrollListenAddr 是控制面注册服务（gRPC over TLS）的监听地址；为空表示不启用节点接入。 |
| `OPENGENT_TUNNEL__HUB_LISTEN_ADDR` | `tunnel.hub_listen_addr` | 字符串 | — | HubListenAddr 是 Gateway 中 Tunnel Hub（gRPC over mTLS）的监听地址；为空表示不承载 Hub。 |
| `OPENGENT_TUNNEL__ENROLL_PUBLIC_ADDR` | `tunnel.enroll_public_addr` | 字符串 | `localhost:8443` | EnrollPublicAddr 与 HubPublicAddr 是节点访问注册服务与 Tunnel Hub 的 host:port，写入安装命令。 |
| `OPENGENT_TUNNEL__HUB_PUBLIC_ADDR` | `tunnel.hub_public_addr` | 字符串 | `localhost:8444` | EnrollPublicAddr 与 HubPublicAddr 是节点访问注册服务与 Tunnel Hub 的 host:port，写入安装命令。 |
| `OPENGENT_TUNNEL__SERVER_NAME` | `tunnel.server_name` | 字符串 | `localhost` | ServerName 是注册服务与 Hub 证书中的主机名，节点据此校验。 |
| `OPENGENT_TUNNEL__CONTROL_LISTEN_ADDR` | `tunnel.control_listen_addr` | 字符串 | — | ControlListenAddr 是 Gateway 中 NodeControlService（gRPC over mTLS，只接受平台组件证书）的监听地址；ControlAddr 是控制面访问它的 host:port（D-021）。 |
| `OPENGENT_TUNNEL__CONTROL_ADDR` | `tunnel.control_addr` | 字符串 | — | ControlListenAddr 是 Gateway 中 NodeControlService（gRPC over mTLS，只接受平台组件证书）的监听地址；ControlAddr 是控制面访问它的 host:port（D-021）。 |
| `OPENGENT_TUNNEL__CA_CERT_FILE` | `tunnel.ca_cert_file` | 字符串 | — | CACertFile / CAKeyFile 是平台内部 CA 的证书与私钥文件。 |
| `OPENGENT_TUNNEL__CA_KEY_FILE` | `tunnel.ca_key_file` | 字符串 | — | CACertFile / CAKeyFile 是平台内部 CA 的证书与私钥文件。 |
| `OPENGENT_TUNNEL__CA_GENERATE` | `tunnel.ca_generate` | 布尔 | — | CAGenerate 允许控制面在 CA 文件不存在时生成（单机 Compose 部署：CA 保存在数据卷中）。 |
| `OPENGENT_TUNNEL__NODE_CERT_TTL` | `tunnel.node_cert_ttl` | 时长 | `720h` | NodeCertTTL 是签发给节点、实例与平台组件的证书有效期；到期前由持有方在线续期。 |
| `OPENGENT_TUNNEL__REGISTRATION_TOKEN_TTL` | `tunnel.registration_token_ttl` | 时长 | `24h` | RegistrationTokenTTL 是机器注册令牌（安装命令中的一次性令牌）的有效期。 |
| `OPENGENT_TUNNEL__CONTROL_ADVERTISE_ADDR` | `tunnel.control_advertise_addr` | 字符串 | — | ControlAdvertiseAddr 是其他 Gateway 副本访问本副本 NodeControlService 的 host:port（多副本时为 Pod 地址，例如 10.42.0.17:8445）。 |
| `OPENGENT_TUNNEL__OPERATOR_CHART` | `tunnel.operator_chart` | 字符串 | — | OperatorChart 覆盖 K8s / K3s 目标安装命令中的 Operator Chart（例如内网镜像的 Chart 仓库或 OCI 地址，安装命令固定为与控制面同版本的 Chart，见 version.ChartVersion）。 |
| `OPENGENT_TUNNEL__CREDENTIAL_LISTEN_ADDR` | `tunnel.credential_listen_addr` | 字符串 | — | CredentialListenAddr 是 Gateway 中模型凭据代换端点（HTTPS，mTLS，只接受实例证书；D-057）的监听地址；为空表示不提供。 |
| `OPENGENT_TUNNEL__CREDENTIAL_PUBLIC_ADDR` | `tunnel.credential_public_addr` | 字符串 | — | CredentialListenAddr 是 Gateway 中模型凭据代换端点（HTTPS，mTLS，只接受实例证书；D-057）的监听地址；为空表示不提供。 |
| `OPENGENT_TUNNEL__CREDENTIAL_ADDR` | `tunnel.credential_addr` | 字符串 | — | CredentialAddr 是控制面访问 Gateway 代换监听的 host:port（例如 Compose 中的 gateway:8446）：模型网关的连接测试（`:test`）经其内部端点 `/internal/model-gateway/test` 执行，以控制面的平台组件证书认证。 |
| `OPENGENT_TUNNEL__RELAY_ENTRY__ENROLL_ADDR` | `tunnel.relay_entry.enroll_addr` | 字符串 | — | EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。 |
| `OPENGENT_TUNNEL__RELAY_ENTRY__HUB_ADDR` | `tunnel.relay_entry.hub_addr` | 字符串 | — | EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。 |
| `OPENGENT_TUNNEL__RELAY_ENTRY__CREDENTIAL_ADDR` | `tunnel.relay_entry.credential_addr` | 字符串 | — | EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。 |
| `OPENGENT_TUNNEL__K8S_OPERATOR_IMAGE` | `tunnel.k8s_operator_image` | 字符串 | — | K8sOperatorImage / K8sEgressImage 覆盖模式 B 集群内组件的镜像（默认为与平台同版本的公开镜像，D-052）。 |
| `OPENGENT_TUNNEL__K8S_EGRESS_IMAGE` | `tunnel.k8s_egress_image` | 字符串 | — | K8sOperatorImage / K8sEgressImage 覆盖模式 B 集群内组件的镜像（默认为与平台同版本的公开镜像，D-052）。 |
| `OPENGENT_LIFECYCLE__WORKERS` | `lifecycle.workers` | 数字 | `10` | Workers 是生命周期队列的总并发上限（>= 3 时在默认队列、instance_operation_v2 与自动能力重启队列 instance_capability_restart_v1 之间切分，<= 2 时各队列保留 1 个最小槽位）。 |
| `OPENGENT_LIFECYCLE__DRAIN_V2_ONLY` | `lifecycle.drain_v2_only` | 布尔 | — | DrainV2Only 开启回滚排空模式：仅消费 instance_operation_v2 与 instance_capability_restart_v1 队列，不注册周期清扫任务、不消费 default 队列，用于完整回滚到上一版本前阻止后台新建操作与旧任务交接，直至在途操作归零。 |
| `OPENGENT_LIFECYCLE__ENSURE_TIMEOUT` | `lifecycle.ensure_timeout` | 时长 | `15m` | EnsureTimeout 是等待节点创建并启动容器（含拉取镜像）的上限。 |
| `OPENGENT_LIFECYCLE__READY_TIMEOUT` | `lifecycle.ready_timeout` | 时长 | `5m` | ReadyTimeout 是容器启动后等待 Runtime 就绪的上限。 |
| `OPENGENT_LIFECYCLE__SCHEDULE_TIMEOUT` | `lifecycle.schedule_timeout` | 时长 | `10m` | ScheduleTimeout 是等待容量的上限：创建实例时没有节点放得下，或模式 B 集群中的实例 Pod 无法调度时，等待其他实例释放资源或集群扩容的时间，超过后以 NO_CAPACITY 失败。 |
| `OPENGENT_LIFECYCLE__STOP_GRACE` | `lifecycle.stop_grace` | 时长 | `60s` | StopGrace 是优雅停止的等待时间（需求文档 §5.3.2 graceful_timeout）。 |
| `OPENGENT_LIFECYCLE__IDLE_CHECK_INTERVAL` | `lifecycle.idle_check_interval` | 时长 | `1m` | IdleCheckInterval 是空闲休眠检查的间隔。 |
| `OPENGENT_LIFECYCLE__METRICS_LISTEN_ADDR` | `lifecycle.metrics_listen_addr` | 字符串 | `` | MetricsListenAddr 非空时在该地址（host:port）提供生命周期启动指标的 /metrics（Prometheus），默认关闭，不要对外开放。 |
| `OPENGENT_LIFECYCLE__PREWARM_SANDBOX_TEMPLATES` | `lifecycle.prewarm_sandbox_templates` | 布尔 | `false` | PrewarmSandboxTemplates 默认关闭；开启后，当 Runtime 版本设为平台默认版本（含自动晋升为默认）时，异步在活跃租户的就绪沙箱目标上预热默认规格模板（遵循 D-151：仅预热模板，绝不预建成员实例）。 |
| `OPENGENT_OBJECTSTORE__ENDPOINT` | `objectstore.endpoint` | 字符串 | — | Endpoint 是 host[:port]，不含协议（例如 oss-cn-hangzhou.aliyuncs.com、minio:9000）。 |
| `OPENGENT_OBJECTSTORE__SECURE` | `objectstore.secure` | 布尔 | `true` | Secure 为 true 时使用 HTTPS。 |
| `OPENGENT_OBJECTSTORE__REGION` | `objectstore.region` | 字符串 | `us-east-1` | Region 是签名使用的区域；MinIO 等不区分区域的服务保持默认值。 |
| `OPENGENT_OBJECTSTORE__BUCKET` | `objectstore.bucket` | 字符串 | — | Bucket 是平台使用的桶（快照、桌面安装包、Agent 制品），需预先创建。 |
| `OPENGENT_OBJECTSTORE__ACCESS_KEY` | `objectstore.access_key` | 字符串 | — | AccessKey / SecretKey 是访问凭据；只来自环境变量或配置文件，不写日志。 |
| `OPENGENT_OBJECTSTORE__SECRET_KEY` | `objectstore.secret_key` | 字符串 | — | AccessKey / SecretKey 是访问凭据；只来自环境变量或配置文件，不写日志。 |
| `OPENGENT_OBJECTSTORE__ADDRESSING_STYLE` | `objectstore.addressing_style` | 字符串 | `auto` | AddressingStyle 取 auto / path / virtual。 |
| `OPENGENT_OBJECTSTORE__CA_FILE` | `objectstore.ca_file` | 字符串 | — | CAFile 是自建服务的 CA 证书（PEM）；为空时使用系统根证书。 |
| `OPENGENT_OBJECTSTORE__PRESIGN_TTL` | `objectstore.presign_ttl` | 时长 | `15m` | PresignTTL 是预签名 URL 的有效期（实例侧直接上传 / 下载快照时使用）。 |
| `OPENGENT_SIGNUP__MODE` | `signup.mode` | 字符串 | `disabled` | Mode：disabled（默认，不开放）、open（邮箱验证后立即创建租户）、approval（邮箱验证后等待超级管理员审批）。 |
| `OPENGENT_SIGNUP__PLAN_KEY` | `signup.plan_key` | 字符串 | — | PlanKey 是自助注册的租户使用的套餐；为空时为默认套餐。 |
| `OPENGENT_SIGNUP__RATE_LIMIT` | `signup.rate_limit` | 数字 | `10` | RateLimit 是每个来源 IP 每小时允许的注册请求数。 |
| `OPENGENT_IDP__FEISHU_ACCOUNTS_URL` | `idp.feishu_accounts_url` | 字符串 | — | FeishuAccountsURL / FeishuOpenURL 是飞书的登录授权与开放接口地址，默认 https://accounts.feishu.cn、https://open.feishu.cn。 |
| `OPENGENT_IDP__FEISHU_OPEN_URL` | `idp.feishu_open_url` | 字符串 | — | FeishuAccountsURL / FeishuOpenURL 是飞书的登录授权与开放接口地址，默认 https://accounts.feishu.cn、https://open.feishu.cn。 |
| `OPENGENT_IDP__DINGTALK_LOGIN_URL` | `idp.dingtalk_login_url` | 字符串 | — | DingTalkLoginURL / DingTalkAPIURL 是钉钉的登录授权与开放接口地址，默认 https://login.dingtalk.com、https://api.dingtalk.com。 |
| `OPENGENT_IDP__DINGTALK_API_URL` | `idp.dingtalk_api_url` | 字符串 | — | DingTalkLoginURL / DingTalkAPIURL 是钉钉的登录授权与开放接口地址，默认 https://login.dingtalk.com、https://api.dingtalk.com。 |
| `OPENGENT_IDP__WECOM_LOGIN_URL` | `idp.wecom_login_url` | 字符串 | — | WeComLoginURL / WeComAPIURL 是企业微信的扫码登录与开放接口地址，默认 https://login.work.weixin.qq.com、https://qyapi.weixin.qq.com。 |
| `OPENGENT_IDP__WECOM_API_URL` | `idp.wecom_api_url` | 字符串 | — | WeComLoginURL / WeComAPIURL 是企业微信的扫码登录与开放接口地址，默认 https://login.work.weixin.qq.com、https://qyapi.weixin.qq.com。 |
| `OPENGENT_IDP__WECOM_OPEN_URL` | `idp.wecom_open_url` | 字符串 | — | WeComOpenURL 是企业微信客户端内网页授权（snsapi_privateinfo）的地址，默认 https://open.weixin.qq.com。 |
| `OPENGENT_AGENTS__NPM_REGISTRY` | `agents.npm_registry` | 字符串 | `https://registry.npmjs.org/` | NPMRegistry 是实例安装 npm 制品时使用的 npm 源（默认 https://registry.npmjs.org/），可改为内网或国内镜像；出站预设 agent_packages 按它的主机放行。 |
| `OPENGENT_AGENTS__ARTIFACT_PRESIGN_TTL` | `agents.artifact_presign_ttl` | 时长 | — | ArtifactPresignTTL 是 Agent 制品预签名下载地址的有效期（待确认第 263 项）；0（默认）沿用 objectstore.presign_ttl。 |
| `OPENGENT_AGENTS__NPM_TARBALL_HOSTS` | `agents.npm_tarball_hosts` | 列表 | — | NPMTarballHosts 是"拉取制品"时允许的 tarball 主机（待确认第 264 项）：为空（默认）时 dist.tarball 可以指向任何主机（仍经出站红线拒绝云元数据与链路本地地址）；设置后只允许这些主机与 npm_registry 的主机。 |
| `OPENGENT_AGENTS__ANTIGRAVITY_MANIFEST_BASE` | `agents.antigravity_manifest_base` | 字符串 | — | AntigravityManifestBase 是 Antigravity CLI 官方发布清单的基地址（默认 https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests），可改为内网镜像地址；为空时使用官方默认地址。 |
| `OPENGENT_MODEL_GATEWAY__ENABLED` | `model_gateway.enabled` | 布尔 | `false` | Enabled 与 Gateway 的 model_gateway.enabled 取同一个值：关闭时实例启动配置不下发模型网关条目。 |
| `OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER` | `model_gateway.attempt_unknown_after` | 时长 | `1h` | AttemptUnknownAfter 是模型网关尝试保持 dispatching 多久后标为 unknown，默认 1 小时，最短 5 分钟。 |
| `OPENGENT_MODEL_GATEWAY__MODEL_SYNC_INTERVAL` | `model_gateway.model_sync_interval` | 时长 | `6h` | ModelSyncInterval 是开启了定期同步的连接读取上游模型列表的间隔，默认 6 小时，最短 1 小时。 |
| `OPENGENT_MODEL_GATEWAY__BACKEND_COST_SYNC_INTERVAL` | `model_gateway.backend_cost_sync_interval` | 时长 | — | BackendCostSyncInterval 是外部后端实际费用的周期同步间隔（第 202 项）：默认 0 不做周期同步（产品决定 166：不轮询），只有租户管理员手动同步；大于 0 时（1–24 小时）对租户安全策略开启了 record_backend_cost 的租户的外部连接按此间隔同步昨天与今天。 |
| `OPENGENT_MODEL_GATEWAY__PUBLIC_URL` | `model_gateway.public_url` | 字符串 | `` | PublicURL 是 Gateway 上实例外调用方的推理入口（虚拟 Key，P1；与 Gateway 读取同一个变量 OPENGENT_MODEL_GATEWAY__PUBLIC_URL）。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH` | `model_gateway.plugin_digest_mismatch` | 字符串 | `fail` | PluginDigestMismatch 是插件 manifest 摘要不一致时的处理（与 Gateway 读取同一个变量 OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH，D-084 第 92 项）：fail（默认）拒绝启动；disable_plugin 照常启动，该插件在目录中标为 digest_mismatch、对所有租户停用。 |
| `OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS` | `model_gateway.bundled_sub2api_urls` | 列表 | — | BundledSub2APIURLs 是平台自带的 Sub2API（Compose profile sub2api、Helm sub2api.enabled）在集群 / Compose 网络中的地址，逗号分隔（OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS，Compose 与 Helm 在启用时设置）。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_CATALOG_URL` | `model_gateway.plugin_catalog_url` | 字符串 | — | PluginCatalogURL 是 Magpie 社区供应商插件目录地址（OpenCode v1 插件市场 tagged.json）；为空时使用默认社区地址，设为 "off" 可在离线环境禁用远端拉取。 |
| `OPENGENT_IMAGE_BUILD__ENABLED` | `image_build.enabled` | 布尔 | `false` | Enabled（OPENGENT_IMAGE_BUILD__ENABLED）默认关闭：构建机与平台仓库属于部署，没有部署时 :build 返回 503 BUILD_SERVICE_UNAVAILABLE；镜像与修订的维护不受影响。 |
| `OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS` | `image_build.require_sandboxed_builders` | 布尔 | `true` | RequireSandboxedBuilders（默认 true）：构建容器只在上报了 gVisor（runsc）或 Kata 运行时的构建机上运行（D-081，多租户部署的要求）。 |
| `OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS` | `image_build.allow_tenant_builders` | 布尔 | `false` | AllowTenantBuilders（默认 false）：允许超级管理员标记 build_enabled 的租户机器构建本租户的镜像（单租户部署，同一主机不能运行两套 Node Agent）。 |
| `OPENGENT_IMAGE_BUILD__TRIVY_DB_REPOSITORY` | `image_build.trivy_db_repository` | 字符串 | `mirror.gcr.io/aquasec/trivy-db:2,ghcr.io/aquasecurity/trivy-db:2` | TrivyDBRepository 是漏洞库的 OCI 仓库（逗号分隔，按顺序尝试；CI4）。 |
| `OPENGENT_IMAGE_BUILD__TRIVY_JAVA_DB_REPOSITORY` | `image_build.trivy_java_db_repository` | 字符串 | `mirror.gcr.io/aquasec/trivy-java-db:1,ghcr.io/aquasecurity/trivy-java-db:1` | TrivyJavaDBRepository 是 Java 索引库（扫描 jar / war 需要），同上；为空时跳过 Java 归档。 |
| `OPENGENT_REGISTRY__ENABLED` | `registry.enabled` | 布尔 | `false` | Enabled（OPENGENT_REGISTRY__ENABLED）默认关闭：关闭时 token 接口返回 503，实例不会得到仓库凭据。 |
| `OPENGENT_REGISTRY__HOST` | `registry.host` | 字符串 | — | Host 是镜像引用中的仓库地址（host[:port]，例如 registry.example.com，或经 Gateway 的 /v2/ 时为平台域名）。 |
| `OPENGENT_REGISTRY__NAMESPACE` | `registry.namespace` | 字符串 | `opengent` | Namespace 是平台仓库的顶层目录：租户镜像在 <namespace>/t-<租户>/<key>，平台镜像在 <namespace>/platform/。 |
| `OPENGENT_REGISTRY__SERVICE` | `registry.service` | 字符串 | `opengent-registry` | Service 与 Issuer 必须与仓库的 auth.token.service / auth.token.issuer 一致。 |
| `OPENGENT_REGISTRY__ISSUER` | `registry.issuer` | 字符串 | `opengent` | Service 与 Issuer 必须与仓库的 auth.token.service / auth.token.issuer 一致。 |
| `OPENGENT_REGISTRY__TOKEN_KEY_FILE` | `registry.token_key_file` | 字符串 | — | TokenKeyFile / TokenCertFile 是令牌签名私钥与自签名证书（PEM；证书即仓库的 rootcertbundle）。 |
| `OPENGENT_REGISTRY__TOKEN_CERT_FILE` | `registry.token_cert_file` | 字符串 | — | TokenKeyFile / TokenCertFile 是令牌签名私钥与自签名证书（PEM；证书即仓库的 rootcertbundle）。 |
| `OPENGENT_REGISTRY__TOKEN_KEY_GENERATE` | `registry.token_key_generate` | 布尔 | — | TokenKeyGenerate 为 true 时两个文件都不存在则生成（单机部署，写入与仓库共享的卷）。 |
| `OPENGENT_REGISTRY__URL` | `registry.url` | 字符串 | — | URL 是控制面访问仓库 API 的内部地址（回收任务删除 manifest）；为空时回收只标记、不删除。 |
| `OPENGENT_REGISTRY__PULL_TOKEN_TTL` | `registry.pull_token_ttl` | 时长 | `10m` | PullTokenTTL 是 Docker / SSH 节点每次拉取使用的令牌有效期，默认 10 分钟。 |
| `OPENGENT_REGISTRY__ROBOT_TOKEN_TTL` | `registry.robot_token_ttl` | 时长 | `5m` | RobotTokenTTL 是机器人凭据换取的拉取令牌有效期，默认 5 分钟。 |
| `OPENGENT_REGISTRY__ROBOT_TTL` | `registry.robot_ttl` | 时长 | `1440h` | RobotTTL 是机器人凭据的有效期（默认 60 天）；剩余不足 RobotRotateBefore（默认 30 天）时下次下发前轮换。 |
| `OPENGENT_REGISTRY__ROBOT_ROTATE_BEFORE` | `registry.robot_rotate_before` | 时长 | `720h` | RobotTTL 是机器人凭据的有效期（默认 60 天）；剩余不足 RobotRotateBefore（默认 30 天）时下次下发前轮换。 |
| `OPENGENT_REGISTRY__TOKEN_RATE_LIMIT` | `registry.token_rate_limit` | 数字 | `300` | TokenRateLimit 是 GET /api/v1/registry/token 每个来源 IP 每分钟的总请求上限（默认 300）。 |
| `OPENGENT_REGISTRY__TOKEN_AUTH_FAILURE_LIMIT` | `registry.token_auth_failure_limit` | 数字 | `20` | TokenAuthFailureLimit 是 GET /api/v1/registry/token 每个来源 IP / 每个凭据每分钟允许的鉴权失败上限（默认 20）。 |
| `OPENGENT_SANDBOX__E2B_PLATFORM_EGRESS` | `sandbox.e2b_platform_egress` | 布尔 | — | E2BPlatformEgress（OPENGENT_SANDBOX__E2B_PLATFORM_EGRESS，默认关闭）让 e2b 驱动开放 egress=platform（M7-6）：只在该部署的 E2B 平台通过 platform 模式的出站一致性测试（红线：放行域名解析到元数据 / 私有地址时仍不可达，plan-m7-sandbox-drivers.md 5.4 第 2 点）后开启。 |
| `OPENGENT_SANDBOX__VERCEL_PLATFORM_EGRESS` | `sandbox.vercel_platform_egress` | 布尔 | — | VercelPlatformEgress（OPENGENT_SANDBOX__VERCEL_PLATFORM_EGRESS，默认关闭）同样让 vercel 驱动开放 egress=platform（M7-4）：Vercel 的 subnets.deny 优先于放行，红线由驱动显式下发，但真实平台上的红线一致性测试通过前不开放。 |
| `OPENGENT_SANDBOX__E2B_SESSION_CAP` | `sandbox.e2b_session_cap` | 时长 | `24h` | E2BSessionCap（默认 24h = E2B Pro 的连续运行上限）是 E2B 云（hosting=saas）目标的默认会话上限，0 表示不限时长、不做计划内重启。 |
| `OPENGENT_SANDBOX__SESSION_RESTART_WINDOW` | `sandbox.session_restart_window` | 时长 | `30m` | 单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。 |
| `OPENGENT_SANDBOX__SESSION_FORCE_MARGIN` | `sandbox.session_force_margin` | 时长 | `5m` | 单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。 |
| `OPENGENT_SANDBOX__SESSION_IDLE_QUIET` | `sandbox.session_idle_quiet` | 时长 | `10m` | 单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。 |
| `OPENGENT_SANDBOX__SESSION_RESTART_JITTER` | `sandbox.session_restart_jitter` | 时长 | `10m` | 单次运行上限前的计划内重启（M7-5，用户待确认第 100、134 项）：E2B 与 Vercel 的一次会话有硬上限，控制面在上限前 SessionRestartWindow（默认 30m）起、实例空闲（SessionIdleQuiet 内没有访问且实例内没有回合、终端、IDE、待确认）时重启，窗口起点按实例错开最多 SessionRestartJitter（默认 10m）；到上限前 SessionForceMargin（默认 5m）仍不空闲时排空后强制重启并通知所有者。 |
| `OPENGENT_SANDBOX__SESSION_MAX_RESTARTS` | `sandbox.session_max_restarts` | 数字 | `5` | 同一目标上同时进行的计划内重启最多 SessionMaxRestarts 个（默认 5，强制重启不受限）。 |
| `OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS` | `targets.block_private_targets` | 布尔 | — | BlockPrivateTargets 开启后禁止控制面在接入与预检自托管沙箱、Kubernetes API 或 SSH 安装时拨号 RFC1918/CGNAT/ULA 等私网地址，防止多租户 SaaS 中租户探测平台 VPC/K8s 内网服务。 |
| `OPENGENT_TARGETS__ALLOWED_PRIVATE_TARGETS` | `targets.allowed_private_targets` | 列表 | — | AllowedPrivateTargets 是 BlockPrivateTargets=true 时的私网放行白名单（逗号分隔的 CIDR、IP、主机名或 http(s) URL）；云元数据、链路本地与回环地址永不放行。 |
| `OPENGENT_MODEL_PROVIDERS__AUTO_TEST_INTERVAL` | `model_providers.auto_test_interval` | 时长 | `6h` | AutoTestInterval（OPENGENT_MODEL_PROVIDERS__AUTO_TEST_INTERVAL，默认 6h，最短 1h）是开启了"记住测试结果并定期自动测试"的租户自动测试每个供应商的间隔。 |
| `OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF` | `runtime.bootstrap_image_ref` | 字符串 | — | BootstrapImageRef（OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF）为固定 digest 的 Runtime 镜像引用；非空时控制面启动会幂等登记该版本。 |
| `OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE` | `runtime.bootstrap_manifest_file` | 字符串 | — | BootstrapManifestFile（OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE）可选指向本地 /opt/opengent/runtime.json 副本，用于离线部署免访问外部镜像仓库完成启动引导。 |
| `OPENGENT_RUNTIME__INSECURE_REGISTRIES` | `runtime.insecure_registries` | 列表 | — | InsecureRegistries（OPENGENT_RUNTIME__INSECURE_REGISTRIES）允许以明文 HTTP（含内网地址）读取 OCI Labels 的仓库 host[:port] 列表（如本地 Compose 仓库）。 |
| `OPENGENT_RUNTIME__PRIVATE_REGISTRIES` | `runtime.private_registries` | 列表 | — | PrivateRegistries（OPENGENT_RUNTIME__PRIVATE_REGISTRIES）允许访问内网/私网地址（HTTPS）读取 OCI Labels 的私有仓库 host[:port] 列表；未配置时私网地址默认拒绝。 |
| `OPENGENT_CAPABILITIES__ONLINE_MARKETPLACE` | `capabilities.online_marketplace` | 布尔 | `true` | OnlineMarketplace（OPENGENT_CAPABILITIES__ONLINE_MARKETPLACE，默认开启）允许控制面在浏览和安装能力市场时向固定白名单上游（skills.sh 与 registry.modelcontextprotocol.io）实时检索并回源安装，上游不可达时自动降级到内置快照；离线环境可显式设为 false 关闭出网查询。 |
| `OPENGENT_TELEMETRY__OTLP__ENABLED` | `telemetry.otlp.enabled` | 布尔 | `false` | Enabled 开启平台级 OTLP 导出（OPENGENT_TELEMETRY__OTLP__ENABLED），默认关闭。 |
| `OPENGENT_TELEMETRY__OTLP__ENDPOINT` | `telemetry.otlp.endpoint` | 字符串 | — | Endpoint 是 OTLP/HTTP 接收器基址（例如 http://otel-collector:4318 或 https://otlp.example.com）；导出器会自动拼接 /v1/traces 与 /v1/metrics。 |
| `OPENGENT_TELEMETRY__OTLP__SERVICE_NAME` | `telemetry.otlp.service_name` | 字符串 | `opengent-gateway` | ServiceName 写入 OTLP resource 的 service.name 属性，默认 opengent-gateway。 |
| `OPENGENT_TELEMETRY__OTLP__HEADERS` | `telemetry.otlp.headers` | map[string]string | — | Headers 是随 OTLP HTTP 请求发送的可选附加请求头（如鉴权令牌，不落日志）。 |
| `OPENGENT_TELEMETRY__OTLP__EXPORT_TRACES` | `telemetry.otlp.export_traces` | 布尔 | `true` | ExportTraces 控制是否导出 GenAI Semantic Conventions Span 至 /v1/traces，默认开启。 |
| `OPENGENT_TELEMETRY__OTLP__EXPORT_METRICS` | `telemetry.otlp.export_metrics` | 布尔 | `true` | ExportMetrics 控制是否导出 Token/延迟/请求计数指标至 /v1/metrics，默认开启。 |
| `OPENGENT_TELEMETRY__OTLP__BATCH_SIZE` | `telemetry.otlp.batch_size` | 数字 | `64` | BatchSize 是单批导出的最大记录条数，默认 64。 |
| `OPENGENT_TELEMETRY__OTLP__FLUSH_INTERVAL` | `telemetry.otlp.flush_interval` | 时长 | `5s` | FlushInterval 是后台异步刷盘周期，默认 5s。 |
| `OPENGENT_CACHE__DRIVER` | `cache.driver` | 字符串 | — | Driver 取 memory（默认）或 redis。 |
| `OPENGENT_CACHE__REDIS_URL` | `cache.redis_url` | 字符串 | — | RedisURL 是 redis:// 或 rediss:// 地址，可含密码；只来自环境变量或配置文件，不写日志。 |

## Gateway

| 环境变量 | YAML 键 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `OPENGENT_MODE` | `mode` | 字符串 | `production` | Mode 与控制面相同：production（默认）或 development。 |
| `OPENGENT_HTTP__ADDR` | `http.addr` | 字符串 | — | Addr 是监听地址；为空表示不提供 HTTP 入口（只承载 Tunnel Hub）。 |
| `OPENGENT_HTTP__CONTROL_PLANE_URL` | `http.control_plane_url` | 字符串 | — | ControlPlaneURL 是控制面地址，`/api/v1/*` 转发到这里。 |
| `OPENGENT_HTTP__ENV_DOMAIN` | `http.env_domain` | 字符串 | `env.localhost` | EnvDomain 是实例域名后缀（需求文档 §7.7 env_domain）；为空表示不提供实例代理。 |
| `OPENGENT_HTTP__REQUIRE_DISTINCT_ENV_DOMAIN` | `http.require_distinct_env_domain` | 布尔 | `false` | RequireDistinctEnvDomain 为 true 时，要求 http.env_domain 与 http.allowed_origins 中的所有 http(s) 来源使用不同可注册站点（SaaS 多租户生产强约束，需求文档 §7.7 / §18.1）。 |
| `OPENGENT_HTTP__PREVIEW_DOMAIN` | `http.preview_domain` | 字符串 | — | PreviewDomain 是端口预览域名后缀（需求文档 §7.2，M6 P），例如 preview.example.com；为空表示不提供端口预览。 |
| `OPENGENT_HTTP__INSTALL_DIR` | `http.install_dir` | 字符串 | — | InstallDir 存放节点安装脚本与二进制，经 /install/ 下载；为空表示不提供。 |
| `OPENGENT_HTTP__DOWNLOADS_DIR` | `http.downloads_dir` | 字符串 | — | DownloadsDir 存放桌面端版本产物；为空表示禁用下载。 |
| `OPENGENT_HTTP__WEB_ROOT` | `http.web_root` | 字符串 | — | WebRoot 是用户 Web 静态资源目录；为空时返回占位页。 |
| `OPENGENT_HTTP__ADMIN_ROOT` | `http.admin_root` | 字符串 | — | AdminRoot 是 Admin Web 构建产物目录，在 /admin/ 下提供；为空表示不提供（M3 前 `/` 跳转到 `/admin/`）。 |
| `OPENGENT_HTTP__ALLOWED_ORIGINS` | `http.allowed_origins` | 列表 | — | AllowedOrigins 是允许跨域访问实例的来源（用户 Web 的平台地址、桌面端自定义协议源，逗号分隔）。 |
| `OPENGENT_HTTP__PUBLIC_SCHEME` | `http.public_scheme` | 字符串 | `https` | PublicScheme 是用户访问 Gateway 的协议，写入转发到实例的 X-Forwarded-Proto，默认 https。 |
| `OPENGENT_HTTP__ENV_PORT` | `http.env_port` | 数字 | — | EnvPort 是实例地址中的端口（与控制面的 http.env_port 一致）；0 表示协议默认端口。 |
| `OPENGENT_HTTP__REGISTRY_URL` | `http.registry_url` | 字符串 | — | RegistryURL 是平台内置镜像仓库的内部地址（例如 http://image-registry:5000）；非空时平台域名下的 /v2/ 转发到仓库（自定义镜像，CI2）。 |
| `OPENGENT_HTTP__TRUSTED_PROXIES` | `http.trusted_proxies` | 列表 | — | TrustedProxies 是平台 HTTP 入口前的可信反向代理（Ingress / 负载均衡 / Nginx）的 IP 或 CIDR（逗号分隔）：只有来自这些地址的请求才采信 X-Forwarded-For（从右向左取首个非可信地址）并重写为转发到控制面与仓库的 X-Forwarded-For；为空（默认）时一律丢弃客户端带来的 X-Forwarded-* 与 X-Real-Ip 并按直连对端地址重写。 |
| `OPENGENT_HTTP__SHUTDOWN_TIMEOUT` | `http.shutdown_timeout` | 时长 | `20s` | ShutdownTimeout 是收到停止信号后等待进行中请求结束的上限。 |
| `OPENGENT_AUTH__SIGNING_KEY` | `auth.signing_key` | 字符串 | — | SigningKey 与控制面的 auth.signing_key 相同，用于校验平台 Access Token。 |
| `OPENGENT_DATABASE__URL` | `database.url` | 字符串 | — | URL 是 PostgreSQL 连接串（postgres://…）；迁移以该账号（表所有者）执行，查询切换到 AppRole。 |
| `OPENGENT_DATABASE__MAX_CONNS` | `database.max_conns` | 数字 | `10` | MaxConns 是连接池的最大连接数。 |
| `OPENGENT_DATABASE__MIGRATE_ON_START` | `database.migrate_on_start` | 布尔 | — | MigrateOnStart 为 true 时启动时先执行数据库迁移（goose up）再打开连接池。 |
| `OPENGENT_DATABASE__APP_ROLE` | `database.app_role` | 字符串 | `opengent_app` | AppRole 是应用查询时切换到的数据库角色，使行级安全生效；为空则不切换（仅限开发与测试，生产模式拒绝为空）。 |
| `OPENGENT_LOG__LEVEL` | `log.level` | 字符串 | `info` | Level 取 debug / info / warn / error。 |
| `OPENGENT_LOG__FORMAT` | `log.format` | 字符串 | `json` | Format 取 json（默认）或 text。 |
| `OPENGENT_TUNNEL__ENROLL_LISTEN_ADDR` | `tunnel.enroll_listen_addr` | 字符串 | — | EnrollListenAddr 是控制面注册服务（gRPC over TLS）的监听地址；为空表示不启用节点接入。 |
| `OPENGENT_TUNNEL__HUB_LISTEN_ADDR` | `tunnel.hub_listen_addr` | 字符串 | `:8444` | HubListenAddr 是 Gateway 中 Tunnel Hub（gRPC over mTLS）的监听地址；为空表示不承载 Hub。 |
| `OPENGENT_TUNNEL__ENROLL_PUBLIC_ADDR` | `tunnel.enroll_public_addr` | 字符串 | — | EnrollPublicAddr 与 HubPublicAddr 是节点访问注册服务与 Tunnel Hub 的 host:port，写入安装命令。 |
| `OPENGENT_TUNNEL__HUB_PUBLIC_ADDR` | `tunnel.hub_public_addr` | 字符串 | — | EnrollPublicAddr 与 HubPublicAddr 是节点访问注册服务与 Tunnel Hub 的 host:port，写入安装命令。 |
| `OPENGENT_TUNNEL__SERVER_NAME` | `tunnel.server_name` | 字符串 | `localhost` | ServerName 是注册服务与 Hub 证书中的主机名，节点据此校验。 |
| `OPENGENT_TUNNEL__CONTROL_LISTEN_ADDR` | `tunnel.control_listen_addr` | 字符串 | `127.0.0.1:8445` | ControlListenAddr 是 Gateway 中 NodeControlService（gRPC over mTLS，只接受平台组件证书）的监听地址；ControlAddr 是控制面访问它的 host:port（D-021）。 |
| `OPENGENT_TUNNEL__CONTROL_ADDR` | `tunnel.control_addr` | 字符串 | — | ControlListenAddr 是 Gateway 中 NodeControlService（gRPC over mTLS，只接受平台组件证书）的监听地址；ControlAddr 是控制面访问它的 host:port（D-021）。 |
| `OPENGENT_TUNNEL__CA_CERT_FILE` | `tunnel.ca_cert_file` | 字符串 | — | CACertFile / CAKeyFile 是平台内部 CA 的证书与私钥文件。 |
| `OPENGENT_TUNNEL__CA_KEY_FILE` | `tunnel.ca_key_file` | 字符串 | — | CACertFile / CAKeyFile 是平台内部 CA 的证书与私钥文件。 |
| `OPENGENT_TUNNEL__CA_GENERATE` | `tunnel.ca_generate` | 布尔 | — | CAGenerate 允许控制面在 CA 文件不存在时生成（单机 Compose 部署：CA 保存在数据卷中）。 |
| `OPENGENT_TUNNEL__NODE_CERT_TTL` | `tunnel.node_cert_ttl` | 时长 | `720h` | NodeCertTTL 是签发给节点、实例与平台组件的证书有效期；到期前由持有方在线续期。 |
| `OPENGENT_TUNNEL__REGISTRATION_TOKEN_TTL` | `tunnel.registration_token_ttl` | 时长 | — | RegistrationTokenTTL 是机器注册令牌（安装命令中的一次性令牌）的有效期。 |
| `OPENGENT_TUNNEL__CONTROL_ADVERTISE_ADDR` | `tunnel.control_advertise_addr` | 字符串 | — | ControlAdvertiseAddr 是其他 Gateway 副本访问本副本 NodeControlService 的 host:port（多副本时为 Pod 地址，例如 10.42.0.17:8445）。 |
| `OPENGENT_TUNNEL__OPERATOR_CHART` | `tunnel.operator_chart` | 字符串 | — | OperatorChart 覆盖 K8s / K3s 目标安装命令中的 Operator Chart（例如内网镜像的 Chart 仓库或 OCI 地址，安装命令固定为与控制面同版本的 Chart，见 version.ChartVersion）。 |
| `OPENGENT_TUNNEL__CREDENTIAL_LISTEN_ADDR` | `tunnel.credential_listen_addr` | 字符串 | — | CredentialListenAddr 是 Gateway 中模型凭据代换端点（HTTPS，mTLS，只接受实例证书；D-057）的监听地址；为空表示不提供。 |
| `OPENGENT_TUNNEL__CREDENTIAL_PUBLIC_ADDR` | `tunnel.credential_public_addr` | 字符串 | — | CredentialListenAddr 是 Gateway 中模型凭据代换端点（HTTPS，mTLS，只接受实例证书；D-057）的监听地址；为空表示不提供。 |
| `OPENGENT_TUNNEL__CREDENTIAL_ADDR` | `tunnel.credential_addr` | 字符串 | — | CredentialAddr 是控制面访问 Gateway 代换监听的 host:port（例如 Compose 中的 gateway:8446）：模型网关的连接测试（`:test`）经其内部端点 `/internal/model-gateway/test` 执行，以控制面的平台组件证书认证。 |
| `OPENGENT_TUNNEL__RELAY_ENTRY__ENROLL_ADDR` | `tunnel.relay_entry.enroll_addr` | 字符串 | — | EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。 |
| `OPENGENT_TUNNEL__RELAY_ENTRY__HUB_ADDR` | `tunnel.relay_entry.hub_addr` | 字符串 | — | EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。 |
| `OPENGENT_TUNNEL__RELAY_ENTRY__CREDENTIAL_ADDR` | `tunnel.relay_entry.credential_addr` | 字符串 | — | EnrollAddr / HubAddr / CredentialAddr 是沙箱经中继访问注册服务、Tunnel Hub 与凭据代换端点的 host:port。 |
| `OPENGENT_TUNNEL__K8S_OPERATOR_IMAGE` | `tunnel.k8s_operator_image` | 字符串 | — | K8sOperatorImage / K8sEgressImage 覆盖模式 B 集群内组件的镜像（默认为与平台同版本的公开镜像，D-052）。 |
| `OPENGENT_TUNNEL__K8S_EGRESS_IMAGE` | `tunnel.k8s_egress_image` | 字符串 | — | K8sOperatorImage / K8sEgressImage 覆盖模式 B 集群内组件的镜像（默认为与平台同版本的公开镜像，D-052）。 |
| `OPENGENT_CACHE__DRIVER` | `cache.driver` | 字符串 | — | Driver 取 memory（默认）或 redis。 |
| `OPENGENT_CACHE__REDIS_URL` | `cache.redis_url` | 字符串 | — | RedisURL 是 redis:// 或 rediss:// 地址，可含密码；只来自环境变量或配置文件，不写日志。 |
| `OPENGENT_SECRETS__MASTER_KEY` | `secrets.master_key` | 字符串 | — | MasterKey 是信封加密的主密钥（32 字节，标准 Base64），控制面与 Gateway 使用同一个值；丢失后已保存的密钥无法解密。 |
| `OPENGENT_SECRETS__LEGACY_AAD_WRITE` | `secrets.legacy_aad_write` | 布尔 | — | LegacyAADWrite 用于从 D-150 之前版本滚动升级期间保持旧副本兼容：设为 true 时仍持久化 bound_destination 并兼容读取 v0/v1，但新写与轮换密文暂按 aad_version=0 封装；全部副本升级完毕后恢复默认 false 即自动写入 aad_version=1。 |
| `OPENGENT_OBJECTSTORE__ENDPOINT` | `objectstore.endpoint` | 字符串 | — | Endpoint 是 host[:port]，不含协议（例如 oss-cn-hangzhou.aliyuncs.com、minio:9000）。 |
| `OPENGENT_OBJECTSTORE__SECURE` | `objectstore.secure` | 布尔 | `true` | Secure 为 true 时使用 HTTPS。 |
| `OPENGENT_OBJECTSTORE__REGION` | `objectstore.region` | 字符串 | `us-east-1` | Region 是签名使用的区域；MinIO 等不区分区域的服务保持默认值。 |
| `OPENGENT_OBJECTSTORE__BUCKET` | `objectstore.bucket` | 字符串 | — | Bucket 是平台使用的桶（快照、桌面安装包、Agent 制品），需预先创建。 |
| `OPENGENT_OBJECTSTORE__ACCESS_KEY` | `objectstore.access_key` | 字符串 | — | AccessKey / SecretKey 是访问凭据；只来自环境变量或配置文件，不写日志。 |
| `OPENGENT_OBJECTSTORE__SECRET_KEY` | `objectstore.secret_key` | 字符串 | — | AccessKey / SecretKey 是访问凭据；只来自环境变量或配置文件，不写日志。 |
| `OPENGENT_OBJECTSTORE__ADDRESSING_STYLE` | `objectstore.addressing_style` | 字符串 | `auto` | AddressingStyle 取 auto / path / virtual。 |
| `OPENGENT_OBJECTSTORE__CA_FILE` | `objectstore.ca_file` | 字符串 | — | CAFile 是自建服务的 CA 证书（PEM）；为空时使用系统根证书。 |
| `OPENGENT_OBJECTSTORE__PRESIGN_TTL` | `objectstore.presign_ttl` | 时长 | `15m` | PresignTTL 是预签名 URL 的有效期（实例侧直接上传 / 下载快照时使用）。 |
| `OPENGENT_MODEL_GATEWAY__ENABLED` | `model_gateway.enabled` | 布尔 | `false` | Enabled 打开代换端点上的 `/m/{protocol}/…` 路径（OPENGENT_MODEL_GATEWAY__ENABLED），默认关闭；关闭时 `/m/` 一律 404，与未引入模型网关时相同。 |
| `OPENGENT_MODEL_GATEWAY__MAX_REQUEST_BYTES` | `model_gateway.max_request_bytes` | 数字 | `134217728` | MaxRequestBytes 是单个请求体（解压后）的上限，默认 128 MiB。 |
| `OPENGENT_MODEL_GATEWAY__REQUEST_READ_TIMEOUT` | `model_gateway.request_read_timeout` | 时长 | `60s` | RequestReadTimeout 是读取请求体的空闲时限（每收到字节即顺延），默认 60 秒。 |
| `OPENGENT_MODEL_GATEWAY__MAX_ATTEMPTS` | `model_gateway.max_attempts` | 数字 | `3` | MaxAttempts 是一次请求首轮（首字节之前）最多尝试的上游（账户）次数，默认 3；若路由组开启 patience_sec（上限 240 秒），全员临时限流或过载时还会在 patience 窗口内按退避（2s→30s，最多 12 轮）与各候选 Retry-After 重试临时繁忙候选（D-124a）。 |
| `OPENGENT_MODEL_GATEWAY__ACCOUNT_MAX_CONCURRENCY` | `model_gateway.account_max_concurrency` | 数字 | `0` | AccountMaxConcurrency 是每个账户同时在上游的请求数上限的默认值，默认 0（不限）；超出时排队，满了换下一个候选。 |
| `OPENGENT_MODEL_GATEWAY__ACCOUNT_MAX_RPM` | `model_gateway.account_max_rpm` | 数字 | `0` | AccountMaxRPM 是每个账户每分钟发往上游的请求数上限的默认值，默认 0（不限）。 |
| `OPENGENT_MODEL_GATEWAY__AFFINITY_TTL` | `model_gateway.affinity_ttl` | 时长 | `1h` | AffinityTTL 是会话粘连（同一会话固定到上次回答的账户，只在内存中保存会话键的哈希，D-078）的有效期，默认 1 小时。 |
| `OPENGENT_MODEL_GATEWAY__CONTINUATION_TTL` | `model_gateway.continuation_ttl` | 时长 | `168h` | ContinuationTTL 是有状态 continuation 绑定（Responses 的回复被上游保存后，previous_response_id → 产生它的连接、账户与路由组发布版本，保存在数据库中、只存响应 ID 的哈希）的有效期，默认 168h（7 天），取值 1h–720h（上游保存回复 30 天）。 |
| `OPENGENT_MODEL_GATEWAY__PUBLIC_URL` | `model_gateway.public_url` | 字符串 | `` | PublicURL 是实例外调用方（虚拟 Key，P1）的推理入口，例如 https://models.example.com：Gateway HTTP 监听上 Host 为该主机的请求只提供 `/m/{protocol}/…`，以虚拟 Key 鉴权。 |
| `OPENGENT_MODEL_GATEWAY__PUBLIC_IP_RATE_LIMIT` | `model_gateway.public_ip_rate_limit` | 数字 | `1200` | PublicIPRateLimit 是推理入口每个客户端 IP 每分钟的请求上限（在鉴权之前计数），默认 1200，0 为不限。 |
| `OPENGENT_MODEL_GATEWAY__PUBLIC_AUTH_FAILURE_LIMIT` | `model_gateway.public_auth_failure_limit` | 数字 | `30` | PublicAuthFailureLimit 是每个客户端 IP 每分钟允许的鉴权失败次数，默认 30；用完后该 IP 在本分钟内的请求不再查库，一律 429。 |
| `OPENGENT_MODEL_GATEWAY__TRUSTED_PROXIES` | `model_gateway.trusted_proxies` | 列表 | — | TrustedProxies 是推理入口前的可信反向代理（Ingress / 负载均衡）的 IP 或 CIDR：只有来自它们的请求才采信 X-Forwarded-For（取最右侧的非可信地址）作为客户端 IP。 |
| `OPENGENT_MODEL_GATEWAY__METRICS_LISTEN_ADDR` | `model_gateway.metrics_listen_addr` | 字符串 | `` | MetricsListenAddr 非空时在该地址（host:port）提供模型网关的 /metrics（Prometheus，例如允许列表之外被拒的端点计数）。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH` | `model_gateway.plugin_digest_mismatch` | 字符串 | `fail` | PluginDigestMismatch 是插件 manifest 摘要不一致时的处理（与控制面读取同一个变量，见 ServerModelGateway）：fail（默认）拒绝启动；disable_plugin 照常启动，不注册该插件，路由时把它的成员按插件不可用跳过（digest_mismatch），并计入 opengent_model_gateway_plugin_digest_mismatch。 |
| `OPENGENT_MODEL_GATEWAY__MANAGEMENT_LOCKOUT_RECOVERY` | `model_gateway.management_lockout_recovery` | 字符串 | `restart` | ManagementLockoutRecovery 是外部后端管理请求连续被拒后的地址级暂停如何解除（第 172 项）：restart（默认）直到 Gateway 重启；cooldown 距最后一次被拒满 30 分钟后自动解除。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_RUNTIME` | `model_gateway.plugin_runtime` | 字符串 | — | PluginRuntime 是执行 Magpie / OpenCode v1 供应商插件的 JS 运行时路径（bun 或 node）；为空时自动在 PATH 中依次探测 bun、node。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_STORAGE_DIR` | `model_gateway.plugin_storage_dir` | 字符串 | — | PluginStorageDir 是 Gateway 存放已安装 Magpie / OpenCode v1 供应商插件包的隔离目录；为空时使用系统临时目录子路径。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_CATALOG_URL` | `model_gateway.plugin_catalog_url` | 字符串 | — | PluginCatalogURL 是 Magpie 社区供应商插件目录地址（与 ServerModelGateway 同名变量）；设为 "off" 禁用远端目录。 |
| `OPENGENT_MODEL_GATEWAY__PLUGIN_SANDBOX_MODE` | `model_gateway.plugin_sandbox_mode` | 字符串 | `auto` | PluginSandboxMode 控制 Magpie / OpenCode v1 供应商插件子进程的 OS 级沙箱隔离（D-134）：auto（默认，Linux 下启用 --unshare-all 空网络命名空间与受控 Unix Socket 出站代理，生产模式缺失可用 bwrap 时默认拒绝启动，仅非生产环境告警降级）、bwrap（强制模式，任意环境下必须存在可用 bwrap，否则拒绝启动）、off（显式关闭 OS 沙箱）。 |
| `OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS` | `model_gateway.block_private_upstreams` | 布尔 | `false` | BlockPrivateUpstreams 开启后禁止模型网关（/m/、/p/、外部连接器与保存前探测）访问 RFC1918/CGNAT/ULA 等私网地址，防止多租户 SaaS 中租户探测或代理平台 VPC/K8s 内网服务。 |
| `OPENGENT_MODEL_GATEWAY__ALLOWED_PRIVATE_UPSTREAMS` | `model_gateway.allowed_private_upstreams` | 列表 | — | AllowedPrivateUpstreams 是 BlockPrivateUpstreams=true 时的私网放行白名单（逗号分隔的 CIDR、IP、主机名或 http(s) URL）；平台自带的 BundledSub2APIURLs 会自动加入放行名单，云元数据、链路本地与回环地址永不放行。 |
| `OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS` | `model_gateway.bundled_sub2api_urls` | 列表 | — | BundledSub2APIURLs 与 ServerModelGateway 读取同一环境变量（OPENGENT_MODEL_GATEWAY__BUNDLED_SUB2API_URLS），在 BlockPrivateUpstreams=true 时自动豁免平台自带 Sub2API 地址。 |
| `OPENGENT_RELAY__PEERS` | `relay.peers` | []config.RelayPeer | — | Peers 是要连接的中继。 |
| `OPENGENT_RELAY__CONNECTIONS_PER_PEER` | `relay.connections_per_peer` | 数字 | `2` | ConnectionsPerPeer 是每个副本到每个中继的连接数，默认 2。 |
| `OPENGENT_RELAY__MAX_STREAMS` | `relay.max_streams` | 数字 | `2048` | MaxStreams 是每条连接同时承载的数据流上限，默认 2048；超出时拒绝新的沙箱连接。 |
| `OPENGENT_RELAY__ENROLL_UPSTREAM` | `relay.enroll_upstream` | 字符串 | — | EnrollUpstream 是控制面注册服务的地址（host:port，例如 server:8443），注册流量原样透传（TLS 由注册服务终止）。 |
| `OPENGENT_RELAY__CERT_TTL` | `relay.cert_ttl` | 时长 | `2160h` | CertTTL 是续期时签发的中继证书有效期，默认 90 天。 |
| `OPENGENT_RELAY__REPLICA` | `relay.replica` | 字符串 | — | Replica 是本副本在中继日志与指标中的名称，为空时取主机名（Pod 名）。 |
| `OPENGENT_RELAY__METRICS_LISTEN_ADDR` | `relay.metrics_listen_addr` | 字符串 | — | MetricsListenAddr 非空时在该地址提供连接器的 /metrics（Prometheus），不要对外开放。 |
| `OPENGENT_TELEMETRY__OTLP__ENABLED` | `telemetry.otlp.enabled` | 布尔 | `false` | Enabled 开启平台级 OTLP 导出（OPENGENT_TELEMETRY__OTLP__ENABLED），默认关闭。 |
| `OPENGENT_TELEMETRY__OTLP__ENDPOINT` | `telemetry.otlp.endpoint` | 字符串 | — | Endpoint 是 OTLP/HTTP 接收器基址（例如 http://otel-collector:4318 或 https://otlp.example.com）；导出器会自动拼接 /v1/traces 与 /v1/metrics。 |
| `OPENGENT_TELEMETRY__OTLP__SERVICE_NAME` | `telemetry.otlp.service_name` | 字符串 | `opengent-gateway` | ServiceName 写入 OTLP resource 的 service.name 属性，默认 opengent-gateway。 |
| `OPENGENT_TELEMETRY__OTLP__HEADERS` | `telemetry.otlp.headers` | map[string]string | — | Headers 是随 OTLP HTTP 请求发送的可选附加请求头（如鉴权令牌，不落日志）。 |
| `OPENGENT_TELEMETRY__OTLP__EXPORT_TRACES` | `telemetry.otlp.export_traces` | 布尔 | `true` | ExportTraces 控制是否导出 GenAI Semantic Conventions Span 至 /v1/traces，默认开启。 |
| `OPENGENT_TELEMETRY__OTLP__EXPORT_METRICS` | `telemetry.otlp.export_metrics` | 布尔 | `true` | ExportMetrics 控制是否导出 Token/延迟/请求计数指标至 /v1/metrics，默认开启。 |
| `OPENGENT_TELEMETRY__OTLP__BATCH_SIZE` | `telemetry.otlp.batch_size` | 数字 | `64` | BatchSize 是单批导出的最大记录条数，默认 64。 |
| `OPENGENT_TELEMETRY__OTLP__FLUSH_INTERVAL` | `telemetry.otlp.flush_interval` | 时长 | `5s` | FlushInterval 是后台异步刷盘周期，默认 5s。 |

## 公网中继（relay）

| 环境变量 | YAML 键 | 类型 | 默认值 | 说明 |
| --- | --- | --- | --- | --- |
| `OPENGENT_RELAY_LISTEN__ENROLL` | `listen.enroll` | 字符串 | `:8443` | Enroll / Hub / Credential 是沙箱访问注册服务、Tunnel Hub 与凭据代换端点的公网监听地址。 |
| `OPENGENT_RELAY_LISTEN__HUB` | `listen.hub` | 字符串 | `:8444` | Enroll / Hub / Credential 是沙箱访问注册服务、Tunnel Hub 与凭据代换端点的公网监听地址。 |
| `OPENGENT_RELAY_LISTEN__CREDENTIAL` | `listen.credential` | 字符串 | `:8446` | Enroll / Hub / Credential 是沙箱访问注册服务、Tunnel Hub 与凭据代换端点的公网监听地址。 |
| `OPENGENT_RELAY_LISTEN__CONNECTOR` | `listen.connector` | 字符串 | `:7443` | Connector 是平台连接器（Gateway）连入的监听地址。 |
| `OPENGENT_RELAY_LISTEN__METRICS` | `listen.metrics` | 字符串 | `127.0.0.1:9464` | Metrics 是 Prometheus 指标与健康检查的监听地址，不要对公网开放。 |
| `OPENGENT_RELAY_SERVER_NAME` | `server_name` | 字符串 | — | ServerName 是期望的 SNI，必须等于平台的 tunnel.server_name。 |
| `OPENGENT_RELAY_PLATFORM_CA_FILE` | `platform_ca_file` | 字符串 | — | PlatformCAFile 是平台 CA 证书（公开），只用于校验连接器的客户端证书与本中继的证书链。 |
| `OPENGENT_RELAY_PLATFORM_CA_FINGERPRINT` | `platform_ca_fingerprint` | 字符串 | — | PlatformCAFingerprint 是平台 CA 证书 DER 的 SHA-256（与安装命令中的指纹相同），启动时比对 PlatformCAFile。 |
| `OPENGENT_RELAY_CERT_FILE` | `cert_file` | 字符串 | `/var/lib/opengent-relay/relay.pem` | CertFile / KeyFile 是中继证书与私钥（opengent-relay init 生成私钥与 CSR，控制面签发证书）。 |
| `OPENGENT_RELAY_KEY_FILE` | `key_file` | 字符串 | `/var/lib/opengent-relay/relay-key.pem` | CertFile / KeyFile 是中继证书与私钥（opengent-relay init 生成私钥与 CSR，控制面签发证书）。 |
| `OPENGENT_RELAY_ALLOW_CIDRS` | `allow_cidrs` | 列表 | — | AllowCIDRs 非空时只接受这些来源地址段（例如沙箱平台公布的出口地址段）。 |
| `OPENGENT_RELAY_LIMITS__HELLO_TIMEOUT` | `limits.hello_timeout` | 时长 | `5s` | HelloTimeout 是读完 ClientHello 的上限。 |
| `OPENGENT_RELAY_LIMITS__MAX_HELLO_BYTES` | `limits.max_hello_bytes` | 数字 | `16384` | MaxHelloBytes 是 ClientHello 检查阶段最多读取的字节数，超过即拒绝。 |
| `OPENGENT_RELAY_LIMITS__PER_IP_RATE` | `limits.per_ip_rate` | 数字 | `50` | PerIPRate / PerIPBurst 是每个来源 IP 新建连接的令牌桶（每秒速率与突发量）。 |
| `OPENGENT_RELAY_LIMITS__PER_IP_BURST` | `limits.per_ip_burst` | 数字 | `200` | PerIPRate / PerIPBurst 是每个来源 IP 新建连接的令牌桶（每秒速率与突发量）。 |
| `OPENGENT_RELAY_LIMITS__PER_IP_CONCURRENT` | `limits.per_ip_concurrent` | 数字 | `2000` | PerIPConcurrent / MaxConcurrent 是每个来源 IP 与全局的并发连接上限（包括检查中的连接）。 |
| `OPENGENT_RELAY_LIMITS__MAX_CONCURRENT` | `limits.max_concurrent` | 数字 | `20000` | PerIPConcurrent / MaxConcurrent 是每个来源 IP 与全局的并发连接上限（包括检查中的连接）。 |
| `OPENGENT_RELAY_LIMITS__OPEN_TIMEOUT` | `limits.open_timeout` | 时长 | `10s` | OpenTimeout 是下发 Open 之后等待连接器回连 OpenData 的上限。 |
| `OPENGENT_RELAY_LIMITS__IDLE_TIMEOUT` | `limits.idle_timeout` | 时长 | `10m` | IdleTimeout 是转发中的连接两个方向都没有数据时的关闭时限；0 表示不限。 |
| `OPENGENT_RELAY_LIMITS__DEFAULT_MAX_STREAMS` | `limits.default_max_streams` | 数字 | `2048` | DefaultMaxStreams 是连接器未声明 max_streams 时每条会话的数据流上限。 |
| `OPENGENT_RELAY_LOG__LEVEL` | `log.level` | 字符串 | `info` | Level 取 debug / info / warn / error。 |
| `OPENGENT_RELAY_LOG__FORMAT` | `log.format` | 字符串 | `json` | Format 取 json（默认）或 text。 |

## Node Agent（node）

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_NODE_AGENT_PACKAGE_CONNECT_TIMEOUT` | `10s` | AgentPackageConnectTimeout 是下载制品时建立连接（含 TLS 握手）的上限，AgentPackageHeaderTimeout 是发出请求后等待响应头的上限（待确认第 272 项）：对象存储丢包时不必等 TCP 连接超时（Linux 约 127 秒）才退回镜像 CLI。 |
| `OPENGENT_NODE_AGENT_PACKAGE_HEADER_TIMEOUT` | `30s` | AgentPackageConnectTimeout 是下载制品时建立连接（含 TLS 握手）的上限，AgentPackageHeaderTimeout 是发出请求后等待响应头的上限（待确认第 272 项）：对象存储丢包时不必等 TCP 连接超时（Linux 约 127 秒）才退回镜像 CLI。 |
| `OPENGENT_NODE_LOG_LEVEL` | `info` | LogLevel 取 debug / info / warn / error。 |
| `OPENGENT_NODE_EGRESS` | `proxy` | Egress 是实例出站方式：proxy（默认，经节点出站代理）或 open（直接出站，只用于本地开发，需同时设置 OPENGENT_NODE_DEV=1）。 |
| `OPENGENT_NODE_EGRESS_IMAGE` | 与组件版本相同的出站代理镜像 | EgressImage 是 Node Agent 创建的出站代理容器的镜像。 |
| `OPENGENT_NODE_EGRESS_DIR` | `/var/lib/opengent-egress` | EgressDir 是写入出站策略文件的目录（出站代理容器挂载同一目录读取）。 |
| `OPENGENT_NODE_EGRESS_VOLUME` | — | EgressVolume 是挂载在 EgressDir 并与出站代理共用的 Docker 卷（Node Agent 运行在容器中时设置）。 |
| `OPENGENT_NODE_HOST_FIREWALL` | `nftables` | HostFirewall 是 proxy 模式下实例网络在宿主机上的默认拒绝：nftables（默认）或 off（见 arch-egress.md）。 |
| `OPENGENT_NODE_DEV` | `0` | 开关：设为 `1` 时启用。Development 为真时才允许 Egress=open（只用于本地开发）。 |
| `OPENGENT_NODE_MODE` | `docker` | Mode 是实例实现：docker（默认）或 ssh（没有 Docker 的主机：systemd 单元，D-065）。 |
| `OPENGENT_NODE_DATA_DIR` | `/var/lib/opengent` | DataDir 是 ssh 模式下 rootfs 与实例数据的目录。 |
| `OPENGENT_NODE_INSECURE_REGISTRIES` | — | InsecureRegistries 是 ssh 模式下经明文 HTTP 拉取镜像的仓库（逗号分隔；回环与私有地址总是明文）。 |
| `OPENGENT_NODE_BUILDKIT_IMAGE` | — | BuildKitImage 是构建机运行自定义镜像构建的 rootless BuildKit 镜像（CI3）；为空时使用内置的 digest 固定版本。 |
| `OPENGENT_NODE_TRIVY_IMAGE` | — | TrivyImage 是构建机扫描自定义镜像的 Trivy 镜像（CI4）；为空时使用内置的 digest 固定版本。 |
| `OPENGENT_NODE_SCOPE` | — | Scope 是 Docker 模式下本节点资源的作用域标签（opengent.scope，例如 Compose 项目名）：同一主机上先后运行的不同部署互不接管对方的实例网络与出站代理。 |
| `OPENGENT_NODE_AGENT_PACKAGE_DIR` | — | AgentPackageDir 是 Docker 模式下 Agent 制品的节点缓存目录（PRD §9.7），为空时为 <state-dir>/agent-packages；AgentPackageVolume 非空时实例改为从该 Docker 卷按子路径挂载（Node Agent 运行在容器中、缓存目录是同一个卷的挂载点）。 |
| `OPENGENT_NODE_AGENT_PACKAGE_VOLUME` | — | AgentPackageDir 是 Docker 模式下 Agent 制品的节点缓存目录（PRD §9.7），为空时为 <state-dir>/agent-packages；AgentPackageVolume 非空时实例改为从该 Docker 卷按子路径挂载（Node Agent 运行在容器中、缓存目录是同一个卷的挂载点）。 |
| `OPENGENT_NODE_AGENT_PACKAGE_REVERIFY` | `0` | 开关：设为 `1` 时启用。AgentPackageReverify 为真时每次复用节点缓存中的制品前按下载时记录的目录摘要重新校验（待确认第 266 项，默认关）；不一致时重新下载。 |

## K8s / K3s Operator（operator）

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT` | `10m0s` | ScheduleTimeout 是实例 Pod 无法调度（集群容量不足等）时等待的时间（OPENGENT_OPERATOR_SCHEDULE_TIMEOUT，默认 10m），超时后启动以容量不足失败并撤回 Pod。 |
| `OPENGENT_OPERATOR_LOG_LEVEL` | `info` | LogLevel 取 debug / info / warn / error。 |
| `OPENGENT_OPERATOR_NAMESPACE` | `opengent-system` | Namespace 是 Operator 所在的命名空间：身份 Secret 与选主 Lease 放在这里。 |
| `OPENGENT_OPERATOR_IDENTITY_SECRET` | `opengent-operator-identity` | IdentitySecret 保存注册后的节点身份、证书与私钥。 |
| `OPENGENT_OPERATOR_ENROLL` | — | EnrollAddr / HubAddr 是首次注册时注册服务与 Tunnel Hub 的 host:port（与 Node Agent 的安装命令相同）；身份 Secret 已存在时不再使用 EnrollAddr。 |
| `OPENGENT_OPERATOR_HUB` | — | EnrollAddr / HubAddr 是首次注册时注册服务与 Tunnel Hub 的 host:port（与 Node Agent 的安装命令相同）；身份 Secret 已存在时不再使用 EnrollAddr。 |
| `OPENGENT_OPERATOR_SERVER_NAME` | — | ServerName 是注册服务与 Hub 证书中的主机名（平台的 tunnel.server_name）。 |
| `OPENGENT_OPERATOR_CA_FINGERPRINT` | — | CAFingerprint 是平台 CA 证书 DER 的 SHA-256，首次注册时据此校验注册服务。 |
| `OPENGENT_OPERATOR_TOKEN_FILE` | `/etc/opengent-operator/registration/token` | TokenFile 是一次性注册令牌所在的文件（Helm Chart 从 Secret 挂载）；注册成功后不再读取。 |
| `OPENGENT_OPERATOR_CLUSTER_NAME` | `kubernetes` | ClusterName 作为节点的主机名上报。 |
| `OPENGENT_OPERATOR_LEADER_ELECTION` | `1` | 开关：设为 `1` 时启用。LeaderElection 为真（默认）时多副本经 Lease 选主，只有主副本连接平台并调和。 |
| `OPENGENT_OPERATOR_HEALTH_ADDR` | `:8081` | HealthAddr / MetricsAddr 是健康检查与 Prometheus 指标的监听地址。 |
| `OPENGENT_OPERATOR_METRICS_ADDR` | `:8080` | HealthAddr / MetricsAddr 是健康检查与 Prometheus 指标的监听地址。 |
| `OPENGENT_OPERATOR_TUNNEL_ONLY` | — | 开关：设为 `1` 时启用。TunnelOnly 让 Operator 作为模式 B 的集群内隧道组件运行（需求文档 §8.3.1；M2 B2）：写入期望状态、回报结果、连到实例 Pod、维护出站策略，但不调和 AgentInstance（调和在平台控制面进行）。 |
| `OPENGENT_OPERATOR_IMAGE` | — | Image 是 Operator 自身的镜像：K8s 构建机的构建 Pod 用它运行受信的 prepare / publish 步骤（自定义镜像 CI7a）。 |
| `OPENGENT_OPERATOR_BUILDKIT_IMAGE` | — | BuildKitImage 覆盖构建使用的 rootless BuildKit 镜像（内网同步副本，必须以 digest 固定）；为空时使用内置默认值。 |
| `OPENGENT_OPERATOR_TRIVY_IMAGE` | — | TrivyImage 覆盖漏洞扫描使用的 Trivy 镜像（同上）。 |
| `OPENGENT_OPERATOR_BUILD_JAVA_DB` | — | 开关：设为 `1` 时启用。BuildJavaDB 为真时 K8s 构建也下载 Java 索引库（每次构建下载，约数百 MB）；默认不下载，跳过 jar / war。 |
| `OPENGENT_OPERATOR_BUILD_BASE_CACHE_CLAIM` | — | BuildBaseCacheClaim 是预置的 PVC 名称，用于跨构建复用基础镜像 OCI layout；为空时每次构建使用 emptyDir。 |
| `OPENGENT_OPERATOR_BUILD_TRIVY_CACHE_CLAIM` | — | BuildTrivyCacheClaim 是预置的 PVC 名称，用于跨构建复用 Trivy 漏洞库；为空时每次构建使用 emptyDir。 |
| `OPENGENT_OPERATOR_BUILDS_ENABLED` | — | Builds 决定本集群是否作为自定义镜像构建机（OPENGENT_OPERATOR_BUILDS_ENABLED，Chart 按 builds.enabled 设置）。 |
| `OPENGENT_OPERATOR_L1_USER_NAMESPACES` | — | 开关：设为 `1` 时启用。L1UserNamespaces 为真时对 L1（runc，未设置 RuntimeClass）实例 Pod 启用 Kubernetes User Namespaces（hostUsers: false，K8s v1.36 GA）；需 Linux ≥ 6.3、containerd ≥ 2.0 且存储卷支持 idmapped mounts。 |

## 出站代理（egress）

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_EGRESS_CONNECT_PORT` | `3128` | ConnectPort 是 HTTP CONNECT 端口（0 表示关闭）；DNSPort 是 DNS 端口。 |
| `OPENGENT_EGRESS_DNS_PORT` | `53` | ConnectPort 是 HTTP CONNECT 端口（0 表示关闭）；DNSPort 是 DNS 端口。 |
| `OPENGENT_EGRESS_RELOAD_INTERVAL` | `250ms` | ReloadInterval 是出站代理轮询检查策略文件元数据变更的周期。 |
| `OPENGENT_EGRESS_LOG_LEVEL` | `info` | LogLevel 取 debug / info / warn / error。 |
| `OPENGENT_EGRESS_POLICY_FILE` | `/etc/opengent-egress/policy.json` | PolicyFile 是 Node Agent 写入的出站策略文件。 |
| `OPENGENT_EGRESS_POLICY_CONFIGMAP` | — | PolicyConfig 是 K8s Operator 写入策略的 ConfigMap（namespace/name），设置后代替 PolicyFile。 |
| `OPENGENT_EGRESS_LISTEN_IP` | `0.0.0.0` | ListenIP 是代理与 DNS 的监听地址。 |
| `OPENGENT_EGRESS_PROXY_IP` | — | ProxyIP 是 DNS 应答中返回的 IPv4 地址：auto（客户端所在网络上的本机地址）、具体地址或 service:<namespace>/<name>（其 Cluster IP）。 |
| `OPENGENT_EGRESS_PORTS` | `80,443` | Ports 是按 SNI / Host 转发的端口（逗号分隔）；port=listen-port 表示在另一端口监听（例如 443=8443）。 |
| `OPENGENT_EGRESS_UPSTREAM_DNS` | — | UpstreamDNS 是上游 DNS 的 host:port；为空时使用系统解析器。 |

## Runtime Agent（runtime-agent，实例内）

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_AGENT_UID` | `10001` | AgentUID 是运行 T3 与终端的用户（统计终端前台进程只看该用户）。 |
| `OPENGENT_LOG_LEVEL` | `info` | LogLevel 取 debug / info / warn / error。 |
| `OPENGENT_PLATFORM_CA` | — | PlatformCA 是平台内部 CA 证书（PEM 内容），用于校验访问两个 mTLS 端口的客户端证书。 |
| `OPENGENT_FORWARD_ADDR` | `:7443` | ForwardAddr 是转发到 T3 Runtime 的 mTLS 端口（Gateway 经此访问 T3）；ControlAddr 是控制 API 的 mTLS 端口（arch-platform.md）。 |
| `OPENGENT_CONTROL_ADDR` | `:7444` | ForwardAddr 是转发到 T3 Runtime 的 mTLS 端口（Gateway 经此访问 T3）；ControlAddr 是控制 API 的 mTLS 端口（arch-platform.md）。 |
| `OPENGENT_RUNTIME_ADDR` | `127.0.0.1:3773` | RuntimeAddr 是 T3 Runtime 在实例内回环上的地址。 |
| `OPENGENT_INIT_SOCKET` | `/run/opengent/init.sock` | InitSocket 是 og-init 的 Unix 套接字。 |
| `OPENGENT_EGRESS_PROXY` | — | EgressProxy 是执行目标注入的出站代理地址（快照访问对象存储时使用）。 |
| `OPENGENT_INSTANCE_ID` | — | InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为 true，此时还要以实例证书建立实例主动隧道。 |
| `OPENGENT_INSTANCE_TUNNEL` | — | 开关：设为 `1` 时启用。InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为 true，此时还要以实例证书建立实例主动隧道。 |
| `OPENGENT_EGRESS_MODE` | — | EgressMode 是沙箱目标的出站方式（M7-6，OPENGENT_EGRESS_MODE）：platform 表示出站由沙箱平台的原生策略执行、直连互联网；为空或其他值按 tunnel 处理。 |
| `OPENGENT_IDENTITY_DIR` | `/var/lib/opengent-runtime/identity` | InstanceID 与 Tunnel* 是实例证书的引导配置（M2 U3、V1，所有目标）；InstanceTunnel 只在没有节点的目标上为 true，此时还要以实例证书建立实例主动隧道。 |
| `OPENGENT_CREDENTIAL_ENDPOINT` | — | CredentialEndpoint 是模型凭据代换端点的 host:port（D-057）；为空表示不使用代换。 |
| `OPENGENT_MODEL_ADDR` | `127.0.0.1:7447` | CredentialEndpoint 是模型凭据代换端点的 host:port（D-057）；为空表示不使用代换。 |
| `OPENGENT_TUNNEL_ENROLL` | — | TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。 |
| `OPENGENT_TUNNEL_HUB` | — | TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。 |
| `OPENGENT_TUNNEL_SERVER_NAME` | — | TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。 |
| `OPENGENT_TUNNEL_CA_FINGERPRINT` | — | TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。 |
| `OPENGENT_TUNNEL_TOKEN` | — | TunnelEnroll / TunnelHub 是兑换实例证书的注册服务与实例主动隧道的 Tunnel Hub（host:port）；TunnelServerName 与 TunnelCAFingerprint 用于校验它们；TunnelToken 是执行目标注入的一次性引导令牌。 |
| `OPENGENT_TUNNEL_TOKEN_DELIVERY` | — | TunnelTokenDelivery 为 file 时表示一次性引导令牌经由身份目录中的 bootstrap-token 文件投递，不在容器环境变量中注入 OPENGENT_TUNNEL_TOKEN。 |

## og-init（实例内）

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_LOG_LEVEL` | `info` | LogLevel 取 debug / info / warn / error。 |
| `OPENGENT_T3_BIN` | `/usr/local/bin/t3` | T3Bin / RuntimeAgentBin 是镜像中 T3 Runtime 与 Runtime Agent 的可执行文件。 |
| `OPENGENT_RUNTIME_AGENT_BIN` | `/opt/opengent/runtime/runtime-agent` | T3Bin / RuntimeAgentBin 是镜像中 T3 Runtime 与 Runtime Agent 的可执行文件。 |
| `OPENGENT_CODE_SERVER_BIN` | `/opt/code-server/bin/code-server` | CodeServerBin 是镜像中的 code-server（M6 C17）；IDEPort 是它在回环上的端口。 |
| `OPENGENT_AGENT_UID` | `10001` | AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。 |
| `OPENGENT_AGENT_GID` | 与 `OPENGENT_AGENT_UID` 相同 | AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。 |
| `OPENGENT_RUNTIME_UID` | `10002` | AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。 |
| `OPENGENT_RUNTIME_GID` | 与 `OPENGENT_RUNTIME_UID` 相同 | AgentUID / AgentGID 与 RuntimeUID / RuntimeGID 是 agent 与 og-runtime 的身份。 |
| `OPENGENT_T3_PORT` | `3773` | T3Port 是 T3 Runtime 在回环上的端口（SSH 目标的实例共用主机网络，每个实例一个端口）。 |
| `OPENGENT_IDE_PORT` | `13337` | CodeServerBin 是镜像中的 code-server（M6 C17）；IDEPort 是它在回环上的端口。 |

## 自定义镜像构建步骤（operator build-step，K8s 构建 Pod 内）

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_BUILD_PROXY` | — | Proxy 是受信步骤访问镜像仓库与漏洞库时使用的出站代理 CONNECT 地址（host:port）；为空时直接连接。 |

## ogctl 与 SDK

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPENGENT_BASE_URL` | `http://localhost:8080` | BaseURL 是平台地址（Gateway）。 |
| `OPENGENT_API_KEY` | — | APIKey 是通用 API 令牌或服务账号令牌（供 ogctl api 使用）。 |
| `OPENGENT_PLATFORM_TOKEN` | — | PlatformToken 是平台超管运维专用令牌（供 ogctl platform 使用，须为超级管理员个人 API Token `ogt_...`，不与租户令牌混用）。 |
| `OPENGENT_TENANT_TOKEN` | — | TenantToken 是租户管理专用令牌（供 ogctl tenant 使用，推荐租户服务账号 Key `ogsa_...` 或租户管理员个人 API Token `ogt_...`，不与平台令牌混用）。 |
| `OPENGENT_TENANT` | — | Tenant 是默认租户（slug 或 ID，对应 X-OpenGent-Tenant）。 |
