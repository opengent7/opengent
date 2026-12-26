#!/usr/bin/env bash
# t3code 子模块跨仓一致性与出包前门禁检查（防止未提交改动、未推送提交、过期 SDK 副本或缺失制品镜像进入发布链路）。
#
# 用法：
#   scripts/t3code-preflight.sh [选项]
#     --require-clean          要求 t3code 工作区无未提交或未跟踪改动（git status --porcelain 为空）
#     --require-pushed         要求 t3code HEAD 已推送至 origin/main（fetch 后为 origin/main 的祖先）
#     --require-sdk-sync       要求 t3code/packages/opengent-sdk 已提交且与主仓 sdk/typescript 构建产物一致
#     --require-gitlink-match  要求主仓库 HEAD 记录的 t3code gitlink 与当前 t3code HEAD 一致
#     --require-sync-ledger    要求 docs/runtime/dev-t3code-sync.md 的 D-140 同步基线台账首行与当前 t3code HEAD 包含的最新上游同步一致
#     --require-artifact       要求镜像仓库中已存在对应的 opengent/t3code:<10位提交号> 制品镜像
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd -P)
cd "$root"

require_clean=0
require_pushed=0
require_sdk_sync=0
require_gitlink_match=0
require_sync_ledger=0
require_artifact=0

while [ $# -gt 0 ]; do
  case "$1" in
    --require-clean) require_clean=1 ;;
    --require-pushed) require_pushed=1 ;;
    --require-sdk-sync) require_sdk_sync=1 ;;
    --require-gitlink-match) require_gitlink_match=1 ;;
    --require-sync-ledger) require_sync_ledger=1 ;;
    --require-artifact) require_artifact=1 ;;
    -h|--help)
      sed -n '2,11p' "$0"
      exit 0
      ;;
    *)
      echo "unknown option: $1" >&2
      exit 2
      ;;
  esac
  shift
done

t3_dir="$root/t3code"
if [ ! -d "$t3_dir" ]; then
  echo "t3code-preflight: directory $t3_dir does not exist" >&2
  exit 1
fi
t3_real=$(cd "$t3_dir" && pwd -P)
t3_top_raw=$(git -C "$t3_real" rev-parse --show-toplevel 2>/dev/null || true)
t3_top=""
if [ -n "$t3_top_raw" ] && [ -d "$t3_top_raw" ]; then
  t3_top=$(cd "$t3_top_raw" && pwd -P)
fi
if [ "$t3_top" != "$t3_real" ]; then
  echo "t3code-preflight: submodule t3code is not initialized (expected worktree at $t3_real, got '${t3_top:-none}')" >&2
  echo "run: git submodule update --init t3code" >&2
  exit 1
fi
t3_dir="$t3_real"

t3_sha=$(git -C "$t3_dir" rev-parse "HEAD^{commit}")
t3_rev=${t3_sha:0:10}
gitlink_sha=""
if gitlink_tree=$(git ls-tree HEAD t3code 2>/dev/null); then
  gitlink_sha=$(printf '%s\n' "$gitlink_tree" | awk '{print $3}')
fi
gitlink_rev=${gitlink_sha:0:10}
main_sha=$(git rev-parse --short=10 HEAD 2>/dev/null || echo "none")

echo "t3code-preflight: opengent=$main_sha gitlink=${gitlink_rev:-none} t3code=$t3_rev ($t3_sha)"

if [ "$require_clean" -eq 1 ]; then
  dirty=$(git -C "$t3_dir" status --porcelain)
  if [ -n "$dirty" ]; then
    echo "t3code-preflight: t3code working tree has uncommitted changes:" >&2
    printf '%s\n' "$dirty" >&2
    echo "commit and push changes to opengent7/t3code main before packaging." >&2
    exit 1
  fi
fi

if [ "$require_sdk_sync" -eq 1 ]; then
  if ! git -C "$t3_dir" diff --quiet HEAD -- packages/opengent-sdk || \
     [ -n "$(git -C "$t3_dir" ls-files --others --exclude-standard -- packages/opengent-sdk)" ]; then
    echo "t3code-preflight: t3code/packages/opengent-sdk has uncommitted changes; commit the synced SDK copy first." >&2
    exit 1
  fi
fi

if [ "$require_gitlink_match" -eq 1 ]; then
  if [ -z "$gitlink_sha" ]; then
    echo "t3code-preflight: main repository gitlink for t3code not found in HEAD." >&2
    exit 1
  fi
  if [ "$t3_sha" != "$gitlink_sha" ]; then
    echo "t3code-preflight: main repo HEAD gitlink ($gitlink_sha) != t3code HEAD ($t3_sha)." >&2
    echo "stage and commit the updated t3code submodule pointer in the main repository." >&2
    exit 1
  fi
