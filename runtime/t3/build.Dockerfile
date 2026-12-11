# 从 t3code git archive 构建双架构 Linux CLI 与用户 Web 归档（见 scripts/build-t3-runtime.sh）。
# 核心优化：
#   1. 依赖清单（manifests）独立分层，源码改动不击穿 pnpm install 与 Rust 编译缓存；
#   2. JS bundle、OPENGENT_REMOTE=1 用户 Web、Rust t3-resource-monitor 双架构交叉编译全部在 BUILDPLATFORM 原生执行一次；
#   3. arm64 主机（Apple Silicon）直接复用 node-amd64 二进制在原生 arm64 上交叉生成 linux-x64 SEA 单可执行文件，消除 x86_64 模拟下的全量打包；
#   4. 目标架构阶段仅组装原生外部依赖（node-pty 等）并执行冒烟，挂载 pnpm store/metadata 与 ccache 持久化缓存并用 pigz 多核压缩。
ARG NODE_IMAGE=node:26.14.0-bookworm

FROM --platform=linux/amd64 ${NODE_IMAGE} AS node-amd64
FROM --platform=linux/arm64 ${NODE_IMAGE} AS node-arm64

# 仅提取依赖清单与补丁，使日常 .ts/.tsx 源码改动 100% 命中 pnpm install 层缓存。
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS manifests
WORKDIR /src
RUN --mount=type=bind,target=/ctx \
    set -eu; cd /ctx; \
    for f in package.json pnpm-lock.yaml pnpm-workspace.yaml .npmrc .pnpmfile.cjs; do \
      if [ -f "$f" ]; then cp -a "$f" "/src/$f"; fi; \
    done; \
    if [ -d patches ]; then cp -a patches /src/patches; fi; \
    if [ -d apps/mobile/deps ]; then mkdir -p /src/apps/mobile && cp -a apps/mobile/deps /src/apps/mobile/deps; fi; \
    if [ -d apps/web/deps ]; then mkdir -p /src/apps/web && cp -a apps/web/deps /src/apps/web/deps; fi; \
    find apps evals infra oxlint-plugin-t3code packages scripts -maxdepth 4 -name package.json \
      -exec sh -c 'for p; do mkdir -p "/src/$(dirname "$p")" && cp -a "$p" "/src/$p"; done' sh {} +

