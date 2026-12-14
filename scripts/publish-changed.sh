#!/usr/bin/env bash
# 按改动范围执行增量构建与发布（不再每次全量编译/构建/推送全部 6 个平台镜像 + 3.6 GB Runtime + T3 制品）。
#
# 用法：
#   scripts/publish-changed.sh [选项]
#     --base REF              基线提交/引用（未指定时由 detect-publish-targets.sh 自动推导）
#     --head REF              目标提交/引用（默认 HEAD）
#     --merge-base            使用 git merge-base <base> <head> 作为对比起点
#     --targets LIST          目标覆盖：auto（默认，按 diff）| all | 逗号或空格分隔的目标列表（如 gateway 或 server,gateway,runtime）
#     --version VER           镜像版本标签（默认：若当前在 v* 标签上取标签名，否则取短提交号）
#     --namespace NS          镜像仓库命名空间（默认 registry.cn-hangzhou.aliyuncs.com/opengent）
#     --platforms LIST        目标架构列表（默认 linux/amd64,linux/arm64）
#     --push                  推送构建产物到镜像仓库（不传时仅本地构建验证，不推送）
#     --tag-latest            推送后仅更新本次实际构建的平台组件 :latest 标签（不触碰未改动组件）
#     --alias-from TAG        推送时为未改动的平台组件执行服务端清单别称（imagetools create TAG -> VERSION，<1s 零上传）；
#                             若远端缺少某组件的 TAG，自动回退到构建该组件以保证版本号集合完整
#     --skip-runtime          跳过 Runtime 多架构镜像构建/推送（即使检测到 runtime 改动）
#     --skip-t3               跳过 t3code 制品检查与发布
#     --update-bootstrap      推送 Runtime 时同步回填 Helm/Compose 引导摘要（需 --push）
#     --register              推送 Runtime 后经 ogctl 自动登记（需 --push）
#     --no-auto-verify        透传给 build-runtime-multiarch.sh --no-auto-verify（需 --register）
#     --token-file FILE       透传给 build-runtime-multiarch.sh --token-file（需 --register）
#     --builder NAME          指定 buildx builder（透传给 build-runtime-multiarch.sh）
#     --charts                若 charts 受影响且 VERSION 为 v*，打包 Helm Charts 到 .build/charts
#     --allow-dirty           允许在脏工作区执行（默认 --push 拒绝未提交改动）
#     --dry-run               仅打印增量发布计划与将执行的命令，不执行构建或推送
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd -P)
cd "$ROOT"
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh

BASE_REF=""
HEAD_REF="HEAD"
USE_MERGE_BASE=0
TARGETS="auto"
VERSION_ARG="${VERSION:-}"
NAMESPACE="${IMAGE_NAMESPACE:-registry.cn-hangzhou.aliyuncs.com/opengent}"
PLATFORMS="${IMAGE_PLATFORMS:-linux/amd64,linux/arm64}"
PUSH=0
TAG_LATEST=0
ALIAS_FROM=""
SKIP_RUNTIME=0
SKIP_T3=0
UPDATE_BOOTSTRAP=0
REGISTER=0
NO_AUTO_VERIFY=0
TOKEN_FILE=""
BUILDER="${RUNTIME_BUILDER:-}"
PACKAGE_CHARTS=0
ALLOW_DIRTY=0
DRY_RUN=0

while [ $# -gt 0 ]; do
  case "$1" in
    --base) BASE_REF=$2; shift 2 ;;
    --head) HEAD_REF=$2; shift 2 ;;
    --merge-base) USE_MERGE_BASE=1; shift ;;
    --targets) TARGETS=$2; shift 2 ;;
    --version) VERSION_ARG=$2; shift 2 ;;
    --namespace) NAMESPACE=$2; shift 2 ;;
    --platforms) PLATFORMS=$2; shift 2 ;;
    --push) PUSH=1; shift ;;
    --tag-latest) TAG_LATEST=1; shift ;;
    --alias-from) ALIAS_FROM=$2; shift 2 ;;
    --skip-runtime) SKIP_RUNTIME=1; shift ;;
    --skip-t3) SKIP_T3=1; shift ;;
    --update-bootstrap) UPDATE_BOOTSTRAP=1; shift ;;
    --register) REGISTER=1; shift ;;
    --no-auto-verify) NO_AUTO_VERIFY=1; shift ;;
    --token-file) TOKEN_FILE=$2; shift 2 ;;
    --builder) BUILDER=$2; shift 2 ;;
    --charts) PACKAGE_CHARTS=1; shift ;;
    --allow-dirty) ALLOW_DIRTY=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,26p' "$0"; exit 0 ;;
    *) echo "publish-changed: unknown option: $1" >&2; exit 2 ;;
  esac
