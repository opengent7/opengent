#!/usr/bin/env python3
"""Validate and write /opt/opengent/runtime.json during Runtime image build (D-131)."""

import json
import os
import re
import sys

VERSION_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$")
CLI_KEY_RE = re.compile(r"^[a-z0-9][a-z0-9-]{0,31}$")
ARCHIVE_RE = re.compile(r"^t3-(.+)-linux-(?:x64|arm64)\.tar\.gz$")
KNOWN_FEATURES = frozenset({
    "trusted_issuer",
    "mcp_assertion",
    "ide:code-server",
    "acp:qwen-code",
    "agent-packages",
    "managed_policy",
})
TRUSTED_FEATURES = frozenset({"trusted_issuer", "mcp_assertion"})
MANIFEST_PATH = "/opt/opengent/runtime.json"
T3_SOURCE_PATH = "/opt/t3/SOURCE"


def fail(msg: str) -> None:
    print(f"write-runtime-manifest: {msg}", file=sys.stderr)
    sys.exit(1)


def parse_args(argv: list[str]) -> tuple[str, str, str, str, dict[str, str], str, list[str]]:
    if len(argv) < 5:
        fail(
            "usage: write-runtime-manifest.py <runtime_ver> <t3_ver> <min_client> <features_csv> [--cli key=ver ...] [--variant NAME] [--cli-order k1,k2,...]"
        )
    rv, t3, min_client, features_csv = [a.strip() for a in argv[1:5]]
    clis: dict[str, str] = {}
    variant = ""
    cli_order: list[str] = []
    rest = argv[5:]
    i = 0
    while i < len(rest):
        if rest[i] == "--cli":
            if i + 1 >= len(rest):
                fail("--cli requires a key=version value")
            pair = rest[i + 1]
            i += 2
        elif rest[i].startswith("--cli="):
            pair = rest[i][len("--cli="):]
            i += 1
        elif rest[i] == "--variant":
            if i + 1 >= len(rest):
                fail("--variant requires a value")
            variant = rest[i + 1].strip()
            i += 2
            continue
        elif rest[i].startswith("--variant="):
            variant = rest[i][len("--variant="):].strip()
            i += 1
            continue
        elif rest[i] == "--cli-order":
            if i + 1 >= len(rest):
                fail("--cli-order requires a comma-separated list")
            raw_order = rest[i + 1].strip()
            cli_order = [k.strip() for k in raw_order.split(",") if k.strip()]
            i += 2
            continue
        elif rest[i].startswith("--cli-order="):
            raw_order = rest[i][len("--cli-order="):].strip()
            cli_order = [k.strip() for k in raw_order.split(",") if k.strip()]
            i += 1
            continue
        else:
            fail(f"unexpected argument: {rest[i]!r}")
        if "=" not in pair:
            fail(f"invalid --cli entry {pair!r}: expected key=version")
        raw_key, raw_ver = pair.split("=", 1)
        key, ver = raw_key.strip(), raw_ver.strip()
        if not CLI_KEY_RE.fullmatch(key):
            fail(f"invalid CLI key: {raw_key!r}")
        if key in clis:
            fail(f"duplicate CLI key: {key!r}")
        if not VERSION_RE.fullmatch(ver):
            fail(f"invalid {key} version: {raw_ver!r}")
        clis[key] = ver
    for k in cli_order:
        if not CLI_KEY_RE.fullmatch(k):
            fail(f"invalid cli_order key: {k!r}")
    if len(set(cli_order)) != len(cli_order):
        fail(f"duplicate keys in cli_order: {cli_order!r}")
    return rv, t3, min_client, features_csv, clis, variant, cli_order


def main(argv: list[str]) -> None:
    rv, t3, min_client, features_csv, clis, variant, cli_order = parse_args(argv)

    if not VERSION_RE.fullmatch(rv) or rv.lower() == "latest":
        fail(f"invalid RUNTIME_VERSION: {rv!r}")
    if not VERSION_RE.fullmatch(t3):
        fail(f"invalid T3_VERSION: {t3!r}")
    if min_client and not VERSION_RE.fullmatch(min_client):
        fail(f"invalid MIN_CLIENT_VERSION: {min_client!r}")

    features = sorted({f.strip() for f in features_csv.split(",") if f.strip()})
    unknown = [f for f in features if f not in KNOWN_FEATURES]
    if unknown:
        fail(f"unknown RUNTIME_FEATURES: {unknown}")

    t3_source_path = os.environ.get("OPENGENT_T3_SOURCE_PATH", T3_SOURCE_PATH)
    manifest_path = os.environ.get("OPENGENT_MANIFEST_OUTPUT_PATH", MANIFEST_PATH)

    with open(t3_source_path, encoding="utf-8") as fh:
        source = fh.read().strip()
    if source.startswith("archive "):
        archive_name = source[len("archive "):]
        m = ARCHIVE_RE.fullmatch(archive_name)
        if not m or m.group(1) != t3:
            fail(f"T3 archive {source!r} does not match T3_VERSION {t3!r}")
    elif source.startswith("npm "):
        if TRUSTED_FEATURES & set(features):
            fail(f"npm fallback {source!r} cannot declare trusted_issuer/mcp_assertion")
    else:
        fail(f"unexpected {t3_source_path}: {source!r}")

    doc: dict[str, object] = {
        "schema": 1,
        "version": rv,
        "t3_version": t3,
        "features": features,
        "clis": dict(sorted(clis.items())),
    }
    if min_client:
        doc["min_client_version"] = min_client
    if variant:
        doc["variant"] = variant
    if cli_order:
        doc["cli_order"] = cli_order

    with open(manifest_path, "w", encoding="utf-8") as fh:
        fh.write(json.dumps(doc, indent=2, sort_keys=True) + "\n")
    os.chmod(manifest_path, 0o644)

    with open(manifest_path, encoding="utf-8") as fh:
        check = json.load(fh)
    if (
        check.get("schema") != 1
        or check.get("version") != rv
        or check.get("t3_version") != t3
        or check.get("clis") != dict(sorted(clis.items()))
    ):
        fail("round-trip manifest verification failed")


if __name__ == "__main__":
    main(sys.argv)
