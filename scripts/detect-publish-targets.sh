#!/usr/bin/env bash
# 基于 Git 变更与 Go 包/文件级依赖图，精确计算本次需要构建或发布的增量目标（单事实来源）。
# 供 make publish-plan、scripts/publish-changed.sh、scripts/pr-prep.sh 与 .github/workflows/images.yml 共用。
#
# 用法：
#   scripts/detect-publish-targets.sh [选项]
#     --base REF              基线提交/引用（未指定时自动推导：相对 origin/main 的 merge-base，或 main 上为 HEAD~1）
#     --head REF              目标提交/引用（默认 HEAD）
#     --merge-base            使用 git merge-base <base> <head> 作为对比起点（PR 分支推荐）
#     --files-file PATH       直接从文件读取变更路径（每行一个，便于单测与 CI 复用）
#     --all                   强制选中全部目标（6 个平台镜像 + runtime + t3-artifact + charts）
#     --targets LIST          显式指定目标（逗号或空格分隔；支持 auto / all / server / gateway / gateway-plugins / node / egress / operator / relay / runtime / t3-artifact / charts）
#     --include-untracked     将工作区未提交/未跟踪改动一并纳入分析（本地提交前预览）
#     --format FMT            输出格式：text（默认）| json | env | github-output
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd -P)

BASE_REF=""
HEAD_REF="HEAD"
USE_MERGE_BASE=0
FILES_FILE=""
FORCE_ALL=0
EXPLICIT_TARGETS=""
INCLUDE_UNTRACKED=0
FORMAT="text"

while [ $# -gt 0 ]; do
  case "$1" in
    --base) BASE_REF=$2; shift 2 ;;
    --head) HEAD_REF=$2; shift 2 ;;
    --merge-base) USE_MERGE_BASE=1; shift ;;
    --files-file) FILES_FILE=$2; shift 2 ;;
    --all) FORCE_ALL=1; shift ;;
    --targets) EXPLICIT_TARGETS=$2; shift 2 ;;
    --include-untracked) INCLUDE_UNTRACKED=1; shift ;;
    --format) FORMAT=$2; shift 2 ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "detect-publish-targets: unknown option: $1" >&2; exit 2 ;;
  esac
done

case "$FORMAT" in
  text|json|env|github-output) ;;
  *) echo "detect-publish-targets: unsupported --format '$FORMAT'" >&2; exit 2 ;;
esac

exec python3 - "$ROOT" "$BASE_REF" "$HEAD_REF" "$USE_MERGE_BASE" "$FILES_FILE" "$FORCE_ALL" "$EXPLICIT_TARGETS" "$INCLUDE_UNTRACKED" "$FORMAT" <<'PY'
import collections
import fnmatch
import json
import os
import re
import shlex
import subprocess
import sys

(
    root,
    base_ref,
    head_ref,
    use_merge_base_s,
    files_file,
    force_all_s,
    explicit_targets_s,
    include_untracked_s,
    fmt,
) = sys.argv[1:10]

use_merge_base = use_merge_base_s == "1"
force_all = force_all_s == "1"
include_untracked = include_untracked_s == "1"

CANONICAL_PLATFORM = ["server", "gateway", "node", "egress", "operator", "relay"]
VALID_PLATFORM = set(CANONICAL_PLATFORM) | {"gateway-plugins"}
VALID_TARGETS = VALID_PLATFORM | {"runtime", "t3-artifact", "charts"}
MOD_PREFIX = "github.com/opengent7/opengent/server/"
ZERO_SHA = "0" * 40


