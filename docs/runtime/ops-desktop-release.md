# 桌面端打包、签名与分发

> 状态：有效
> 最后核对：2026-10-26（主仓库基线 376ce0b2；恢复镜像提交并重验 macOS x64 无签名构建）
> 关联代码：server/internal/gateway/downloads.go、server/internal/app/gateway.go、deploy/compose/docker-compose.yml、deploy/helm/opengent/templates/_helpers.tpl、server/internal/service/desktop_release.go、admin-web/src/features/desktop-releases/、scripts/desktop-dev-signing.sh、scripts/desktop-dev-signing.ps1、t3code/scripts/build-desktop-artifact.ts、t3code/scripts/lib/opengent-desktop.ts、t3code/scripts/lib/opengent-adhoc-sign.ts、t3code/scripts/lib/opengent-nsis.nsh

本文是 OpenGent 桌面端（T3 Code 私有镜像以 `OPENGENT_REMOTE=1` 构建）的打包与签名手册。需求见 PRD §11.9，决策见 D-037。

**当前阶段：开发测试使用自签名材料。** Apple Developer ID 与 Windows Authenticode 证书到位之前，安装包用自签证书（macOS / Windows）与开发 GPG 密钥（Linux）签名。这些包只用于开发测试，不具备公众信任，Gatekeeper / SmartScreen 仍可能拦截，不得对外分发。正式签名与公证（D2 的完成标准）在证书到位后补验。

## 打包

在 `t3code/` 中执行（Node.js 24、pnpm 11 与上游工具链，见 `t3code/AGENTS.md`；macOS 先按下文配置自签身份）：

```bash
OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64     # macOS arm64 dmg + zip
OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:x64       # macOS x64 dmg + zip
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
| `signing.pfx`、`signing.cer` | `export-windows` 导出的同一 PKCS#12 私钥容器与 DER 公共证书；密码仍为 `p12-password` |
| `signing.keychain-db`、`keychain-password` | macOS 独立钥匙串文件；不修改登录钥匙串，也不加入搜索列表 |
| `gnupg/`、`gpg-public.asc` | Linux 校验文件的签名密钥（独立 GNUPGHOME）与公钥 |

不要把这些文件提交到仓库，也不要用于正式发布。

如果 `init` 已生成 P12、但钥匙串导入失败，不要删除证书或重新生成身份；在可访问 macOS 钥匙串服务的会话执行 `scripts/desktop-dev-signing.sh import-macos` 恢复导入。此时 `export-windows` 仍可从已有 P12 导出 Windows 材料；中断的 `init` 不代表后续 GPG 初始化已完成。

## macOS：自签名构建

```bash
scripts/desktop-dev-signing.sh unlock
eval "$(scripts/desktop-dev-signing.sh env)"   # OPENGENT_MAC_SIGN_IDENTITY / OPENGENT_MAC_SIGN_KEYCHAIN
cd t3code && OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64
```

默认开发构建（不带 `--signed`）的 afterPack 钩子用 `OPENGENT_MAC_SIGN_IDENTITY` 签名整个应用；没有设置时退回 ad-hoc 签名。核对：

```bash
codesign -dv --verbose=2 /Applications/OpenGent.app 2>&1 | grep Authority   # Authority=OpenGent Dev Signing
codesign --verify --deep --strict /Applications/OpenGent.app
```

自签名的好处是签名身份稳定：更新后钥匙串中保存的平台登录凭据与系统隐私权限仍然有效（ad-hoc 签名每次构建都不同）。首次打开仍需在 Finder 中右键"打开"，或在"系统设置 → 隐私与安全性"中允许。

### macOS x64：Apple Silicon 交叉打包与启动

```bash
export PATH="$HOME/.local/share/mise/installs/node/24.18.1/bin:$PATH"
export HTTPS_PROXY=http://127.0.0.1:6152 NODE_USE_ENV_PROXY=1
export CARGO_HTTP_PROXY="$HTTPS_PROXY"
rustup target add x86_64-apple-darwin
scripts/desktop-dev-signing.sh unlock
eval "$(scripts/desktop-dev-signing.sh env)"
(cd t3code && OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:x64)

