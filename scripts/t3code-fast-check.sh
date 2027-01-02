#!/usr/bin/env bash
# t3code 子模块快速差分内循环预检（秒级校验变更文件格式、lint 与同目录单测，避免反复空跑 9,500+ 文件全量 pnpm check）。
# 退出码语义：
#   0 = 实际执行并通过检查
#   1 = 确定性格式 / lint / 单测失败
#   2 = BLOCKED（Node/vp 工具链缺失、基线引用不可达或 Git 发现失败）
#   3 = NOT_RUN（无 t3code 内部可检变更，或变更文件数超过单次快速上限 50 需延后至审后收口 vp run check:changed [base-ref] --compact）
#
# 用法：
#   scripts/t3code-fast-check.sh [选项] [t3code-relative-file...]
#     --t3-dir DIR           t3code 目录路径（默认 <repo>/t3code）
#     --base REF             t3code 内对比基线提交/引用（合并已提交 + 暂存 + 工作区 + 未跟踪改动）
#     --max-files N          快速单次检查文件数上限（默认 50；超出且无法收敛至合并后/工作区增量时返回退出码 3 NOT_RUN）
#     --scope MODE           变更收敛范围：auto（默认，超上限时依次收敛至 post-merge 或 worktree 增量）| full | post-merge | worktree
#     --fix, --format        先用已校准 Node/vp 原地格式化变更文件（vp fmt --write），再跑 lint 与单测
#     --browser              将变更及同目录 *.browser.test.ts(x) 一并纳入单次 vp test run（默认仅跑无头单测）
#     --no-react-compiler    跳过 apps/{web,mobile}/src 变更文件的单文件 React Compiler 快速检查
#     --no-i18n-check        跳过 i18n / packages/opengent-i18n 变更时的单次校准 Node i18n-check.ts 校验
#     --dry-run              当存在待检源文件时校验 Node/vp 工具链并输出待执行命令，不实际运行 vp
#   资源护栏环境变量（防止多 Agent 并发下 V8 OOM 与双 Vitest 线程池过度抢占 CPU/RAM）：
#     T3_FAST_CHECK_NODE_HEAP_MB  未显式设置 --max-old-space-size 时的默认 Node 堆上限 MB（默认 4096；设 0 禁用）
#     T3_FAST_CHECK_MAX_WORKERS   传给 vp test run 的 --maxWorkers 上限（默认并发按 CPU 核数自适应 1..4，串行 2..6；设 0 禁用）
#     T3_FAST_CHECK_JOBS          只读步骤并发槽位上限（默认 2；T3_FAST_CHECK_SERIAL=1 时强制为 1）
set -euo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_NAMESPACE GIT_CEILING_DIRECTORIES

EXIT_PASS=0
EXIT_FAIL=1
EXIT_BLOCKED=2
EXIT_NOT_RUN=3

PWD_PHYS_VAL=""
pwd_physical() {
  local raw=""
  PWD_PHYS_VAL=""
  raw=$(cd -P "$1" 2>/dev/null && pwd -P && printf 'X') || return 1
  raw=${raw%X}
  PWD_PHYS_VAL=${raw%$'\n'}
  [ -n "$PWD_PHYS_VAL" ] || return 1
  return 0
}

READLINK_VAL=""
readlink_exact() {
  local raw=""
  READLINK_VAL=""
  raw=$(readlink -n "$1" 2>/dev/null && printf 'X') || return 1
  READLINK_VAL=${raw%X}
  [ -n "$READLINK_VAL" ] || return 1
  return 0
}

if ! pwd_physical "$(dirname "$0")/.."; then
  echo "t3code-fast-check: failed to canonicalize repository root" >&2
  exit "$EXIT_BLOCKED"
fi
ROOT="$PWD_PHYS_VAL"
T3_DIR="$ROOT/t3code"
BASE_REF=""
MAX_FILES=50
SCOPE_MODE="auto"
SCOPE_EXPLICIT=0
DRY_RUN=0
FIX_MODE=0
INCLUDE_BROWSER_TESTS=0
RUN_REACT_COMPILER=1
RUN_I18N_CHECK=1
EXPLICIT_FILES=()

while [ $# -gt 0 ]; do
  case "$1" in
    --t3-dir)
      [ $# -ge 2 ] || { echo "t3code-fast-check: --t3-dir requires a value" >&2; exit "$EXIT_BLOCKED"; }
      T3_DIR=$2
      shift 2
      ;;
    --base)
      [ $# -ge 2 ] || { echo "t3code-fast-check: --base requires a value" >&2; exit "$EXIT_BLOCKED"; }
      case "$2" in
        -*) echo "t3code-fast-check: --base value must not start with '-'" >&2; exit "$EXIT_BLOCKED" ;;
      esac
      BASE_REF=$2
      shift 2
      ;;
    --max-files)
      [ $# -ge 2 ] || { echo "t3code-fast-check: --max-files requires a value" >&2; exit "$EXIT_BLOCKED"; }
      case "$2" in
        ''|*[!0-9]*|0) echo "t3code-fast-check: --max-files must be a positive integer" >&2; exit "$EXIT_BLOCKED" ;;
      esac
      MAX_FILES=$2
      shift 2
      ;;
    --scope)
      [ $# -ge 2 ] || { echo "t3code-fast-check: --scope requires a value (auto|full|post-merge|worktree)" >&2; exit "$EXIT_BLOCKED"; }
      case "$2" in
        auto|full|post-merge|worktree)
          SCOPE_MODE=$2
          SCOPE_EXPLICIT=1
          ;;
        *)
          echo "t3code-fast-check: invalid --scope '$2' (expected auto|full|post-merge|worktree)" >&2
          exit "$EXIT_BLOCKED"
          ;;
      esac
      shift 2
      ;;
    --fix|--format)
      FIX_MODE=1
      shift
      ;;
    --browser|--with-browser-tests)
      INCLUDE_BROWSER_TESTS=1
      shift
      ;;
    --no-react-compiler)
      RUN_REACT_COMPILER=0
      shift
      ;;
    --no-i18n-check)
      RUN_I18N_CHECK=0
      shift
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      sed -n '2,20p' "$0"
      exit "$EXIT_PASS"
      ;;
    --)
      shift
      while [ $# -gt 0 ]; do
        EXPLICIT_FILES+=("$1")
        shift
      done
      ;;
    -*)
      echo "t3code-fast-check: unknown option: $1" >&2
      exit "$EXIT_BLOCKED"
      ;;
    *)
      EXPLICIT_FILES+=("$1")
      shift
      ;;
  esac
done

if [ ! -d "$T3_DIR" ]; then
  echo "t3code-fast-check: directory '$T3_DIR' not found" >&2
  exit "$EXIT_BLOCKED"
fi
if ! pwd_physical "$T3_DIR"; then
  echo "t3code-fast-check: failed to canonicalize directory '$T3_DIR'" >&2
  exit "$EXIT_BLOCKED"
fi
T3_DIR="$PWD_PHYS_VAL"