def git(*args, check=True):
    res = subprocess.run(
        ["git", "-C", root, *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if check and res.returncode != 0:
        raise RuntimeError(f"git {' '.join(args)} failed: {res.stderr.strip()}")
    return res


def is_valid_commit(ref):
    if not ref or ref == ZERO_SHA:
        return False
    return git("cat-file", "-e", f"{ref}^{{commit}}", check=False).returncode == 0


_COMMENT_OR_STRING_RE = re.compile(
    r'//[^\n]*|/\*[\s\S]*?\*/|`[^`]*`|"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'',
    re.MULTILINE,
)
_IMPORT_HEADER_TOK_RE = re.compile(
    r'//[^\n]*|/\*[\s\S]*?\*/|`[^`]*`|"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'|[()]|[A-Za-z_][A-Za-z0-9_]*|\.'
)


def strip_go_comments_and_strings(src):
    return _COMMENT_OR_STRING_RE.sub(" ", src)


def parse_go_imports(src):
    if MOD_PREFIX not in src:
        return set()
    imports = set()
    state = "before_package"
    for m in _IMPORT_HEADER_TOK_RE.finditer(src):
        tok = m.group(0)
        c0 = tok[0]
        if c0 == "/" or c0 == "'":
            continue
        if state == "before_package":
            if tok == "package":
                state = "package_name"
            continue
        if state == "package_name":
            state = "top"
            continue
        if state == "top":
            if tok == "import":
                state = "import_head"
                continue
            if tok in ("func", "type", "var", "const"):
                break
            continue
        if state == "import_head":
            if tok == "(":
                state = "import_group"
                continue
            if c0 == '"' or c0 == "`":
                q = tok[1:-1]
                if q.startswith(MOD_PREFIX):
                    imports.add(q[len(MOD_PREFIX) :])
                state = "top"
            continue
        if state == "import_group":
            if tok == ")":
                state = "top"
                continue
            if c0 == '"' or c0 == "`":
                q = tok[1:-1]
                if q.startswith(MOD_PREFIX):
                    imports.add(q[len(MOD_PREFIX) :])
    return imports


def parse_go_embeds(src):
    if "//go:embed " not in src:
        return []
    patterns = []
    for line in src.splitlines():
        s = line.strip()
        if s.startswith("//go:embed "):
            rest = s[len("//go:embed ") :].strip()
            for tok in shlex.split(rest):
                if tok.startswith("all:"):
                    tok = tok[4:]
                if tok:
                    patterns.append(tok)
    return patterns


def is_ignored_go_build(src):
    for line in src.splitlines()[:12]:
        s = line.strip()
        if s.startswith("//go:build"):
            expr = s[len("//go:build") :].strip()
            if expr in ("ignore", "integration", "windows", "darwin", "!linux"):
                return True
        if s.startswith("package "):
            break
    return False


def build_go_graph(needed_shared_pkgs=(), need_embeds=True):
    server_dir = os.path.join(root, "server")
    pkg_imports = collections.defaultdict(set)
    pkg_files = collections.defaultdict(list)
    pkg_embeds = collections.defaultdict(list)
    file_sources = {}
    if not os.path.isdir(server_dir):
        return {}, {}, {}

    track_sources = bool(needed_shared_pkgs)
    for dirpath, dirnames, filenames in os.walk(server_dir):
        dirnames[:] = [d for d in dirnames if not d.startswith(".") and d != "testdata"]
        rel_dir = os.path.relpath(dirpath, server_dir).replace(os.sep, "/")
        if rel_dir == ".":
            rel_dir = ""
        if rel_dir == "test" or rel_dir.startswith("test/"):
            continue
        for fn in sorted(filenames):
            if not fn.endswith(".go") or fn.endswith("_test.go") or fn.endswith("_darwin.go") or fn.endswith("_windows.go"):
                continue
            fp = os.path.join(dirpath, fn)
            with open(fp, encoding="utf-8", errors="ignore") as fh:
                src = fh.read()
            if is_ignored_go_build(src):
                continue
            pkg_files[rel_dir].append(fp)
            if track_sources:
                file_sources[fp] = src
            pkg_imports[rel_dir].update(parse_go_imports(src))
            if need_embeds:
                for pat in parse_go_embeds(src):
                    pkg_embeds[rel_dir].append(pat)

    cmds = ["server", "gateway", "node", "egress", "operator", "relay", "og-init", "runtime-agent"]
    cmd_deps = {}
    for c in cmds:
        start = f"cmd/{c}"
        seen = set()
        stack = [start]
        while stack:
            p = stack.pop()
            if p in seen:
                continue
            seen.add(p)
            for dep in pkg_imports.get(p, ()):
                if dep not in seen:
                    stack.append(dep)
        cmd_deps[c] = seen

    # 对跨组件共享的大包（internal/config、internal/domain）按需做文件/符号级传递闭包分析，
    # 避免修改单个控制面模型文件误触 3.6 GB 的 Runtime 或无关组件。
    shared_file_cmds = {}
    for pkg_rel, pkg_name in (("internal/config", "config"), ("internal/domain", "domain")):
        if pkg_rel not in needed_shared_pkgs:
            continue
        files = sorted(pkg_files.get(pkg_rel, []))
        if not files:
            continue
        file_defs = {}
        file_has_init = {}
        file_tokens = {}
        for fp in files:
            raw = file_sources[fp]
            clean = strip_go_comments_and_strings(raw)
            defs = set()
            # 顶层函数（非方法）
            for m in re.finditer(r"(?m)^func\s+([A-Za-z_][A-Za-z0-9_]*)\s*[\[(]", clean):
                name = m.group(1)
                if name == "init":
                    file_has_init[fp] = True
                else:
                    defs.add(name)
            # 方法归属到接收者类型名，保证引用某类型时会覆盖其所有方法文件
            for m in re.finditer(
                r"(?m)^func\s*\(\s*(?:[A-Za-z_][A-Za-z0-9_]*\s+)?\*?([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\s*\)",
                clean,
            ):
                defs.add(m.group(1))
            for m in re.finditer(r"(?m)^type\s+([A-Za-z_][A-Za-z0-9_]*)\b", clean):
                defs.add(m.group(1))
            for m in re.finditer(r"(?m)^type\s*\(([\s\S]*?)^\s*\)", clean):
                for lm in re.finditer(r"(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)\b", m.group(1)):
                    defs.add(lm.group(1))
            for m in re.finditer(r"(?m)^(?:var|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b", clean):
                defs.add(m.group(1))
            for m in re.finditer(r"(?m)^(?:var|const)\s*\(([\s\S]*?)^\s*\)", clean):
                for lm in re.finditer(
                    r"(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)(?:\s*,|\s+[A-Za-z_*\[\]]|\s*=|\s*$)",
                    m.group(1),
                ):
                    tok = lm.group(1)
                    if tok != "_":
                        defs.add(tok)
            file_defs[fp] = defs
            file_tokens[fp] = set(re.findall(r"\b[A-Za-z_][A-Za-z0-9_]*\b", clean))

        sym_to_files = collections.defaultdict(set)
        for fp, defs in file_defs.items():
            for s in defs:
                sym_to_files[s].add(fp)

        intra_deps = collections.defaultdict(set)
        for fp, toks in file_tokens.items():
            for t in toks:
                for def_fp in sym_to_files.get(t, ()):
                    if def_fp != fp:
                        intra_deps[fp].add(def_fp)

        pkg_used_files = {}
        for p, pfiles in pkg_files.items():
            if p == pkg_rel or pkg_rel not in pkg_imports.get(p, ()):
                continue
            used = set()
            for fp in pfiles:
                raw = file_sources[fp]
                alias = pkg_name
                m = re.search(
                    rf'(?m)^\s*([A-Za-z_][A-Za-z0-9_]*|\.)\s+"{re.escape(MOD_PREFIX + pkg_rel)}"',
                    raw,
                )
                clean = strip_go_comments_and_strings(raw)
                if m and m.group(1) == ".":
                    used.update(files)
                    break
                if m:
                    alias = m.group(1)
                for sm in re.finditer(rf"\b{re.escape(alias)}\.([A-Za-z_][A-Za-z0-9_]*)\b", clean):
                    used.update(sym_to_files.get(sm.group(1), ()))
            for fp, has_init in file_has_init.items():
                if has_init:
                    used.add(fp)
            stack = list(used)
            while stack:
                cur = stack.pop()
                for dep in intra_deps.get(cur, ()):
                    if dep not in used:
                        used.add(dep)
                        stack.append(dep)
            pkg_used_files[p] = used

        all_importers = {c for c in cmds if pkg_rel in cmd_deps[c]}
        for fp in files:
            rel_repo = os.path.relpath(fp, root).replace(os.sep, "/")
            matched_cmds = set()
            if file_has_init.get(fp) or not file_defs.get(fp):
                matched_cmds = set(all_importers)
            else:
                for c in cmds:
                    for p in cmd_deps[c]:
                        if fp in pkg_used_files.get(p, ()):
                            matched_cmds.add(c)
                            break
            shared_file_cmds[rel_repo] = matched_cmds

    return cmd_deps, pkg_embeds, shared_file_cmds


def is_test_or_doc_path(path):
    base = os.path.basename(path)
    if path.startswith("docs/") or base.endswith(".md") or path in ("LICENSE", "CODE_OF_CONDUCT.md", "SECURITY.md"):
        return True
    if path.endswith("_test.go") or path == "server/test" or path.startswith("server/test/"):
        return True
    if path.startswith("admin-web/e2e/") or path.startswith("admin-web/e2e-live/"):
        return True
    if re.search(r"\.(test|spec)\.[cm]?[jt]sx?$", base):
        return True
    return False


def match_embed(pkg_rel, sub_path, patterns):
    for pat in patterns:
        norm = pat.rstrip("/")
        if fnmatch.fnmatch(sub_path, pat) or sub_path == norm or sub_path.startswith(norm + "/"):
            return True
    return False


def cmd_to_targets(cmd_name):
    if cmd_name in ("og-init", "runtime-agent"):
        return ["runtime"]
    if cmd_name in CANONICAL_PLATFORM:
        return [cmd_name]
    return []


# --- 1. 处理显式 --all / --targets ---
explicit_mode = None
explicit_list = []
if force_all:
    explicit_mode = "all"
elif explicit_targets_s:
    raw_tokens = [t.strip() for t in re.split(r"[\s,]+", explicit_targets_s.strip()) if t.strip()]
    if raw_tokens == ["all"]:
        explicit_mode = "all"
    elif raw_tokens == ["auto"]:
        explicit_mode = None
    elif raw_tokens == ["none"]:
        explicit_mode = "explicit"
        explicit_list = []
    else:
        for t in raw_tokens:
            if t not in VALID_TARGETS:
                sys.stderr.write(
                    f"detect-publish-targets: unknown target '{t}' (valid: auto, all, none, {', '.join(sorted(VALID_TARGETS))})\n"
                )
                sys.exit(2)
        explicit_mode = "explicit"
        explicit_list = raw_tokens

reasons = collections.defaultdict(list)
changed_files = []
resolved_base = ""
fallback_reason = ""
need_sdk_sync = False
need_api_compat = False
need_desktop = False

def add_target(target, reason):
    if reason not in reasons[target]:
        reasons[target].append(reason)

if explicit_mode == "all":
    for c in CANONICAL_PLATFORM:
        add_target(c, "--all")
    add_target("runtime", "--all")
    add_target("t3-artifact", "--all")
    add_target("charts", "--all")
elif explicit_mode == "explicit":
    for t in explicit_list:
        add_target(t, "--targets")
else:
    # --- 2. 收集变更文件列表 ---
    if files_file:
        with open(files_file, encoding="utf-8") as fh:
            changed_files = [line.strip() for line in fh if line.strip()]
        resolved_base = f"files:{files_file}"
    else:
        if not is_valid_commit(head_ref):
            sys.stderr.write(f"detect-publish-targets: invalid --head ref '{head_ref}'\n")
            sys.exit(2)
        head_sha = git("rev-parse", f"{head_ref}^{{commit}}").stdout.strip()

        if base_ref:
            if not is_valid_commit(base_ref):
                fallback_reason = f"base ref '{base_ref}' not reachable in local git history; falling back to all targets"
            else:
                if use_merge_base:
                    mb = git("merge-base", base_ref, head_sha, check=False)
                    if mb.returncode == 0 and mb.stdout.strip():
                        resolved_base = mb.stdout.strip()
                    else:
                        fallback_reason = f"cannot compute merge-base between '{base_ref}' and '{head_ref}'; falling back to all targets"
                else:
                    resolved_base = git("rev-parse", f"{base_ref}^{{commit}}").stdout.strip()
        else:
            # 自动推导基线：优先用相对 origin/main 的 merge-base（当分支领先 origin/main 时），否则用 HEAD~1。
            origin_main = git("rev-parse", "--verify", "--quiet", "origin/main^{commit}", check=False)
            if origin_main.returncode == 0:
                mb = git("merge-base", origin_main.stdout.strip(), head_sha, check=False)
                if mb.returncode == 0 and mb.stdout.strip() and mb.stdout.strip() != head_sha:
                    resolved_base = mb.stdout.strip()
            if not resolved_base:
                parent = git("rev-parse", "--verify", "--quiet", f"{head_sha}~1^{{commit}}", check=False)
                if parent.returncode == 0 and parent.stdout.strip():
                    resolved_base = parent.stdout.strip()
                else:
                    fallback_reason = "no parent commit available for diff; falling back to all targets"

        if not fallback_reason:
            diff_out = git("diff", "--name-only", resolved_base, head_sha).stdout
            file_set = {line.strip() for line in diff_out.splitlines() if line.strip()}
            if include_untracked:
                wt_diff = git("diff", "--name-only", head_sha).stdout
                for line in wt_diff.splitlines():
                    if line.strip():
                        file_set.add(line.strip())
                untracked = git("ls-files", "--others", "--exclude-standard").stdout
                for line in untracked.splitlines():
                    if line.strip():
                        file_set.add(line.strip())
            changed_files = sorted(file_set)

    if fallback_reason:
        for c in CANONICAL_PLATFORM:
            add_target(c, fallback_reason)
        add_target("runtime", fallback_reason)
        add_target("t3-artifact", fallback_reason)
        add_target("charts", fallback_reason)
    else:
        server_graph_paths = [
            p
            for p in changed_files
            if p.startswith("server/")
            and not is_test_or_doc_path(p)
            and p not in ("server/go.mod", "server/go.sum")
        ]
        if server_graph_paths:
            need_embeds = any(not p.endswith(".go") for p in server_graph_paths)
            needed_shared_pkgs = set()
            for p in server_graph_paths:
                if p.endswith(".go"):
                    pkg_rel = os.path.dirname(p[len("server/") :]).replace("\\", "/")
                    if pkg_rel in ("internal/config", "internal/domain"):
                        needed_shared_pkgs.add(pkg_rel)
            cmd_deps, pkg_embeds, shared_file_cmds = build_go_graph(
                needed_shared_pkgs=needed_shared_pkgs,
                need_embeds=need_embeds,
            )
        else:
            cmd_deps, pkg_embeds, shared_file_cmds = {}, {}, {}
        all_cmds = list(cmd_deps.keys())

        for path in changed_files:
            if path == "server/api/openapi.yaml":
                need_api_compat = True

            if path == "t3code":
                add_target("t3-artifact", path)
                add_target("gateway", f"{path} (user-web)")
                add_target("runtime", f"{path} (t3 cli)")
                need_sdk_sync = True
                need_desktop = True
                continue

            if path in ("scripts/desktop-dev-signing.sh", "scripts/desktop-dev-signing.ps1"):
                need_desktop = True
                continue

            if path == "scripts/package-charts.sh":
                add_target("charts", path)
                continue

            if is_test_or_doc_path(path):
                continue

            if path in ("runtime/t3/build.Dockerfile", "scripts/build-t3-runtime.sh", "scripts/publish-t3-runtime.sh"):
                add_target("t3-artifact", path)
                add_target("gateway", f"{path} (t3 user-web artifact)")
                add_target("runtime", f"{path} (t3 cli artifact)")
                continue

            if path == "scripts/t3-version.sh":
                add_target("t3-artifact", path)
                add_target("runtime", path)
                continue

            if path in ("scripts/build-runtime-multiarch.sh", "scripts/fetch-t3-runtime.sh"):
                add_target("runtime", path)
                continue

            if path.startswith("runtime/"):
                if not path.startswith("runtime/t3/") and not path.startswith("runtime/.build/"):
                    add_target("runtime", path)
                continue

            if path in ("deploy/docker/Dockerfile", "deploy/docker/docker-bake.hcl", "scripts/build-image-binaries.sh"):
                for c in CANONICAL_PLATFORM:
                    add_target(c, path)
                continue

            if path in ("deploy/scripts/install-node.sh", "deploy/scripts/uninstall-node.sh"):
                add_target("gateway", f"{path} (gateway install asset)")
                continue

            if path.startswith("deploy/helm/opengent-operator/"):
                add_target("gateway", f"{path} (embedded operator chart)")
                add_target("charts", path)
                continue

            if path.startswith("deploy/helm/opengent/"):
                add_target("charts", path)
                continue

            if path.startswith("admin-web/"):
                add_target("gateway", f"{path} (admin-web)")
                continue

            if path.startswith("sdk/typescript/"):
                add_target("gateway", f"{path} (admin-web sdk)")
                need_sdk_sync = True
                continue

            if path in ("package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "scripts/precompress-static.mjs") or path.startswith("patches/"):
                add_target("gateway", f"{path} (web build)")
                continue

            if path in ("server/go.mod", "server/go.sum"):
                for c in CANONICAL_PLATFORM:
                    add_target(c, path)
                add_target("runtime", path)
                continue

            if path.startswith("server/"):
                rel_server = path[len("server/") :]
                pkg_rel = os.path.dirname(rel_server).replace("\\", "/")
                matched_cmds = set()

                if path.endswith(".go"):
                    if pkg_rel in ("internal/config", "internal/domain"):
                        if path in shared_file_cmds:
                            matched_cmds.update(shared_file_cmds[path])
                        else:
                            # 已删除或未能解析的新文件：保守回退到该包的全部引用组件。
                            for c in all_cmds:
                                if pkg_rel in cmd_deps.get(c, ()):
                                    matched_cmds.add(c)
                    else:
                        for c in all_cmds:
                            if pkg_rel in cmd_deps.get(c, ()):
                                matched_cmds.add(c)
                else:
                    # 非 .go 文件：检查是否被任何生产包的 //go:embed 嵌入。
                    for embed_pkg, patterns in pkg_embeds.items():
                        prefix = (embed_pkg + "/") if embed_pkg else ""
                        if not rel_server.startswith(prefix):
                            continue
                        sub_path = rel_server[len(prefix) :]
                        if match_embed(embed_pkg, sub_path, patterns):
                            for c in all_cmds:
                                if embed_pkg in cmd_deps.get(c, ()):
                                    matched_cmds.add(c)

                for c in matched_cmds:
                    for t in cmd_to_targets(c):
                        add_target(t, path)

        # 版本耦合传播（确保同版本号的默认镜像引用不指向旧版）：
        # - egress 变更 → node（默认拉取 egress:<version>）、server（默认 K8s egress:<version>）、gateway（内置 node 与 operator chart）
        # - operator 变更 → server（默认 K8s operator:<version>）、gateway（内置 operator chart）
        # - node 变更 → gateway（内置 /opt/opengent/install/opengent-node-linux-*）
        if "egress" in reasons:
            add_target("node", "coupled:egress (default egress:<version>)")
            add_target("server", "coupled:egress (default K8s egress:<version>)")
            add_target("gateway", "coupled:egress (embedded operator chart & node)")
        if "operator" in reasons:
            add_target("server", "coupled:operator (default K8s operator:<version>)")
            add_target("gateway", "coupled:operator (embedded operator chart)")
        if "node" in reasons:
            add_target("gateway", "coupled:node (embedded node install binaries)")

# 规范排序输出
platform_targets = [c for c in CANONICAL_PLATFORM if c in reasons]
if "gateway-plugins" in reasons:
    platform_targets.append("gateway-plugins")
alias_targets = [c for c in CANONICAL_PLATFORM if c not in reasons]
need_runtime = "runtime" in reasons
need_t3_artifact = "t3-artifact" in reasons
need_charts = "charts" in reasons
need_qemu = "node" in platform_targets
need_t3_for_gateway = ("gateway" in platform_targets) or ("gateway-plugins" in platform_targets)
has_any_image = bool(platform_targets) or need_runtime or need_t3_artifact

skipped_targets = list(alias_targets)
if not need_runtime:
    skipped_targets.append("runtime")
if not need_t3_artifact:
    skipped_targets.append("t3-artifact")

result = {
    "base": resolved_base,
    "head": head_ref,
    "fallback_reason": fallback_reason,
    "changed_files_count": len(changed_files),
    "changed_files": changed_files,
    "platform_targets": platform_targets,
    "alias_targets": alias_targets,
    "skipped_targets": skipped_targets,
    "need_t3_artifact": need_t3_artifact,
    "need_runtime": need_runtime,
    "need_charts": need_charts,
    "need_desktop": need_desktop,
    "need_qemu": need_qemu,
    "need_t3_for_gateway": need_t3_for_gateway,
    "need_sdk_sync": need_sdk_sync,
    "need_api_compat": need_api_compat,
    "has_any_image": has_any_image,
    "reasons": {k: reasons[k] for k in sorted(reasons)},
}

if fmt == "json":
    print(json.dumps(result, ensure_ascii=False, indent=2))
elif fmt == "env":
    def b(v):
        return "1" if v else "0"
    print(f"BASE_RESOLVED={shlex.quote(resolved_base)}")
    print(f"FALLBACK_REASON={shlex.quote(fallback_reason)}")
    print(f"CHANGED_FILES_COUNT={len(changed_files)}")
    print(f"PLATFORM_TARGETS={shlex.quote(' '.join(platform_targets))}")
    print(f"ALIAS_TARGETS={shlex.quote(' '.join(alias_targets))}")
    print(f"SKIPPED_TARGETS={shlex.quote(' '.join(skipped_targets))}")
    print(f"NEED_T3_ARTIFACT={b(need_t3_artifact)}")
    print(f"NEED_RUNTIME={b(need_runtime)}")
    print(f"NEED_CHARTS={b(need_charts)}")
    print(f"NEED_DESKTOP={b(need_desktop)}")
    print(f"NEED_QEMU={b(need_qemu)}")
    print(f"NEED_T3_FOR_GATEWAY={b(need_t3_for_gateway)}")
    print(f"NEED_SDK_SYNC={b(need_sdk_sync)}")
    print(f"NEED_API_COMPAT={b(need_api_compat)}")
    print(f"HAS_ANY_IMAGE={b(has_any_image)}")
elif fmt == "github-output":
    def tf(v):
        return "true" if v else "false"
    print(f"platform_targets={' '.join(platform_targets)}")
    print(f"alias_targets={' '.join(alias_targets)}")
    print(f"need_platform={tf(bool(platform_targets))}")
    print(f"need_t3_artifact={tf(need_t3_artifact)}")
    print(f"need_runtime={tf(need_runtime)}")
    print(f"need_charts={tf(need_charts)}")
    print(f"need_qemu={tf(need_qemu)}")
    print(f"need_t3_for_gateway={tf(need_t3_for_gateway)}")
    print(f"has_any_image={tf(has_any_image)}")
    print(f"fallback_reason={fallback_reason}")
else:
    base_label = resolved_base[:10] if re.fullmatch(r"[0-9a-f]{40}", resolved_base) else (resolved_base or "explicit")
    print(f"==> publish-plan: base={base_label} head={head_ref} changed_files={len(changed_files)}")
    if fallback_reason:
        print(f"    fallback : {fallback_reason}")
    active_all = []
    if need_t3_artifact:
        active_all.append("t3-artifact")
    active_all.extend(platform_targets)
    if need_runtime:
        active_all.append("runtime")
    if need_charts:
        active_all.append("charts")
    print(f"    publish  : {', '.join(active_all) if active_all else 'none (0 images to build/push)'}")
    print(f"    skip     : {', '.join(skipped_targets) if skipped_targets else 'none'}")
    if active_all:
        print("    triggers :")
        for t in active_all:
            items = reasons.get(t, [])
            preview = ", ".join(items[:5])
            if len(items) > 5:
                preview += f", ... (+{len(items) - 5} more)"
            print(f"      - {t}: {preview}")
    notes = []
    if need_sdk_sync:
        notes.append("t3code SDK sync check (make t3code-sdk CHECK=1)")
    if need_api_compat:
        notes.append("OpenAPI compatibility check (make api-compat)")
    if need_desktop:
        notes.append("desktop installers changed (build separately per docs/runtime/dev-desktop-release.md)")
    if notes:
        print("    notes    :")
        for n in notes:
            print(f"      - {n}")
PY
