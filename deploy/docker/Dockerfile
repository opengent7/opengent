# OpenGent 平台组件镜像（server/gateway/node/egress/operator/relay），构建上下文为仓库根目录。
# 架构无关阶段运行在 BUILDPLATFORM 上并交叉编译 Go。

# FROM 中引用的参数须在首个 FROM 前声明。
ARG T3_ARTIFACT=no-t3-artifact
# go-build 镜像内编译；go-prebuilt 打包 make image-binaries 预编译产物（.build/images/）。
ARG GO_BINARIES=go-build
# web 镜像内构建并预压缩；web-prebuilt 打包宿主机预构建静态资产（.build/images/admin-web/）。
ARG WEB_DIST=web
# user-web 镜像内解压并预压缩；user-web-prebuilt 打包宿主机预解压预压缩资产（.build/images/user-web/）。
ARG USER_WEB_DIST=user-web

FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS web
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} COREPACK_ENABLE_DOWNLOAD_PROMPT=0 COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY}
# Node.js 25+ 不再内置 corepack。
RUN npm install -g corepack@0.36.0 && corepack enable
WORKDIR /src
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY patches/ patches/
COPY admin-web/package.json admin-web/
COPY sdk/typescript/package.json sdk/typescript/
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile --filter "@opengent/admin-web..."
COPY sdk/typescript/ sdk/typescript/
COPY admin-web/ admin-web/
COPY scripts/precompress-static.mjs scripts/precompress-static.mjs
# 不随生产镜像分发 source map，并为静态资产预生成 .br/.gz 副本。
RUN VITE_SOURCEMAP=false pnpm -C admin-web build && find admin-web/dist -name "*.map" -delete && node scripts/precompress-static.mjs admin-web/dist

FROM scratch AS web-prebuilt
COPY .build/images/admin-web /src/admin-web/dist

FROM ${WEB_DIST} AS web-dist

# 用户 Web 取自 t3code 制品镜像；默认空制品（Gateway 首页跳 /admin/）。
FROM scratch AS no-t3-artifact
COPY deploy/docker/.keep /t3-archive/.keep
FROM ${T3_ARTIFACT} AS t3-artifact
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS user-web
RUN --mount=type=bind,from=t3-artifact,source=/t3-archive,target=/tmp/t3-archive,ro \
    --mount=type=bind,source=scripts/precompress-static.mjs,target=/tmp/precompress-static.mjs,ro \
    mkdir -p /opt/opengent/web \
 && for f in /tmp/t3-archive/t3-web-opengent-*.tar.gz; do if [ -f "$f" ]; then tar -xzf "$f" -C /opt/opengent/web; fi; done \
 && node /tmp/precompress-static.mjs /opt/opengent/web

FROM scratch AS user-web-prebuilt
COPY .build/images/user-web /opt/opengent/web

FROM ${USER_WEB_DIST} AS user-web-dist

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS go-src
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOTOOLCHAIN=auto GOPROXY=${GOPROXY}
WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod go mod download
COPY server/ ./
ARG VERSION=dev
ARG COMMIT=none
ENV LDFLAGS="-s -w -X github.com/opengent7/opengent/server/internal/version.Version=${VERSION} -X github.com/opengent7/opengent/server/internal/version.Commit=${COMMIT}"

# 按组件拆分编译与预编译阶段，使增量发布单个组件（如仅 gateway 或仅 server）时：
#   1. 无需编译/存在其余组件二进制（如不依赖 egress 即可构建 server/gateway）；
#   2. 组件间不共享二进制层，互不击穿 BuildKit 缓存。
FROM go-src AS go-build-server
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/server ./cmd/server

FROM go-src AS go-build-gateway
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/gateway ./cmd/gateway

FROM go-src AS go-build-node
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/node ./cmd/node

FROM go-src AS go-build-egress
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/egress ./cmd/egress

FROM go-src AS go-build-operator
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/operator ./cmd/operator

FROM go-src AS go-build-relay
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/relay ./cmd/relay

