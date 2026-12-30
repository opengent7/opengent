# make e2e-m1a 使用的最小 Runtime 镜像：真实的 og-init 与 runtime-agent，T3 用替身（server/test/testdata/faket3），
# 不需要下载 Agent CLI，也不调用模型。构建上下文为仓库根目录。
# GO_BINARIES=go-prebuilt：打包 scripts/e2e-m1a.sh 预先编译到 .build/images/runtime-test/ 的可执行文件（CI 复用 Go 构建缓存）。
ARG GO_BINARIES=go-build
FROM golang:1.27-bookworm AS go-build
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOTOOLCHAIN=auto GOPROXY=${GOPROXY}
WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod go mod download
COPY server/ ./
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -o /out/og-init ./cmd/og-init && go build -o /out/runtime-agent ./cmd/runtime-agent && \
    go build -o /out/t3 ./test/testdata/faket3

FROM scratch AS go-prebuilt
COPY .build/images/runtime-test/ /out/

FROM ${GO_BINARIES} AS build

FROM busybox:1.36
RUN addgroup -g 10001 agent && adduser -D -u 10001 -G agent -h /home/agent agent \
 && addgroup -g 10002 og-runtime && adduser -D -H -u 10002 -G og-runtime -h /nonexistent og-runtime \
 && chmod 0700 /home/agent && mkdir -p /workspace && chown agent:agent /workspace
COPY --from=build /out/og-init /out/runtime-agent /opt/opengent/runtime/
RUN ln -s og-init /opt/opengent/runtime/og-identity \
 && ln -s og-init /opt/opengent/runtime/og-tokendrop-client
COPY --from=build /out/t3 /usr/local/bin/t3
ENTRYPOINT ["/opt/opengent/runtime/og-init"]
