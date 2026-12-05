"""生成 Python SDK 的生成层与资源命名空间（AGENTS.md §7）。

1. openapi-python-client 从 server/api/openapi.yaml 生成 opengent/_gen（不要手改）；
2. 按 TypeScript SDK 的命名规则（sdk/typescript/scripts/gen-operations.mjs）生成 opengent/_resources.py：
   命名空间取 tag，方法名取 operationId 去掉资源名词（createInstance → client.instances.create）；
   同步与异步各一套，签名取自生成的 sync_detailed，返回成功响应体，非 2xx 抛出 APIError；
3. 从 ErrorCode 生成 opengent/_errorcodes.py。

用法（在 sdk/python 下）：uv run python scripts/generate.py
"""

from __future__ import annotations

import ast
import re
import shutil
import subprocess
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent
SPEC = ROOT.parent.parent / "server" / "api" / "openapi.yaml"
GEN = ROOT / "opengent" / "_gen"
METHODS = ("get", "post", "put", "patch", "delete")
HEADER_ONLY = {"x_open_gent_tenant"}


def pascal(s: str) -> str:
    return "".join(w[:1].upper() + w[1:] for w in re.split(r"[-_]", s) if w)


def camel(s: str) -> str:
    return s[:1].lower() + s[1:]


def snake(s: str) -> str:
    s = re.sub(r"([A-Z]+)([A-Z][a-z])", r"\1_\2", s)
    return re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", s).replace("-", "_").lower()


def singular(w: str) -> str:
    if w.endswith("ies"):
        return w[:-3] + "y"
    if re.search(r"(ss|x)es$", w):
        return w[:-2]
    return re.sub(r"s$", "", w)


def json_success(op: dict) -> bool:
    for code, resp in sorted((op.get("responses") or {}).items()):
        if not str(code).startswith("2"):
            continue
        content = resp.get("content")
        if content is None:
            return True
        return "application/json" in content
    return False


def operations(spec: dict) -> list[dict]:
    """与 TypeScript SDK 相同的命名规则（按文件顺序处理同名冲突）。"""
    namespaces: dict[str, dict[str, dict]] = {}
    for path, item in spec["paths"].items():
        for method in METHODS:
            op = item.get(method)
            if not op or not json_success(op):
                continue
            tag = (op.get("tags") or ["default"])[0]
            plural = pascal(tag)
            name = op["operationId"]
            for noun in (plural, pascal(singular(tag))):
                m = re.search(re.escape(noun) + r"(?=[A-Z]|$)", name)
                if m and m.start() > 0:
                    name = camel(name[: m.start()] + name[m.start() + len(noun) :]) or name
                    break
            ns = camel(plural)
            methods = namespaces.setdefault(ns, {})
            if name in methods:
                prev = methods.pop(name)
                methods[prev["operationId"]] = prev
                name = op["operationId"]
            methods[name] = {
                "method": method,
                "path": path,
                "operationId": op["operationId"],
                "tag": tag,
                "requestBody": op.get("requestBody"),
            }
    out = []
    for ns in sorted(namespaces):
        for name in sorted(namespaces[ns]):
            out.append({"ns": ns, "name": name, **namespaces[ns][name]})
    return out


def norm_path(p: str) -> str:
    return re.sub(r"\{[^}]+\}", "{}", p)


class GenModule:
    """从生成的接口模块中读出的签名信息。"""

    def __init__(self, path: Path):
        self.path = path
        self.tree = ast.parse(path.read_text())
        self.funcs = {n.name: n for n in self.tree.body if isinstance(n, ast.FunctionDef | ast.AsyncFunctionDef)}
        kw = self.funcs["_get_kwargs"]
        self.method = self.url = ""
        for node in ast.walk(kw):
            if isinstance(node, ast.Dict):
                for k, v in zip(node.keys, node.values, strict=False):
                    if isinstance(k, ast.Constant) and k.value == "method" and isinstance(v, ast.Constant):
                        self.method = v.value
                    if isinstance(k, ast.Constant) and k.value == "url":
                        if isinstance(v, ast.Constant):
                            self.url = v.value
                        elif isinstance(v, ast.Call) and isinstance(v.func, ast.Attribute):
                            base = v.func.value
                            if isinstance(base, ast.Constant):
                                self.url = base.value

    def imports(self) -> list[ast.ImportFrom | ast.Import]:
        return [n for n in self.tree.body if isinstance(n, ast.ImportFrom | ast.Import)]


