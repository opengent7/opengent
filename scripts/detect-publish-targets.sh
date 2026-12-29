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
import unicodedata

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


def _is_go_ident_start(ch):
    if ("a" <= ch <= "z") or ("A" <= ch <= "Z") or ch == "_":
        return True
    return ord(ch) >= 128 and unicodedata.category(ch)[0] == "L"


def _is_go_ident_cont(ch):
    if ("a" <= ch <= "z") or ("A" <= ch <= "Z") or ("0" <= ch <= "9") or ch == "_":
        return True
    if ord(ch) < 128:
        return False
    cat = unicodedata.category(ch)
    return cat[0] == "L" or cat == "Nd"


def _scan_go_interpreted_string(src, start):
    n = len(src)
    i = start + 1
    out = []
    while i < n:
        ch = src[i]
        if ch == '"':
            return "".join(out), i + 1, True
        if ch == "\n":
            return "", i, False
        if ch == "\\":
            i += 1
            if i >= n:
                return "", i, False
            esc = src[i]
            simple = {
                "a": "\a",
                "b": "\b",
                "f": "\f",
                "n": "\n",
                "r": "\r",
                "t": "\t",
                "v": "\v",
                "\\": "\\",
                '"': '"',
            }
            if esc in simple:
                out.append(simple[esc])
                i += 1
            elif esc == "x" and i + 2 < n:
                try:
                    out.append(chr(int(src[i + 1 : i + 3], 16)))
                except ValueError:
                    return "", i, False
                i += 3
            elif esc == "u" and i + 4 < n:
                try:
                    out.append(chr(int(src[i + 1 : i + 5], 16)))
                except ValueError:
                    return "", i, False
                i += 5
            elif esc == "U" and i + 8 < n:
                try:
                    cp = int(src[i + 1 : i + 9], 16)
                    if cp > 0x10FFFF:
                        return "", i, False
                    out.append(chr(cp))
                except ValueError:
                    return "", i, False
                i += 9
            elif "0" <= esc <= "7" and i + 2 < n and all("0" <= c <= "7" for c in src[i : i + 3]):
                val = int(src[i : i + 3], 8)
                if val > 255:
                    return "", i, False
                out.append(chr(val))
                i += 3
            else:
                return "", i, False
            continue
        out.append(ch)
        i += 1
    return "", n, False


def _scan_go_rune(src, start):
    n = len(src)
    i = start + 1
    while i < n:
        ch = src[i]
        if ch == "'":
            return i + 1, True
        if ch == "\n":
            return i, False
        if ch == "\\":
            i += 2
            continue
        i += 1
    return n, False


def strip_go_comments_and_strings(src):
    if src.startswith("\ufeff"):
        src = src[1:]
    out = []
    n = len(src)
    i = 0
    while i < n:
        ch = src[i]
        nxt = src[i + 1] if i + 1 < n else ""
        if ch == "/" and nxt == "/":
            i += 2
            while i < n and src[i] != "\n":
                i += 1
            out.append(" ")
            continue
        if ch == "/" and nxt == "*":
            end = src.find("*/", i + 2)
            if end < 0:
                return None
            out.append(" ")
            i = end + 2
            continue
        if ch == "`":
            end = src.find("`", i + 1)
            if end < 0:
                return None
            out.append(" ")
            i = end + 1
            continue
        if ch == '"':
            _, next_i, ok = _scan_go_interpreted_string(src, i)
            if not ok:
                return None
            out.append(" ")
            i = next_i
            continue
        if ch == "'":
            next_i, ok = _scan_go_rune(src, i)
            if not ok:
                return None
            out.append(" ")
            i = next_i
            continue
        out.append(ch)
        i += 1
    return "".join(out)