# Linux 下 t3-resource-monitor 为纯 Rust，在 BUILDPLATFORM 原生一次交叉编译双架构并独立缓存。
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS resource-monitor
RUN set -eu; \
    cross_pkgs="gcc-x86-64-linux-gnu libc6-dev-amd64-cross"; \
    if [ "$(uname -m)" = "x86_64" ]; then cross_pkgs="gcc-aarch64-linux-gnu libc6-dev-arm64-cross"; fi; \
    apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 update \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 install -y --no-install-recommends \
      build-essential curl ca-certificates $cross_pkgs \
 && rm -rf /var/lib/apt/lists/*
ARG T3_BUILD_PROXY=
RUN if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}"; fi; \
    curl -sSf https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain stable \
      -t aarch64-unknown-linux-gnu -t x86_64-unknown-linux-gnu
ENV PATH=/root/.cargo/bin:${PATH} \
    CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=x86_64-linux-gnu-gcc \
    CARGO_TARGET_AARCH64_UNKNOWN_LINUX_GNU_LINKER=aarch64-linux-gnu-gcc
WORKDIR /src
COPY native/resource-monitor/ native/resource-monitor/
RUN --mount=type=cache,id=t3-cargo-registry,target=/root/.cargo/registry \
    --mount=type=cache,id=t3-cargo-target,target=/src/native/resource-monitor/target \
    if [ -n "${T3_BUILD_PROXY}" ]; then export CARGO_HTTP_PROXY="${T3_BUILD_PROXY}"; fi; \
    cargo build --locked --release --manifest-path native/resource-monitor/Cargo.toml \
      --target aarch64-unknown-linux-gnu --target x86_64-unknown-linux-gnu \
 && mkdir -p /out/linux-arm64 /out/linux-x64 \
 && cp native/resource-monitor/target/aarch64-unknown-linux-gnu/release/t3-resource-monitor /out/linux-arm64/t3-resource-monitor \
 && cp native/resource-monitor/target/x86_64-unknown-linux-gnu/release/t3-resource-monitor /out/linux-x64/t3-resource-monitor

# 在 BUILDPLATFORM 原生安装工作区依赖、打包服务端/Web、生成 SEA 可执行文件与用户 Web 归档。
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS js-deps
ARG BUILDARCH
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
# pnpm 11+ 不读 NPM_CONFIG_REGISTRY（只认 pnpm_config_* 与 .npmrc），三处同时设置。
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} \
    pnpm_config_registry=${NPM_CONFIG_REGISTRY} \
    COREPACK_ENABLE_DOWNLOAD_PROMPT=0 \
    COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY} \
    PATH=/src/node_modules/.bin:/src/scripts/node_modules/.bin:/src/apps/server/node_modules/.bin:${PATH}
RUN printf 'registry=%s\n' "${NPM_CONFIG_REGISTRY}" > /root/.npmrc \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 update \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 install -y --no-install-recommends \
      build-essential python3 pkg-config libsecret-1-dev ca-certificates git patchelf pigz ccache \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g corepack@0.36.0 && corepack enable
WORKDIR /src
COPY --from=manifests /src/ /src/
RUN --mount=type=cache,id=t3-pnpm-store-${BUILDARCH},target=/root/.local/share/pnpm/store \
    --mount=type=cache,id=t3-pnpm-meta,target=/root/.cache/pnpm \
    pnpm_config_cache_dir=/root/.cache/pnpm \
    pnpm install --frozen-lockfile --filter "t3..." --filter "@t3tools/web..." --filter "@t3tools/scripts..."

FROM js-deps AS js-bundle
COPY . .
ARG T3_VERSION
RUN node scripts/update-release-package-versions.ts "${T3_VERSION}"
ENV VP_NODE_VERSION=26.14.0
# 预置 linux-x64 目标 Node 二进制到 tsdown 缓存，免去从 nodejs.org 下载并支持在 arm64 主机原生交叉生成 linux-x64 SEA。
COPY --from=node-amd64 /usr/local/bin/node /root/.cache/tsdown/node/v26.14.0/linux-x64/node
ARG T3_BUILD_PROXY=
RUN --mount=type=cache,id=t3-pnpm-store-${BUILDARCH},target=/root/.local/share/pnpm/store \
    --mount=type=cache,id=t3-pnpm-meta,target=/root/.cache/pnpm \
    if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}" NODE_USE_ENV_PROXY=1; fi; \
    pnpm_config_cache_dir=/root/.cache/pnpm pnpm_config_prefer_offline=true \
    NODE_OPTIONS=--max-old-space-size=4096 pnpm exec vp run --filter t3 build
# build-exe 内部 clean:true 会清空 dist-exe，先将每次产物暂存到 /out-exe。
RUN set -eu; \
    mkdir -p /out-exe; \
    node apps/server/scripts/cli.ts build-exe --verbose; \
    if [ "$(uname -m)" = "aarch64" ]; then \
      cp apps/server/dist-exe/t3 /out-exe/t3-linux-arm64; \
      node apps/server/scripts/cli.ts build-exe --verbose --target linux-x64; \
      cp apps/server/dist-exe/t3-linux-x64 /out-exe/t3-linux-x64; \
    else \
      cp apps/server/dist-exe/t3 /out-exe/t3-linux-x64; \
    fi
# 用户 Web（OPENGENT_REMOTE=1，与架构无关），只在 BUILDPLATFORM 原生构建一次。
RUN set -eu; \
    if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}" NODE_USE_ENV_PROXY=1; fi; \
    rm -rf apps/web/dist; \
    (cd apps/web && OPENGENT_REMOTE=1 NODE_OPTIONS=--max-old-space-size=4096 vp build) \
 && OPENGENT_REMOTE=1 node scripts/apply-web-brand-assets.ts production apps/web/dist \
 && find apps/web/dist -name "*.map" -delete \
 && test -f apps/web/dist/index.html \
 && mkdir -p /out-web \
 && tar -C apps/web/dist -I "pigz" -cf "/out-web/t3-web-opengent-${T3_VERSION}.tar.gz" .

# 目标架构打包基座：仅在依赖清单变更时执行 pnpm install，源码改动不重跑。
FROM node-arm64 AS pkg-deps-arm64
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} \
    pnpm_config_registry=${NPM_CONFIG_REGISTRY} \
    COREPACK_ENABLE_DOWNLOAD_PROMPT=0 \
    COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY} \
    VP_NODE_VERSION=26.14.0 \
    PATH=/src/node_modules/.bin:/src/scripts/node_modules/.bin:/src/apps/server/node_modules/.bin:${PATH}
RUN printf 'registry=%s\n' "${NPM_CONFIG_REGISTRY}" > /root/.npmrc \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 update \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 install -y --no-install-recommends \
      build-essential python3 pkg-config libsecret-1-dev ca-certificates git patchelf pigz ccache \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /opt/fast-gzip && printf '#!/bin/sh\nexec pigz "$@"\n' > /opt/fast-gzip/gzip && chmod +x /opt/fast-gzip/gzip \
 && npm install -g corepack@0.36.0 && corepack enable
WORKDIR /src
COPY --from=manifests /src/ /src/
# amd64 主机不能交叉生成 linux-arm64 SEA，因此 arm64 打包基座同时保留 t3... 以备目标阶段回退执行 build-exe。
RUN --mount=type=cache,id=t3-pnpm-store-arm64,target=/root/.local/share/pnpm/store \
    --mount=type=cache,id=t3-pnpm-meta,target=/root/.cache/pnpm \
    pnpm_config_cache_dir=/root/.cache/pnpm \
    pnpm install --frozen-lockfile --filter "t3..." --filter "@t3tools/scripts..."

FROM node-amd64 AS pkg-deps-amd64
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} \
    pnpm_config_registry=${NPM_CONFIG_REGISTRY} \
    COREPACK_ENABLE_DOWNLOAD_PROMPT=0 \
    COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY} \
    VP_NODE_VERSION=26.14.0 \
    PATH=/src/node_modules/.bin:/src/scripts/node_modules/.bin:${PATH}
RUN printf 'registry=%s\n' "${NPM_CONFIG_REGISTRY}" > /root/.npmrc \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 update \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 install -y --no-install-recommends \
      build-essential python3 pkg-config libsecret-1-dev ca-certificates git patchelf pigz ccache \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /opt/fast-gzip && printf '#!/bin/sh\nexec pigz "$@"\n' > /opt/fast-gzip/gzip && chmod +x /opt/fast-gzip/gzip \
 && npm install -g corepack@0.36.0 && corepack enable
WORKDIR /src
COPY --from=manifests /src/ /src/
# linux-x64 SEA 已在 js-bundle 生成，此处只需 @t3tools/scripts 运行打包与冒烟脚本。
RUN --mount=type=cache,id=t3-pnpm-store-amd64,target=/root/.local/share/pnpm/store \
    --mount=type=cache,id=t3-pnpm-meta,target=/root/.cache/pnpm \
    pnpm_config_cache_dir=/root/.cache/pnpm \
    pnpm install --frozen-lockfile --filter "@t3tools/scripts..."

FROM pkg-deps-arm64 AS archive-arm64
COPY . .
ARG T3_VERSION
RUN node scripts/update-release-package-versions.ts "${T3_VERSION}"
COPY --from=js-bundle /src/apps/server/dist/ /src/apps/server/dist/
COPY --from=js-bundle /out-exe/ /src/apps/server/dist-exe/
COPY --from=resource-monitor /out/ /tmp/rm/
RUN --mount=type=cache,id=t3-stage-pnpm-store-arm64,target=/root/.cache/stage-pnpm/store \
    --mount=type=cache,id=t3-stage-pnpm-meta-arm64,target=/root/.cache/stage-pnpm/cache \
    --mount=type=cache,id=t3-ccache-arm64,target=/root/.ccache \
    set -eu; \
    if [ ! -f apps/server/dist-exe/t3-linux-arm64 ]; then \
      node apps/server/scripts/cli.ts build-exe --verbose; \
      mv apps/server/dist-exe/t3 apps/server/dist-exe/t3-linux-arm64; \
    fi; \
    PATH="/opt/fast-gzip:${PATH}" \
    pnpm_config_store_dir=/root/.cache/stage-pnpm/store \
    pnpm_config_cache_dir=/root/.cache/stage-pnpm/cache \
    pnpm_config_prefer_offline=true \
    CC="ccache gcc" CXX="ccache g++" \
      node scripts/build-cli-archive.ts --platform linux --arch arm64 --version "${T3_VERSION}" --resource-monitor-dir /tmp/rm --output-dir /out \
 && node scripts/smoke-cli-archive.ts --archive /out/* --expect-version "${T3_VERSION}"

FROM pkg-deps-amd64 AS archive-amd64
COPY . .
ARG T3_VERSION
RUN node scripts/update-release-package-versions.ts "${T3_VERSION}"
COPY --from=js-bundle /src/apps/server/dist/ /src/apps/server/dist/
COPY --from=js-bundle /out-exe/ /src/apps/server/dist-exe/
COPY --from=resource-monitor /out/ /tmp/rm/
RUN --mount=type=cache,id=t3-stage-pnpm-store-amd64,target=/root/.cache/stage-pnpm/store \
    --mount=type=cache,id=t3-stage-pnpm-meta-amd64,target=/root/.cache/stage-pnpm/cache \
    --mount=type=cache,id=t3-ccache-amd64,target=/root/.ccache \
    set -eu; \
    PATH="/opt/fast-gzip:${PATH}" \
    pnpm_config_store_dir=/root/.cache/stage-pnpm/store \
    pnpm_config_cache_dir=/root/.cache/stage-pnpm/cache \
    pnpm_config_prefer_offline=true \
    CC="ccache gcc" CXX="ccache g++" \
      node scripts/build-cli-archive.ts --platform linux --arch x64 --version "${T3_VERSION}" --resource-monitor-dir /tmp/rm --output-dir /out \
 && node scripts/smoke-cli-archive.ts --archive /out/* --expect-version "${T3_VERSION}"

FROM scratch AS out-arm64
COPY --from=archive-arm64 /out/ /
COPY --from=js-bundle /out-web/ /

FROM scratch AS out-amd64
COPY --from=archive-amd64 /out/ /
COPY --from=js-bundle /out-web/ /

FROM scratch AS out-all
COPY --from=archive-arm64 /out/ /
COPY --from=archive-amd64 /out/ /
COPY --from=js-bundle /out-web/ /