def success_type(returns: ast.expr) -> str:
    """Response[Union[ErrorBody, X]] → X；只有错误或 Any 时为 None。"""
    assert isinstance(returns, ast.Subscript)
    inner = returns.slice
    elts: list[ast.expr]
    if isinstance(inner, ast.Subscript) and isinstance(inner.value, ast.Name) and inner.value.id == "Union":
        sl = inner.slice
        elts = list(sl.elts) if isinstance(sl, ast.Tuple) else [sl]
    else:
        elts = [inner]
    kept = [ast.unparse(e) for e in elts if ast.unparse(e) not in ("ErrorBody", "Any")]
    if not kept:
        return "None"
    if len(kept) == 1:
        return kept[0]
    return "Union[" + ", ".join(kept) + "]"


def _collect_schema_refs(node: object, out: set[str]) -> None:
    if isinstance(node, dict):
        ref = node.get("$ref")
        if isinstance(ref, str) and ref.startswith("#/components/schemas/"):
            out.add(ref.rsplit("/", 1)[-1])
        for v in node.values():
            _collect_schema_refs(v, out)
    elif isinstance(node, list):
        for v in node:
            _collect_schema_refs(v, out)


def _enforce_strict_request_models(spec: dict) -> None:
    """对声明 additionalProperties: false 的纯请求模型在 from_dict 中拒绝未知键，避免拼写错误被静默丢弃。"""
    schemas = (spec.get("components") or {}).get("schemas") or {}
    resp_refs: set[str] = set()
    for item in (spec.get("paths") or {}).values():
        if not isinstance(item, dict):
            continue
        for method in METHODS:
            op = item.get(method)
            if isinstance(op, dict):
                _collect_schema_refs(op.get("responses"), resp_refs)
    changed = True
    while changed:
        changed = False
        for name in list(resp_refs):
            before = len(resp_refs)
            _collect_schema_refs(schemas.get(name), resp_refs)
            if len(resp_refs) > before:
                changed = True

    for name, schema in schemas.items():
        if not isinstance(schema, dict) or schema.get("additionalProperties") is not False or name in resp_refs:
            continue
        stem = snake(name)
        path = GEN / "models" / f"{stem}.py"
        if not path.exists():
            continue
        text = path.read_text()
        anchor = f"        {stem} = cls(\n"
        if anchor not in text:
            raise RuntimeError(f"strict request model patch anchor missing in {path}")
        guard = (
            "        if d:\n"
            "            raise ValueError(f\"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}\")\n\n"
        )
        path.write_text(text.replace(anchor, guard + anchor, 1))


def _preserve_unset_optional_lists(spec: dict) -> None:
    """修复 openapi-python-client 在 from_dict 中把缺省的可选数组初始化为 [] 而非 UNSET 的问题，
    防止 PATCH 请求模型把未传入的 applicable_agents 序列化成 []。"""
    schemas = (spec.get("components") or {}).get("schemas") or {}
    targets = (
        "CreateMcpServerRequest",
        "CreateGatewayMcpServerRequest",
        "UpdateMcpServerRequest",
        "UpdateMcpServerConfigRequest",
        "UpdateGatewayMcpServerRequest",
        "McpRemote",
        "McpServerRemote",
        "GatewayMcpRemote",
    )
    for name in targets:
        schema = schemas.get(name)
        if not isinstance(schema, dict):
            continue
        required = set(schema.get("required") or [])
        props = schema.get("properties") or {}
        path = GEN / "models" / f"{snake(name)}.py"
        if not path.exists():
            continue
        text = path.read_text()
        for prop_name, prop_schema in props.items():
            if prop_name in required or not isinstance(prop_schema, dict) or prop_schema.get("type") != "array":
                continue
            attr = snake(prop_name)
            # 匹配 openapi-python-client 生成的可选数组解码块：
            #     <attr> = []
            #     _<attr> = d.pop("<prop>", UNSET)
            #     for <attr>_item_data in (_<attr> or []):
            #         <body...>
            #         <attr>.append(<attr>_item)
            pattern = re.compile(
                rf"(?P<indent>        ){re.escape(attr)} = \[\]\n"
                rf"        _{re.escape(attr)} = d\.pop\(\"{re.escape(prop_name)}\", UNSET\)\n"
                rf"        for {re.escape(attr)}_item_data in \(_{re.escape(attr)} or \[\]\):\n"
                rf"(?P<body>(?:            .*\n|\n)+?)"
                rf"            {re.escape(attr)}\.append\({re.escape(attr)}_item\)\n"
            )
            m = pattern.search(text)
            if not m:
                continue
            ann_match = re.search(rf"^    {re.escape(attr)}: ([^\n=]+) = UNSET$", text, re.MULTILINE)
            ann = ann_match.group(1).strip() if ann_match else "Union[Unset, list[Any]]"
            indented_body = "".join(
                ("    " + line if line.strip() else line) for line in m.group("body").splitlines(keepends=True)
            )
            replacement = (
                f"        {attr}: {ann} = UNSET\n"
                f'        _{attr} = d.pop("{prop_name}", UNSET)\n'
                f"        if not isinstance(_{attr}, Unset):\n"
                f"            {attr} = []\n"
                f"            for {attr}_item_data in _{attr}:\n"
                f"{indented_body}"
                f"                {attr}.append({attr}_item)\n"
            )
            text = text[: m.start()] + replacement + text[m.end() :]
        path.write_text(text)


