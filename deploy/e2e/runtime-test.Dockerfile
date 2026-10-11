# make e2e-m1a 使用的最小 Runtime 镜像：真实的 og-init 与 runtime-agent，T3 用替身（server/test/testdata/faket3），
# 不需要下载 Agent CLI，也不调用模型。构建上下文为仓库根目录。
FROM golang:1.27-bookworm AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV CGO_ENABLED=0 GOTOOLCHAIN=auto GOPROXY=${GOPROXY}
WORKDIR /src/server
COPY server/ ./
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -o /out/og-init ./cmd/og-init && go build -o /out/runtime-agent ./cmd/runtime-agent && \
    go build -o /out/t3 ./test/testdata/faket3

FROM busybox:1.36
RUN addgroup -g 10001 agent && adduser -D -u 10001 -G agent -h /home/agent agent \
 && addgroup -g 10002 og-runtime && adduser -D -H -u 10002 -G og-runtime -h /nonexistent og-runtime \
 && chmod 0700 /home/agent && mkdir -p /workspace && chown agent:agent /workspace
COPY --from=build /out/og-init /out/runtime-agent /opt/opengent/runtime/
COPY --from=build /out/t3 /usr/local/bin/t3
ENTRYPOINT ["/opt/opengent/runtime/og-init"]