RUN_TMPDIR=""
STEP_PIDS=()
remove_step_pid() {
  local target=$1 pid next=()
  for pid in ${STEP_PIDS[@]+"${STEP_PIDS[@]}"}; do
    if [ "$pid" != "$target" ]; then
      next+=("$pid")
    fi
  done
  STEP_PIDS=(${next[@]+"${next[@]}"})
}
terminate_single_group() {
  local pid=$1 tries=0
  kill -TERM -- -"$pid" 2>/dev/null || true
  while [ "$tries" -lt 10 ]; do
    if ! kill -0 -- -"$pid" 2>/dev/null; then
      break
    fi
    sleep 0.05
    tries=$((tries + 1))
  done
  kill -KILL -- -"$pid" 2>/dev/null || true
}
terminate_step_groups() {
  local pid tries any_alive
  if [ "${#STEP_PIDS[@]}" -eq 0 ]; then
    return 0
  fi
  for pid in "${STEP_PIDS[@]}"; do
    kill -TERM -- -"$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
  done
  tries=0
  while [ "$tries" -lt 10 ]; do
    any_alive=0
    for pid in "${STEP_PIDS[@]}"; do
      if kill -0 -- -"$pid" 2>/dev/null || kill -0 "$pid" 2>/dev/null; then
        any_alive=1
        break
      fi
    done
    [ "$any_alive" -eq 0 ] && break
    sleep 0.05
    tries=$((tries + 1))
  done
  for pid in "${STEP_PIDS[@]}"; do
    kill -KILL -- -"$pid" 2>/dev/null || kill -KILL "$pid" 2>/dev/null || true
  done
  for pid in "${STEP_PIDS[@]}"; do
    wait "$pid" 2>/dev/null || true
  done
  STEP_PIDS=()
}
cleanup_run_tmpdir() {
  terminate_step_groups
  if [ -n "${RUN_TMPDIR:-}" ] && [ -d "$RUN_TMPDIR" ]; then
    rm -rf "$RUN_TMPDIR"
  fi
}
on_interrupt_signal() {
  local sig=$1 code=$2
  cleanup_run_tmpdir
  trap - "$sig" EXIT
  kill -s "$sig" "$$" 2>/dev/null || exit "$code"
  exit "$code"
}
trap 'cleanup_run_tmpdir' EXIT
trap 'on_interrupt_signal INT 130' INT
trap 'on_interrupt_signal TERM 143' TERM
trap 'on_interrupt_signal HUP 129' HUP
RUN_TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/og-t3-fast.XXXXXXXX")
chmod 700 "$RUN_TMPDIR"

node_major_of() {
  local bin=$1
  [ -x "$bin" ] || return 1
  "$bin" -p 'process.versions.node.split(".")[0]' 2>/dev/null || return 1
}

collect_node_candidate_bins() {
  local pattern=$1 mise_root d nvm_root
  mise_root="${MISE_DATA_DIR:-${HOME:-}/.local/share/mise}"
  if [ -n "$mise_root" ] && [ -d "$mise_root/installs/node" ]; then
    while IFS= read -r d; do
      if [ -n "$d" ]; then
        printf '%s\n' "$d/bin"
      fi
    done < <(find "$mise_root/installs/node" -maxdepth 1 \( -type d -o -type l \) -name "$pattern" 2>/dev/null | sort -r)
  fi
  for nvm_root in "${NVM_DIR:-}" "${HOME:-}/.nvm" "${HOME:-}/devel/soft/nvm"; do
    if [ -n "$nvm_root" ] && [ -d "$nvm_root/versions/node" ]; then
      while IFS= read -r d; do
        if [ -n "$d" ]; then
          printf '%s\n' "$d/bin"
        fi
      done < <(find "$nvm_root/versions/node" -maxdepth 1 -type d -name "v${pattern}" 2>/dev/null | sort -r)
    fi
  done
  return 0
}

ensure_modern_node() {
  local cur_node cur_major cand cand_major
  cur_node=$(command -v node 2>/dev/null || true)
  cur_major=0
  if [ -n "$cur_node" ]; then
    cur_major=$(node_major_of "$cur_node" || echo 0)
  fi
  if [ "$cur_major" -ge 26 ]; then
    return 0
  fi

  local tier26=()
  if [ -n "${T3_NODE26_BIN:-}" ]; then
    tier26+=("$T3_NODE26_BIN")
  fi
  while IFS= read -r d; do
    if [ -n "$d" ]; then
      tier26+=("$d")
    fi
  done < <(collect_node_candidate_bins '26*')

  for cand in "${tier26[@]+"${tier26[@]}"}"; do
    if [ -x "$cand/node" ]; then
      cand_major=$(node_major_of "$cand/node" || echo 0)
      if [ "$cand_major" -ge 26 ]; then
        export PATH="$cand:$PATH"
        return 0
      fi
    fi
  done

  if [ "$cur_major" -ge 24 ]; then
    return 0
  fi

  local tier24=()
  while IFS= read -r d; do
    if [ -n "$d" ]; then
      tier24+=("$d")
    fi
  done < <(collect_node_candidate_bins '25*'; collect_node_candidate_bins '24*')

  for cand in "${tier24[@]+"${tier24[@]}"}"; do
    if [ -x "$cand/node" ]; then
      cand_major=$(node_major_of "$cand/node" || echo 0)
      if [ "$cand_major" -ge 24 ]; then
        export PATH="$cand:$PATH"
        return 0
      fi
    fi
  done

  echo "t3code-fast-check: Node >= 24 (recommended 26) required for t3code checks, found '${cur_major}'" >&2
  return "$EXIT_BLOCKED"
}

verify_git_repo_toplevel() {
  local repo_dir=$1 label=$2 canon_dir="" top_raw="" toplevel=""
  if ! pwd_physical "$repo_dir"; then
    echo "t3code-fast-check: $label '$repo_dir' is inaccessible" >&2
    exit "$EXIT_BLOCKED"
  fi
  canon_dir="$PWD_PHYS_VAL"
  if ! git -C "$canon_dir" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    echo "t3code-fast-check: $label '$canon_dir' is not a valid git working tree" >&2
    exit "$EXIT_BLOCKED"
  fi
  if ! top_raw=$(git -C "$canon_dir" rev-parse --show-toplevel 2>/dev/null && printf 'X'); then
    echo "t3code-fast-check: failed to resolve git top-level for $label '$canon_dir'" >&2
    exit "$EXIT_BLOCKED"
  fi
  top_raw=${top_raw%X}
  toplevel=${top_raw%$'\n'}
  if [ -z "$toplevel" ] || ! pwd_physical "$toplevel"; then
    echo "t3code-fast-check: failed to canonicalize git top-level for $label '$canon_dir'" >&2
    exit "$EXIT_BLOCKED"
  fi
  toplevel="$PWD_PHYS_VAL"
  if [ "$toplevel" != "$canon_dir" ]; then
    echo "t3code-fast-check: $label '$canon_dir' is not an initialized git repository/submodule (resolved top-level '$toplevel'; run 'git submodule update --init t3code')" >&2
    exit "$EXIT_BLOCKED"
  fi
}

PROBE_HAS_HEAD=0
probe_git_head_state() {
  local repo_dir=$1 label=$2 rc=0 symref="" existing_ref="" canon_dir=""
  verify_git_repo_toplevel "$repo_dir" "$label"
  pwd_physical "$repo_dir" || exit "$EXIT_BLOCKED"
  canon_dir="$PWD_PHYS_VAL"
  if git -C "$canon_dir" rev-parse --verify --quiet "HEAD^{commit}" >/dev/null 2>&1; then
    PROBE_HAS_HEAD=1
    return 0
  else
    rc=$?
  fi
  if [ "$rc" -ne 1 ]; then
    echo "t3code-fast-check: failed to verify git HEAD commit in $label '$canon_dir' (exit $rc)" >&2
    exit "$EXIT_BLOCKED"
  fi
  if ! symref=$(git -C "$canon_dir" symbolic-ref -q HEAD 2>/dev/null) || [ -z "$symref" ]; then
    echo "t3code-fast-check: failed to resolve git HEAD in $label '$canon_dir'" >&2
    exit "$EXIT_BLOCKED"
  fi
  if ! existing_ref=$(git -C "$canon_dir" for-each-ref --format='%(refname)' -- "$symref" 2>/dev/null); then
    echo "t3code-fast-check: failed to verify unborn branch ref '$symref' in $label '$canon_dir'" >&2
    exit "$EXIT_BLOCKED"
  fi
  existing_ref=$(printf '%s' "$existing_ref" | tr -d '\r\n[:space:]')
  if [ -n "$existing_ref" ]; then
    echo "t3code-fast-check: git HEAD commit verification failed on populated branch '$symref' in $label '$canon_dir'" >&2
    exit "$EXIT_BLOCKED"
  fi
  PROBE_HAS_HEAD=0
  return 0
}

