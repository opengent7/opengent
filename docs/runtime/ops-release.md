# 版本与发布

> 状态：有效
> 最后核对：2026-12-01（增加环境 ID 发布命令）。此前 2026-11-19（发布前检查加入 `make test-race`，`govulncheck` 改为 `make vuln`，D-105）。此前 2026-11-13（v0.1.7 已完成发布与发布后 SSH 节点复核；GitHub Actions 当前不可用，按"手动发布"执行）
> 关联代码：.github/workflows/images.yml、.github/workflows/charts.yml、deploy/docker/docker-bake.hcl、scripts/build-image-binaries.sh、scripts/package-charts.sh、scripts/build-t3-runtime.sh、scripts/publish-t3-runtime.sh、sdk/go/version.go、sdk/python/pyproject.toml、sdk/typescript/package.json、deploy/helm/*/Chart.yaml

## 版本号

OpenGent 的版本号跟随 t3code 子模块的基线版本（D-101）：发布时 `t3code/apps/server/package.json` 的 `version` 是多少，平台就发 `v<该版本>`。所有组件使用同一个版本：

| 组件 | 版本从哪里来 |
| --- | --- |
| 平台镜像（server、gateway、node、egress、operator、relay） | 发布标签：`registry.cn-hangzhou.aliyuncs.com/opengent/<组件>:v0.1.7`；二进制内的版本同为标签（`scripts/build-image-binaries.sh` 的 `VERSION`） |
| Helm Chart（`opengent`、`opengent-operator`） | 打包时由标签决定：Chart `0.1.7`、`appVersion` `v0.1.7`（与镜像标签一致，`scripts/package-charts.sh`）；`Chart.yaml` 中的版本同步改为同一个值，便于从源码安装 |
| 桌面端 | t3code 基线版本（`apps/desktop/package.json`），与平台相同；需要时用 `T3CODE_DESKTOP_VERSION` 覆盖 |
| 实例 Runtime（t3 制品） | `scripts/build-t3-runtime.sh` 生成 `<基线版本>-og-<t3code 短提交号>`，制品镜像标签是 t3code 提交号；在 Admin Web 中登记为 Runtime 版本，不随平台版本改名 |
| SDK（Go、Python、TypeScript） | `sdk/go/version.go`、`sdk/python/pyproject.toml` 与 `opengent/_version.py`、`sdk/typescript/package.json` 与 `src/version.ts` 中的同一个值；Go SDK 另打子模块标签 `sdk/go/v0.1.7` |

1.0 之前接口路径仍为 `/api/v1`，次版本可能包含不兼容变更，在发布说明中标注。数据库迁移保证向前兼容一个版本（AGENTS.md §3.8）。

## 发布前检查

在发布提交上全部通过后才打标签：

1. 工作区干净，`make gen` 之后没有 diff。
2. `make lint`、`make test`、`make test-race`、`make test-int`（需要 Docker 的集成测试在 Linux 上运行）、`make sdk`、`make e2e`。
3. 两种架构的镜像都能构建（`docker buildx bake -f deploy/docker/docker-bake.hcl`）；t3code 子模块提交的 Runtime 制品已发布（`make t3-fetch` 能取到）。
4. 干净环境验收：Compose 部署跑通 `scripts/e2e-m1a.sh` 的主流程与 `admin-web` 的 `e2e:live`；Helm 部署（K3s）跑通主流程；SSH 机器与一个沙箱平台目标各创建一个实例并完成真实回合。
5. 安全检查：`make vuln`（`govulncheck`，server 与 sdk/go；CI 的 `go-vuln` 任务同样运行，D-105）、前端依赖审计（`pnpm audit --prod`）、仓库密钥扫描，没有未处理的高危项。

## 发布

GitHub Actions 可用时：

```bash
git tag -a v0.1.7 -m "OpenGent v0.1.7" <发布提交>
git tag sdk/go/v0.1.7 <发布提交>
git push origin v0.1.7 sdk/go/v0.1.7
```

`images` 工作流构建并推送两种架构的镜像（标签 `v0.1.7`），`charts` 工作流打包两个 Chart 并创建 GitHub Release `v0.1.7`。

### 手动发布（Actions 不可用时）

打标签与推送同上，然后在一台能访问镜像仓库的机器上：

1. 镜像：`VERSION=v0.1.7 COMMIT=$(git rev-parse HEAD) scripts/build-image-binaries.sh amd64 arm64`，再用 `docker-container` 驱动的 buildx 构建器执行 `VERSION=v0.1.7 COMMIT=… docker buildx bake -f deploy/docker/docker-bake.hcl --push`（阿里云仓库拒绝 OCI 证明清单时加 `--provenance=false --sbom=false`）。登录凭据不写入文件。
2. Chart：`scripts/package-charts.sh v0.1.7 .build/charts`，`gh release create v0.1.7 --title "OpenGent v0.1.7" --notes-file <发布说明>`，`gh release upload v0.1.7 .build/charts/*`。
3. 桌面端：按 `ops-desktop-release.md` 构建与签名，上传到发布页或下载地址，再经 `POST /api/v1/desktop-releases` 在平台登记。

Python 与 TypeScript SDK 发布到 PyPI / npm 只在 CI 中进行（AGENTS.md §7），Actions 不可用时这一步顺延，源码与 Go SDK 标签照常发布。

v0.1.7 的实际发布、验收和交付物清单已归档到 [release-v0.1.7.md](../archive/release-v0.1.7.md)。

## 一次性发布闸门

### 环境 ID（`environment_id_rollout`）

平台为每个实例分配 T3 环境 ID（plan-client-instance-environment §6.2）。升级后闸门默认为 `pending`：`Instance` 响应一律返回
`environment_id_status: confirming`、`environment_id_pending: true`，控制面读取描述符的结果不写回，补采扫描暂停。

所有 worker、Gateway 与配对 API 副本都已升级到支持"被动访问不唤醒"的版本、旧请求与在途操作已排空后，执行一次：

```bash
opengent-server rollout environment-id complete [--config FILE]   # 重置所有实例为 confirming 并更换运行标识
opengent-server rollout environment-id pending  [--config FILE]   # 仅用于在兼容版本之间暂停
```

两条命令幂等（重复执行输出 `noop`），在 `platform_settings` 行锁下执行，并写审计 `setEnvironmentIdRollout`（来源 `cli:用户@主机`、
切换前后状态、`changed` / `noop`、受影响实例数）。`complete` 之后不支持回滚到不含本功能的版本承接流量或作业。

**升级顺序（不兼容）**：`Instance` 新增的 `environment_id`、`environment_id_status`、`environment_id_pending` 是必填字段。
先升级平台，再升级客户端与三种 SDK；新版 SDK 连旧版平台时：Python SDK 解析 `Instance` 失败；TypeScript 得到 `undefined`；
Go SDK 得到零值（`EnvironmentIdPending == false`、`EnvironmentIdStatus == ""`）。因此判断能否自动连接时一律以
`environment_id_status == "applied"` 为准（旧平台的缺省值不会满足），不要只看 `environment_id_pending == false`。

## 发布说明

发布说明写在 GitHub Release 中：新功能、不兼容变更（接口、配置项、迁移）、升级步骤与已知问题。不另建 CHANGELOG 文件。