elif [ -n "$gitlink_sha" ] && [ "$t3_sha" != "$gitlink_sha" ]; then
  echo "t3code-preflight: note: t3code HEAD ($t3_rev) differs from main repo HEAD gitlink ($gitlink_rev); remember to bump main repo gitlink after publishing." >&2
fi

run_sdk_sync_check() {
  ./scripts/sync-t3code-sdk.sh --check
}

verify_pushed_ancestry() {
  local ref=$1
  if ! git -C "$t3_dir" merge-base --is-ancestor "$t3_sha" "$ref"; then
    echo "t3code-preflight: t3code HEAD ($t3_rev) is not merged/pushed into origin/main." >&2
    echo "push t3code to origin/main before publishing artifacts or packaging installers." >&2
    exit 1
  fi
}

fetch_origin_main_and_verify() {
  if ! git -C "$t3_dir" fetch -q origin refs/heads/main; then
    echo "t3code-preflight: failed to fetch origin/main in t3code; cannot verify HEAD is pushed." >&2
    exit 1
  fi
  verify_pushed_ancestry FETCH_HEAD
}

run_pushed_and_ledger_checks() {
  local need_upstream_fetch=0
  if [ "$require_pushed" -eq 1 ] && [ "$require_sync_ledger" -eq 1 ] && [ -z "${T3_UPSTREAM_REF:-}" ]; then
    need_upstream_fetch=1
  fi

  if [ "$require_pushed" -eq 1 ]; then
    if [ "$need_upstream_fetch" -eq 1 ]; then
      if git -C "$t3_dir" fetch -q origin "+refs/heads/main:refs/remotes/origin/main" "+refs/heads/upstream/main:refs/remotes/origin/upstream/main"; then
        verify_pushed_ancestry refs/remotes/origin/main
        need_upstream_fetch=0
      else
        fetch_origin_main_and_verify
      fi
    else
      fetch_origin_main_and_verify
    fi
  fi

  if [ "$require_sync_ledger" -eq 1 ]; then
    local ledger_file="${T3_SYNC_LEDGER_FILE:-$root/docs/runtime/dev-t3code-sync.md}"
    if [ "$need_upstream_fetch" -eq 1 ]; then
      if ! git -C "$t3_dir" fetch -q origin "+refs/heads/upstream/main:refs/remotes/origin/upstream/main"; then
        echo "t3code-preflight: failed to fetch origin/upstream/main in t3code; cannot verify sync ledger against upstream/main." >&2
        exit 1
      fi
    fi
    python3 - "$t3_dir" "$t3_sha" "$ledger_file" "${T3_UPSTREAM_REF:-}" <<'PY'
import pathlib, re, subprocess, sys

t3_dir, t3_sha, ledger_path, explicit_upstream_ref = sys.argv[1:5]
p = pathlib.Path(ledger_path)
if not p.is_file():
    sys.stderr.write(f"t3code-preflight: sync ledger file not found: {ledger_path}\n")
    sys.exit(1)

lines = p.read_text(encoding="utf-8").splitlines()
in_ledger = False
data_row = None
for line in lines:
    stripped = line.strip()
    if stripped.startswith("## 同步基线台账"):
        in_ledger = True
        continue
    if in_ledger and stripped.startswith("## "):
        break
    if not in_ledger or not stripped.startswith("|"):
        continue
    cells = [c.strip() for c in stripped.strip("|").split("|")]
    if len(cells) < 3:
        continue
    if cells[0] == "日期" or all(set(c) <= set("-: ") for c in cells):
        continue
    data_row = cells
    break

if data_row is None:
    sys.stderr.write(f"t3code-preflight: failed to parse top row of '## 同步基线台账' in {ledger_path}\n")
    sys.exit(1)

sha_re = re.compile(r"`([0-9a-f]{7,40})`")
m_up = sha_re.search(data_row[1])
m_gl = sha_re.search(data_row[2])
if not m_up or not m_gl:
    sys.stderr.write(
        f"t3code-preflight: top sync ledger row in {ledger_path} must contain backticked upstream and gitlink SHAs; got {data_row[:3]!r}\n"
    )
    sys.exit(1)

ledger_up_short = m_up.group(1)
ledger_gl_short = m_gl.group(1)

summary_lines = [l for l in lines if l.strip().startswith("当前上游基线")]
if not summary_lines or f"`{ledger_up_short}`" not in summary_lines[0]:
    sys.stderr.write(
        f"t3code-preflight: '当前上游基线' summary in {ledger_path} does not match top ledger upstream baseline `{ledger_up_short}`.\n"
    )
    sys.exit(1)

def git_out(*args):
    return subprocess.check_output(["git", "-C", t3_dir, *args], text=True, stderr=subprocess.PIPE).strip()

def git_ok(*args):
    return subprocess.call(["git", "-C", t3_dir, *args], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) == 0

def is_ancestor(anc, desc):
    rc = subprocess.call(
        ["git", "-C", t3_dir, "merge-base", "--is-ancestor", anc, desc],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    if rc == 0:
        return True
    if rc == 1:
        return False
    sys.stderr.write(
        f"t3code-preflight: git merge-base --is-ancestor {anc[:10]} {desc[:10]} failed with exit code {rc}.\n"
    )
    sys.exit(1)

def raw_commit_parents(sha):
    try:
        body = git_out("cat-file", "-p", sha)
    except subprocess.CalledProcessError:
        sys.stderr.write(f"t3code-preflight: failed to inspect commit object {sha[:10]}.\n")
        sys.exit(1)
    parents = []
    for line in body.splitlines():
        if line == "":
            break
        if line.startswith("parent "):
            parents.append(line.split()[1])
    return parents

try:
    ledger_gl_full = git_out("rev-parse", "--verify", f"{ledger_gl_short}^{{commit}}")
except subprocess.CalledProcessError:
    sys.stderr.write(f"t3code-preflight: sync ledger gitlink {ledger_gl_short} not found in t3code history.\n")
    sys.exit(1)

try:
    ledger_up_full = git_out("rev-parse", "--verify", f"{ledger_up_short}^{{commit}}")
except subprocess.CalledProcessError:
    sys.stderr.write(f"t3code-preflight: sync ledger upstream baseline {ledger_up_short} not found in t3code history.\n")
    sys.exit(1)

upstream_ref = explicit_upstream_ref
if not upstream_ref and git_ok("rev-parse", "--verify", "-q", "refs/remotes/origin/upstream/main"):
    upstream_ref = "refs/remotes/origin/upstream/main"

if upstream_ref:
    if git_out("rev-parse", "--is-shallow-repository") == "true":
        sys.stderr.write(
            f"t3code-preflight: shallow t3code repository cannot authoritatively verify D-140 sync ledger against {upstream_ref}; fetch full history (git fetch --unshallow).\n"
        )
        sys.exit(1)
    if not git_ok("rev-parse", "--verify", "-q", upstream_ref):
        sys.stderr.write(f"t3code-preflight: configured upstream ref {upstream_ref} not found in t3code.\n")
        sys.exit(1)
    try:
        actual_up_full = git_out("merge-base", t3_sha, upstream_ref)
    except subprocess.CalledProcessError:
        sys.stderr.write(
            f"t3code-preflight: failed to compute merge-base between t3code HEAD ({t3_sha[:10]}) and {upstream_ref}.\n"
        )
        sys.exit(1)

    raw_parents = raw_commit_parents(ledger_gl_full)
    on_first_parent = False
    first_parent_sha = raw_parents[0] if raw_parents else None
    if ledger_gl_full == t3_sha:
        on_first_parent = True
    elif first_parent_sha is not None:
        if git_ok("cat-file", "-e", f"{first_parent_sha}^{{commit}}"):
            # Bounded first-parent walk: excludes first_parent_sha so the walk stops immediately
            # at ledger_gl_full (O(depth) instead of scanning full repository history).
            bounded = git_out("rev-list", "--first-parent", f"^{first_parent_sha}", t3_sha).splitlines()
            on_first_parent = ledger_gl_full in bounded
    else:
        full_chain = git_out("rev-list", "--first-parent", t3_sha).splitlines()
        on_first_parent = ledger_gl_full in full_chain

    if not on_first_parent and not is_ancestor(ledger_gl_full, t3_sha):
        sys.stderr.write(
            f"t3code-preflight: sync ledger gitlink {ledger_gl_short} ({ledger_gl_full[:10]}) is not an ancestor of t3code HEAD ({t3_sha[:10]}).\n"
        )
        sys.exit(1)

    if ledger_up_full != actual_up_full and not is_ancestor(ledger_up_full, t3_sha):
        sys.stderr.write(
            f"t3code-preflight: sync ledger upstream baseline {ledger_up_short} ({ledger_up_full[:10]}) is not an ancestor of t3code HEAD ({t3_sha[:10]}).\n"
        )
        sys.exit(1)

    if not is_ancestor(ledger_up_full, ledger_gl_full):
        sys.stderr.write(
            f"t3code-preflight: sync ledger upstream baseline {ledger_up_short} ({ledger_up_full[:10]}) is not an ancestor of ledger gitlink {ledger_gl_short} ({ledger_gl_full[:10]}).\n"
        )
        sys.exit(1)

    if actual_up_full != ledger_up_full:
        sys.stderr.write(
            f"t3code-preflight: {ledger_path} top ledger upstream baseline ({ledger_up_full[:10]}) != "
            f"actual upstream merge-base in t3code HEAD ({actual_up_full[:10]}); update the D-140 sync ledger.\n"
        )
        sys.exit(1)

    def find_sync_commit():
        first_parent_commits = git_out("rev-list", "--first-parent", t3_sha).splitlines()
        n = len(first_parent_commits)
        if n == 0:
            return t3_sha
        lo = 0
        step = 1
        while lo + step < n and is_ancestor(actual_up_full, first_parent_commits[lo + step]):
            lo += step
            step *= 2
        hi = min(lo + step, n) - 1
        while lo < hi:
            mid = (lo + hi + 1) // 2
            if is_ancestor(actual_up_full, first_parent_commits[mid]):
                lo = mid
            else:
                hi = mid - 1
        candidate = first_parent_commits[lo]
        if lo == n - 1:
            cand_parents = raw_commit_parents(candidate)
            if cand_parents and not git_ok("cat-file", "-e", f"{cand_parents[0]}^{{commit}}"):
                sys.stderr.write(
                    f"t3code-preflight: shallow history missing parent {cand_parents[0][:10]} of {candidate[:10]}; fetch deeper history to verify sync ledger.\n"
                )
                sys.exit(1)
        return candidate

    is_exact_sync = False
    if on_first_parent:
        if first_parent_sha is None:
            is_exact_sync = True
        else:
            if not git_ok("cat-file", "-e", f"{first_parent_sha}^{{commit}}"):
                sys.stderr.write(
                    f"t3code-preflight: shallow history missing first parent {first_parent_sha[:10]} of ledger gitlink {ledger_gl_full[:10]}; fetch deeper history to verify sync ledger.\n"
                )
                sys.exit(1)
            if not is_ancestor(actual_up_full, first_parent_sha):
                is_exact_sync = True

    sync_commit = ledger_gl_full if is_exact_sync else find_sync_commit()
    if ledger_gl_full != sync_commit:
        sys.stderr.write(
            f"t3code-preflight: {ledger_path} top ledger gitlink ({ledger_gl_full[:10]}) != "
            f"merge commit ({sync_commit[:10]}) that brought upstream {actual_up_full[:10]} into t3code HEAD ({t3_sha[:10]}).\n"
        )
        sys.exit(1)
    print(f"t3code-preflight: verified sync ledger baseline={actual_up_full[:10]} sync_merge={sync_commit[:10]}")
else:
    if not is_ancestor(ledger_gl_full, t3_sha):
        sys.stderr.write(
            f"t3code-preflight: sync ledger gitlink {ledger_gl_short} ({ledger_gl_full[:10]}) is not an ancestor of t3code HEAD ({t3_sha[:10]}).\n"
        )
        sys.exit(1)
    if not is_ancestor(ledger_up_full, t3_sha):
        sys.stderr.write(
            f"t3code-preflight: sync ledger upstream baseline {ledger_up_short} ({ledger_up_full[:10]}) is not an ancestor of t3code HEAD ({t3_sha[:10]}).\n"
        )
        sys.exit(1)
    if not is_ancestor(ledger_up_full, ledger_gl_full):
        sys.stderr.write(
            f"t3code-preflight: sync ledger upstream baseline {ledger_up_short} ({ledger_up_full[:10]}) is not an ancestor of ledger gitlink {ledger_gl_short} ({ledger_gl_full[:10]}).\n"
        )
        sys.exit(1)
    # Best-effort offline heuristic when origin/upstream/main is absent (requires --require-pushed
    # for authoritative online verification): fail if a merge-upstream commit appears after ledger_gl_full.
    pattern = re.compile(r"merge[- ]upstream", re.I)
    for commit in git_out("rev-list", "--first-parent", "--merges", f"{ledger_gl_full}..{t3_sha}").splitlines():
        subj = git_out("show", "-s", "--format=%s", commit)
        p2_subj = ""
        if git_ok("rev-parse", "--verify", "-q", f"{commit}^2"):
            p2_subj = git_out("show", "-s", "--format=%s", f"{commit}^2")
        if pattern.search(subj) or pattern.search(p2_subj):
            sys.stderr.write(
                f"t3code-preflight: found unrecorded upstream sync merge {commit[:10]} ('{subj}') after ledger gitlink {ledger_gl_full[:10]}; update {ledger_path}.\n"
            )
            sys.exit(1)
    print(f"t3code-preflight: verified sync ledger (offline) baseline={ledger_up_full[:10]} gitlink={ledger_gl_full[:10]}")
PY
  fi
}

run_artifact_check() {
  local repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
  local image="${repo}:${t3_rev}"
  if ! docker buildx imagetools inspect "$image" >/dev/null 2>&1 && ! docker manifest inspect "$image" >/dev/null 2>&1; then
    echo "t3code-preflight: artifact image $image not found in registry (run make t3-runtime && make t3-publish)." >&2
    exit 1
  fi
  echo "t3code-preflight: verified artifact image $image"
}

heavy_jobs=()
if [ "$require_sdk_sync" -eq 1 ]; then
  heavy_jobs+=("sdk_sync")
fi
if [ "$require_pushed" -eq 1 ] || [ "$require_sync_ledger" -eq 1 ]; then
  heavy_jobs+=("pushed_and_ledger")
fi
if [ "$require_artifact" -eq 1 ]; then
  heavy_jobs+=("artifact")
fi

if [ "${#heavy_jobs[@]}" -le 1 ]; then
  for job in "${heavy_jobs[@]+"${heavy_jobs[@]}"}"; do
    case "$job" in
      sdk_sync) run_sdk_sync_check ;;
      pushed_and_ledger) run_pushed_and_ledger_checks ;;
      artifact) run_artifact_check ;;
    esac
  done