CHANGED_RAW=()
WORKTREE_RAW=()
POST_MERGE_RAW=()
ACTIVE_SCOPE_LABEL=""

is_ignored_t3_relpath() {
  case "$1" in
    node_modules/*|*/node_modules/*|dist/*|*/dist/*|dist-electron/*|*/dist-electron/*|.repos/*|.vite-plus/*|*/.vite-plus/*|packages/opengent-sdk/lib/*|*/routeTree.gen.ts|routeTree.gen.ts)
      return 0
      ;;
  esac
  return 1
}

is_i18n_relpath() {
  case "$1" in
    i18n/*|*/i18n/*|packages/opengent-i18n/*|scripts/i18n-check.ts)
      return 0
      ;;
  esac
  return 1
}

array_contains() {
  local needle=$1 item
  shift
  for item in "$@"; do
    if [[ "$item" == "$needle" ]]; then
      return 0
    fi
  done
  return 1
}

add_bucket_unique() {
  local bucket=$1 p=$2
  p=${p#./}
  if [ -z "$p" ] || is_ignored_t3_relpath "$p"; then
    return 0
  fi
  case "$bucket" in
    raw)
      array_contains "$p" ${CHANGED_RAW[@]+"${CHANGED_RAW[@]}"} || CHANGED_RAW+=("$p")
      ;;
    worktree)
      array_contains "$p" ${WORKTREE_RAW[@]+"${WORKTREE_RAW[@]}"} || WORKTREE_RAW+=("$p")
      ;;
    post_merge)
      array_contains "$p" ${POST_MERGE_RAW[@]+"${POST_MERGE_RAW[@]}"} || POST_MERGE_RAW+=("$p")
      ;;
  esac
}

collect_git_z_into() {
  local bucket=$1 tmp_z="$RUN_TMPDIR/gitz.out" entry
  shift
  if ! git -C "$T3_DIR" "$@" >"$tmp_z"; then
    rm -f "$tmp_z"
    echo "t3code-fast-check: git discovery command failed in '$T3_DIR': git $*" >&2
    exit "$EXIT_BLOCKED"
  fi
  while IFS= read -r -d '' entry; do
    if [ -n "$entry" ]; then
      add_bucket_unique "$bucket" "$entry"
    fi
  done <"$tmp_z"
  rm -f "$tmp_z"
  return 0
}

verify_git_repo_toplevel "$T3_DIR" "repository"

VERIFIED_BASE=""
VERIFIED_BASE_SHA=""
VERIFIED_MERGE_BASE=""
LATEST_MERGE=""
CLOSEOUT_T3_CMD=""
has_head=0

resolve_closeout_t3_cmd() {
  local base_sha="" mb_check=""
  if [ -z "$VERIFIED_BASE" ] && [ -n "$BASE_REF" ]; then
    if base_sha=$(git -C "$T3_DIR" rev-parse --verify --quiet "${BASE_REF}^{commit}" 2>/dev/null) && [ -n "$base_sha" ] &&
      mb_check=$(git -C "$T3_DIR" merge-base "$base_sha" HEAD 2>/dev/null) && [ -n "$mb_check" ]; then
      VERIFIED_BASE="$BASE_REF"
      VERIFIED_BASE_SHA="$base_sha"
      VERIFIED_MERGE_BASE="$mb_check"
    fi
  fi
  if [ -n "$VERIFIED_BASE" ]; then
    CLOSEOUT_T3_CMD="cd t3code && ./node_modules/.bin/vp run check:changed $VERIFIED_BASE --compact"
  else
    CLOSEOUT_T3_CMD="cd t3code && ./node_modules/.bin/vp run check:changed --compact"
  fi
}

anchor_crosses_parents() {
  local anchor=$1 cand=$2 parents_out="" parent="" p_rc=0 IFS=' '
  if ! parents_out=$(git -C "$T3_DIR" rev-list --parents -n 1 "$cand" 2>/dev/null); then
    echo "t3code-fast-check: failed to inspect parents of '$cand' in '$T3_DIR'" >&2
    exit "$EXIT_BLOCKED"
  fi
  parents_out=$(printf '%s' "$parents_out" | tr '\r\n\t' '   ')
  set -- $parents_out
  shift
  for parent in "$@"; do
    if [ "$parent" = "$anchor" ]; then
      return 0
    fi
    if git -C "$T3_DIR" merge-base --is-ancestor "$anchor" "$parent" >/dev/null 2>&1; then
      p_rc=0
    else
      p_rc=$?
    fi
    if [ "$p_rc" -gt 1 ]; then
      echo "t3code-fast-check: failed to verify parent ancestry between '$anchor' and '$parent' in '$T3_DIR'" >&2
      exit "$EXIT_BLOCKED"
    fi
    if [ "$p_rc" -ne 0 ]; then
      return 0
    fi
  done
  return 1
}

merge_incorporates_base() {
  local cand=$1 anc_rc=0
  [ -n "$VERIFIED_BASE_SHA" ] || return 1
  if git -C "$T3_DIR" merge-base --is-ancestor "$VERIFIED_BASE_SHA" "$cand" >/dev/null 2>&1; then
    anc_rc=0
  else
    anc_rc=$?
  fi
  if [ "$anc_rc" -gt 1 ]; then
    echo "t3code-fast-check: failed to verify merge ancestry between '$VERIFIED_BASE' and '$cand' in '$T3_DIR'" >&2
    exit "$EXIT_BLOCKED"
  fi
  if [ "$anc_rc" -eq 0 ]; then
    if anchor_crosses_parents "$VERIFIED_BASE_SHA" "$cand"; then
      return 0
    fi
    return 1
  fi
  if [ -z "$VERIFIED_MERGE_BASE" ] || [ "$VERIFIED_MERGE_BASE" = "$VERIFIED_BASE_SHA" ]; then
    return 1
  fi
  if git -C "$T3_DIR" merge-base --is-ancestor "$VERIFIED_MERGE_BASE" "$cand" >/dev/null 2>&1; then
    anc_rc=0
  else
    anc_rc=$?
  fi
  if [ "$anc_rc" -gt 1 ]; then
    echo "t3code-fast-check: failed to verify merge ancestry between '$VERIFIED_MERGE_BASE' and '$cand' in '$T3_DIR'" >&2
    exit "$EXIT_BLOCKED"
  fi
  if [ "$anc_rc" -ne 0 ]; then
    return 1
  fi
  anchor_crosses_parents "$VERIFIED_MERGE_BASE" "$cand"
}

resolve_latest_branch_merge() {
  local merges_file="$RUN_TMPDIR/merges.out" merge_cand="" wt_item
  LATEST_MERGE=""
  POST_MERGE_RAW=()
  if [ -z "$VERIFIED_BASE" ] || [ -z "$VERIFIED_BASE_SHA" ] || [ "$has_head" -ne 1 ]; then
    return 0
  fi
  if ! git -C "$T3_DIR" rev-list --first-parent --merges "${VERIFIED_BASE_SHA}..HEAD" >"$merges_file" 2>/dev/null; then
    rm -f "$merges_file"
    echo "t3code-fast-check: failed to inspect merge history '${VERIFIED_BASE}..HEAD' in '$T3_DIR'" >&2
    exit "$EXIT_BLOCKED"
  fi
  while IFS= read -r merge_cand; do
    merge_cand=$(printf '%s' "$merge_cand" | tr -d '\r\n[:space:]')
    [ -n "$merge_cand" ] || continue
    if merge_incorporates_base "$merge_cand"; then
      LATEST_MERGE="$merge_cand"
      break
    fi
  done <"$merges_file"
  rm -f "$merges_file"
  if [ -z "$LATEST_MERGE" ]; then
    return 0
  fi
  collect_git_z_into post_merge diff -z --no-renames --name-only --diff-filter=ACMRTD "${LATEST_MERGE}...HEAD" --
  for wt_item in ${WORKTREE_RAW[@]+"${WORKTREE_RAW[@]}"}; do
    add_bucket_unique post_merge "$wt_item"
  done
}

if [ "${#EXPLICIT_FILES[@]}" -gt 0 ]; then
  if [ "$SCOPE_EXPLICIT" -eq 1 ] && [ "$SCOPE_MODE" != "auto" ]; then
    echo "t3code-fast-check: --scope $SCOPE_MODE cannot be combined with explicit file paths" >&2
    exit "$EXIT_BLOCKED"
  fi
  for f in "${EXPLICIT_FILES[@]}"; do
    case "$f" in
      /*|..|../*|*/../*|*/..)
        echo "t3code-fast-check: explicit file path must be relative to t3code/ without '..' traversal" >&2
        exit "$EXIT_BLOCKED"
        ;;
    esac
    f=${f#./}
    f=${f#t3code/}
    f=${f#./}
    case "$f" in
      /*|..|../*|*/../*|*/..)
        echo "t3code-fast-check: explicit file path must be relative to t3code/ without '..' traversal" >&2
        exit "$EXIT_BLOCKED"
        ;;
    esac
    add_bucket_unique raw "$f"
  done
else
  probe_git_head_state "$T3_DIR" "repository"
  has_head=$PROBE_HAS_HEAD

  effective_base="$BASE_REF"
  if [ -z "$effective_base" ] && [ "$has_head" -eq 1 ] && [ "$T3_DIR" = "$ROOT/t3code" ]; then
    probe_git_head_state "$ROOT" "outer repository"
    if [ "$PROBE_HAS_HEAD" -eq 1 ]; then
      if ! outer_ls=$(git -C "$ROOT" ls-tree HEAD t3code); then
        echo "t3code-fast-check: failed to resolve outer HEAD gitlink for t3code in '$ROOT'" >&2
        exit "$EXIT_BLOCKED"
      fi
      outer_gitlink=$(printf '%s\n' "$outer_ls" | awk '{print $3}')
      if ! t3_head=$(git -C "$T3_DIR" rev-parse "HEAD^{commit}"); then
        echo "t3code-fast-check: failed to resolve inner HEAD commit in '$T3_DIR'" >&2
        exit "$EXIT_BLOCKED"
      fi
      if [ -n "$outer_gitlink" ] && [ "$outer_gitlink" != "$t3_head" ]; then
        effective_base="$outer_gitlink"
      fi
    fi
  fi

  if [ -n "$effective_base" ]; then
    if ! verified_base_sha=$(git -C "$T3_DIR" rev-parse --verify --quiet "${effective_base}^{commit}" 2>/dev/null) || [ -z "$verified_base_sha" ]; then
      echo "t3code-fast-check: base commit '$effective_base' is unavailable in '$T3_DIR'" >&2
      exit "$EXIT_BLOCKED"
    fi
    if [ "$has_head" -ne 1 ]; then
      echo "t3code-fast-check: cannot compare base '$effective_base' against unborn HEAD in '$T3_DIR'" >&2
      exit "$EXIT_BLOCKED"
    fi
    if ! merge_base_sha=$(git -C "$T3_DIR" merge-base "$verified_base_sha" HEAD 2>/dev/null) || [ -z "$merge_base_sha" ]; then
      echo "t3code-fast-check: cannot resolve merge-base between '$effective_base' and HEAD in '$T3_DIR' (shallow clone or unrelated history)" >&2
      exit "$EXIT_BLOCKED"
    fi
    VERIFIED_BASE="$effective_base"
    VERIFIED_BASE_SHA="$verified_base_sha"
    VERIFIED_MERGE_BASE="$merge_base_sha"
  fi

  if [ "$has_head" -eq 1 ]; then
    collect_git_z_into worktree diff -z --no-renames --name-only --diff-filter=ACMRTD HEAD --
  fi
  collect_git_z_into worktree diff -z --cached --no-renames --name-only --diff-filter=ACMRTD --
  collect_git_z_into worktree ls-files -z --others --exclude-standard

  case "$SCOPE_MODE" in
    worktree)
      CHANGED_RAW=(${WORKTREE_RAW[@]+"${WORKTREE_RAW[@]}"})
      ACTIVE_SCOPE_LABEL="worktree"
      ;;
    post-merge)
      if [ -z "$VERIFIED_BASE" ]; then
        echo "t3code-fast-check: --scope post-merge requires a diverged outer gitlink or explicit --base <ref>"
        exit "$EXIT_NOT_RUN"
      fi
      resolve_latest_branch_merge
      if [ -z "$LATEST_MERGE" ]; then
        echo "t3code-fast-check: no branch merge commit incorporating '${VERIFIED_BASE:0:10}' found in ${VERIFIED_BASE:0:10}..HEAD"
        exit "$EXIT_NOT_RUN"
      fi
      CHANGED_RAW=(${POST_MERGE_RAW[@]+"${POST_MERGE_RAW[@]}"})
      ACTIVE_SCOPE_LABEL="post-merge(${LATEST_MERGE:0:10})"
      ;;
    full|auto)
      if [ -n "$VERIFIED_BASE" ]; then
        collect_git_z_into raw diff -z --no-renames --name-only --diff-filter=ACMRTD "${VERIFIED_BASE}...HEAD" --
      fi
      for wt_item in ${WORKTREE_RAW[@]+"${WORKTREE_RAW[@]}"}; do
        add_bucket_unique raw "$wt_item"
      done
      if [ "$SCOPE_MODE" = "auto" ] && [ "${#CHANGED_RAW[@]}" -gt "$MAX_FILES" ]; then
        FULL_DELTA_COUNT="${#CHANGED_RAW[@]}"
        resolve_closeout_t3_cmd
        resolve_latest_branch_merge
        if [ -n "$LATEST_MERGE" ] && [ "${#POST_MERGE_RAW[@]}" -gt 0 ] && [ "${#POST_MERGE_RAW[@]}" -le "$MAX_FILES" ]; then
          CHANGED_RAW=("${POST_MERGE_RAW[@]}")
          ACTIVE_SCOPE_LABEL="post-merge(${LATEST_MERGE:0:10},${#CHANGED_RAW[@]}/${FULL_DELTA_COUNT})"
          echo "t3code-fast-check: ${FULL_DELTA_COUNT} changed files exceed fast single-shot cap ($MAX_FILES); narrowing inner-loop check to ${#CHANGED_RAW[@]} post-merge file(s) since ${LATEST_MERGE:0:10} (full delta deferred to post-review closeout '$CLOSEOUT_T3_CMD')"
        elif [ "${#WORKTREE_RAW[@]}" -gt 0 ] && [ "${#WORKTREE_RAW[@]}" -le "$MAX_FILES" ]; then
          CHANGED_RAW=("${WORKTREE_RAW[@]}")
          ACTIVE_SCOPE_LABEL="worktree(${#CHANGED_RAW[@]}/${FULL_DELTA_COUNT})"
          echo "t3code-fast-check: ${FULL_DELTA_COUNT} changed files exceed fast single-shot cap ($MAX_FILES); narrowing inner-loop check to ${#CHANGED_RAW[@]} active worktree file(s) (full delta deferred to post-review closeout '$CLOSEOUT_T3_CMD')"
        fi
      fi
      ;;
  esac