done

if [ "$TAG_LATEST" -eq 1 ] && [ "$PUSH" -ne 1 ]; then
  echo "publish-changed: --tag-latest requires --push" >&2; exit 2
fi
if [ -n "$ALIAS_FROM" ] && [ "$PUSH" -ne 1 ]; then
  echo "publish-changed: --alias-from requires --push" >&2; exit 2
fi
if [ "$UPDATE_BOOTSTRAP" -eq 1 ] && [ "$PUSH" -ne 1 ]; then
  echo "publish-changed: --update-bootstrap requires --push" >&2; exit 2
fi
if [ "$REGISTER" -eq 1 ] && [ "$PUSH" -ne 1 ]; then
  echo "publish-changed: --register requires --push" >&2; exit 2
fi

if [ "$PUSH" -eq 1 ] && [ "$ALLOW_DIRTY" -ne 1 ] && [ "$DRY_RUN" -ne 1 ]; then
  dirty=$(git status --porcelain --ignore-submodules=none)
  if [ -n "$dirty" ]; then
    echo "publish-changed: refusing to push from dirty working tree (commit/stash first, or pass --allow-dirty):" >&2
    printf '%s\n' "$dirty" >&2
    exit 1
  fi
fi

# 推导默认版本号（标签优先，否则短提交号）
if [ -z "$VERSION_ARG" ]; then
  exact_tag=$(git tag --points-at "$HEAD_REF" --list 'v*' --sort=-v:refname 2>/dev/null | head -n 1 || true)
  if [ -n "$exact_tag" ]; then
    VERSION_ARG=$exact_tag
  else
    VERSION_ARG=$(git rev-parse --short=7 "$HEAD_REF")
  fi
fi
COMMIT_SHA=$(git rev-parse "$HEAD_REF^{commit}")
WORKTREE_HEAD_SHA=$(git rev-parse "HEAD^{commit}")
if [ "$DRY_RUN" -ne 1 ] && [ "$COMMIT_SHA" != "$WORKTREE_HEAD_SHA" ]; then
  echo "publish-changed: refusing to build/publish with --head '$HEAD_REF' (${COMMIT_SHA:0:10}) != checked-out HEAD (${WORKTREE_HEAD_SHA:0:10}); checkout that commit first or pass --dry-run for planning" >&2
  exit 2
fi

if [ -n "$BASE_REF" ] && [ "$TARGETS" = "auto" ]; then
  if base_sha=$(git rev-parse --verify --quiet "$BASE_REF^{commit}" 2>/dev/null) && [ "$base_sha" = "$COMMIT_SHA" ]; then
    echo "publish-changed: WARNING: --base '$BASE_REF' resolves to the same commit as --head '$HEAD_REF' (${COMMIT_SHA:0:10}); diff will be empty (0 changed files). If you already merged/synced main, pass the last published commit SHA or previous v* tag as --base." >&2
  fi
fi

if [ -n "$ALIAS_FROM" ]; then
  case "$VERSION_ARG" in
    v[0-9]*)
      echo "publish-changed: WARNING: --alias-from '$ALIAS_FROM' on formal release tag '$VERSION_ARG' reuses prior component binaries whose embedded --version still reports '$ALIAS_FROM'. Omit --alias-from and pass --targets all for strict binary version parity." >&2
      ;;
  esac
fi

detect_args=(--head "$HEAD_REF")
[ -z "$BASE_REF" ] || detect_args+=(--base "$BASE_REF")
[ "$USE_MERGE_BASE" -eq 1 ] && detect_args+=(--merge-base)
auto_detect_args=("${detect_args[@]}")
[ "$TARGETS" != "auto" ] && detect_args+=(--targets "$TARGETS")

# 先打印人类可读的增量发布计划
./scripts/detect-publish-targets.sh "${detect_args[@]}" --format text
# 再加载机器可读变量
plan_env=$(./scripts/detect-publish-targets.sh "${detect_args[@]}" --format env)
eval "$plan_env"

