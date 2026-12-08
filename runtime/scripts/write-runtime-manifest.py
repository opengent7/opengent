#!/usr/bin/env python3
"""Validate and write /opt/opengent/runtime.json during Runtime image build (D-131)."""

import json
import os
import re
import sys

VERSION_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$")
ARCHIVE_RE = re.compile(r"^t3-(.+)-linux-(?:x64|arm64)\.tar\.gz$")
KNOWN_FEATURES = frozenset({
    "trusted_issuer",
    "mcp_assertion",
    "ide:code-server",
    "acp:qwen-code",
    "agent-packages",
})
TRUSTED_FEATURES = frozenset({"trusted_issuer", "mcp_assertion"})
MANIFEST_PATH = "/opt/opengent/runtime.json"
T3_SOURCE_PATH = "/opt/t3/SOURCE"


def fail(msg: str) -> None:
    print(f"write-runtime-manifest: {msg}", file=sys.stderr)
    sys.exit(1)


def main(argv: list[str]) -> None:
    if len(argv) != 7:
        fail("usage: write-runtime-manifest.py <runtime_ver> <t3_ver> <min_client> <features_csv> <claude_ver> <codex_ver>")

    rv, t3, min_client, features_csv, claude_ver, codex_ver = [a.strip() for a in argv[1:7]]

    if not VERSION_RE.fullmatch(rv) or rv.lower() == "latest":
        fail(f"invalid RUNTIME_VERSION: {rv!r}")
    if not VERSION_RE.fullmatch(t3):
        fail(f"invalid T3_VERSION: {t3!r}")
    if min_client and not VERSION_RE.fullmatch(min_client):
        fail(f"invalid MIN_CLIENT_VERSION: {min_client!r}")
    for key, ver in (("claude-code", claude_ver), ("codex", codex_ver)):
        if not VERSION_RE.fullmatch(ver):
            fail(f"invalid {key} version: {ver!r}")

    features = sorted({f.strip() for f in features_csv.split(",") if f.strip()})
    unknown = [f for f in features if f not in KNOWN_FEATURES]
    if unknown:
        fail(f"unknown RUNTIME_FEATURES: {unknown}")

    with open(T3_SOURCE_PATH, encoding="utf-8") as fh:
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
        fail(f"unexpected {T3_SOURCE_PATH}: {source!r}")

    doc: dict[str, object] = {
        "schema": 1,
        "version": rv,
        "t3_version": t3,
        "features": features,
        "clis": {
            "claude-code": claude_ver,
            "codex": codex_ver,
        },
    }
    if min_client:
        doc["min_client_version"] = min_client

    with open(MANIFEST_PATH, "w", encoding="utf-8") as fh:
        fh.write(json.dumps(doc, indent=2, sort_keys=True) + "\n")
    os.chmod(MANIFEST_PATH, 0o644)

    with open(MANIFEST_PATH, encoding="utf-8") as fh:
        check = json.load(fh)
    if check.get("schema") != 1 or check.get("version") != rv or check.get("t3_version") != t3:
        fail("round-trip manifest verification failed")


if __name__ == "__main__":
    main(sys.argv)