fi

if [ "${#CHANGED_RAW[@]}" -eq 0 ]; then
  echo "t3code-fast-check: no changed files detected in $T3_DIR"
  exit "$EXIT_NOT_RUN"
fi

if [ "${#CHANGED_RAW[@]}" -gt "$MAX_FILES" ]; then
  resolve_closeout_t3_cmd
  echo "t3code-fast-check: ${#CHANGED_RAW[@]} changed files exceed fast single-shot cap ($MAX_FILES); deferring to post-review closeout '$CLOSEOUT_T3_CMD'"
  exit "$EXIT_NOT_RUN"
fi

FMT_FILES=()
LINT_FILES=()
TEST_FILES=()
BROWSER_SKIPPED_FILES=()
WEB_COMPILER_FILES=()
MOBILE_COMPILER_FILES=()
REMOVED_MOBILE_COMPILER_FILES=()

add_unique() {
  local kind=$1 val=$2 safe_rel existing
  val=${val#./}
  safe_rel="./${val}"
  case "$kind" in
    fmt)
      for existing in ${FMT_FILES[@]+"${FMT_FILES[@]}"}; do
        if [ "$existing" = "$safe_rel" ]; then return 0; fi
      done
      FMT_FILES+=("$safe_rel")
      ;;
    lint)
      for existing in ${LINT_FILES[@]+"${LINT_FILES[@]}"}; do
        if [ "$existing" = "$safe_rel" ]; then return 0; fi
      done
      LINT_FILES+=("$safe_rel")
      ;;
    test)
      for existing in ${TEST_FILES[@]+"${TEST_FILES[@]}"}; do
        if [ "$existing" = "$safe_rel" ]; then return 0; fi
      done
      TEST_FILES+=("$safe_rel")
      ;;
    browser_skipped)
      for existing in ${BROWSER_SKIPPED_FILES[@]+"${BROWSER_SKIPPED_FILES[@]}"}; do
        if [ "$existing" = "$val" ]; then return 0; fi
      done
      BROWSER_SKIPPED_FILES+=("$val")
      ;;
    web_compiler)
      for existing in ${WEB_COMPILER_FILES[@]+"${WEB_COMPILER_FILES[@]}"}; do
        if [ "$existing" = "$val" ]; then return 0; fi
      done
      WEB_COMPILER_FILES+=("$val")
      ;;
    mobile_compiler)
      for existing in ${MOBILE_COMPILER_FILES[@]+"${MOBILE_COMPILER_FILES[@]}"}; do
        if [ "$existing" = "$val" ]; then return 0; fi
      done
      MOBILE_COMPILER_FILES+=("$val")
      ;;
    removed_mobile_compiler)
      for existing in ${REMOVED_MOBILE_COMPILER_FILES[@]+"${REMOVED_MOBILE_COMPILER_FILES[@]}"}; do
        if [ "$existing" = "$val" ]; then return 0; fi
      done
      REMOVED_MOBILE_COMPILER_FILES+=("$val")
      ;;
  esac
}

