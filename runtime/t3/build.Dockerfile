# 从 t3code git archive 构建 Linux CLI 与用户 Web 归档（见 scripts/build-t3-runtime.sh）。
# node-pty 在 Linux 无预编译包，须按目标架构构建；Node 版本与上游 engines.node / SEA 严格一致。
FROM node:26.14.0-bookworm AS build
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
# pnpm 11+ 不读 NPM_CONFIG_REGISTRY（只认 pnpm_config_* 与 .npmrc），三处同时设置。
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} pnpm_config_registry=${NPM_CONFIG_REGISTRY} COREPACK_ENABLE_DOWNLOAD_PROMPT=0 COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY}
RUN printf 'registry=%s\n' "${NPM_CONFIG_REGISTRY}" > /root/.npmrc
RUN apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 update \
 && apt-get -o Acquire::ForceIPv4=true -o Acquire::Retries=3 install -y --no-install-recommends build-essential python3 pkg-config libsecret-1-dev curl ca-certificates git patchelf \
 && rm -rf /var/lib/apt/lists/*
RUN curl -sSf https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain stable
# 暴露工作区依赖中的 vp 供 build-exe 调用。
ENV PATH=/src/node_modules/.bin:/root/.cargo/bin:${PATH}
# Node 25+ 不再内置 corepack。
RUN npm install -g corepack@0.36.0 && corepack enable
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile --filter "t3..." --filter "@t3tools/web..." --filter "@t3tools/scripts..."
ARG T3_VERSION
RUN node scripts/update-release-package-versions.ts "${T3_VERSION}"
ENV VP_NODE_VERSION=26.14.0
# T3_BUILD_PROXY 仅用于许可证数据（Node fetch 需 NODE_USE_ENV_PROXY=1）与 cargo 下载 crates.io，不作用于 apt/npm。
ARG T3_BUILD_PROXY=
RUN if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}" NODE_USE_ENV_PROXY=1; fi; \
    # 版本对齐后 vp run 会重新执行 pnpm install；调高堆上限避免小内存主机 OOM。
    NODE_OPTIONS=--max-old-space-size=3584 pnpm exec vp run --filter t3 build
RUN node apps/server/scripts/cli.ts build-exe --verbose
RUN --mount=type=cache,target=/root/.cargo/registry \
    if [ -n "${T3_BUILD_PROXY}" ]; then export CARGO_HTTP_PROXY="${T3_BUILD_PROXY}"; fi; \
    cargo build --release --manifest-path native/resource-monitor/Cargo.toml
RUN set -eu; arch="$(uname -m)"; case "$arch" in x86_64) key=linux-x64; a=x64 ;; aarch64) key=linux-arm64; a=arm64 ;; *) exit 1 ;; esac; \
    mkdir -p /tmp/rm/$key && cp native/resource-monitor/target/release/t3-resource-monitor /tmp/rm/$key/; \
    node scripts/build-cli-archive.ts --platform linux --arch "$a" --version "${T3_VERSION}" --resource-monitor-dir /tmp/rm --output-dir /out \
 && node scripts/smoke-cli-archive.ts --archive /out/* --expect-version "${T3_VERSION}"
# 用户 Web（OPENGENT_REMOTE=1，与架构无关），由 Gateway http.web_root 提供。
RUN if [ -n "${T3_BUILD_PROXY}" ]; then export HTTPS_PROXY="${T3_BUILD_PROXY}" HTTP_PROXY="${T3_BUILD_PROXY}" NODE_USE_ENV_PROXY=1; fi; \
    set -eu; rm -rf apps/web/dist; \
    (cd apps/web && OPENGENT_REMOTE=1 NODE_OPTIONS=--max-old-space-size=3584 vp build) \
 && OPENGENT_REMOTE=1 node scripts/apply-web-brand-assets.ts production apps/web/dist \
 && find apps/web/dist -name "*.map" -delete \
 && test -f apps/web/dist/index.html \
 && tar -C apps/web/dist -czf "/out/t3-web-opengent-${T3_VERSION}.tar.gz" .

FROM scratch
COPY --from=build /out/ /