def main() -> None:
    if GEN.exists():
        shutil.rmtree(GEN)
    subprocess.run(
        [
            "openapi-python-client",
            "generate",
            "--path",
            str(SPEC),
            "--meta",
            "none",
            "--output-path",
            str(GEN),
            "--config",
            str(ROOT / "openapi-python-client.yaml"),
        ],
        check=True,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )
    # openapi-python-client 按集合顺序输出部分导入，排序后保证每次生成的结果一致（CI 检查生成代码无 diff）。
    subprocess.run(
        ["ruff", "check", "--isolated", "--quiet", "--select", "I", "--fix", "--exit-zero", str(GEN)], check=True
    )
    spec = yaml.safe_load(SPEC.read_text())
    _enforce_strict_request_models(spec)
    _preserve_unset_optional_lists(spec)

    modules: dict[tuple[str, str], tuple[str, GenModule]] = {}
    for f in sorted((GEN / "api").glob("*/*.py")):
        if f.name == "__init__.py":
            continue
        m = GenModule(f)
        modname = "._gen.api." + f.parent.name + "." + f.stem
        modules[(m.method, norm_path(m.url))] = (modname, m)

    schemas = (spec.get("components") or {}).get("schemas") or {}
    imports: dict[str, set[str]] = {}
    plain: set[str] = set()
    aliases: list[str] = []
    sync_classes: dict[str, list[str]] = {}
    async_classes: dict[str, list[str]] = {}
    for op in operations(spec):
        key = (op["method"], norm_path(op["path"]))
        if key not in modules:
            continue  # openapi-python-client 不支持的请求体（二进制上传）
        modname, mod = modules[key]
        alias = "_" + snake(op["operationId"])
        aliases.append(f"from {modname} import sync_detailed as {alias}_sync, asyncio_detailed as {alias}_async")
        for node in mod.imports():
            if isinstance(node, ast.ImportFrom) and node.level == 3:
                src = "._gen" + ("." + node.module if node.module else "")
                for n in node.names:
                    if n.name not in ("AuthenticatedClient", "Client", "errors", "Response"):
                        imports.setdefault(src, set()).add(n.name)
            elif isinstance(node, ast.Import):
                for n in node.names:
                    if n.name not in ("httpx",):
                        plain.add(n.name)
            elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module not in ("http",):
                for n in node.names:
                    if node.module != "httpx":
                        imports.setdefault(node.module or "", set()).add(n.name)
        rb = op.get("requestBody")
        optional_empty_body = False
        if isinstance(rb, dict) and not rb.get("required", False):
            rb_schema = (((rb.get("content") or {}).get("application/json") or {}).get("schema")) or {}
            ref = rb_schema.get("$ref") if isinstance(rb_schema, dict) else None
            if isinstance(ref, str) and ref.startswith("#/components/schemas/"):
                target_schema = schemas.get(ref.rsplit("/", 1)[-1]) or {}
                if isinstance(target_schema, dict) and not target_schema.get("required"):
                    optional_empty_body = True
        fn = mod.funcs["sync_detailed"]
        params: list[str] = []
        call: list[str] = []
        for a in fn.args.args:
            params.append(f"{a.arg}: {ast.unparse(a.annotation)}" if a.annotation else a.arg)
            call.append(a.arg)
        kwparams: list[str] = []
        for a, d in zip(fn.args.kwonlyargs, fn.args.kw_defaults, strict=False):
            if a.arg == "client":
                call.append("client=self._c._raw")
                continue
            if a.arg in HEADER_ONLY:
                call.append(f"{a.arg}=self._c._tenant_value()")
                continue
            ann = ast.unparse(a.annotation) if a.annotation else "Any"
            if a.arg == "body" and d is None and optional_empty_body and ann not in ("Any", ""):
                imports.setdefault("._gen.types", set()).update(("UNSET", "Unset"))
                kwparams.append(f"body: Union[Unset, {ann}] = UNSET")
                call.append(f"body={ann}() if isinstance(body, Unset) else body")
                continue
            kwparams.append(f"{a.arg}: {ann}" + (f" = {ast.unparse(d)}" if d is not None else ""))
            call.append(f"{a.arg}={a.arg}")
        # 必填的关键字参数在前，带默认值的在后。
        kwparams.sort(key=lambda p: "=" in p)
        sig = ", ".join(["self", *params, *(["*", *kwparams] if kwparams else [])])
        ret = success_type(fn.returns) if fn.returns else "None"
        name = snake(op["name"])
        doc = f'"""{op["operationId"]}（{op["method"].upper()} {op["path"]}）。"""'
        args = ", ".join(call)
        sync_classes.setdefault(op["ns"], []).append(
            f"    def {name}({sig}) -> {ret}:\n        {doc}\n"
            f"        return _ok({alias}_sync({args}))  # type: ignore[return-value]\n"
        )
        async_classes.setdefault(op["ns"], []).append(
            f"    async def {name}({sig}) -> {ret}:\n        {doc}\n"
            f"        return _ok(await {alias}_async({args}))  # type: ignore[return-value]\n"
        )

    out = [
        "# Code generated by sdk/python/scripts/generate.py from server/api/openapi.yaml. DO NOT EDIT.",
        "# ruff: noqa",
        "from __future__ import annotations",
        "",
        "from typing import TYPE_CHECKING, Any, Optional, Union",
        "",
    ]
    out += [f"import {n}" for n in sorted(plain)]
    for src in sorted(imports):
        if src in ("typing", "__future__"):
            continue
        names = ", ".join(sorted(imports[src]))
        out.append(f"from {src} import {names}" if src.startswith(".") else f"from {src} import {names}")
    out.append("from ._errors import _ok")
    out += sorted(aliases)
    out += ["", "if TYPE_CHECKING:", "    from ._client import AsyncClient, Client", ""]

    def classes(kind: str, table: dict[str, list[str]], owner: str) -> None:
        out.append(f"class _{kind}Resources:")
        out.append(f'    """按 OpenAPI tag 分组的资源命名空间（{owner} 继承）。"""')
        out.append("")
        out.append("    def __init__(self) -> None:")
        for ns in sorted(table):
            out.append(f"        self.{snake(ns)} = {kind}{pascal(ns)}Resource(self)  # type: ignore[arg-type]")
        out.append("")
        for ns in sorted(table):
            out.append("")
            out.append(f"class {kind}{pascal(ns)}Resource:")
            out.append(f'    """{ns} 命名空间。"""')
            out.append("")
            out.append(f"    def __init__(self, c: {owner}) -> None:")
            out.append("        self._c = c")
            out.append("")
            out.extend(table[ns])

    classes("", sync_classes, "Client")
    out.append("")
    classes("Async", async_classes, "AsyncClient")

    table = [
        "",
        "",
        "# operationId → (HTTP 方法, 路径模板)，契约测试与 Client.request 使用。",
        "OPERATIONS: dict[str, tuple[str, str]] = {",
    ]
    for path, item in spec["paths"].items():
        for method in METHODS:
            if method in item:
                table.append(f'    "{item[method]["operationId"]}": ("{method.upper()}", "{path}"),')
    table.append("}")
    out += table
    (ROOT / "opengent" / "_resources.py").write_text("\n".join(out) + "\n")

    codes = spec["components"]["schemas"]["ErrorCode"]["enum"]
    ec = [
        "# Code generated by sdk/python/scripts/generate.py from server/api/openapi.yaml. DO NOT EDIT.",
        '"""已知的错误码（OpenAPI ErrorCode）。服务端可能返回更新版本新增的错误码，因此 APIError.code 是 str。"""',
        "",
        "",
        "class ErrorCodes:",
    ]
    ec += [f'    {c} = "{c}"' for c in codes]
    (ROOT / "opengent" / "_errorcodes.py").write_text("\n".join(ec) + "\n")

    # 契约声明了 Idempotency-Key（操作级或路径级参数）的写操作：只为它们附加幂等键并重试
    # （与 Go、TypeScript SDK 同一规则）。
    ref = "#/components/parameters/IdempotencyKey"
    writes = sorted(
        (path, method.upper())
        for path, item in spec["paths"].items()
        for method in ("post", "put", "patch", "delete")
        if method in item
        and any(p.get("$ref") == ref for p in [*item[method].get("parameters", []), *item.get("parameters", [])])
    )
    idem = [
        "# Code generated by sdk/python/scripts/generate.py from server/api/openapi.yaml. DO NOT EDIT.",
        '"""契约声明了 Idempotency-Key 的写操作（方法与路径模板）：服务端只对这些请求提供幂等重放。"""',
        "",
        "IDEMPOTENT_WRITES: tuple[tuple[str, str], ...] = (",
        *(f'    ("{m}", "{p}"),' for p, m in writes),
        ")",
    ]
    (ROOT / "opengent" / "_idempotency.py").write_text("\n".join(idem) + "\n")
    subprocess.run(
        ["ruff", "format", "--quiet", "opengent/_resources.py", "opengent/_errorcodes.py", "opengent/_idempotency.py"],
        cwd=ROOT,
        check=True,
    )
    print(f"generated {sum(len(v) for v in sync_classes.values())} operations", file=sys.stderr)


if __name__ == "__main__":
    main()