# 挂载生成的 DMG 后，将路径指向其中的 OpenGent.app。
app=/Volumes/OpenGent/OpenGent.app
/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c 'Print CFBundleName' "$app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c 'Print CFBundleURLTypes' "$app/Contents/Info.plist"
file "$app/Contents/MacOS/OpenGent" "$app/Contents/Resources/resource-monitor/t3-resource-monitor"
codesign -dv --verbose=2 "$app" 2>&1
codesign --verify --deep --strict "$app"
T3CODE_HOME="$(mktemp -d)" arch -x86_64 "$app/Contents/MacOS/OpenGent"
```

预期身份为 `com.opengent.desktop` / `OpenGent` / `opengent`，签名为 `Authority=OpenGent Dev Signing`。启动使用独立 `T3CODE_HOME`，不要覆盖 `HOME` 或使用已有用户数据；核对内置服务端实际就绪及持续存活，不能只看窗口出现。结束后关闭自己启动的应用并删除测试数据目录。Rosetta 必须已安装；缺少时将启动验收标为未验证。本轮按要求不安装 Rosetta，不在沙箱中调用 codesign 或访问钥匙串。

只生成待签名产物时，在没有签名环境变量的 shell 中使用显式开关：

```bash
(cd t3code && OPENGENT_REMOTE=1 OPENGENT_MAC_SKIP_SIGNING=1 pnpm dist:desktop:dmg:x64 --keep-stage)
```

`OPENGENT_MAC_SKIP_SIGNING=1` 仅允许 OpenGent 的 macOS 未指定 `--signed` 构建：省略 afterPack 签名钩子，设置 `mac.identity=null`、`mac.notarize=false`、`dmg.sign=false`，不执行 ad-hoc 签名。与 `--signed`、自签身份/钥匙串或 CSC 签名配置并用会报错，不会静默忽略签名意图。此模式只用于先产出文件、再在沙箱外签名；不能作为自签名验收通过。

2026-10-26 重做验证（镜像 `1bdb9bcbba888546b47cc39b3c6ad05824d12ee7`，从 `d026d67361` 创建真实仓库 worktree）：

- **已验证**：恢复 Windows NSIS 协议注册、显式 PFX 签名配置、按实际产品名检查 Windows 可执行文件，以及 sharp 背景/PNG ICNS 生成。3 个聚焦测试文件共 114 项通过，scripts 类型检查与定向 lint 通过。提交后在真实 `opengent/t3code` 中执行 `git cat-file -t 1bdb9bcbba888546b47cc39b3c6ad05824d12ee7` 返回 `commit`。
- **已生成并核对**：无签名 x64 `.app` 与 ZIP；保留在 `/tmp/og-d1b/out/OpenGent.app`、`/tmp/og-d1b/out/OpenGent-0.0.45-x64.zip`（含 ZIP blockmap）。`PlistBuddy` 返回 `com.opengent.desktop` / `OpenGent` / `opengent`；主程序和 resource-monitor 的 `file` 均为 `Mach-O 64-bit executable x86_64`。`unzip -tq` 返回 `No errors detected`；`iconutil -c iconset` 成功反解出 10 个图标尺寸。node-pty x64 构建完成，构建日志明确输出 `skipped macOS code signing reason=identity explicitly is set to null`。
- **DMG 失败**：上述完整命令退出 1，`hdiutil: create failed - 设备未配置`，随后 dmgbuild 报 `plistlib.InvalidFileException`；本轮没有 DMG 可交付，不能将已有 `.app` / ZIP 写成 DMG 成功。需在可访问磁盘映像服务的 macOS 会话补做 DMG。
- **自签名与 codesign 验证：通过（2026-10-26，沙箱外）**。`init`/`import-macos` 补好独立钥匙串后，对 x64 `.app` 副本执行 `codesign --force --deep --sign "OpenGent Dev Signing" --keychain …/signing.keychain-db`（与 afterPack 钩子相同的参数），`codesign --verify --deep --strict` 输出 `valid on disk` / `satisfies its Designated Requirement`；`codesign -dv`：`Identifier=com.opengent.desktop`、`Format=app bundle with Mach-O thin (x86_64)`、`Authority=OpenGent Dev Signing`。自签证书在 `security find-identity` 中为 `CSSMERR_TP_NOT_TRUSTED`，属预期。签名后文件摘要变化，ZIP 需重新打包并重算摘要；DMG 在受限沙箱内因 `hdiutil` 失败，未在沙箱外重试。
- **启动未验证**：本机未安装 Rosetta，本轮没有安装或启动 x64 应用；内置服务端持续存活待有 Rosetta 的 macOS 主机会话补验。

本轮 `pnpm install --frozen-lockfile` 完成依赖链接后，prepare 的 `vp config --no-agent` 因 Git 公共配置文件不可写而失败。随后以 `--frozen-lockfile --ignore-scripts` 恢复锁定依赖，构建进程设置 `pnpm_config_verify_deps_before_run=false` 避免 pnpm 自动重装再次触发该步骤，未提交锁文件变更。Rust target 与 Cargo 下载使用可写的临时 `RUSTUP_HOME` / `CARGO_HOME`；`HTTPS_PROXY=http://127.0.0.1:6152`、`NODE_USE_ENV_PROXY=1`、`CARGO_HTTP_PROXY` 按要求设置，未覆盖 `HOME`。