def parse_go_header_imports(src):
    if src.startswith("\ufeff"):
        src = src[1:]
    n = len(src)
    i = 0

    def next_token():
        nonlocal i
        while i < n:
            ch = src[i]
            if ch in (" ", "\t", "\r", "\n"):
                i += 1
                continue
            if ch == "/" and i + 1 < n and src[i + 1] == "/":
                i += 2
                while i < n and src[i] != "\n":
                    i += 1
                continue
            if ch == "/" and i + 1 < n and src[i + 1] == "*":
                end = src.find("*/", i + 2)
                if end < 0:
                    return ("error", "unterminated block comment")
                i = end + 2
                continue
            if ch == "`":
                end = src.find("`", i + 1)
                if end < 0:
                    return ("error", "unterminated raw string")
                val = src[i + 1 : end].replace("\r", "")
                i = end + 1
                return ("string", val)
            if ch == '"':
                val, next_i, ok = _scan_go_interpreted_string(src, i)
                if not ok:
                    return ("error", "invalid string literal")
                i = next_i
                return ("string", val)
            if ch == "'":
                next_i, ok = _scan_go_rune(src, i)
                if not ok:
                    return ("error", "invalid rune literal")
                i = next_i
                return ("rune", "")
            if ch in ("(", ")", ";", "."):
                i += 1
                return ("punct", ch)
            if _is_go_ident_start(ch):
                start = i
                i += 1
                while i < n and _is_go_ident_cont(src[i]):
                    i += 1
                return ("ident", src[start:i])
            i += 1
            return ("other", ch)
        return ("eof", "")

    def record(path_val, alias):
        if path_val.startswith(MOD_PREFIX):
            import_aliases.append((path_val[len(MOD_PREFIX) :], alias))

    import_aliases = []

    tok = next_token()
    if tok != ("ident", "package"):
        return [], False
    pkg_tok = next_token()
    if pkg_tok[0] != "ident" or pkg_tok[1] in ("package", "import", "func", "type", "var", "const"):
        return [], False

    while True:
        tok = next_token()
        while tok == ("punct", ";"):
            tok = next_token()
        if tok[0] == "eof":
            return import_aliases, True
        if tok[0] == "error":
            return [], False
        if tok[0] == "ident" and tok[1] in ("func", "type", "var", "const"):
            return import_aliases, True
        if tok != ("ident", "import"):
            return [], False

        nxt = next_token()
        if nxt[0] == "error":
            return [], False
        if nxt == ("punct", "("):
            while True:
                item = next_token()
                while item == ("punct", ";"):
                    item = next_token()
                if item[0] == "error" or item[0] == "eof":
                    return [], False
                if item == ("punct", ")"):
                    break
                alias = None
                if item == ("punct", ".") or item[0] == "ident":
                    alias = item[1]
                    item = next_token()
                if item[0] != "string":
                    return [], False
                record(item[1], alias)
        else:
            alias = None
            if nxt == ("punct", ".") or nxt[0] == "ident":
                alias = nxt[1]
                nxt = next_token()
            if nxt[0] != "string":
                return [], False
            record(nxt[1], alias)


_GO_KEYWORDS = frozenset({
    "break", "case", "chan", "const", "continue",
    "default", "defer", "else", "fallthrough", "for",
    "func", "go", "goto", "if", "import",
    "interface", "map", "package", "range", "return",
    "select", "struct", "switch", "type", "var",
})
_GO_ASI_KEYWORDS = frozenset({"break", "continue", "fallthrough", "return"})


_PURE_VAR_CONSTRUCTORS = frozenset({
    ("errors", "New"),
    ("fmt", "Errorf"),
    ("regexp", "MustCompile"),
    ("net/netip", "MustParsePrefix"),
    ("net/netip", "MustParseAddr"),
    ("math/big", "NewRat"),
    ("math/big", "NewInt"),
    ("time", "Date"),
    ("golang.org/x/net/idna", "New"),
    ("golang.org/x/net/idna", "MapForLookup"),
    ("golang.org/x/net/idna", "StrictDomainName"),
    ("golang.org/x/net/idna", "CheckHyphens"),
    ("golang.org/x/net/idna", "BidiRule"),
})
_PURE_GO_BUILTINS = frozenset({
    "bool", "byte", "rune", "string",
    "int", "int8", "int16", "int32", "int64",
    "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
    "float32", "float64", "complex64", "complex128",
    "append", "make", "new", "len", "cap", "complex", "real", "imag", "min", "max",
})
_HEX_DIGITS = frozenset("0123456789abcdefABCDEF")


def _token_triggers_asi(tok):
    kind, val = tok
    if kind in ("ident", "lit"):
        return True
    if kind == "kw" and val in _GO_ASI_KEYWORDS:
        return True
    if kind == "punct" and val in (")", "]", "}"):
        return True
    if kind == "op" and val in ("++", "--"):
        return True
    return False


