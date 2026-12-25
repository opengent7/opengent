#!/usr/bin/env python3
"""Validate and write /opt/opengent/runtime.json during Runtime image build (D-131)."""

import json
import os
import re
import sys

VERSION_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$")
CLI_KEY_RE = re.compile(r"^[a-z0-9][a-z0-9-]{0,31}$")
DIGEST_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9:._+-]{0,127}$")
ARCHIVE_RE = re.compile(r"^t3-(.+)-linux-(?:x64|arm64)\.tar\.gz$")
MAX_MIGRATIONS = 512
KNOWN_FEATURES = frozenset({
    "trusted_issuer",
    "mcp_assertion",
    "ide:code-server",
    "acp:qwen-code",
    "agent-packages",
    "managed_policy",
    "run_verify",
    "hermetic_egress",
    "pre_pr_gate",
    "provider_hot_reload",
})
TRUSTED_FEATURES = frozenset({"trusted_issuer", "mcp_assertion"})
MANIFEST_PATH = "/opt/opengent/runtime.json"
T3_SOURCE_PATH = "/opt/t3/SOURCE"


def fail(msg: str) -> None:
    print(f"write-runtime-manifest: {msg}", file=sys.stderr)
    sys.exit(1)


def parse_bool_flag(raw: str) -> bool:
    if raw in ("true", "false"):
        return raw == "true"
    fail(f"invalid boolean value: {raw!r}")
    return False


def normalize_migrations(values: list[object]) -> list[int]:
    if not values:
        fail("t3_v2_migrations must be non-empty")
    if len(values) > MAX_MIGRATIONS:
        fail(f"too many t3_v2_migrations ({len(values)} > {MAX_MIGRATIONS})")
    previous = 0
    for item in values:
        if type(item) is not int or not previous < item <= 2**63 - 1:
            fail(f"invalid t3_v2_migrations entry: {item!r}")
        previous = item
    if len(",".join(map(str, values))) > 4096:
        fail("t3_v2_migrations label exceeds 4096 bytes")
    return values


def load_migrations_file(path: str) -> list[int]:
    try:
        with open(path, "rb") as fh:
            raw = fh.read(65537)
        if len(raw) > 65536:
            fail("migrations file exceeds 65536 bytes")
        data = json.loads(raw.decode("utf-8"))
    except (OSError, ValueError, RecursionError) as exc:
        fail(f"read migrations file {path!r}: {exc}")
    if not isinstance(data, list) or not data:
        fail(f"migrations file {path!r} must contain a non-empty JSON integer array")
    return normalize_migrations(data)


def parse_migrations_csv(raw: str) -> list[int]:
    raw = raw.strip()
    if not raw:
        fail("--t3-v2-migrations requires a non-empty list")
    if raw.startswith("["):
        try:
            data = json.loads(raw)
        except json.JSONDecodeError as exc:
            fail(f"invalid --t3-v2-migrations JSON: {exc}")
        if not isinstance(data, list):
            fail("--t3-v2-migrations JSON must be an array")
        return normalize_migrations(data)
    items: list[object] = []
    for part in raw.split(","):
        p = part.strip()
        if not re.fullmatch(r"[1-9][0-9]{0,18}", p):
            fail(f"invalid --t3-v2-migrations entry: {p!r}")
        items.append(int(p))
    return normalize_migrations(items)


def take_option_value(rest: list[str], index: int, flag: str, missing_msg: str) -> tuple[str, int]:
    arg = rest[index]
    if arg == flag:
        if index + 1 >= len(rest):
            fail(missing_msg)
        return rest[index + 1], index + 2
    return arg[len(flag) + 1:], index + 1


