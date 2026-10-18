# 桌面端打包、签名与分发

> 状态：有效
> 最后核对：2026-10-18（M2 S5：更新源迁到对象存储）
> 关联代码：server/internal/gateway/downloads.go、server/internal/app/gateway.go、deploy/compose/docker-compose.yml、deploy/helm/opengent/templates/_helpers.tpl、server/internal/service/desktop_release.go、admin-web/src/features/desktop-releases/、scripts/desktop-dev-signing.sh、t3code/scripts/build-desktop-artifact.ts、t3code/scripts/lib/opengent-desktop.ts、t3code/scripts/lib/opengent-adhoc-sign.ts

本文是 OpenGent 桌面端（T3 Code 私有镜像以 `OPENGENT_REMOTE=1` 构建）的打包与签名手册。需求见 PRD §11.9，决策见 D-037。

**当前阶段：开发测试使用自签名材料。** Apple Developer ID 与 Windows Authenticode 证书到位之前，安装包用自签证书（macOS）与开发 GPG 密钥（Linux）签名。这些包只用于开发测试，Gatekeeper / SmartScreen 会拦截，不得对外分发。正式签名与公证（D2 的完成标准）在证书到位后进行，届时只替换签名身份与 CI 密钥。

## 打包

在 `t3code/` 中执行（需要 Node.js、pnpm 与上游工具链，见 `t3code/AGENTS.md`）：

```bash
OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64     # macOS arm64 dmg + zip
OPENGENT_REMOTE=1 pnpm dist:desktop:linux         # Linux x64 AppImage + deb（在 Linux 或 Linux 容器中）
```

`OPENGENT_REMOTE=1` 时安装包使用 OpenGent 的身份：应用 ID `com.opengent.desktop`、产品名 OpenGent、包名 `opengent`、`opengent://` 协议、OpenGent 图标与元数据，不带上游的更新源。产物在 `t3code/release/`。

## 开发签名材料

```bash
scripts/desktop-dev-signing.sh init      # 一次：生成自签代码签名证书与 GPG 签名密钥
```

材料放在 `OPENGENT_DEV_SIGNING_DIR`（默认 `~/.opengent-dev-signing`，权限 0700）：

| 文件 | 用途 |
| --- | --- |
| `cert.pem` | 自签证书（CN `OpenGent Dev Signing`，仅限代码签名，825 天） |
| `signing.p12`、`p12-password` | 证书与私钥（CI 密钥库保存这两项） |
| `signing.keychain-db`、`keychain-password` | macOS 独立钥匙串文件；不修改登录钥匙串，也不加入搜索列表 |
| `gnupg/`、`gpg-public.asc` | Linux 校验文件的签名密钥（独立 GNUPGHOME）与公钥 |

不要把这些文件提交到仓库，也不要用于正式发布。

## macOS：自签名构建

```bash
scripts/desktop-dev-signing.sh unlock
eval "$(scripts/desktop-dev-signing.sh env)"   # OPENGENT_MAC_SIGN_IDENTITY / OPENGENT_MAC_SIGN_KEYCHAIN
cd t3code && OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64
```

未签名构建（不带 `--signed`）的 afterPack 钩子用 `OPENGENT_MAC_SIGN_IDENTITY` 签名整个应用；没有设置时退回 ad-hoc 签名。核对：

```bash
codesign -dv --verbose=2 /Applications/OpenGent.app 2>&1 | grep Authority   # Authority=OpenGent Dev Signing
codesign --verify --deep --strict /Applications/OpenGent.app
```

自签名的好处是签名身份稳定：更新后钥匙串中保存的平台登录凭据与系统隐私权限仍然有效（ad-hoc 签名每次构建都不同）。首次打开仍需在 Finder 中右键"打开"，或在"系统设置 → 隐私与安全性"中允许。

## Linux：校验文件与签名

```bash
scripts/desktop-dev-signing.sh checksums t3code/release
gpg --verify SHA256SUMS.asc SHA256SUMS                  # 测试者先导入 gpg-public.asc
sha256sum -c SHA256SUMS
```

## Windows

Windows 打包验证与签名一起暂缓（2026-10-14 决定）。开发阶段计划用 PowerShell `New-SelfSignedCertificate -Type CodeSigningCert` 生成自签证书，通过 electron-builder 的 `CSC_LINK` / `CSC_KEY_PASSWORD` 签名；正式发布使用 Azure Trusted Signing 或 EV 证书。

## CI

- 签名材料只保存在 CI 密钥库：`signing.p12` 以 base64 保存，另存其密码；Linux 签名私钥以 `gpg --export-secret-keys --armor` 的结果保存。
- 构建作业在临时目录中创建钥匙串、导入 `signing.p12`，设置 `OPENGENT_MAC_SIGN_IDENTITY` 与 `OPENGENT_MAC_SIGN_KEYCHAIN` 后构建，结束时删除钥匙串。

## 正式签名（证书到位后）