# Gateway 下载物固定含双架构 Node Agent；与目标架构无关，多架构构建只编译一次。
FROM go-src AS go-build-install
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out/install \
    && for arch in amd64 arm64; do \
      GOOS=linux GOARCH=$arch go build -trimpath -ldflags "$LDFLAGS" -o /out/install/opengent-node-linux-$arch ./cmd/node \
        && (cd /out/install && sha256sum opengent-node-linux-$arch > opengent-node-linux-$arch.sha256) || exit 1; \
    done

FROM scratch AS go-prebuilt-server
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/server /out/server

FROM scratch AS go-prebuilt-gateway
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/gateway /out/gateway

FROM scratch AS go-prebuilt-node
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/node /out/node

FROM scratch AS go-prebuilt-egress
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/egress /out/egress

FROM scratch AS go-prebuilt-operator
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/operator /out/operator

FROM scratch AS go-prebuilt-relay
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/relay /out/relay

FROM scratch AS go-prebuilt-install
COPY .build/images/install/ /out/install/

FROM ${GO_BINARIES}-server AS bin-server
FROM ${GO_BINARIES}-gateway AS bin-gateway
FROM ${GO_BINARIES}-node AS bin-node
FROM ${GO_BINARIES}-egress AS bin-egress
FROM ${GO_BINARIES}-operator AS bin-operator
FROM ${GO_BINARIES}-relay AS bin-relay
FROM ${GO_BINARIES}-install AS node-install

# 纯静态目录骨架（不依赖任何二进制，长期命中缓存）；命名卷首次挂载时继承这些属主与权限（65532 为 distroless nonroot）。
FROM --platform=$BUILDPLATFORM busybox:1.37 AS build-dirs
RUN mkdir -p /out/data && chown 65532:65532 /out/data && chmod 0700 /out/data \
 && mkdir -p /out/relay-data && chown 65532:65532 /out/relay-data && chmod 0700 /out/relay-data \
 # /srv/opengent/downloads 独立于 /var/lib/opengent：Compose 以只读挂载后者，无法在其下新建嵌套挂载点。
 && mkdir -p /out/downloads && chown 65532:65532 /out/downloads \
 # 仓库容器只读挂载 token.crt，因此目录设为 0755。
 && mkdir -p /out/registry-auth && chown 65532:65532 /out/registry-auth && chmod 0755 /out/registry-auth

# 仅 egress 目标需要 libcap2-bin 与 setcap；构建其他组件时完全跳过本阶段。
FROM --platform=$BUILDPLATFORM debian:bookworm-slim AS egress-caps
RUN apt-get update \
    && apt-get install -y --no-install-recommends libcap2-bin \
    && rm -rf /var/lib/apt/lists/*
COPY --from=bin-egress /out/egress /out/egress
# 非 root 绑定 53/80/443 仅授予二进制文件能力；K8s 下 drop ALL + 禁提权不能执行带文件能力的二进制，另留无能力副本。
RUN cp /out/egress /out/egress-unprivileged && setcap cap_net_bind_service=+ep /out/egress

# Operator Chart 版本规则同 version.ChartVersion：v0.2.0 → 0.2.0；提交号 → 0.0.0-g{sha}；dev → 0.0.0-dev。
FROM --platform=$BUILDPLATFORM busybox:1.37 AS operator-chart
ARG VERSION=dev
COPY deploy/helm/opengent-operator /chart/opengent-operator
RUN case "$VERSION" in \
      v[0-9]*) cv=${VERSION#v}; av=$VERSION ;; \
      dev|"") cv=0.0.0-dev; av=latest ;; \
      *) cv=0.0.0-g$VERSION; av=$VERSION ;; \
    esac \
 && sed -i -e "s/^version: .*/version: $cv/" -e "s/^appVersion: .*/appVersion: \"$av\"/" /chart/opengent-operator/Chart.yaml \
 && mkdir -p /out && tar -czf /out/opengent-operator.tgz -C /chart opengent-operator

FROM gcr.io/distroless/static-debian12:nonroot AS server
COPY --from=bin-server /out/server /usr/local/bin/opengent-server
COPY --from=build-dirs --chown=65532:65532 /out/data /var/lib/opengent
COPY --from=build-dirs --chown=65532:65532 /out/registry-auth /var/lib/opengent-registry
VOLUME ["/var/lib/opengent"]
ENTRYPOINT ["/usr/local/bin/opengent-server"]

