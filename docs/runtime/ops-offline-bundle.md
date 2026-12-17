# 离线部署包

> 状态：有效
> 最后核对：2026-12-17（补充 D-150 离线升级兼容开关与私网阻断变量同步说明）
> 关联代码：`scripts/build-offline-bundle.sh`、`deploy/offline/install.sh`、`scripts/offline-and-publish.test.mjs`、`deploy/compose/`、`deploy/helm/`

用于没有外网的内网环境（PRD §12.4）。在能联网的机器上构建部署包，拷贝到内网主机后执行包内的 `install.sh`，安装过程不访问外网。

## 构建

```bash
make offline-bundle VERSION=v0.2.0 RUNTIME_IMAGE=registry.example.com/opengent/runtime@sha256:… ARCH=amd64
# 或在本机构建平台镜像：BUNDLE_ARGS=--build（构建参数同 make dev，例如 T3_ARTIFACT、GOPROXY）
```

产物 `dist/offline/opengent-offline-<版本>-linux-<架构>.tar` 包含：

| 目录 | 内容 |
| --- | --- |
| `images/` | `platform.tar.gz`：server、gateway、node、egress、operator、relay；`third-party.tar.gz`：从 `deploy/compose/docker-compose.yml` 动态解析全部默认非 profile 服务镜像（PostgreSQL、Mailpit、本地镜像仓库；传入 `--include-optional` 时额外包含 Silo、Sub2API、Valkey 等可选 profile 镜像，可用 `--list-third-party` 预检）；`runtime.tar.gz`：Runtime 镜像（`opengent/runtime:<版本>`） |
| `charts/` | 平台 Chart 与 Operator Chart |
| `compose/` | `docker-compose.yml` 与 `.env.example` |
| `bin/`、`scripts/` | 两种架构的 Node Agent 二进制（含 `.sha256`，取自 Gateway 镜像）、安装与卸载脚本 |
| `sdk/` | Go 模块 zip、Python wheel 与 sdist、npm 包 |
| 根目录 | `install.sh`、`manifest.json`（版本、提交、镜像列表、Runtime 镜像来源）、`SHA256SUMS` |

平台镜像默认从已发布的仓库（`registry.cn-hangzhou.aliyuncs.com/opengent`）按版本标签拉取，Runtime 镜像必须以 digest 指定。

构建机注意事项：

- **目标架构：** 在 Apple Silicon 的 OrbStack / Docker Desktop 上为 amd64 构建时，本机已有的同名多架构镜像可能使拉取报 `cannot overwrite digest`。可以让 Docker 命令在一台目标架构的主机上执行：`DOCKER_HOST=ssh://root@<amd64 主机> make offline-bundle …`。镜像在该主机上构建、拉取并导出，其余步骤（git、SDK 打包）仍在本机。这台主机之后不能直接用于"无外网验收"，因为镜像已经在它本地，验收前要先删除包内的这些镜像。
- **Python SDK：** 访问 PyPI 受限时设置 `UV_INDEX_URL`（例如 `https://mirrors.aliyun.com/pypi/simple/`）。

## 安装

解开包后在包目录中执行：

- `./install.sh verify`：只校验文件。
- `./install.sh compose [--dir /opt/opengent] [--public-url …] [--http-bind 0.0.0.0]`：单机部署。脚本依次：
  1. 校验文件，导入镜像；
  2. 生成 `.env`：随机签名密钥、主密钥与数据库密码，镜像标签为包的版本。`.env` 已存在时保留，只更新镜像标签（从早于 D-150 的版本升级时，如需保留回滚或跨版本混跑兼容，请先在 `.env` 显式加入 `OPENGENT_SECRETS__LEGACY_AAD_WRITE=true`，升级稳定后再改为 `false`；多租户内网部署请对照 `compose/.env.example` 同步配置 `OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS` 与 `OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS`）；
  3. 以 `--pull never` 启动平台；
  4. 把 Runtime 与出站代理镜像推送到平台自带的镜像仓库，打印 Runtime 的 digest 引用与后续步骤：取初始密码、登记 Runtime 版本、离线安装 Node Agent。
- `./install.sh push --registry <内网仓库/命名空间> [--values-out values-offline.yaml]`：把全部平台、第三方与 Runtime 镜像推送到内网仓库，并自动生成 `values-offline.yaml`（将 `image.registry`、`image.tag`、`postgresql.image`、`registry.image`、`runtime.bootstrapImageRef` 及可选 `objectstore.silo.image` / `sub2api.*` / `redis.bundled.image` 全部改写为内网镜像引用，确保断网集群 `helm install -f values-offline.yaml` 零外网拉取；也可单独运行 `./install.sh render-values --registry <内网仓库/命名空间>` 预览/生成，并可用 `helm template` 核验所有输出镜像均指向内网仓库）。

## 内网中的其他依赖

- **Node Agent：** 在其他主机上安装时，Gateway 镜像已内置安装脚本与二进制，平台给出的安装命令从平台自身下载。出站代理镜像用 `--egress-image` 指向内网可拉取的地址。
- **Runtime 镜像：** 节点必须能拉取。单机部署时，平台自带的镜像仓库只在回环上发布，需要把它发布给节点，或推送到节点能访问的仓库。
- **Agent 认证与模型：** 实例访问模型服务需要内网可达的模型网关，按出站规则放行。
- **验收记录（2026-10-20）：** 测试主机（Debian 13、Docker CE 29.7.2）用 nftables 拒绝全部外网与代理访问，只放行回环与内网。在这种状态下依次完成：
  1. `install.sh verify` 与 `install.sh compose`；
  2. 以 `ogctl e2e-m1a prepare` 创建租户、成员与项目，用平台自带仓库中的 digest 登记 Runtime；
  3. 用包内二进制以 `scripts/install-node.sh --binary … --egress-image 127.0.0.1:5000/opengent/egress:<版本>` 离线接入本机 Docker 节点；
  4. 用 `ogctl e2e-m1a m5` 创建实例、在真实 T3 上兑换成员与受控访问凭据、吊销后断开。
