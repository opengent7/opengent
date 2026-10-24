# 从 T3 Code 私有镜像源码构建 Linux CLI 归档（M3 R-B），供 Runtime 镜像安装；步骤与上游 release-desktop.yml 的 CLI 归档一致：
# JS bundle → Node 单可执行文件（build-exe）→ resource-monitor（Rust）→ build-cli-archive.ts。
# node-pty 在 Linux 上没有预编译包，需要在目标架构上编译，因此按目标平台构建（不交叉编译）。
# 构建上下文是 t3code 的 git archive（只含已提交的文件，不含 .repos），见 scripts/build-t3-runtime.sh。
# build-exe 用 Node 的单可执行文件（SEA）构建，需要 Node ≥ 25.7；上游 CI 由全局 vp 按 VP_NODE_VERSION 下载。
# 这里从官方镜像取同版本的 node，只在 build-exe 步骤中使用；其余步骤按上游 engines 使用 Node 24。
FROM node:26.8.2-bookworm-slim AS sea-node

FROM node:24-bookworm AS build
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
# pnpm 11 不读 NPM_CONFIG_REGISTRY（只认 pnpm_config_* 与 .npmrc），三处都写上，换源时 npm / corepack / pnpm 一致。
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} pnpm_config_registry=${NPM_CONFIG_REGISTRY} COREPACK_ENABLE_DOWNLOAD_PROMPT=0 COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY}
RUN printf 'registry=%s\n' "${NPM_CONFIG_REGISTRY}" > /root/.npmrc
RUN apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 update \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 install -y --no-install-recommends build-essential python3 pkg-config libsecret-1-dev curl ca-certificates git \
 && rm -rf /var/lib/apt/lists/*
RUN curl -sSf https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain stable
# 上游 CI 全局安装 vp；这里用工作区依赖中的 vp（build-exe 会直接调用它）。
ENV PATH=/src/node_modules/.bin:/root/.cargo/bin:${PATH}
RUN corepack enable
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile --filter "t3..." --filter "@t3tools/web..." --filter "@t3tools/scripts..."
# 与上游 release.yml 一致：构建前把各包版本对齐到发布版本（t3 --version 与归档名使用它）。
ARG T3_VERSION
RUN node scripts/update-release-package-versions.ts "${T3_VERSION}"
# 与上游 apps/server/vite.config.ts 的 SEA_NODE_VERSION 保持一致。
ENV VP_NODE_VERSION=26.8.2
# T3_BUILD_PROXY 只用于两处外部下载：Web 构建插件 third-party-licenses 从 raw.githubusercontent.com 下载 SPDX 许可证数据
#（Node 的 fetch 需要 NODE_USE_ENV_PROXY=1 才读代理变量），以及 cargo 从 crates.io 下载依赖。apt、npm 不经过它。
ARG T3_BUILD_PROXY=
RUN if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}" NODE_USE_ENV_PROXY=1; fi; \
    # 版本对齐后 vp run 会重新执行 pnpm install；默认约 2 GB 的堆在小内存主机上不够。
    NODE_OPTIONS=--max-old-space-size=3584 pnpm exec vp run --filter t3 build
COPY --from=sea-node /usr/local/bin/node /opt/sea-node/bin/node
RUN PATH=/opt/sea-node/bin:$PATH node apps/server/scripts/cli.ts build-exe --verbose
RUN --mount=type=cache,target=/root/.cargo/registry \
    if [ -n "${T3_BUILD_PROXY}" ]; then export CARGO_HTTP_PROXY="${T3_BUILD_PROXY}"; fi; \
    cargo build --release --manifest-path native/resource-monitor/Cargo.toml
RUN set -eu; arch="$(uname -m)"; case "$arch" in x86_64) key=linux-x64; a=x64 ;; aarch64) key=linux-arm64; a=arm64 ;; *) exit 1 ;; esac; \
    mkdir -p /tmp/rm/$key && cp native/resource-monitor/target/release/t3-resource-monitor /tmp/rm/$key/; \
    node scripts/build-cli-archive.ts --platform linux --arch "$a" --version "${T3_VERSION}" --resource-monitor-dir /tmp/rm --output-dir /out \
 && node scripts/smoke-cli-archive.ts --archive /out/* --expect-version "${T3_VERSION}"
# 用户 Web（M3 P2）：同一源码以 OPENGENT_REMOTE=1 构建 Web 客户端并换上 OpenGent 图标，Gateway 镜像以 http.web_root 提供。
# 与架构无关，两种架构的构建产物相同。
RUN if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}" NODE_USE_ENV_PROXY=1; fi; \
    set -eu; rm -rf apps/web/dist; \
    (cd apps/web && OPENGENT_REMOTE=1 NODE_OPTIONS=--max-old-space-size=3584 vp build) \
 && OPENGENT_REMOTE=1 node scripts/apply-web-brand-assets.ts production apps/web/dist \
 && find apps/web/dist -name "*.map" -delete \
 && test -f apps/web/dist/index.html \
 && tar -C apps/web/dist -czf "/out/t3-web-opengent-${T3_VERSION}.tar.gz" .

FROM scratch
COPY --from=build /out/ /
