# OpenGent 平台组件镜像（server、gateway、node、egress、operator、relay），构建上下文为仓库根目录：
#   docker build -f deploy/docker/Dockerfile --target server -t opengent/server .
# Compose 部署见 deploy/compose。

# 多架构构建（docker buildx --platform linux/amd64,linux/arm64）时，与目标架构无关的阶段在构建机架构（BUILDPLATFORM）上
# 运行，Go 交叉编译，只有最终镜像中的 RUN 需要模拟器。

# 用户 Web 的来源（见下方 user-web 阶段）；FROM 中使用的参数必须在第一个 FROM 之前声明。
ARG T3_ARTIFACT=no-t3-artifact
# Go 可执行文件的来源：go-build 在镜像内编译（默认）；go-prebuilt 取构建上下文中 make image-binaries 的产物
# （.build/images/，CI 用 runner 上持久的 Go 构建缓存编译，比镜像内冷编译快得多）。
ARG GO_BINARIES=go-build

# Admin Web 构建产物，由 Gateway 在 /admin/ 下提供。NPM_CONFIG_REGISTRY 可按网络环境覆盖。
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS web
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org/
ENV NPM_CONFIG_REGISTRY=${NPM_CONFIG_REGISTRY} COREPACK_ENABLE_DOWNLOAD_PROMPT=0 COREPACK_NPM_REGISTRY=${NPM_CONFIG_REGISTRY}
# Node.js 25 起官方镜像不再自带 corepack，按固定版本安装后再按 package.json 的 packageManager 启用 pnpm。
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
# Source map 只用于本地排障，不随镜像对外提供。
RUN pnpm -C admin-web build && find admin-web/dist -name "*.map" -delete

# 用户 Web（T3 改造版客户端，OPENGENT_REMOTE=1 构建，M3 P2）来自 t3code 制品镜像：
#   --build-arg T3_ARTIFACT=registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交前 10 位>
# 默认是空制品，Gateway 按未配置用户 Web 处理（首页跳转到 /admin/）。
FROM scratch AS no-t3-artifact
COPY deploy/docker/.keep /t3-archive/.keep
FROM ${T3_ARTIFACT} AS t3-artifact
FROM --platform=$BUILDPLATFORM busybox:1.37 AS user-web
COPY --from=t3-artifact /t3-archive/ /tmp/t3-archive/
RUN mkdir -p /opt/opengent/web \
 && for f in /tmp/t3-archive/t3-web-opengent-*.tar.gz; do if [ -f "$f" ]; then tar -xzf "$f" -C /opt/opengent/web; fi; done

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS go-src
# GOPROXY 可按网络环境覆盖（例如 --build-arg GOPROXY=https://goproxy.cn,direct）。
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOTOOLCHAIN=auto GOPROXY=${GOPROXY}
WORKDIR /src/server
# 先只复制依赖清单下载模块：源码变化不会让这一层失效。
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

# 仅 Gateway 需要两种架构的 Node Agent 下载物；与目标架构无关，多架构构建时只编译一次。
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
# 先装 setcap 并建好目录：这些层不依赖可执行文件，源码变化时保持缓存。setcap 只在本阶段使用，不进入最终镜像。
RUN apt-get update \
    && apt-get install -y --no-install-recommends libcap2-bin \
    && rm -rf /var/lib/apt/lists/*
# 数据目录：命名卷首次挂载时继承这里的属主，非 root 进程可以写入 CA 与初始密码文件。
RUN mkdir -p /out/data && chown 65532:65532 /out/data && chmod 0700 /out/data
# 公网中继的状态目录（私钥与证书）：非 root 进程可写，命名卷首次挂载时继承属主与 0700。
RUN mkdir -p /out/relay-data && chown 65532:65532 /out/relay-data && chmod 0700 /out/relay-data
# 下载目录：预建挂载点（Gateway 根文件系统只读），命名卷首次挂载时继承非 root 属主。不放在 /var/lib/opengent 下：
# Compose 把共享的平台卷只读挂载在那里，嵌套的挂载点无法在已有的只读卷中创建。
RUN mkdir -p /out/downloads && chown 65532:65532 /out/downloads
# 平台镜像仓库的令牌签名材料（自定义镜像 CI2）：控制面首次启动时生成，仓库容器只读挂载其中的证书，因此目录 0755。
RUN mkdir -p /out/registry-auth && chown 65532:65532 /out/registry-auth && chmod 0755 /out/registry-auth
COPY --from=go-binaries /out/ /out/
# 出站代理需要在非 root 下绑定 53/80/443；只给该可执行文件授予低端口能力，不给容器增加其他特权。
# K8s 中代理监听非特权端口（Service 做端口映射），而 drop ALL + 禁止提权的容器不能执行带文件能力的程序，因此另留一份
# 不带能力的副本（M2 N1）。
RUN cp /out/egress /out/egress-unprivileged && setcap cap_net_bind_service=+ep /out/egress

# Operator Chart（M2 H3）：随 Gateway 在 /install/opengent-operator.tgz 提供，版本与平台相同（K8s 目标的安装命令下载它）。
# Chart 版本规则同 version.ChartVersion：v0.2.0 → 0.2.0；提交号 → 0.0.0-g{提交号}；开发构建 → 0.0.0-dev（镜像 latest）。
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

# Node Agent 需要访问宿主机的 Docker 套接字，以 root 运行（与 systemd 安装方式一致）；带 nft 用于路由实例的主隔离边界。
FROM alpine:3.22 AS node
RUN apk add --no-cache nftables
COPY --from=build /out/node /usr/local/bin/opengent-node
ENTRYPOINT ["/usr/local/bin/opengent-node"]

# 出站代理（需求文档 §8.6.7）：非 root 运行；仅二进制自身带 NET_BIND_SERVICE 能力。
FROM gcr.io/distroless/static-debian12:nonroot AS egress
COPY --from=build /out/egress /usr/local/bin/opengent-egress
COPY --from=build /out/egress-unprivileged /usr/local/bin/opengent-egress-unprivileged
ENTRYPOINT ["/usr/local/bin/opengent-egress"]
CMD ["run"]

# K8s / K3s Operator（M2 K2）：在目标集群中以 Deployment 运行，只访问 K8s API 与 Tunnel Hub，非 root。
FROM gcr.io/distroless/static-debian12:nonroot AS operator
COPY --from=build /out/operator /usr/local/bin/opengent-operator
ENTRYPOINT ["/usr/local/bin/opengent-operator"]
CMD ["run"]

# 公网中继（D-080）：运行在平台集群之外的公网主机上，只透传沙箱到平台三个服务的 TCP、不终止平台 TLS。非 root，
# 默认端口（8443 / 8444 / 8446 / 7443 / 9464）都是非特权端口。私钥与证书保存在 /var/lib/opengent-relay（数据卷）；
# 首次签发：docker run --rm -v <卷>:/var/lib/opengent-relay <镜像> init --name <名称> > <名称>.csr
FROM gcr.io/distroless/static-debian12:nonroot AS relay
COPY --from=build /out/relay /usr/local/bin/opengent-relay
COPY --from=build --chown=65532:65532 /out/relay-data /var/lib/opengent-relay
VOLUME ["/var/lib/opengent-relay"]
EXPOSE 8443 8444 8446 7443
ENTRYPOINT ["/usr/local/bin/opengent-relay"]
CMD ["serve"]