用户级 Electron 缓存不可写时，可设置 `ELECTRON_DOWNLOAD_CACHE_MODE=1`（electron-builder 26.15.6 的只读缓存模式）、`ELECTRON_BUILDER_CACHE=<可写临时目录>` 与 `TMPDIR=<可写临时目录>`。这些设置不代替签名或启动验证。

## Linux：校验文件与签名

```bash
scripts/desktop-dev-signing.sh checksums t3code/release
gpg --verify SHA256SUMS.asc SHA256SUMS                  # 测试者先导入 gpg-public.asc
sha256sum -c SHA256SUMS
```

## Windows

### 开发自签名：一条命令

Windows 构建机先安装 Node.js 24、pnpm 11、Rust（目标 `x86_64-pc-windows-msvc` / `aarch64-pc-windows-msvc`）、Python 3、Visual Studio Build Tools 的对应 C++ 工具、对应架构的 Spectre 库与 Windows SDK，检出子模块并执行 `pnpm -C t3code install --frozen-lockfile`。附带 WSL runtime 时还需要 `tar.exe` 和相应 Linux CLI 归档；普通 Windows 包不必提供它。

在主仓库根目录执行：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch x64
# ARM64 包改用 -Arch arm64
```

首次执行会在 `OPENGENT_DEV_SIGNING_DIR`（默认用户目录的 `.opengent-dev-signing`）生成 `CodeSigningCert` 自签证书，导出 PFX、公共证书和随机密码，并限制凭据 ACL；已有材料则复用，不轮换身份、不添加系统信任。若需复用 macOS/Linux 已有证书，先执行 `scripts/desktop-dev-signing.sh export-windows`，再安全传递 `signing.pfx`、`signing.cer`、`p12-password` 到 Windows 的材料目录。不要复制 macOS 钥匙串，不要将任何凭据放进仓库。

脚本通过环境变量设置 `OPENGENT_REMOTE=1`、`OPENGENT_WINDOWS_DEV_SIGNING=1`、`CSC_LINK`、`CSC_KEY_PASSWORD`，执行 `pnpm dist:desktop:win:<arch> --signed`，结束后恢复原环境。该显式开发路径使用 SHA-256 Authenticode 并要求签名成功；缺少凭据会失败，不会退回未签名包。没有开发标记的 `--signed` 仍走上游 Azure Trusted Signing。helper 不把密码写入 pnpm 参数或 staged 配置；electron-builder 的标准 SignTool 后端仍会通过子进程参数传递密码。示例 `-ExecutionPolicy Bypass` 只作用于本次 PowerShell 进程，不修改持久执行策略；组织组策略仍优先。

NSIS 使用专用 include 注册 `opengent://`，按每用户/全机安装作用域写 `Software\Classes\opengent`，启动命令为 `"<安装目录>\OpenGent.exe" "%1"`。卸载只移除仍指向当前安装目录的注册，更新过程保留；单独设置 electron-builder 顶层 `protocols` 不足以给 NSIS 注册协议。

### 验收与 SmartScreen

在目标架构 Windows 上安装后，检查安装器、主程序和解包原生模块的 Authenticode 签名、签名证书与预期证书一致；自签证书尚未被测试机信任时，系统信任校验失败是预期行为，不等于文件没有签名。

