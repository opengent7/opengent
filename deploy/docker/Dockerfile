# OpenGent 平台组件镜像（server/gateway/node/egress/operator/relay），构建上下文为仓库根目录。
# 架构无关阶段运行在 BUILDPLATFORM 上并交叉编译 Go。

# FROM 中引用的参数须在首个 FROM 前声明。
ARG T3_ARTIFACT=no-t3-artifact
# go-build 镜像内编译；go-prebuilt 打包 make image-binaries 预编译产物（.build/images/）。
ARG GO_BINARIES=go-build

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
RUN pnpm -C admin-web build && find admin-web/dist -name "*.map" -delete && node scripts/precompress-static.mjs admin-web/dist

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

FROM go-src AS go-build
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    for c in server gateway node egress operator relay; do \
      GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "$LDFLAGS" -o /out/$c ./cmd/$c || exit 1; \
    done

# Gateway 下载物固定含双架构 Node Agent；与目标架构无关，多架构构建只编译一次。
FROM go-src AS go-build-install
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out/install \
    && for arch in amd64 arm64; do \
      GOOS=linux GOARCH=$arch go build -trimpath -ldflags "$LDFLAGS" -o /out/install/opengent-node-linux-$arch ./cmd/node \
        && (cd /out/install && sha256sum opengent-node-linux-$arch > opengent-node-linux-$arch.sha256) || exit 1; \
    done

FROM scratch AS go-prebuilt
ARG TARGETARCH
COPY .build/images/linux-${TARGETARCH}/ /out/

FROM scratch AS go-prebuilt-install
COPY .build/images/install/ /out/install/

FROM ${GO_BINARIES} AS go-binaries
FROM ${GO_BINARIES}-install AS node-install

FROM --platform=$BUILDPLATFORM debian:bookworm-slim AS build
# 先装 setcap 并预建目录以维持层缓存；命名卷首次挂载时继承这些属主与权限（65532 为 distroless nonroot）。
RUN apt-get update \
    && apt-get install -y --no-install-recommends libcap2-bin \
    && rm -rf /var/lib/apt/lists/*
RUN mkdir -p /out/data && chown 65532:65532 /out/data && chmod 0700 /out/data
RUN mkdir -p /out/relay-data && chown 65532:65532 /out/relay-data && chmod 0700 /out/relay-data
# /srv/opengent/downloads 独立于 /var/lib/opengent：Compose 以只读挂载后者，无法在其下新建嵌套挂载点。
RUN mkdir -p /out/downloads && chown 65532:65532 /out/downloads
# 仓库容器只读挂载 token.crt，因此目录设为 0755。
RUN mkdir -p /out/registry-auth && chown 65532:65532 /out/registry-auth && chmod 0755 /out/registry-auth
COPY --from=go-binaries /out/ /out/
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
COPY --from=build /out/server /usr/local/bin/opengent-server
COPY --from=build --chown=65532:65532 /out/data /var/lib/opengent
COPY --from=build --chown=65532:65532 /out/registry-auth /var/lib/opengent-registry
VOLUME ["/var/lib/opengent"]
ENTRYPOINT ["/usr/local/bin/opengent-server"]

FROM gcr.io/distroless/static-debian12:nonroot AS gateway
COPY --from=build /out/gateway /usr/local/bin/opengent-gateway
COPY --from=build --chown=65532:65532 /out/downloads /srv/opengent/downloads
COPY --from=web /src/admin-web/dist /opt/opengent/admin
ENV OPENGENT_HTTP__ADMIN_ROOT=/opt/opengent/admin
COPY --from=user-web /opt/opengent/web /opt/opengent/web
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
 && mkdir -p /var/lib/opengent/magpie-plugins /srv/opengent/downloads \
 && chown -R 65532:65532 /var/lib/opengent /srv/opengent/downloads
COPY --from=build /out/gateway /usr/local/bin/opengent-gateway
COPY --from=web /src/admin-web/dist /opt/opengent/admin
ENV OPENGENT_HTTP__ADMIN_ROOT=/opt/opengent/admin
COPY --from=user-web /opt/opengent/web /opt/opengent/web
ENV OPENGENT_HTTP__WEB_ROOT=/opt/opengent/web
COPY --from=node-install /out/install/ /opt/opengent/install/
COPY --from=operator-chart /out/opengent-operator.tgz /opt/opengent/install/opengent-operator.tgz
COPY --chmod=0644 deploy/scripts/install-node.sh /opt/opengent/install/install-node.sh
COPY --chmod=0644 deploy/scripts/uninstall-node.sh /opt/opengent/install/uninstall-node.sh
ENV OPENGENT_MODEL_GATEWAY__PLUGIN_STORAGE_DIR=/var/lib/opengent/magpie-plugins \
    OPENGENT_MODEL_GATEWAY__PLUGIN_SANDBOX_MODE=bwrap
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/opengent-gateway"]

# Node Agent 需访问宿主机 Docker 套接字与维护 nftables，以 root 运行。
FROM alpine:3.22 AS node
RUN apk add --no-cache nftables
COPY --from=build /out/node /usr/local/bin/opengent-node
ENTRYPOINT ["/usr/local/bin/opengent-node"]

FROM gcr.io/distroless/static-debian12:nonroot AS egress
COPY --from=build /out/egress /usr/local/bin/opengent-egress
COPY --from=build /out/egress-unprivileged /usr/local/bin/opengent-egress-unprivileged
ENTRYPOINT ["/usr/local/bin/opengent-egress"]
CMD ["run"]

FROM gcr.io/distroless/static-debian12:nonroot AS operator
COPY --from=build /out/operator /usr/local/bin/opengent-operator
ENTRYPOINT ["/usr/local/bin/opengent-operator"]
CMD ["run"]

# 公网中继仅透传 TCP、不终止平台 TLS；所有默认端口均为非特权端口，私钥/证书保存在 /var/lib/opengent-relay。
FROM gcr.io/distroless/static-debian12:nonroot AS relay
COPY --from=build /out/relay /usr/local/bin/opengent-relay
COPY --from=build --chown=65532:65532 /out/relay-data /var/lib/opengent-relay
VOLUME ["/var/lib/opengent-relay"]
EXPOSE 8443 8444 8446 7443
ENTRYPOINT ["/usr/local/bin/opengent-relay"]
CMD ["serve"]