# 若显式传入 --targets 子集，核对实际 diff 受影响目标并警告遗漏组件（防单二进制漏发，如只发 server 漏掉 gateway）。
if [ "$TARGETS" != "auto" ] && [ "$TARGETS" != "all" ]; then
  if auto_plan_json=$(./scripts/detect-publish-targets.sh "${auto_detect_args[@]}" --format json 2>/dev/null); then
    omitted_targets=$(python3 -c '
import json, sys
auto_p = json.loads(sys.argv[1])
chosen = set(sys.argv[2].split())
missing = [t for t in auto_p.get("platform_targets", []) if t not in chosen]
if auto_p.get("need_runtime") and sys.argv[3] != "1":
    missing.append("runtime")
print(" ".join(missing))
' "$auto_plan_json" "${PLATFORM_TARGETS:-}" "${NEED_RUNTIME:-0}" 2>/dev/null || true)
    if [ -n "$omitted_targets" ]; then
      echo "publish-changed: WARNING: explicit --targets '$TARGETS' omits diff-affected target(s): $omitted_targets (partial rollout risk)" >&2
    fi
  fi
fi

# 构造数组（兼容 macOS Bash 3.2 的 set -euo pipefail 与空数组）
build_targets=()
if [ -n "${PLATFORM_TARGETS:-}" ]; then
  read -r -a build_targets <<< "$PLATFORM_TARGETS"
fi
alias_candidates=()
if [ -n "${ALIAS_TARGETS:-}" ]; then
  read -r -a alias_candidates <<< "$ALIAS_TARGETS"
fi
need_t3=${NEED_T3_ARTIFACT:-0}
need_runtime=${NEED_RUNTIME:-0}
need_charts=${NEED_CHARTS:-0}

if [ "$SKIP_RUNTIME" -eq 1 ] && [ "$need_runtime" -eq 1 ]; then
  echo "==> publish-changed: [skip] runtime (--skip-runtime)"
  need_runtime=0
fi
if [ "$SKIP_T3" -eq 1 ] && [ "$need_t3" -eq 1 ]; then
  echo "==> publish-changed: [skip] t3-artifact (--skip-t3)"
  need_t3=0
fi

# 检查是否需要为未改动平台组件执行服务端清单别称（仅在传入 --alias-from 时）
alias_targets=()
if [ "$PUSH" -eq 1 ] && [ -n "$ALIAS_FROM" ] && [ "${#alias_candidates[@]}" -gt 0 ]; then
  # 仅当至少有一个平台组件构建，或显式按 v* 标签发布时，才为未改动组件打同版本别称；
  # 否则（0 平台组件改动且非 v* 标签）完全跳过，不做无意义的空别称。
  should_alias=0
  if [ "${#build_targets[@]}" -gt 0 ]; then
    should_alias=1
  else
    case "$VERSION_ARG" in
      v[0-9]*) should_alias=1 ;;
    esac
  fi

  if [ "$should_alias" -eq 1 ]; then
    if [ "$ALIAS_FROM" = "$VERSION_ARG" ]; then
      echo "==> publish-changed: [skip] alias-from ($ALIAS_FROM) equals target version ($VERSION_ARG)"
    else
      for c in "${alias_candidates[@]}"; do
        src_img="${NAMESPACE}/${c}:${ALIAS_FROM}"
        if [ "$DRY_RUN" -eq 1 ]; then
          alias_targets+=("$c")
        elif docker buildx imagetools inspect "$src_img" >/dev/null 2>&1 || docker manifest inspect "$src_img" >/dev/null 2>&1; then
          alias_targets+=("$c")
        else
          echo "==> publish-changed: $src_img missing in registry; promoting $c to build list"
          build_targets+=("$c")
        fi
      done
    fi
  fi
fi

# 保障 node 构建（无论 auto 还是显式 --targets node）不引用缺失的同版本 egress 标签（无 --alias-from 补齐时自动将 egress 加入构建清单）。
has_node=0
has_egress=0
for t in "${build_targets[@]+"${build_targets[@]}"}"; do
  [ "$t" = "node" ] && has_node=1
  [ "$t" = "egress" ] && has_egress=1
done
for t in "${alias_targets[@]+"${alias_targets[@]}"}"; do
  [ "$t" = "egress" ] && has_egress=1