def tokenize_go_with_asi(src):
    if src.startswith("\ufeff"):
        src = src[1:]
    tokens = []
    n = len(src)
    i = 0

    def maybe_asi():
        if tokens and _token_triggers_asi(tokens[-1]):
            tokens.append(("semi", ";"))

    while i < n:
        ch = src[i]
        if ch in (" ", "\t", "\r"):
            i += 1
            continue
        if ch == "\n":
            maybe_asi()
            i += 1
            continue
        if ch == "/" and i + 1 < n and src[i + 1] == "/":
            i += 2
            while i < n and src[i] != "\n":
                i += 1
            continue
        if ch == "/" and i + 1 < n and src[i + 1] == "*":
            end = src.find("*/", i + 2)
            if end < 0:
                return None
            if "\n" in src[i + 2 : end]:
                maybe_asi()
            i = end + 2
            continue
        if ch == "`":
            end = src.find("`", i + 1)
            if end < 0:
                return None
            tokens.append(("lit", src[i + 1 : end].replace("\r", "")))
            i = end + 1
            continue
        if ch == '"':
            val, next_i, ok = _scan_go_interpreted_string(src, i)
            if not ok:
                return None
            tokens.append(("lit", val))
            i = next_i
            continue
        if ch == "'":
            next_i, ok = _scan_go_rune(src, i)
            if not ok:
                return None
            tokens.append(("lit", ""))
            i = next_i
            continue
        if ch.isdigit() or (ch == "." and i + 1 < n and src[i + 1].isdigit()):
            if ch == "0" and i + 1 < n and src[i + 1] in ("x", "X"):
                i += 2
                while i < n and (src[i] in _HEX_DIGITS or src[i] in ("_", ".")):
                    i += 1
                if i < n and src[i] in ("p", "P"):
                    if i + 2 < n and src[i + 1] in ("+", "-") and src[i + 2].isdigit():
                        i += 3
                        while i < n and (src[i].isdigit() or src[i] == "_"):
                            i += 1
                    elif i + 1 < n and src[i + 1].isdigit():
                        i += 2
                        while i < n and (src[i].isdigit() or src[i] == "_"):
                            i += 1
            elif ch == "0" and i + 1 < n and src[i + 1] in ("b", "B"):
                i += 2
                while i < n and src[i] in ("0", "1", "_"):
                    i += 1
            elif ch == "0" and i + 1 < n and src[i + 1] in ("o", "O"):
                i += 2
                while i < n and (src[i] in "01234567" or src[i] == "_"):
                    i += 1
            else:
                if ch == ".":
                    i += 1
                while i < n and (src[i].isdigit() or src[i] == "_"):
                    i += 1
                if i < n and src[i] == ".":
                    i += 1
                    while i < n and (src[i].isdigit() or src[i] == "_"):
                        i += 1
                if i < n and src[i] in ("e", "E"):
                    if i + 2 < n and src[i + 1] in ("+", "-") and src[i + 2].isdigit():
                        i += 3
                        while i < n and (src[i].isdigit() or src[i] == "_"):
                            i += 1
                    elif i + 1 < n and src[i + 1].isdigit():
                        i += 2
                        while i < n and (src[i].isdigit() or src[i] == "_"):
                            i += 1
            if i < n and src[i] == "i" and (i + 1 >= n or not _is_go_ident_cont(src[i + 1])):
                i += 1
            tokens.append(("lit", ""))
            continue
        if _is_go_ident_start(ch):
            start = i
            i += 1
            while i < n and _is_go_ident_cont(src[i]):
                i += 1
            word = src[start:i]
            tokens.append(("kw" if word in _GO_KEYWORDS else "ident", word))
            continue
        if ch == ";":
            tokens.append(("semi", ";"))
            i += 1
            continue
        if ch == "." and src[i : i + 3] == "...":
            tokens.append(("op", "..."))
            i += 3
            continue
        if i + 1 < n:
            two = src[i : i + 2]
            if two in ("++", "--", "<-"):
                tokens.append(("op", two))
                i += 2
                continue
        if ch in ("(", ")", "[", "]", "{", "}", ",", "."):
            tokens.append(("punct", ch))
            i += 1
            continue
        tokens.append(("op", ch))
        i += 1

    maybe_asi()
    return tokens