is_mobile_compiler_source_relpath() {
  case "$1" in
    apps/mobile/src/*.ts|apps/mobile/src/*.tsx)
      case "$1" in
        *.test.ts|*.test.tsx|*.d.ts) return 1 ;;
        *) return 0 ;;
      esac
      ;;
  esac
  return 1
}

has_test_file() {
  local needle=$1 existing
  for existing in ${TEST_FILES[@]+"${TEST_FILES[@]}"}; do
    if [ "$existing" = "$needle" ]; then
      return 0
    fi
  done
  return 1
}

RESOLVED_PHYS_PATH=""
resolve_physical_target() {
  local target=$1 dir base link hops=0 phys_dir
  RESOLVED_PHYS_PATH=""
  while [ "${#target}" -gt 1 ] && [ "${target%/}" != "$target" ]; do
    target=${target%/}
  done
  while [ -L "$target" ]; do
    hops=$((hops + 1))
    if [ "$hops" -gt 40 ]; then
      return 1
    fi
    dir=${target%/*}
    [ -n "$dir" ] || dir="/"
    pwd_physical "$dir" || return 1
    phys_dir="$PWD_PHYS_VAL"
    readlink_exact "$target" || return 1
    link="$READLINK_VAL"
    case "$link" in
      /*) target="$link" ;;
      *)
        if [ "$phys_dir" = "/" ]; then
          target="/$link"
        else
          target="$phys_dir/$link"
        fi
        ;;
    esac
    while [ "${#target}" -gt 1 ] && [ "${target%/}" != "$target" ]; do
      target=${target%/}
    done
  done
  if [ -d "$target" ]; then
    pwd_physical "$target" || return 1
    RESOLVED_PHYS_PATH="$PWD_PHYS_VAL"
    return 0
  fi
  dir=${target%/*}
  [ -n "$dir" ] || dir="/"
  base=${target##*/}
  pwd_physical "$dir" || return 1
  phys_dir="$PWD_PHYS_VAL"
  if [ "$phys_dir" = "/" ]; then
    RESOLVED_PHYS_PATH="/$base"
  else
    RESOLVED_PHYS_PATH="$phys_dir/$base"
  fi
  return 0
}

verify_physical_containment_in_t3() {
  local full_path="$T3_DIR/$1"
  if [ ! -e "$full_path" ] && [ ! -L "$full_path" ]; then
    return 0
  fi
  if ! resolve_physical_target "$full_path"; then
    echo "t3code-fast-check: failed to resolve physical path under '$T3_DIR'" >&2
    exit "$EXIT_BLOCKED"
  fi
  case "$RESOLVED_PHYS_PATH" in
    "$T3_DIR"|"$T3_DIR"/*)
      return 0
      ;;
    *)
      echo "t3code-fast-check: refusing path escaping '$T3_DIR' via symlink" >&2
      exit "$EXIT_BLOCKED"
      ;;
  esac
}

discover_colocated_tests_for() {
  local src_rel=$1 rel_dir="" rel_base="" base_stem="" search_dir="" prefix="" cand_abs="" cand_base="" cand_rel=""
  case "$src_rel" in
    */*)
      rel_dir=${src_rel%/*}
      rel_base=${src_rel##*/}
      search_dir="$T3_DIR/$rel_dir"
      ;;
    *)
      rel_dir=""
      rel_base=$src_rel
      search_dir="$T3_DIR"
      ;;
  esac
  case "$rel_base" in
    *.d.ts) base_stem=${rel_base%.d.ts} ;;
    *)      base_stem=${rel_base%.*} ;;
  esac
  [ -n "$base_stem" ] || return 0
  [ -d "$search_dir" ] || return 0
  prefix="${base_stem}."
  for cand_abs in \
    "$search_dir"/*.test.ts \
    "$search_dir"/.[!.]*.test.ts \
    "$search_dir"/..?*.test.ts \
    "$search_dir"/*.test.tsx \
    "$search_dir"/.[!.]*.test.tsx \
    "$search_dir"/..?*.test.tsx; do
    if [ ! -e "$cand_abs" ] && [ ! -L "$cand_abs" ]; then
      continue
    fi
    cand_base=${cand_abs##*/}
    if [ "${cand_base#"$prefix"}" = "$cand_base" ]; then
      continue
    fi
    if [ -n "$rel_dir" ]; then
      cand_rel="$rel_dir/$cand_base"
    else
      cand_rel="$cand_base"
    fi
    verify_physical_containment_in_t3 "$cand_rel"
    [ -f "$T3_DIR/$cand_rel" ] || continue
    case "$cand_base" in
      *.e2e.ts|*.e2e.tsx)
        ;;
      *.browser.test.ts|*.browser.test.tsx)
        if [ "$INCLUDE_BROWSER_TESTS" -eq 1 ]; then
          add_unique test "$cand_rel"
        else
          add_unique browser_skipped "$cand_rel"
        fi
        ;;
      *.test.ts|*.test.tsx)
        add_unique test "$cand_rel"
        ;;
    esac
  done
}

NEEDS_I18N_CHECK=0