```powershell
Get-AuthenticodeSignature '<安装包.exe>' | Format-List Status, StatusMessage, SignerCertificate
Get-AuthenticodeSignature '<安装目录>\OpenGent.exe' | Format-List Status, StatusMessage, SignerCertificate
reg query HKCU\Software\Classes\opengent /s
# 全机安装查 HKLM\Software\Classes\opengent
Start-Process 'opengent://callback'
```

最后一条只验证系统调用正确应用；完整登录回调必须使用真实登录流程，不能把测试链接当登录成功。还需验证内置服务端就绪、升级及卸载后的注册行为。x64 主机产出 ARM64 安装包不能代替 ARM64 Windows 运行验收，构建脚本也会跳过不同宿主架构的原生加载探针。

自签名不建立发布者公有信任或应用信誉。SmartScreen 仍可能显示 “Windows protected your PC”，组织策略或 Smart App Control 可能禁止继续；导入测试证书也不能承诺消除 SmartScreen。D1 开发验收不代表 D2 正式签名验收。[Microsoft SmartScreen 说明](https://learn.microsoft.com/en-us/windows/apps/package-and-deploy/smartscreen-reputation)、[Smart App Control 签名要求](https://learn.microsoft.com/en-us/windows/apps/develop/smart-app-control/code-signing-for-smart-app-control)。

### Windows 验证边界（2026-10-26）

- **已验证（2026-10-26，真实 Windows 10 企业版 x64）**：VS Build Tools 17.14（MSVC 14.44、x64 与 arm64 的 `link.exe` 与 Spectre 库、Windows SDK 22621）、Node 24.22.1、pnpm 11.10.0、Rust 1.99.1、Python 3.12.8 下，`desktop-dev-signing.ps1 Build -Arch x64` 退出码 0，产出 `OpenGent-0.0.45-x64.exe`（141.4 MB）、`latest.yml` 与 blockmap；构建日志 `Validated Windows payload (54 files, 12 sidecar natives)`。脚本在该机生成自签证书；`Get-AuthenticodeSignature` 显示签名者 `CN=OpenGent Dev Signing, O=OpenGent Development`、带 DigiCert 时间戳，`Status=UnknownError`（"证书链终止于不受信任的根证书"），符合自签预期。`VersionInfo.ProductName=OpenGent`。
- **安装运行（产品负责人口头确认，2026-10-26）**：在构建机上安装并测试，反馈"没有问题"；未留存注册表项、`opengent://` 回调、升级与卸载的逐项输出，这些细项仍按"未单独验证"对待。
- **未验证**：Windows arm64 构建与运行（缺 ARM64 Windows 主机，x64 主机构建 ARM64 包不能代替运行验收）；升级与卸载后的注册行为。
- **此前已验证**：恢复后的 114 项聚焦测试、scripts 类型检查、定向 lint、两架构 electron-builder 配置 schema；P12 → PFX/公共证书导出与权限；Linux NSIS 3.11 协议宏编译探针。
- **构建机注意事项**：
  - 通过 SSH 登录的会话里 `winget` 不可用（应用别名报 `Access is denied`），工具链需用官方安装包安装；Windows OpenSSH 会在会话结束时杀掉后台子进程，长任务用计划任务或保持 SSH 会话。
  - 构建 Web 时 `third-party-licenses` 插件会从 `raw.githubusercontent.com` 下载 SPDX 模板；该域名不可达时，先在能访问的机器上 `pnpm licenses:sync`，再把 `t3code/.generated/` 拷到构建机，构建会优先读缓存。
  - VS Build Tools 安装退出码 3010 表示成功但建议重启，构建不需要重启即可进行。

在 macOS 上构建 Windows 包不可行：上游脚本只在 Windows 宿主运行 Windows 前置检查，并未在 macOS/Linux 上直接拒绝，但仍要求 Windows MSVC 原生组件。通用 electron-builder 可用 Wine/Linux 构建 NSIS，但不能因此跳过 OpenGent 的原生依赖。当前机器没有 Wine，不能将最小 NSIS 语法探针冒充完整交叉包。[electron-builder 跨平台限制](https://www.electron.build/v26/docs/features/multi-platform-build/)、[签名环境变量](https://www.electron.build/v26/docs/features/code-signing/)。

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