| 平台 | 方式 | 说明 |
| --- | --- | --- |
| macOS | Developer ID Application + Hardened Runtime + notarytool | 走上游的 `--signed` 流程；凭据在 CI 密钥库 |
| Windows | Azure Trusted Signing 或 EV 证书 | 上游已有 Azure Trusted Signing 配置 |
| Linux | 正式 GPG 发布密钥 | `SHA256SUMS.asc`，公钥公布在下载页 |

## 桌面端版本与更新源

更新源由 Gateway 在 `/downloads/desktop/{channel}/{file}` 提供，文件优先来自对象存储（M2 S5）：Gateway 配置了 `objectstore.*`（与控制面相同的 `OPENGENT_OBJECTSTORE__*`，Compose 与 Helm 已同时传给控制面与 Gateway）时，从桶中的 `platform/downloads/desktop/<channel>/<file>` 读取并经 Gateway 转发（不重定向到预签名地址：URL、缓存头与 Range 行为不变，对象存储不必对客户端可达）；桶中没有的文件回退到本地目录 `http.downloads_dir`（`OPENGENT_HTTP__DOWNLOADS_DIR`，迁移期间两处并存；Compose 已配置 `/srv/opengent/downloads` 只读命名卷）。对象存储读取失败时返回 502，不回退到本地目录，避免客户端拿到过时的清单。两者都未配置时禁用下载。

发布到对象存储：用任意 S3 客户端写入上述前缀，先上传安装包、zip 与 blockmap，最后上传 `latest*.yml`。例如（MinIO 客户端，`og` 为已配置的别名）：

```bash
mc cp dist/OpenGent-1.2.3-arm64.dmg dist/OpenGent-1.2.3-arm64-mac.zip dist/*.blockmap og/<bucket>/platform/downloads/desktop/stable/
mc cp dist/latest-mac.yml og/<bucket>/platform/downloads/desktop/stable/
```

AWS CLI 对应 `aws s3 cp … s3://<bucket>/platform/downloads/desktop/stable/ --endpoint-url …`。仍使用本地目录时，将命名卷以可写方式挂载到发布工具容器，Gateway 保持只读。

1. 将 electron-builder 的安装包、更新所需的 zip、blockmap 与 `latest*.yml`（例如 `latest-mac.yml`、`latest-linux.yml`、`latest.yml`；若构建器输出 `beta*.yml`，也一并保留）上传到对象存储的 `platform/downloads/desktop/<channel>/`（或复制到 `<downloads_dir>/desktop/<channel>/`）。通道只有 `stable` / `beta`；文件名必须匹配 `^[A-Za-z0-9][A-Za-z0-9._-]*$`，不能有空格或子目录，构建时应按此设置 artifactName。先发布安装包和 blockmap，最后原子替换 YAML，避免客户端下载尚不存在的文件。macOS 自动更新还需要 zip，只发布 dmg 不够。
2. 分批发布在 YAML 中设置 `stagingPercentage: 25`（0–100），由 electron-updater 执行分批选择；完整发布设为 100。保留 electron-builder 生成的版本、文件大小与 SHA-512 字段；安装包内容变更后必须重新生成清单，不手改摘要。
3. 超级管理员调用 `POST /api/v1/desktop-releases` 登记元数据。`version` 是不带 `v` 的严格 SemVer，`platform` 是 `mac` / `win` / `linux`，`arch` 例如 `arm64` / `x64`。`files` 填写文件的 `name`、字节数 `size`、Base64 SHA-512 `sha512`；`sha256` 为主安装包的 64 位十六进制 SHA-256。`staging_percentage` 记录与 YAML 相同的比例（省略默认 100）；API 不生成或改写 YAML，也不上传文件。通道、平台、架构和版本重复时返回 `CONFLICT`。
4. 在 Admin Web → 平台 → 系统设置 → 桌面端版本，查看登记列表并分别设置 stable / beta 的推荐版本与最低版本。两者都设置时最低版本不能高于推荐版本；留空可清除。公开的 `GET /api/v1/desktop-releases/policy` 返回两个通道及更新地址，使用控制面的 `http.public_url`，未配置地址时返回相对路径。
5. 验证 `GET` / `HEAD /downloads/desktop/stable/latest-mac.yml` 及清单引用的文件。YAML 响应 `Cache-Control: no-cache`，安装包与 blockmap 长期缓存（immutable），所以发布新版本必须使用新的文件名；不要覆盖已经发布的同名安装包。下载支持 Range，缺失或非法文件返回 404。

桌面端 generic provider 使用策略中的 `update_url` 作为 base URL，再请求相应的通道 YAML；目录和构建器的清单文件名必须与 electron-updater 的 channel 设置一致。客户端按 `arch-client.md`"桌面端更新"读取策略：推荐 / 最低版本为空表示不限制，低于最低版本时只阻止平台模式。签名安装包经平台更新源实际升级的验收尚未完成。