for rel in "${CHANGED_RAW[@]}"; do
  verify_physical_containment_in_t3 "$rel"
  if [ "$RUN_I18N_CHECK" -eq 1 ] && is_i18n_relpath "$rel"; then
    NEEDS_I18N_CHECK=1
  fi
  if [ ! -f "$T3_DIR/$rel" ]; then
    case "$rel" in
      *.e2e.ts|*.e2e.tsx|*.test.ts|*.test.tsx)
        ;;
      *.ts|*.tsx|*.js|*.jsx|*.mjs|*.cjs)
        discover_colocated_tests_for "$rel"
        ;;
    esac
    if [ "$RUN_REACT_COMPILER" -eq 1 ] && is_mobile_compiler_source_relpath "$rel"; then
      add_unique removed_mobile_compiler "${rel#apps/mobile/}"
    fi
    continue
  fi

  case "$rel" in
    *.ts|*.tsx|*.js|*.jsx|*.mjs|*.cjs|*.json|*.css)
      add_unique fmt "$rel"
      ;;
  esac

  case "$rel" in
    *.ts|*.tsx|*.js|*.jsx|*.mjs|*.cjs)
      add_unique lint "$rel"
      ;;
  esac

  case "$rel" in
    *.e2e.ts|*.e2e.tsx)
      ;;
    *.browser.test.ts|*.browser.test.tsx)
      if [ "$INCLUDE_BROWSER_TESTS" -eq 1 ]; then
        add_unique test "$rel"
      else
        add_unique browser_skipped "$rel"
      fi
      ;;
    *.test.ts|*.test.tsx)
      add_unique test "$rel"
      ;;
    *.ts|*.tsx|*.js|*.jsx|*.mjs|*.cjs)
      discover_colocated_tests_for "$rel"
      ;;
  esac

  if [ "$RUN_REACT_COMPILER" -eq 1 ]; then
    case "$rel" in
      apps/web/src/*.ts|apps/web/src/*.tsx)
        case "$rel" in
          *.test.ts|*.test.tsx|*.browser.ts|*.browser.tsx|*.gen.ts) ;;
          *) add_unique web_compiler "$rel" ;;
        esac
        ;;
    esac
    if is_mobile_compiler_source_relpath "$rel"; then
      add_unique mobile_compiler "${rel#apps/mobile/}"
    fi
  fi
done

COMPILER_SUITES=()
COMPILER_TARGETS=()
COMPILER_INCLUDE_MOBILE_ALWAYS=0
COMPILER_REGEX=""

if [ "$RUN_REACT_COMPILER" -eq 1 ]; then
  if [ "${#WEB_COMPILER_FILES[@]}" -gt 0 ] && ! has_test_file "./apps/web/src/reactCompilerCoverage.test.ts"; then
    if [ -e "$T3_DIR/apps/web/src/reactCompilerCoverage.test.ts" ] || [ -L "$T3_DIR/apps/web/src/reactCompilerCoverage.test.ts" ]; then
      verify_physical_containment_in_t3 "apps/web/src/reactCompilerCoverage.test.ts"
      if [ -f "$T3_DIR/apps/web/src/reactCompilerCoverage.test.ts" ]; then
        COMPILER_SUITES+=("./apps/web/src/reactCompilerCoverage.test.ts")
        for cf in ${WEB_COMPILER_FILES[@]+"${WEB_COMPILER_FILES[@]}"}; do
          COMPILER_TARGETS+=("$cf")
        done
      fi
    fi
  fi
  if { [ "${#MOBILE_COMPILER_FILES[@]}" -gt 0 ] || [ "${#REMOVED_MOBILE_COMPILER_FILES[@]}" -gt 0 ]; } && ! has_test_file "./apps/mobile/src/reactCompilerCoverage.test.ts"; then
    if [ -e "$T3_DIR/apps/mobile/src/reactCompilerCoverage.test.ts" ] || [ -L "$T3_DIR/apps/mobile/src/reactCompilerCoverage.test.ts" ]; then
      verify_physical_containment_in_t3 "apps/mobile/src/reactCompilerCoverage.test.ts"
      if [ -f "$T3_DIR/apps/mobile/src/reactCompilerCoverage.test.ts" ]; then
        COMPILER_SUITES+=("./apps/mobile/src/reactCompilerCoverage.test.ts")
        COMPILER_INCLUDE_MOBILE_ALWAYS=1
        for cf in ${MOBILE_COMPILER_FILES[@]+"${MOBILE_COMPILER_FILES[@]}"}; do
          COMPILER_TARGETS+=("$cf")
        done
      fi
    fi
  fi
fi

I18N_CHECK_ACTIVE=0
if [ "$RUN_I18N_CHECK" -eq 1 ] && [ "$NEEDS_I18N_CHECK" -eq 1 ]; then
  verify_physical_containment_in_t3 "scripts/i18n-check.ts"
  if [ ! -f "$T3_DIR/scripts/i18n-check.ts" ]; then
    echo "t3code-fast-check: required i18n checker '$T3_DIR/scripts/i18n-check.ts' is missing or not a regular file (pass --no-i18n-check to opt out)" >&2
    exit "$EXIT_BLOCKED"
  fi
  I18N_CHECK_ACTIVE=1
fi

if [ "${#FMT_FILES[@]}" -eq 0 ] && [ "${#LINT_FILES[@]}" -eq 0 ] && [ "${#TEST_FILES[@]}" -eq 0 ] && [ "${#COMPILER_SUITES[@]}" -eq 0 ] && [ "$I18N_CHECK_ACTIVE" -eq 0 ]; then
  echo "t3code-fast-check: no fmt/lint/unit-testable source files among ${#CHANGED_RAW[@]} changed path(s)"
  exit "$EXIT_NOT_RUN"
fi

ensure_modern_node || exit $?

if [ "${#COMPILER_SUITES[@]}" -gt 0 ]; then
  if ! COMPILER_REGEX=$(node -e '
    const includeAlways = process.argv[1] === "1";
    const files = process.argv.slice(2);
    const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replace(/\r/g, "\\r").replace(/\n/g, "\\n");
    const parts = files.map((f) => `compiles ${esc(f)}$`);
    if (includeAlways) parts.push("^(?!.*compiles )");
    process.stdout.write(parts.join("|"));
  ' "$COMPILER_INCLUDE_MOBILE_ALWAYS" ${COMPILER_TARGETS[@]+"${COMPILER_TARGETS[@]}"}); then
    echo "t3code-fast-check: failed to construct React Compiler test filter" >&2
    exit "$EXIT_BLOCKED"
  fi
fi

VP_BIN="$T3_DIR/node_modules/.bin/vp"
if [ ! -x "$VP_BIN" ]; then
  echo "t3code-fast-check: missing '$VP_BIN' (run pnpm install inside t3code first)" >&2
  exit "$EXIT_BLOCKED"
fi
EFFECT_TSGO_CLI="$T3_DIR/node_modules/@effect/tsgo/dist/effect-tsgo.cjs"

NODE_VER=$(node -v)

detect_cpu_count() {
  if command -v nproc >/dev/null 2>&1; then
    nproc 2>/dev/null || echo 4
  elif command -v sysctl >/dev/null 2>&1; then
    sysctl -n hw.ncpu 2>/dev/null || echo 4
  elif [ -x /usr/sbin/sysctl ]; then
    /usr/sbin/sysctl -n hw.ncpu 2>/dev/null || echo 4
  else
    echo 4
  fi
}

CPU_COUNT=$(detect_cpu_count)
case "$CPU_COUNT" in
  ''|*[!0-9]*|0) CPU_COUNT=4 ;;
esac

NODE_HEAP_MB="${T3_FAST_CHECK_NODE_HEAP_MB:-4096}"
case "$NODE_HEAP_MB" in
  0) ;;
  [1-9]|[1-9][0-9]|[1-9][0-9][0-9]|[1-9][0-9][0-9][0-9]|[1-9][0-9][0-9][0-9][0-9]|[1-9][0-9][0-9][0-9][0-9][0-9]|[1-9][0-9][0-9][0-9][0-9][0-9][0-9])
    if [ "$NODE_HEAP_MB" -gt 1048576 ]; then
      echo "t3code-fast-check: T3_FAST_CHECK_NODE_HEAP_MB must be <= 1048576, got '$NODE_HEAP_MB'" >&2
      exit "$EXIT_BLOCKED"
    fi
    ;;
  *)
    echo "t3code-fast-check: T3_FAST_CHECK_NODE_HEAP_MB must be a canonical non-negative integer (0..1048576), got '$NODE_HEAP_MB'" >&2
    exit "$EXIT_BLOCKED"
    ;;
esac

if [ "${T3_FAST_CHECK_SERIAL:-0}" = "1" ]; then
  STEP_JOBS=1
else
  STEP_JOBS="${T3_FAST_CHECK_JOBS:-2}"
  case "$STEP_JOBS" in
    [1-9]|[1-9][0-9])
      if [ "$STEP_JOBS" -gt 64 ]; then
        echo "t3code-fast-check: T3_FAST_CHECK_JOBS must be <= 64, got '$STEP_JOBS'" >&2
        exit "$EXIT_BLOCKED"
      fi
      ;;
    *)
      echo "t3code-fast-check: T3_FAST_CHECK_JOBS must be a canonical positive integer (1..64), got '$STEP_JOBS'" >&2
      exit "$EXIT_BLOCKED"
      ;;
  esac
fi

if [ -n "${T3_FAST_CHECK_MAX_WORKERS+x}" ] && [ -n "${T3_FAST_CHECK_MAX_WORKERS}" ]; then
  TEST_MAX_WORKERS="$T3_FAST_CHECK_MAX_WORKERS"
  case "$TEST_MAX_WORKERS" in
    0) ;;
    [1-9]|[1-9][0-9]|[1-9][0-9][0-9])
      if [ "$TEST_MAX_WORKERS" -gt 256 ]; then
        echo "t3code-fast-check: T3_FAST_CHECK_MAX_WORKERS must be <= 256, got '$TEST_MAX_WORKERS'" >&2
        exit "$EXIT_BLOCKED"
      fi
      ;;
    *)
      echo "t3code-fast-check: T3_FAST_CHECK_MAX_WORKERS must be a canonical non-negative integer (0..256), got '$TEST_MAX_WORKERS'" >&2
      exit "$EXIT_BLOCKED"
      ;;
  esac
else
  if [ "$STEP_JOBS" -gt 1 ]; then
    TEST_MAX_WORKERS=$((CPU_COUNT / 4))
    [ "$TEST_MAX_WORKERS" -lt 1 ] && TEST_MAX_WORKERS=1
    [ "$TEST_MAX_WORKERS" -gt 4 ] && TEST_MAX_WORKERS=4
  else
    TEST_MAX_WORKERS=$((CPU_COUNT / 2))
    [ "$TEST_MAX_WORKERS" -lt 2 ] && TEST_MAX_WORKERS=2
    [ "$TEST_MAX_WORKERS" -gt 6 ] && TEST_MAX_WORKERS=6
  fi
fi

VP_TEST_WORKER_ARGS=()
if [ "$TEST_MAX_WORKERS" -gt 0 ]; then
  VP_TEST_WORKER_ARGS=(--maxWorkers="$TEST_MAX_WORKERS")
fi

node_options_has_heap_limit() {
  local raw=${1:-}
  [ -n "$raw" ] || return 1
  OG_RAW_NODE_OPTIONS="$raw" env -u NODE_OPTIONS node -e '
    const s = process.env.OG_RAW_NODE_OPTIONS || "";
    const tokens = [];
    let cur = "";
    let inQuote = false;
    let hasTok = false;
    for (let i = 0; i < s.length; i++) {
      const ch = s[i];
      if (inQuote) {
        if (ch === "\\" && i + 1 < s.length) {
          cur += s[++i];
        } else if (ch === "\"") {
          inQuote = false;
        } else {
          cur += ch;
        }
      } else if (ch === "\"") {
        inQuote = true;
        hasTok = true;
      } else if (/\s/.test(ch)) {
        if (hasTok) {
          tokens.push(cur);
          cur = "";
          hasTok = false;
        }
      } else {
        cur += ch;
        hasTok = true;
      }
    }
    if (hasTok) tokens.push(cur);
    const matched = tokens.some((t) => /^--max[-_]old[-_]space[-_]size(?:=|$)/.test(t));
    process.exit(matched ? 0 : 1);
  '
}

EFFECTIVE_NODE_OPTIONS="${NODE_OPTIONS:-}"
HEAP_META_VALUE=""
if [ "$NODE_HEAP_MB" -gt 0 ]; then
  if node_options_has_heap_limit "$EFFECTIVE_NODE_OPTIONS"; then
    HEAP_META_VALUE="caller"
  else
    EFFECTIVE_NODE_OPTIONS="${EFFECTIVE_NODE_OPTIONS:+${EFFECTIVE_NODE_OPTIONS} }--max-old-space-size=${NODE_HEAP_MB}"
    HEAP_META_VALUE="$NODE_HEAP_MB"
  fi
fi

EXTRA_META=""
if [ -n "$ACTIVE_SCOPE_LABEL" ]; then
  EXTRA_META="${EXTRA_META} scope=${ACTIVE_SCOPE_LABEL}"
fi
if [ "$I18N_CHECK_ACTIVE" -eq 1 ]; then
  EXTRA_META="${EXTRA_META} i18n=1"
fi
if [ "${#COMPILER_SUITES[@]}" -gt 0 ]; then
  EXTRA_META="${EXTRA_META} react_compiler=${#COMPILER_TARGETS[@]}"
fi
if [ "${#REMOVED_MOBILE_COMPILER_FILES[@]}" -gt 0 ]; then
  EXTRA_META="${EXTRA_META} mobile_compiler_removed=${#REMOVED_MOBILE_COMPILER_FILES[@]}"
fi
if [ "${#BROWSER_SKIPPED_FILES[@]}" -gt 0 ]; then
  EXTRA_META="${EXTRA_META} browser_skipped=${#BROWSER_SKIPPED_FILES[@]}"
fi
EXTRA_META="${EXTRA_META} jobs=${STEP_JOBS} max_workers=${TEST_MAX_WORKERS}"
if [ -n "$HEAP_META_VALUE" ]; then
  EXTRA_META="${EXTRA_META} heap_mb=${HEAP_META_VALUE}"
fi
echo "t3code-fast-check: node=$NODE_VER fmt=${#FMT_FILES[@]} lint=${#LINT_FILES[@]} tests=${#TEST_FILES[@]}${EXTRA_META}"

FMT_ACTION="--check"
if [ "$FIX_MODE" -eq 1 ]; then
  FMT_ACTION="--write"
fi

if [ "$DRY_RUN" -eq 1 ]; then
  if [ "${#FMT_FILES[@]}" -gt 0 ]; then echo "  [dry-run] vp fmt $FMT_ACTION ${FMT_FILES[*]}"; fi
  if [ "${#LINT_FILES[@]}" -gt 0 ]; then
    if [ -f "$EFFECT_TSGO_CLI" ]; then
      echo "  [dry-run] effect-tsgo vp lint --no-error-on-unmatched-pattern ${LINT_FILES[*]}"
    else
      echo "  [dry-run] vp lint ${LINT_FILES[*]}"
    fi
  fi
  if [ "$I18N_CHECK_ACTIVE" -eq 1 ]; then echo "  [dry-run] node ./scripts/i18n-check.ts"; fi
  if [ "${#TEST_FILES[@]}" -gt 0 ]; then
    if [ "${#VP_TEST_WORKER_ARGS[@]}" -gt 0 ]; then
      echo "  [dry-run] vp test run ${VP_TEST_WORKER_ARGS[*]} ${TEST_FILES[*]}"
    else
      echo "  [dry-run] vp test run ${TEST_FILES[*]}"
    fi
  fi
  if [ "${#COMPILER_SUITES[@]}" -gt 0 ]; then
    if [ "${#VP_TEST_WORKER_ARGS[@]}" -gt 0 ]; then
      echo "  [dry-run] vp test run ${VP_TEST_WORKER_ARGS[*]} ${COMPILER_SUITES[*]} -t $COMPILER_REGEX"
    else
      echo "  [dry-run] vp test run ${COMPILER_SUITES[*]} -t $COMPILER_REGEX"
    fi
  fi
  exit "$EXIT_PASS"
fi

cd "$T3_DIR"
if [ -n "$EFFECTIVE_NODE_OPTIONS" ]; then
  export NODE_OPTIONS="$EFFECTIVE_NODE_OPTIONS"
fi
if [ "$FIX_MODE" -eq 1 ] && [ "${#FMT_FILES[@]}" -gt 0 ]; then
  "$VP_BIN" fmt --write "${FMT_FILES[@]}" || exit "$EXIT_FAIL"
fi

run_fast_step() {
  local step=$1
  case "$step" in
    fmt_check)
      if ! "$VP_BIN" fmt --check "${FMT_FILES[@]}"; then
        echo "t3code-fast-check: formatting drift detected; run './scripts/t3code-fast-check.sh --fix' (or 'make t3-fast-fix') to format with calibrated Node/vp" >&2
        return "$EXIT_FAIL"
      fi
      ;;
    lint)
      if [ -f "$EFFECT_TSGO_CLI" ]; then
        env -u NODE_PATH node "$EFFECT_TSGO_CLI" vp lint --no-error-on-unmatched-pattern "${LINT_FILES[@]}" || return "$EXIT_FAIL"
      else
        "$VP_BIN" lint "${LINT_FILES[@]}" || return "$EXIT_FAIL"
      fi
      ;;
    i18n)
      env -u NODE_PATH -u OPENGENT_REMOTE node ./scripts/i18n-check.ts || return "$EXIT_FAIL"
      ;;
    tests)
      env -u OPENGENT_REMOTE "$VP_BIN" test run ${VP_TEST_WORKER_ARGS[@]+"${VP_TEST_WORKER_ARGS[@]}"} "${TEST_FILES[@]}" || return "$EXIT_FAIL"
      ;;
    compiler)
      env -u OPENGENT_REMOTE "$VP_BIN" test run ${VP_TEST_WORKER_ARGS[@]+"${VP_TEST_WORKER_ARGS[@]}"} "${COMPILER_SUITES[@]}" -t "$COMPILER_REGEX" || return "$EXIT_FAIL"
      ;;
  esac
}

READ_ONLY_STEPS=()
if [ "$FIX_MODE" -eq 0 ] && [ "${#FMT_FILES[@]}" -gt 0 ]; then
  READ_ONLY_STEPS+=("fmt_check")
fi
if [ "${#LINT_FILES[@]}" -gt 0 ]; then
  READ_ONLY_STEPS+=("lint")
fi
if [ "$I18N_CHECK_ACTIVE" -eq 1 ]; then
  READ_ONLY_STEPS+=("i18n")
fi
if [ "${#TEST_FILES[@]}" -gt 0 ]; then
  READ_ONLY_STEPS+=("tests")
fi
if [ "${#COMPILER_SUITES[@]}" -gt 0 ]; then
  READ_ONLY_STEPS+=("compiler")
fi

if [ "${#READ_ONLY_STEPS[@]}" -le 1 ] || [ "$STEP_JOBS" -le 1 ]; then
  for step in "${READ_ONLY_STEPS[@]+"${READ_ONLY_STEPS[@]}"}"; do
    done_file="$RUN_TMPDIR/step-${step}.done"
    set -m
    (
      rc=0
      run_fast_step "$step" || rc=$?
      : >"$done_file"
      exit "$rc"
    ) &
    pid=$!
    set +m
    STEP_PIDS=("$pid")
    rc=0
    wait "$pid" || rc=$?
    if [ ! -f "$done_file" ]; then
      terminate_single_group "$pid"
      [ "$rc" -eq 0 ] && rc=1
    fi
    remove_step_pid "$pid"
    if [ "$rc" -ne 0 ]; then
      exit "$EXIT_FAIL"
    fi
  done
else
  STEP_PIDS=()
  ACTIVE_SLOTS=()
  STEP_NAMES_LAUNCHED=()
  STEP_PIDS_BY_INDEX=()
  STEP_RCS_BY_INDEX=()
  reap_finished_slots() {
    local next_slots=() slot apid astep aidx rrc
    for slot in ${ACTIVE_SLOTS[@]+"${ACTIVE_SLOTS[@]}"}; do
      apid=${slot%%:*}
      local rest=${slot#*:}
      astep=${rest%%:*}
      aidx=${rest#*:}
      if [ -f "$RUN_TMPDIR/step-${astep}.done" ]; then
        rrc=0
        wait "$apid" || rrc=$?
        STEP_RCS_BY_INDEX[$aidx]="$rrc"
        remove_step_pid "$apid"
      elif ! kill -0 "$apid" 2>/dev/null; then
        rrc=0
        wait "$apid" || rrc=$?
        if [ ! -f "$RUN_TMPDIR/step-${astep}.done" ]; then
          terminate_single_group "$apid"
          [ "$rrc" -eq 0 ] && rrc=1
        fi
        STEP_RCS_BY_INDEX[$aidx]="$rrc"
        remove_step_pid "$apid"
      else
        next_slots+=("$slot")
      fi
    done
    ACTIVE_SLOTS=(${next_slots[@]+"${next_slots[@]}"})
  }
  launch_idx=0
  for step in "${READ_ONLY_STEPS[@]}"; do
    while [ "${#ACTIVE_SLOTS[@]}" -ge "$STEP_JOBS" ]; do
      reap_finished_slots
      if [ "${#ACTIVE_SLOTS[@]}" -ge "$STEP_JOBS" ]; then
        sleep 0.05
      fi
    done
    set -m
    (
      rc=0
      run_fast_step "$step" || rc=$?
      : >"$RUN_TMPDIR/step-${step}.done"
      exit "$rc"
    ) >"$RUN_TMPDIR/step-${step}.out" 2>"$RUN_TMPDIR/step-${step}.err" &
    pid=$!
    set +m
    STEP_PIDS+=("$pid")
    ACTIVE_SLOTS+=("${pid}:${step}:${launch_idx}")
    STEP_NAMES_LAUNCHED+=("$step")
    STEP_PIDS_BY_INDEX+=("$pid")
    STEP_RCS_BY_INDEX+=("")
    launch_idx=$((launch_idx + 1))
  done
  ANY_FAILED=0
  for idx in "${!STEP_NAMES_LAUNCHED[@]}"; do
    step="${STEP_NAMES_LAUNCHED[$idx]}"
    pid="${STEP_PIDS_BY_INDEX[$idx]}"
    rc="${STEP_RCS_BY_INDEX[$idx]}"
    if [ -z "$rc" ]; then
      rc=0
      wait "$pid" || rc=$?
      if [ ! -f "$RUN_TMPDIR/step-${step}.done" ]; then
        terminate_single_group "$pid"
        [ "$rc" -eq 0 ] && rc=1
      fi
      remove_step_pid "$pid"
    fi
    cat "$RUN_TMPDIR/step-${step}.out"
    cat "$RUN_TMPDIR/step-${step}.err" >&2
    if [ "$rc" -ne 0 ]; then
      ANY_FAILED=1
    fi
  done
  STEP_PIDS=()
  if [ "$ANY_FAILED" -ne 0 ]; then
    exit "$EXIT_FAIL"
  fi
fi