done
if [ "$has_node" -eq 1 ] && [ "$has_egress" -eq 0 ]; then
  egress_img="${NAMESPACE}/egress:${VERSION_ARG}"
  egress_ready=0
  if [ "$DRY_RUN" -ne 1 ]; then
    if [ "$PUSH" -eq 1 ]; then
      if docker buildx imagetools inspect "$egress_img" >/dev/null 2>&1 || docker manifest inspect "$egress_img" >/dev/null 2>&1; then
        egress_ready=1
      fi
    else
      if docker image inspect "$egress_img" >/dev/null 2>&1; then
        egress_ready=1
      fi
    fi
  fi
  if [ "$egress_ready" -eq 0 ]; then
    echo "==> publish-changed: node requires matching $egress_img; promoting egress to build list"
    build_targets+=("egress")
  fi
fi

# 检查是否需要 gateway 的 T3 制品镜像
need_gateway=0
for t in "${build_targets[@]+"${build_targets[@]}"}"; do
  case "$t" in
    gateway|gateway-plugins) need_gateway=1 ;;
  esac
done

run_charts=0
if [ "$PACKAGE_CHARTS" -eq 1 ] && [ "$need_charts" -eq 1 ]; then
  case "$VERSION_ARG" in
    v[0-9]*) run_charts=1 ;;
    *) echo "==> publish-changed: [skip] charts (VERSION=$VERSION_ARG is not a v* release tag)" ;;
  esac
fi

if [ "$need_t3" -eq 0 ] && [ "${#build_targets[@]}" -eq 0 ] && [ "${#alias_targets[@]}" -eq 0 ] && [ "$need_runtime" -eq 0 ] && [ "$run_charts" -eq 0 ]; then
  echo "==> publish-changed: nothing to build or publish (0 builds, 0 pushes)"
  exit 0
fi

# 1. T3 制品按需检查 / 构建 / 发布（仅当 t3-artifact 受影响，或 gateway/runtime 需要但远端缺失时）
t3_repo="${T3_ARTIFACT_REPO:-${NAMESPACE}/t3code}"
export T3_ARTIFACT_REPO="$t3_repo"
t3_rev=""
t3_artifact="no-t3-artifact"
if [ "$need_t3" -eq 1 ] || [ "$need_gateway" -eq 1 ] || [ "$need_runtime" -eq 1 ]; then
  t3_rev=$(git ls-tree "$HEAD_REF" t3code | awk '{print substr($3, 1, 10)}')
  [ -n "$t3_rev" ] || { echo "publish-changed: cannot resolve t3code gitlink at $HEAD_REF" >&2; exit 1; }
  t3_image="${t3_repo}:${t3_rev}"

  if [ "$need_gateway" -eq 1 ]; then
    t3_artifact="${T3_ARTIFACT:-$t3_image}"
  fi

  t3_recipe_strict=0
  if [ "$need_t3" -eq 1 ]; then
    t3_recipe_strict=1
  elif [ -n "$BASE_REF" ]; then
    diff_base="$BASE_REF"
    if [ "$USE_MERGE_BASE" -eq 1 ]; then
      diff_base=$(git merge-base "$BASE_REF" "$HEAD_REF" 2>/dev/null || printf '%s' "$BASE_REF")
    fi
    if ! git rev-parse --verify --quiet "$diff_base^{commit}" >/dev/null 2>&1; then
      # 无法解析基线提交时 fail-closed，要求严格匹配配方标签。
      t3_recipe_strict=1
    elif ! git diff --quiet "$diff_base" "$HEAD_REF" -- runtime/t3/build.Dockerfile 2>/dev/null; then
      t3_recipe_strict=1
    fi
  else
    # 无 --base 基线可证明 runtime/t3/build.Dockerfile 未变更时按 fail-closed 要求严格匹配配方标签。
    t3_recipe_strict=1
  fi

  if [ "$SKIP_T3" -ne 1 ]; then
    recipe_sha=$(t3_recipe_sha)
    t3_exists=0
    t3_overwrite="${T3_PUBLISH_OVERWRITE:-}"
    if [ "$t3_overwrite" != "1" ]; then
      if remote_recipe=$(t3_remote_artifact_recipe "$t3_image"); then
        if [ -z "$recipe_sha" ]; then
          t3_exists=1
        elif [ -n "$remote_recipe" ] && [ "$remote_recipe" != "$recipe_sha" ]; then
          echo "==> publish-changed: $t3_image recipe $remote_recipe differs from current $recipe_sha; rebuilding"
          t3_overwrite="1"
        elif [ "$t3_recipe_strict" -eq 1 ] && [ "$remote_recipe" != "$recipe_sha" ]; then
          echo "==> publish-changed: $t3_image lacks matching recipe $recipe_sha; rebuilding"
          t3_overwrite="1"
        else
          t3_exists=1
        fi
      fi
    fi

    if [ "$t3_exists" -eq 1 ]; then
      echo "==> publish-changed: [skip] $t3_image already exists in registry"
    elif [ "$need_t3" -eq 1 ] || [ "$need_gateway" -eq 1 ] || [ "$need_runtime" -eq 1 ]; then
      if [ "$DRY_RUN" -eq 1 ]; then
        echo "==> publish-changed: [dry-run] T3_ARTIFACT_REPO=$t3_repo ./scripts/build-t3-runtime.sh all"
        [ "$PUSH" -eq 1 ] && echo "==> publish-changed: [dry-run] T3_PUBLISH_OVERWRITE=${t3_overwrite:-0} T3_ARTIFACT_REPO=$t3_repo ./scripts/publish-t3-runtime.sh"
      else
        echo "==> publish-changed: building missing/stale t3code artifact $t3_image..."
        T3_ARTIFACT_REPO="$t3_repo" ./scripts/build-t3-runtime.sh all
        if [ "$PUSH" -eq 1 ]; then
          T3_PUBLISH_OVERWRITE="${t3_overwrite:-0}" T3_ARTIFACT_REPO="$t3_repo" ./scripts/publish-t3-runtime.sh
        fi
      fi
    fi
  fi
