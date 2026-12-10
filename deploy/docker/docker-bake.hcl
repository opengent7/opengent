# 一次构建全部平台组件镜像（共享一次构建上下文与公共阶段，并行构建与推送），CI 工作流 images 使用：
#   VERSION=<版本> COMMIT=<提交> NAMESPACE=<仓库命名空间> T3_ARTIFACT=<t3制品镜像> docker buildx bake -f deploy/docker/docker-bake.hcl --push
# 默认打包 make image-binaries 预先编译的 Go 可执行文件（GO_BINARIES=go-prebuilt）。

variable "NAMESPACE" { default = "opengent" }
variable "VERSION" { default = "dev" }
variable "COMMIT" { default = "none" }
variable "GO_BINARIES" { default = "go-prebuilt" }
variable "T3_ARTIFACT" { default = "no-t3-artifact" }
variable "PLATFORMS" { default = "linux/amd64,linux/arm64" }

group "default" {
  targets = ["server", "gateway", "node", "egress", "operator", "relay"]
}

target "component" {
  name       = c
  matrix     = { c = ["server", "gateway", "node", "egress", "operator", "relay"] }
  context    = "."
  dockerfile = "deploy/docker/Dockerfile"
  target     = c
  platforms  = split(",", PLATFORMS)
  args = {
    GO_BINARIES = GO_BINARIES
    T3_ARTIFACT = T3_ARTIFACT
    VERSION     = VERSION
    COMMIT      = COMMIT
  }
  tags = ["${NAMESPACE}/${c}:${VERSION}"]
  # 阿里云仓库不接受 BuildKit 的证明清单（application/vnd.oci.empty.v1+json）。
  attest = ["type=provenance,disabled=true", "type=sbom,disabled=true"]
}