else
  preflight_tmp=$(mktemp -d "${TMPDIR:-/tmp}/og-t3-preflight.XXXXXXXX")
  chmod 700 "$preflight_tmp"
  job_pids=()
  terminate_job_groups() {
    local pid tries
    if [ "${#job_pids[@]}" -eq 0 ]; then
      return 0
    fi
    for pid in "${job_pids[@]}"; do
      kill -TERM -- -"$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
    done
    tries=0
    while [ "$tries" -lt 10 ]; do
      local any_alive=0
      for pid in "${job_pids[@]}"; do
        if kill -0 -- -"$pid" 2>/dev/null || kill -0 "$pid" 2>/dev/null; then
          any_alive=1
          break
        fi
      done
      [ "$any_alive" -eq 0 ] && break
      sleep 0.05
      tries=$((tries + 1))
    done
    for pid in "${job_pids[@]}"; do
      kill -KILL -- -"$pid" 2>/dev/null || kill -KILL "$pid" 2>/dev/null || true
    done
    for pid in "${job_pids[@]}"; do
      wait "$pid" 2>/dev/null || true
    done
    job_pids=()
  }
  cleanup_preflight() {
    terminate_job_groups
    if [ -n "${preflight_tmp:-}" ] && [ -d "$preflight_tmp" ]; then
      rm -rf "$preflight_tmp"
    fi
  }
  trap 'cleanup_preflight' EXIT
  on_preflight_signal() {
    local sig=$1 code=$2
    cleanup_preflight
    trap - "$sig" EXIT
    kill -s "$sig" "$$" 2>/dev/null || exit "$code"
    exit "$code"
  }
  trap 'on_preflight_signal INT 130' INT
  trap 'on_preflight_signal TERM 143' TERM
  trap 'on_preflight_signal HUP 129' HUP

  set -m
  for job in "${heavy_jobs[@]}"; do
    (
      case "$job" in
        sdk_sync) run_sdk_sync_check ;;
        pushed_and_ledger) run_pushed_and_ledger_checks ;;
        artifact) run_artifact_check ;;
      esac
    ) >"$preflight_tmp/$job.out" 2>"$preflight_tmp/$job.err" &
    job_pids+=("$!")
  done
  set +m

  first_fail=0
  for idx in "${!heavy_jobs[@]}"; do
    job="${heavy_jobs[$idx]}"
    pid="${job_pids[$idx]}"
    rc=0
    wait "$pid" || rc=$?
    cat "$preflight_tmp/$job.out"
    cat "$preflight_tmp/$job.err" >&2
    if [ "$rc" -ne 0 ] && [ "$first_fail" -eq 0 ]; then
      first_fail=$rc
    fi
  done
  job_pids=()
  if [ "$first_fail" -ne 0 ]; then
    exit "$first_fail"
  fi
fi

echo "t3code-preflight: ok"
