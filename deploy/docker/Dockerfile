# OpenGent 平台组件镜像（server、gateway、node、egress），构建上下文为仓库根目录：
#   docker build -f deploy/docker/Dockerfile --target server -t opengent/server .
# Compose 部署见 deploy/compose。
FROM golang:1.27-bookworm AS build
# GOPROXY 可按网络环境覆盖（例如 --build-arg GOPROXY=https://goproxy.cn,direct）。
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOTOOLCHAIN=auto GOPROXY=${GOPROXY}
WORKDIR /src/server
COPY server/ ./
ARG VERSION=dev
ARG COMMIT=none
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    for c in server gateway node egress; do \
      go build -trimpath -ldflags "-s -w -X github.com/opengent7/opengent/server/internal/version.Version=${VERSION} -X github.com/opengent7/opengent/server/internal/version.Commit=${COMMIT}" \
        -o /out/$c ./cmd/$c || exit 1; \
    done
# 数据目录：命名卷首次挂载时继承这里的属主，非 root 进程可以写入 CA 与初始密码文件。
RUN mkdir -p /out/data && chown 65532:65532 /out/data && chmod 0700 /out/data

FROM gcr.io/distroless/static-debian12:nonroot AS server
COPY --from=build /out/server /usr/local/bin/opengent-server
COPY --from=build --chown=65532:65532 /out/data /var/lib/opengent
VOLUME ["/var/lib/opengent"]
ENTRYPOINT ["/usr/local/bin/opengent-server"]

FROM gcr.io/distroless/static-debian12:nonroot AS gateway
COPY --from=build /out/gateway /usr/local/bin/opengent-gateway
ENTRYPOINT ["/usr/local/bin/opengent-gateway"]

# Node Agent 需要访问宿主机的 Docker 套接字，以 root 运行（与 systemd 安装方式一致）。
FROM gcr.io/distroless/static-debian12 AS node
COPY --from=build /out/node /usr/local/bin/opengent-node
ENTRYPOINT ["/usr/local/bin/opengent-node"]

# 出站代理（需求文档 §8.6.7）：非 root 运行；Docker 默认在容器网络命名空间中允许非特权进程绑定低端口（53 / 80 / 443）。
FROM gcr.io/distroless/static-debian12:nonroot AS egress
COPY --from=build /out/egress /usr/local/bin/opengent-egress
ENTRYPOINT ["/usr/local/bin/opengent-egress"]
CMD ["run"]