def parse_args(
    argv: list[str],
) -> tuple[str, str, str, str, dict[str, str], str, list[str], str, str, list[int], bool | None]:
    if len(argv) < 5:
        fail(
            "usage: write-runtime-manifest.py <runtime_ver> <t3_ver> <min_client> <features_csv> "
            "[--cli key=ver ...] [--variant NAME] [--cli-order k1,k2,...] "
            "[--runtime-agent-version VER] [--settings-defaults-digest DIGEST] "
            "[--migrations-file PATH | --t3-v2-migrations CSV] [--controlled-access-v2[=true|false]]"
        )
    rv, t3, min_client, features_csv = [a.strip() for a in argv[1:5]]
    clis: dict[str, str] = {}
    controlled_access_v2 = None
    value_flags = {
        "--cli": "--cli requires a key=version value",
        "--variant": "--variant requires a value",
        "--cli-order": "--cli-order requires a comma-separated list",
        "--runtime-agent-version": "--runtime-agent-version requires a value",
        "--settings-defaults-digest": "--settings-defaults-digest requires a value",
        "--migrations-file": "--migrations-file requires a path",
        "--t3-v2-migrations": "--t3-v2-migrations requires a value",
    }
    values: dict[str, str] = {}
    rest = argv[5:]
    i = 0
    while i < len(rest):
        arg = rest[i]
        flag = arg.split("=", 1)[0]
        if flag in value_flags:
            val, i = take_option_value(rest, i, flag, value_flags[flag])
            if flag == "--cli":
                if "=" not in val:
                    fail(f"invalid --cli entry {val!r}: expected key=version")
                raw_key, raw_ver = val.split("=", 1)
                key, ver = raw_key.strip(), raw_ver.strip()
                if not CLI_KEY_RE.fullmatch(key):
                    fail(f"invalid CLI key: {raw_key!r}")
                if key in clis:
                    fail(f"duplicate CLI key: {key!r}")
                if not VERSION_RE.fullmatch(ver):
                    fail(f"invalid {key} version: {raw_ver!r}")
                clis[key] = ver
            else:
                values[flag] = val.strip()
            continue
        if arg == "--controlled-access-v2":
            controlled_access_v2 = True
            i += 1
            continue
        if arg.startswith("--controlled-access-v2="):
            controlled_access_v2 = parse_bool_flag(arg[len("--controlled-access-v2="):])
            i += 1
            continue
        fail(f"unexpected argument: {arg!r}")
    variant = values.get("--variant", "")
    raw_order = values.get("--cli-order")
    cli_order = [k.strip() for k in raw_order.split(",") if k.strip()] if raw_order is not None else []
    runtime_agent_version = values.get("--runtime-agent-version", "")
    settings_defaults_digest = values.get("--settings-defaults-digest", "")
    migrations_file = values.get("--migrations-file")
    t3_v2_migrations_csv = values.get("--t3-v2-migrations")
    for k in cli_order:
        if not CLI_KEY_RE.fullmatch(k):
            fail(f"invalid cli_order key: {k!r}")
    if len(set(cli_order)) != len(cli_order):
        fail(f"duplicate keys in cli_order: {cli_order!r}")
    t3_v2_migrations: list[int] = []
    if migrations_file is not None and t3_v2_migrations_csv is not None:
        fail("choose one migration source")
    if migrations_file is not None:
        t3_v2_migrations = load_migrations_file(migrations_file)
    elif t3_v2_migrations_csv is not None:
        t3_v2_migrations = parse_migrations_csv(t3_v2_migrations_csv)
    return (
        rv,
        t3,
        min_client,
        features_csv,
        clis,
        variant,
        cli_order,
        runtime_agent_version,
        settings_defaults_digest,
        t3_v2_migrations,
        controlled_access_v2,
    )


def main(argv: list[str]) -> None:
    (
        rv,
        t3,
        min_client,
        features_csv,
        clis,
        variant,
        cli_order,
        runtime_agent_version,
        settings_defaults_digest,
        t3_v2_migrations,
        controlled_access_v2,
    ) = parse_args(argv)

    if not VERSION_RE.fullmatch(rv) or rv.lower() == "latest":
        fail(f"invalid RUNTIME_VERSION: {rv!r}")
    if not VERSION_RE.fullmatch(t3):
        fail(f"invalid T3_VERSION: {t3!r}")
    if min_client and not VERSION_RE.fullmatch(min_client):
        fail(f"invalid MIN_CLIENT_VERSION: {min_client!r}")
    if runtime_agent_version and not VERSION_RE.fullmatch(runtime_agent_version):
        fail(f"invalid RUNTIME_AGENT_VERSION: {runtime_agent_version!r}")
    if settings_defaults_digest and not DIGEST_RE.fullmatch(settings_defaults_digest):
        fail(f"invalid SETTINGS_DEFAULTS_DIGEST: {settings_defaults_digest!r}")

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
        "runtime_agent_version": runtime_agent_version,
        "min_client_version": min_client,
        "settings_defaults_digest": settings_defaults_digest,
        "features": features,
        "clis": dict(sorted(clis.items())),
    }
    if t3_v2_migrations:
        doc["t3_v2_migrations"] = t3_v2_migrations
    if controlled_access_v2 is not None:
        doc["controlled_access_v2"] = controlled_access_v2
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
        or check.get("features") != features
        or check.get("t3_v2_migrations", []) != t3_v2_migrations
        or check.get("controlled_access_v2") is not controlled_access_v2
        or check.get("clis") != dict(sorted(clis.items()))
        or (runtime_agent_version and check.get("runtime_agent_version") != runtime_agent_version)
        or (settings_defaults_digest and check.get("settings_defaults_digest") != settings_defaults_digest)
    ):
        fail("round-trip manifest verification failed")


if __name__ == "__main__":
    main(sys.argv)