fi

# 2. 增量编译并构建/推送受影响的平台组件镜像
if [ "${#build_targets[@]}" -gt 0 ]; then
  archs_csv=${PLATFORMS//linux\//}
  read -r -a arch_list <<< "${archs_csv//,/ }"
  if [ "${#build_targets[@]}" -gt 0 ]; then
    targets_joined="${build_targets[*]}"
  else
    targets_joined=""
  fi
  bake_cmd=(docker buildx bake -f deploy/docker/docker-bake.hcl)
  [ -z "$BUILDER" ] || bake_cmd+=(--builder "$BUILDER")
  if [ -n "${PLATFORM_BAKE_ARGS:-}" ]; then
    # shellcheck disable=SC2206 # PLATFORM_BAKE_ARGS 允许传入多个 bake 参数（如 CI GHA 缓存）
    bake_cmd+=(${PLATFORM_BAKE_ARGS})
  fi
  [ "$PUSH" -eq 1 ] && bake_cmd+=(--push)
  bake_cmd+=("${build_targets[@]}")

  if [ "$DRY_RUN" -eq 1 ]; then
    echo "==> publish-changed: [dry-run] VERSION=$VERSION_ARG COMMIT=$COMMIT_SHA ./scripts/build-image-binaries.sh --targets \"$targets_joined\" ${arch_list[*]}"
    echo "==> publish-changed: [dry-run] VERSION=$VERSION_ARG COMMIT=$COMMIT_SHA NAMESPACE=$NAMESPACE PLATFORMS=$PLATFORMS T3_ARTIFACT=$t3_artifact ${bake_cmd[*]}"
  else
    echo "==> publish-changed: compiling Go binaries for changed targets: $targets_joined (${arch_list[*]})"
    VERSION="$VERSION_ARG" COMMIT="$COMMIT_SHA" ./scripts/build-image-binaries.sh --targets "$targets_joined" "${arch_list[@]}"
    echo "==> publish-changed: baking platform targets: $targets_joined (version=$VERSION_ARG, push=$PUSH)"
    VERSION="$VERSION_ARG" COMMIT="$COMMIT_SHA" NAMESPACE="$NAMESPACE" PLATFORMS="$PLATFORMS" T3_ARTIFACT="$t3_artifact" \
      "${bake_cmd[@]}"
  fi

  if [ "$PUSH" -eq 1 ] && [ "$TAG_LATEST" -eq 1 ]; then
    for c in "${build_targets[@]}"; do
      if [ "$DRY_RUN" -eq 1 ]; then
        echo "==> publish-changed: [dry-run] docker buildx imagetools create -t ${NAMESPACE}/${c}:latest ${NAMESPACE}/${c}:${VERSION_ARG}"
      else
        echo "==> publish-changed: tagging ${NAMESPACE}/${c}:latest -> ${VERSION_ARG}"
        docker buildx imagetools create -t "${NAMESPACE}/${c}:latest" "${NAMESPACE}/${c}:${VERSION_ARG}"
      fi
    done
  fi
fi

# 3. 服务端清单别称（零构建零上传）补齐未改动组件的同版本号标签
if [ "${#alias_targets[@]}" -gt 0 ]; then
  for c in "${alias_targets[@]}"; do
    src_img="${NAMESPACE}/${c}:${ALIAS_FROM}"
    dst_img="${NAMESPACE}/${c}:${VERSION_ARG}"
    if [ "$DRY_RUN" -eq 1 ]; then
      echo "==> publish-changed: [dry-run] docker buildx imagetools create -t $dst_img $src_img"
    else
      echo "==> publish-changed: aliasing unchanged component $c ($ALIAS_FROM -> $VERSION_ARG)"
      docker buildx imagetools create -t "$dst_img" "$src_img"
    fi
  done
fi

# 4. 实例 Runtime 多架构镜像（仅当 runtime / t3code / og-init / runtime-agent 受影响时）
if [ "$need_runtime" -eq 1 ]; then
  archs_csv=${PLATFORMS//linux\//}
  read -r -a arch_list <<< "${archs_csv//,/ }"
  rt_cmd=(./scripts/build-runtime-multiarch.sh
    --image "${NAMESPACE}/runtime:${VERSION_ARG}"
    --runtime-version "$VERSION_ARG"
    --platforms "$PLATFORMS")
  [ -z "$BUILDER" ] || rt_cmd+=(--builder "$BUILDER")
  [ "$PUSH" -eq 1 ] && rt_cmd+=(--push)
  [ "$UPDATE_BOOTSTRAP" -eq 1 ] && rt_cmd+=(--update-bootstrap)
  [ "$REGISTER" -eq 1 ] && rt_cmd+=(--register)
  [ "$NO_AUTO_VERIFY" -eq 1 ] && rt_cmd+=(--no-auto-verify)
  [ -z "$TOKEN_FILE" ] || rt_cmd+=(--token-file "$TOKEN_FILE")

  if [ "$DRY_RUN" -eq 1 ]; then
    echo "==> publish-changed: [dry-run] T3_ARTIFACT_REPO=$t3_repo ./scripts/fetch-t3-runtime.sh"
    echo "==> publish-changed: [dry-run] compile og-init & runtime-agent (${arch_list[*]})"
    echo "==> publish-changed: [dry-run] ${rt_cmd[*]}"
  else
    echo "==> publish-changed: ensuring verified local t3-archive..."
    T3_REQUIRE_RECIPE_MATCH="${t3_recipe_strict:-0}" T3_ARTIFACT_REPO="$t3_repo" ./scripts/fetch-t3-runtime.sh
    echo "==> publish-changed: compiling og-init and runtime-agent (${arch_list[*]})"
    ldflags="-s -w -X github.com/opengent7/opengent/server/internal/version.Version=${VERSION_ARG} -X github.com/opengent7/opengent/server/internal/version.Commit=${COMMIT_SHA}"
    for a in "${arch_list[@]}"; do
      mkdir -p "runtime/.build/linux-$a"
      (cd server && CGO_ENABLED=0 GOOS=linux GOARCH="$a" go build -trimpath -ldflags "$ldflags" -o "../runtime/.build/linux-$a/" ./cmd/og-init ./cmd/runtime-agent)
    done
    echo "==> publish-changed: building multi-arch runtime image (${NAMESPACE}/runtime:${VERSION_ARG}, push=$PUSH)"
    "${rt_cmd[@]}"
  fi
fi

# 5. Helm Charts（可选，仅在 --charts 且 v* 标签时）
if [ "$run_charts" -eq 1 ]; then
  if [ "$DRY_RUN" -eq 1 ]; then
    echo "==> publish-changed: [dry-run] ./scripts/package-charts.sh $VERSION_ARG .build/charts"
  else
    echo "==> publish-changed: packaging Helm charts for $VERSION_ARG"
    ./scripts/package-charts.sh "$VERSION_ARG" .build/charts
  fi
fi

built_summary="none"
[ "${#build_targets[@]}" -gt 0 ] && built_summary="${build_targets[*]}"
aliased_summary="none"
[ "${#alias_targets[@]}" -gt 0 ] && aliased_summary="${alias_targets[*]}"
echo "==> publish-changed: done (version=$VERSION_ARG, built=[$built_summary], aliased=[$aliased_summary], runtime=$need_runtime, charts=$run_charts)"
