# 离线部署包

> 状态：进行中
> 最后核对：2026-10-19（M5 D1：构建与安装脚本；无外网环境的安装验收待测试机）
> 关联代码：scripts/build-offline-bundle.sh、deploy/offline/install.sh、deploy/compose/、deploy/helm/、deploy/docker/Dockerfile

用于没有外网的内网环境（PRD §12.4）。在能联网的机器上构建部署包，拷贝到内网主机后执行包内的 `install.sh`，安装过程不访问外网。

## 构建

```bash
make offline-bundle VERSION=v0.2.0 RUNTIME_IMAGE=registry.example.com/opengent/runtime@sha256:… ARCH=amd64
# 或在本机构建平台镜像：BUNDLE_ARGS=--build（构建参数同 make dev，例如 T3_ARTIFACT、GOPROXY）
```

产物 `dist/offline/opengent-offline-<版本>-linux-<架构>.tar` 包含：

| 目录 | 内容 |
| --- | --- |
| `images/` | `platform.tar.gz`：server、gateway、node、egress、operator；`third-party.tar.gz`：Compose 使用的 PostgreSQL、Mailpit、对象存储与镜像仓库；`runtime.tar.gz`：Runtime 镜像（`opengent/runtime:<版本>`） |
| `charts/` | 平台 Chart 与 Operator Chart |
| `compose/` | `docker-compose.yml` 与 `.env.example` |
| `bin/`、`scripts/` | 两种架构的 Node Agent 二进制（含 `.sha256`，取自 Gateway 镜像）、安装与卸载脚本 |
| `sdk/` | Go 模块 zip、Python wheel 与 sdist、npm 包 |
| 根目录 | `install.sh`、`manifest.json`（版本、提交、镜像列表、Runtime 镜像来源）、`SHA256SUMS` |

平台镜像默认从已发布的仓库（`registry.cn-hangzhou.aliyuncs.com/opengent`）按版本标签拉取，Runtime 镜像必须以 digest 指定。

## 安装

解开包后在包目录中执行：

- `./install.sh verify`：只校验文件。
- `./install.sh compose [--dir /opt/opengent] [--public-url …] [--http-bind 0.0.0.0]`：单机部署。脚本依次：
  1. 校验文件，导入镜像；
  2. 生成 `.env`：随机签名密钥、主密钥与数据库密码，镜像标签为包的版本。`.env` 已存在时保留，只更新镜像标签；
  3. 以 `--pull never` 启动平台；
  4. 把 Runtime 与出站代理镜像推送到平台自带的镜像仓库，打印 Runtime 的 digest 引用与后续步骤：取初始密码、登记 Runtime 版本、离线安装 Node Agent。
- `./install.sh push --registry <内网仓库/命名空间>`：把全部镜像推送到内网仓库，之后用包内的 Chart 以 Helm 安装（`image.registry` 指向该仓库，见 `ops-deploy-helm.md`）。

## 内网中的其他依赖

- **Node Agent：** 在其他主机上安装时，Gateway 镜像已内置安装脚本与二进制，平台给出的安装命令从平台自身下载。出站代理镜像用 `--egress-image` 指向内网可拉取的地址。
- **Runtime 镜像：** 节点必须能拉取。单机部署时，平台自带的镜像仓库只在回环上发布，需要把它发布给节点，或推送到节点能访问的仓库。
- **Agent 认证与模型：** 实例访问模型服务需要内网可达的模型网关，按出站规则放行。
- **当前限制：** 尚未在无外网的主机上完整验收（计划见 `plan-m5-enhancements.md` D 线）。