def extract_go_top_level_defs(src):
    tokens = tokenize_go_with_asi(src)
    if tokens is None:
        return set(), False, set(), False

    defs = set()
    has_init = False
    ident_tokens = {val for kind, val in tokens if kind == "ident"}
    import_aliases = {}
    n = len(tokens)
    matching = {"(": ")", "[": "]", "{": "}"}

    def record_import_spec(spec_toks):
        if len(spec_toks) == 1 and spec_toks[0][0] == "lit" and spec_toks[0][1]:
            imp_path = spec_toks[0][1]
            alias = imp_path.rsplit("/", 1)[-1]
            import_aliases[alias] = imp_path
        elif len(spec_toks) == 2 and spec_toks[1][0] == "lit" and spec_toks[1][1]:
            alias_tok = spec_toks[0]
            if alias_tok[0] == "ident" and alias_tok[1] != "_":
                import_aliases[alias_tok[1]] = spec_toks[1][1]

    def skip_balanced_in(toks, idx):
        m = len(toks)
        if idx >= m or toks[idx][0] != "punct" or toks[idx][1] not in matching:
            return -1
        stack = [matching[toks[idx][1]]]
        j = idx + 1
        while j < m and stack:
            tk, tv = toks[j]
            if tk == "punct":
                if tv in matching:
                    stack.append(matching[tv])
                elif tv in (")", "]", "}"):
                    if stack[-1] != tv:
                        return -1
                    stack.pop()
            j += 1
        return j if not stack else -1

    def skip_go_type(toks, idx):
        m = len(toks)
        if idx >= m:
            return -1
        tk, tv = toks[idx]
        if tk == "op" and tv == "*":
            return skip_go_type(toks, idx + 1)
        if tk == "punct" and tv == "[":
            end_br = skip_balanced_in(toks, idx)
            return skip_go_type(toks, end_br) if end_br >= 0 else -1
        if tk == "op" and tv == "<-":
            if idx + 1 < m and toks[idx + 1] == ("kw", "chan"):
                return skip_go_type(toks, idx + 2)
            return -1
        if tk == "kw" and tv == "chan":
            nxt = idx + 1
            if nxt < m and toks[nxt] == ("op", "<-"):
                nxt += 1
            return skip_go_type(toks, nxt)
        if tk == "kw" and tv == "map":
            end_br = skip_balanced_in(toks, idx + 1)
            return skip_go_type(toks, end_br) if end_br >= 0 else -1
        if tk == "kw" and tv in ("struct", "interface"):
            return skip_balanced_in(toks, idx + 1)
        if tk == "kw" and tv == "func":
            return skip_func_sig(toks, idx + 1)
        if tk == "punct" and tv == "(":
            return skip_balanced_in(toks, idx)
        if tk == "ident":
            j = idx + 1
            if j + 1 < m and toks[j] == ("punct", ".") and toks[j + 1][0] == "ident":
                j += 2
            if j < m and toks[j] == ("punct", "["):
                j = skip_balanced_in(toks, j)
                if j < 0:
                    return -1
            return j
        return -1

    def skip_func_sig(toks, idx):
        j = skip_balanced_in(toks, idx)
        if j < 0:
            return -1
        m = len(toks)
        if j >= m or toks[j] in (
            ("punct", "{"),
            ("punct", ","),
            ("punct", ")"),
            ("punct", "]"),
            ("punct", "}"),
            ("semi", ";"),
            ("op", "="),
        ):
            return j
        res_end = skip_go_type(toks, j)
        return res_end if res_end >= 0 else j

    def rhs_has_impure_call(rhs_toks, has_blank_lhs):
        m = len(rhs_toks)
        k = 0
        while k < m:
            tk, tv = rhs_toks[k]
            if tk == "kw" and tv == "func":
                prev_tok = rhs_toks[k - 1] if k > 0 else None
                is_type_context = prev_tok in (
                    ("punct", "]"),
                    ("op", "*"),
                    ("kw", "chan"),
                    ("op", "<-"),
                )
                sig_end = skip_func_sig(rhs_toks, k + 1)
                if sig_end < 0:
                    return True
                if not is_type_context and sig_end < m and rhs_toks[sig_end] == ("punct", "{"):
                    body_end = skip_balanced_in(rhs_toks, sig_end)
                    if body_end < 0:
                        return True
                    if body_end < m and rhs_toks[body_end] == ("punct", "("):
                        return True
                    k = body_end
                    continue
                # Function type (e.g. `[]func()`, `make([]func(), register())`, `[]func(){ makeFn() }`):
                # advance only past the signature so trailing args / composite literal elements are still scanned.
                k = sig_end
                continue
            if tk == "punct" and tv == "(" and k > 0:
                pk, pv = rhs_toks[k - 1]
                if pk == "ident":
                    if k >= 3 and rhs_toks[k - 2] == ("punct", ".") and rhs_toks[k - 3][0] == "ident":
                        pkg_alias = rhs_toks[k - 3][1]
                        imp_path = import_aliases.get(pkg_alias)
                        if has_blank_lhs or (imp_path, pv) not in _PURE_VAR_CONSTRUCTORS:
                            return True
                    else:
                        if has_blank_lhs or pv not in _PURE_GO_BUILTINS:
                            return True
                elif pk == "punct" and pv in ("]", "}"):
                    return True
                elif pk == "punct" and pv == ")":
                    # Distinguish pointer type conversion `(*T)(nil)` from chained call `fn()()`.
                    pdepth = 1
                    back = k - 2
                    while back >= 0 and pdepth > 0:
                        if rhs_toks[back] == ("punct", ")"):
                            pdepth += 1
                        elif rhs_toks[back] == ("punct", "("):
                            pdepth -= 1
                        back -= 1
                    open_idx = back + 1
                    is_ptr_conv = (
                        pdepth == 0
                        and open_idx + 1 < k - 1
                        and rhs_toks[open_idx + 1] == ("op", "*")
                        and (open_idx == 0 or rhs_toks[open_idx - 1][0] != "ident")
                    )
                    if not is_ptr_conv:
                        return True
            k += 1
        return False

    def skip_balanced(start_idx):
        if start_idx >= n or tokens[start_idx][0] != "punct" or tokens[start_idx][1] not in matching:
            return -1
        stack = [matching[tokens[start_idx][1]]]
        j = start_idx + 1
        while j < n and stack:
            kind, val = tokens[j]
            if kind == "punct":
                if val in matching:
                    stack.append(matching[val])
                elif val in (")", "]", "}"):
                    if stack[-1] != val:
                        return -1
                    stack.pop()
            j += 1
        return j if not stack else -1

    def skip_to_semi(start_idx, in_group=False):
        stack = []
        j = start_idx
        while j < n:
            kind, val = tokens[j]
            if not stack:
                if kind == "semi":
                    return j + 1
                if in_group and kind == "punct" and val == ")":
                    return j
            if kind == "punct":
                if val in matching:
                    stack.append(matching[val])
                elif val in (")", "]", "}"):
                    if not stack or stack[-1] != val:
                        return -1
                    stack.pop()
            j += 1
        return j if not stack else -1

    def parse_value_spec(idx, in_group, is_var=False):
        nonlocal has_init
        if idx >= n or tokens[idx][0] != "ident":
            return -1
        lhs_idents = []
        lhs_idents.append(tokens[idx][1])
        if tokens[idx][1] != "_":
            defs.add(tokens[idx][1])
        idx += 1
        while idx < n and tokens[idx] == ("punct", ","):
            idx += 1
            if idx >= n or tokens[idx][0] != "ident":
                return -1
            lhs_idents.append(tokens[idx][1])
            if tokens[idx][1] != "_":
                defs.add(tokens[idx][1])
            idx += 1
        spec_rest_start = idx
        end_idx = skip_to_semi(idx, in_group=in_group)
        if end_idx < 0:
            return -1
        if is_var and not has_init:
            spec_end = end_idx - 1 if (end_idx > spec_rest_start and tokens[end_idx - 1][0] == "semi") else end_idx
            eq_pos = -1
            depth = 0
            for j in range(spec_rest_start, spec_end):
                jk, jv = tokens[j]
                if jk == "punct" and jv in matching:
                    depth += 1
                elif jk == "punct" and jv in (")", "]", "}"):
                    depth -= 1
                elif depth == 0 and jk == "op" and jv == "=":
                    eq_pos = j
                    break
            if eq_pos >= 0:
                rhs = tokens[eq_pos + 1 : spec_end]
                if rhs_has_impure_call(rhs, "_" in lhs_idents):
                    has_init = True
        return end_idx

    def parse_type_spec(idx, in_group):
        if idx >= n or tokens[idx][0] != "ident":
            return -1
        if tokens[idx][1] != "_":
            defs.add(tokens[idx][1])
        return skip_to_semi(idx + 1, in_group=in_group)

    i = 0
    while i < n:
        if tokens[i][0] == "semi":
            i += 1
            continue
        kind, val = tokens[i]
        if kind != "kw":
            return set(), False, set(), False
        if val == "package":
            i = skip_to_semi(i + 1, in_group=False)
            if i < 0:
                return set(), False, set(), False
            continue
        if val == "import":
            i += 1
            if i >= n:
                return set(), False, set(), False
            if tokens[i] == ("punct", "("):
                i += 1
                while i < n:
                    while i < n and tokens[i][0] == "semi":
                        i += 1
                    if i >= n:
                        return set(), False, set(), False
                    if tokens[i] == ("punct", ")"):
                        i += 1
                        break
                    spec_start = i
                    i = skip_to_semi(i, in_group=True)
                    if i < 0:
                        return set(), False, set(), False
                    spec_end = i - 1 if (i > spec_start and tokens[i - 1][0] == "semi") else i
                    record_import_spec(tokens[spec_start:spec_end])
                else:
                    return set(), False, set(), False
            else:
                spec_start = i
                i = skip_to_semi(i, in_group=False)
                if i < 0:
                    return set(), False, set(), False
                spec_end = i - 1 if (i > spec_start and tokens[i - 1][0] == "semi") else i
                record_import_spec(tokens[spec_start:spec_end])
            continue
        if val in ("const", "var"):
            is_var = val == "var"
            i += 1
            if i >= n:
                return set(), False, set(), False
            if tokens[i] == ("punct", "("):
                i += 1
                while i < n:
                    while i < n and tokens[i][0] == "semi":
                        i += 1
                    if i >= n:
                        return set(), False, set(), False
                    if tokens[i] == ("punct", ")"):
                        i += 1
                        break
                    i = parse_value_spec(i, in_group=True, is_var=is_var)
                    if i < 0:
                        return set(), False, set(), False
                else:
                    return set(), False, set(), False
            else:
                i = parse_value_spec(i, in_group=False, is_var=is_var)
                if i < 0:
                    return set(), False, set(), False
            continue
        if val == "type":
            i += 1
            if i >= n:
                return set(), False, set(), False
            if tokens[i] == ("punct", "("):
                i += 1
                while i < n:
                    while i < n and tokens[i][0] == "semi":
                        i += 1
                    if i >= n:
                        return set(), False, set(), False
                    if tokens[i] == ("punct", ")"):
                        i += 1
                        break
                    i = parse_type_spec(i, in_group=True)
                    if i < 0:
                        return set(), False, set(), False
                else:
                    return set(), False, set(), False
            else:
                i = parse_type_spec(i, in_group=False)
                if i < 0:
                    return set(), False, set(), False
            continue
        if val == "func":
            i += 1
            if i >= n:
                return set(), False, set(), False
            if tokens[i] == ("punct", "("):
                recv_end = skip_balanced(i)
                if recv_end < 0:
                    return set(), False, set(), False
                recv_type = None
                for rk, rv in tokens[i + 1 : recv_end - 1]:
                    if rk == "punct" and rv == "[":
                        break
                    if rk == "ident":
                        recv_type = rv
                if not recv_type:
                    return set(), False, set(), False
                if recv_type != "_":
                    defs.add(recv_type)
                i = skip_to_semi(recv_end, in_group=False)
                if i < 0:
                    return set(), False, set(), False
            elif tokens[i][0] == "ident":
                fn_name = tokens[i][1]
                if fn_name == "init":
                    has_init = True
                elif fn_name != "_":
                    defs.add(fn_name)
                i = skip_to_semi(i + 1, in_group=False)
                if i < 0:
                    return set(), False, set(), False
            else:
                return set(), False, set(), False
            continue
        return set(), False, set(), False

    return defs, has_init, ident_tokens, True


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
    if src.startswith("\ufeff"):
        src = src[1:]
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
    pkg_file_import_aliases = {}
    file_sources = {}
    unparseable_pkgs = set()
    unparseable_files = set()
    if not os.path.isdir(server_dir):
        return {}, {}, {}, set()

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
            import_aliases, parse_ok = parse_go_header_imports(src)
            if not parse_ok:
                unparseable_pkgs.add(rel_dir)
                unparseable_files.add(fp)
            else:
                if track_sources and import_aliases:
                    pkg_file_import_aliases[fp] = import_aliases
                for imp_pkg, _ in import_aliases:
                    pkg_imports[rel_dir].add(imp_pkg)
            if need_embeds:
                for pat in parse_go_embeds(src):
                    pkg_embeds[rel_dir].append(pat)

    # Fail closed: if any production package has an unparseable Go header, conservatively treat it as
    # potentially importing every discovered package so no affected binary is ever dropped.
    if unparseable_pkgs:
        all_discovered_pkgs = set(pkg_files.keys())
        for bad_pkg in unparseable_pkgs:
            pkg_imports[bad_pkg].update(all_discovered_pkgs)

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
    ident_pat = r"[^\W\d]\w*"
    for pkg_rel, pkg_name in (("internal/config", "config"), ("internal/domain", "domain")):
        if pkg_rel not in needed_shared_pkgs:
            continue
        files = sorted(pkg_files.get(pkg_rel, []))
        if not files:
            continue
        file_defs = {}
        file_has_init = {}
        file_unprovable = {}
        file_tokens = {}
        for fp in files:
            if fp in unparseable_files:
                file_unprovable[fp] = True
                file_defs[fp] = set()
                file_tokens[fp] = set()
                continue
            raw = file_sources[fp]
            defs, has_init, idents, parse_ok = extract_go_top_level_defs(raw)
            if not parse_ok:
                file_unprovable[fp] = True
                file_defs[fp] = set()
                file_tokens[fp] = set()
                continue
            if has_init:
                file_has_init[fp] = True
            file_defs[fp] = defs
            file_tokens[fp] = idents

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
            if p in unparseable_pkgs:
                pkg_used_files[p] = set(files)
                continue
            used = set()
            fallback_all = False
            for fp in pfiles:
                if fp in unparseable_files:
                    fallback_all = True
                    break
                aliases = [alias for imp_pkg, alias in pkg_file_import_aliases.get(fp, ()) if imp_pkg == pkg_rel]
                if not aliases:
                    continue
                if "." in aliases:
                    fallback_all = True
                    break
                effective_aliases = [pkg_name if a is None else a for a in aliases if a != "_"]
                if not effective_aliases:
                    continue
                clean = strip_go_comments_and_strings(file_sources[fp])
                if clean is None:
                    fallback_all = True
                    break
                for alias in effective_aliases:
                    for sm in re.finditer(
                        rf"(?:(?<=^)|(?<=[^\w.])|(?<=\.\.\.)){re.escape(alias)}\s*\.\s*({ident_pat})",
                        clean,
                    ):
                        sym = sm.group(1)
                        owners = sym_to_files.get(sym)
                        if not owners:
                            fallback_all = True
                            break
                        used.update(owners)
                    if fallback_all:
                        break
                if fallback_all:
                    break
            if fallback_all:
                used.update(files)
            else:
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
            if file_unprovable.get(fp) or file_has_init.get(fp) or not file_defs.get(fp):
                matched_cmds = set(all_importers)
            else:
                for c in cmds:
                    for p in cmd_deps[c]:
                        if fp in pkg_used_files.get(p, ()):
                            matched_cmds.add(c)
                            break
            shared_file_cmds[rel_repo] = matched_cmds

    return cmd_deps, pkg_embeds, shared_file_cmds, unparseable_pkgs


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
            cmd_deps, pkg_embeds, shared_file_cmds, unparseable_pkgs = build_go_graph(
                needed_shared_pkgs=needed_shared_pkgs,
                need_embeds=need_embeds,
            )
        else:
            cmd_deps, pkg_embeds, shared_file_cmds, unparseable_pkgs = {}, {}, {}, set()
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
                    if pkg_rel in unparseable_pkgs:
                        matched_cmds.update(all_cmds)
                    elif pkg_rel in ("internal/config", "internal/domain"):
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