FROM gcr.io/distroless/static-debian12:nonroot AS gateway
COPY --from=bin-gateway /out/gateway /usr/local/bin/opengent-gateway
COPY --from=build-dirs --chown=65532:65532 /out/downloads /srv/opengent/downloads
COPY --from=web-dist /src/admin-web/dist /opt/opengent/admin
ENV OPENGENT_HTTP__ADMIN_ROOT=/opt/opengent/admin
COPY --from=user-web-dist /opt/opengent/web /opt/opengent/web
ENV OPENGENT_HTTP__WEB_ROOT=/opt/opengent/web
COPY --from=node-install /out/install/ /opt/opengent/install/
COPY --from=operator-chart /out/opengent-operator.tgz /opt/opengent/install/opengent-operator.tgz
COPY --chmod=0644 deploy/scripts/install-node.sh /opt/opengent/install/install-node.sh
COPY --chmod=0644 deploy/scripts/uninstall-node.sh /opt/opengent/install/uninstall-node.sh
ENTRYPOINT ["/usr/local/bin/opengent-gateway"]

# 可选 D-129 Magpie Provider Plugins 运行镜像：在默认 distroless 之外补充 Node.js/npm 与 bubblewrap OS 沙箱，
# 仅在开启 platform allow_provider_plugins 时使用（默认仍以非 root UID 65532 运行）。
FROM debian:bookworm-slim AS gateway-plugins
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates bubblewrap nodejs npm \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /var/lib/opengent-plugins /srv/opengent/downloads \
 && chown -R 65532:65532 /var/lib/opengent-plugins /srv/opengent/downloads
COPY --from=bin-gateway /out/gateway /usr/local/bin/opengent-gateway
COPY --from=web-dist /src/admin-web/dist /opt/opengent/admin
ENV OPENGENT_HTTP__ADMIN_ROOT=/opt/opengent/admin
COPY --from=user-web-dist /opt/opengent/web /opt/opengent/web
ENV OPENGENT_HTTP__WEB_ROOT=/opt/opengent/web
COPY --from=node-install /out/install/ /opt/opengent/install/
COPY --from=operator-chart /out/opengent-operator.tgz /opt/opengent/install/opengent-operator.tgz
COPY --chmod=0644 deploy/scripts/install-node.sh /opt/opengent/install/install-node.sh
COPY --chmod=0644 deploy/scripts/uninstall-node.sh /opt/opengent/install/uninstall-node.sh
ENV OPENGENT_MODEL_GATEWAY__PLUGIN_STORAGE_DIR=/var/lib/opengent-plugins \
    OPENGENT_MODEL_GATEWAY__PLUGIN_SANDBOX_MODE=bwrap
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/opengent-gateway"]

# Node Agent 需访问宿主机 Docker 套接字与维护 nftables，以 root 运行。
FROM alpine:3.22 AS node
RUN apk add --no-cache nftables
COPY --from=bin-node /out/node /usr/local/bin/opengent-node
ENTRYPOINT ["/usr/local/bin/opengent-node"]

FROM gcr.io/distroless/static-debian12:nonroot AS egress
COPY --from=egress-caps /out/egress /usr/local/bin/opengent-egress
COPY --from=egress-caps /out/egress-unprivileged /usr/local/bin/opengent-egress-unprivileged
ENTRYPOINT ["/usr/local/bin/opengent-egress"]
CMD ["run"]

FROM gcr.io/distroless/static-debian12:nonroot AS operator
COPY --from=bin-operator /out/operator /usr/local/bin/opengent-operator
ENTRYPOINT ["/usr/local/bin/opengent-operator"]
CMD ["run"]

# 公网中继仅透传 TCP、不终止平台 TLS；所有默认端口均为非特权端口，私钥/证书保存在 /var/lib/opengent-relay。
FROM gcr.io/distroless/static-debian12:nonroot AS relay
COPY --from=bin-relay /out/relay /usr/local/bin/opengent-relay
COPY --from=build-dirs --chown=65532:65532 /out/relay-data /var/lib/opengent-relay
VOLUME ["/var/lib/opengent-relay"]
EXPOSE 8443 8444 8446 7443
ENTRYPOINT ["/usr/local/bin/opengent-relay"]
CMD ["serve"]
