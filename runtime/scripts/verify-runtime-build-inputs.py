#!/usr/bin/env python3
"""Verify seed evidence before the final build and again before setting OCI labels."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import sys

MAX_BYTES = 64 * 1024
MAX_LABEL_BYTES = 4096
MAX_MIGRATIONS = 512


def features(raw):
    # Keep the first occurrence for labels. The writer sorts the manifest.
    return dict.fromkeys(item.strip() for item in raw.split(",") if item.strip())


def emit_build_args():
    """Split without evaluation, preserving buildx's --build-arg NAME lookup."""
    try:
        args = iter(shlex.split(os.getenv("RUNTIME_BUILD_ARGS", "")))
    except ValueError:
        raise SystemExit("invalid RUNTIME_BUILD_ARGS: malformed shell quoting") from None

    optional = {"RUNTIME_AGENT_VERSION", "MIN_CLIENT_VERSION", "SETTINGS_DEFAULTS_DIGEST"}
    metadata = optional | {
        "RUNTIME_VERSION", "T3_VERSION", "RUNTIME_FEATURES", "RUNTIME_MANIFEST_SHA256",
        "T3_V2_MIGRATIONS", "T3_V2_MIGRATIONS_KNOWN", "CONTROLLED_ACCESS_V2", "CONTROLLED_ACCESS_V2_KNOWN",
    }
    for name in sorted(optional):
        if os.getenv(name):
            sys.stdout.write("--build-arg\0" + name + "=" + os.environ[name].strip() + "\0")
    for arg in args:
        flag, sep, value = arg.partition("=")
        if flag not in ("--build-arg", "--target", "--label", "--cache-to", "--output", "-o"):
            sys.stdout.write(arg + "\0")
            continue
        if not sep:
            value = next(args, None)
            if value is None:
                raise SystemExit(f"missing value for {flag}")
        if flag == "--build-arg":
            name, assigned, raw = value.partition("=")
            if name in metadata:
                if not assigned:
                    if name not in os.environ:
                        continue
                    raw = os.environ[name]
                if name == "RUNTIME_FEATURES":
                    raw = ",".join(features(raw))
                elif name in optional:
                    raw = raw.strip()
                value = name + "=" + raw
        sys.stdout.write(flag + "\0" + value + "\0")


def unique_fields(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON field")
        result[key] = value
    return result


def read_json(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"missing regular file {path.name}")
    with path.open("rb") as source:
        raw = source.read(MAX_BYTES + 1)
    if len(raw) > MAX_BYTES:
        raise ValueError(f"{path.name} exceeds {MAX_BYTES} bytes")
    return json.loads(raw.decode("utf-8"), object_pairs_hook=unique_fields)


def migration_label(values):
    if not isinstance(values, list) or not 0 < len(values) <= MAX_MIGRATIONS:
        raise ValueError("expected 1..512 migrations")
    previous = 0
    for value in values:
        if type(value) is not int or not previous < value <= 2**63 - 1:
            raise ValueError("migration IDs must be strictly increasing positive integers")
        previous = value
    csv = ",".join(map(str, values))
    if len(csv) > MAX_LABEL_BYTES:
        raise ValueError("migration label exceeds 4096 bytes")
    return csv


def migration_override(raw):
    # Older callers can supply JSON arrays or comma-separated IDs as assertions.
    if len(raw.encode()) > MAX_BYTES:
        raise ValueError("T3_V2_MIGRATIONS too large")
    if raw.lstrip().startswith("["):
        return migration_label(json.loads(raw))
    parts = [part.strip() for part in raw.split(",")]
    if any(not re.fullmatch(r"[1-9][0-9]*", part) for part in parts):
        raise ValueError("invalid T3_V2_MIGRATIONS")
    return migration_label([int(part) for part in parts])


def verify(manifest_path, migrations_path):
    doc = read_json(manifest_path)
    if not isinstance(doc, dict) or type(doc.get("schema")) is not int or doc["schema"] != 1:
        raise ValueError("invalid runtime.json schema")
    expected = {
        "version": os.environ["RUNTIME_VERSION"] or os.environ["T3_VERSION"],
        "t3_version": os.environ["T3_VERSION"],
        "runtime_agent_version": os.environ["RUNTIME_AGENT_VERSION"],
        "min_client_version": os.getenv("MIN_CLIENT_VERSION", ""),
        "settings_defaults_digest": os.getenv("SETTINGS_DEFAULTS_DIGEST", ""),
        "features": sorted(features(os.environ["RUNTIME_FEATURES"])),
        "clis": {},
    }
    for key, value in expected.items():
        if doc.get(key) != value:
            raise ValueError(f"runtime.json {key} differs from build arguments")
    migrations = migration_label(doc.get("t3_v2_migrations"))
    if migration_label(read_json(migrations_path)) != migrations:
        raise ValueError("MIGRATIONS.json differs from runtime.json")
    capability = doc.get("controlled_access_v2")
    if type(capability) is not bool:
        raise ValueError("controlled_access_v2 must be a JSON boolean")
    canonical = json.dumps(doc, sort_keys=True, separators=(",", ":"), allow_nan=False)
    return {
        "T3_V2_MIGRATIONS": migrations,
        "CONTROLLED_ACCESS_V2": "true" if capability else "false",
        "RUNTIME_MANIFEST_SHA256": hashlib.sha256(canonical.encode()).hexdigest(),
        "T3_V2_MIGRATIONS_KNOWN": "true",
        "CONTROLLED_ACCESS_V2_KNOWN": "true",
    }


def main():
    parser = argparse.ArgumentParser()
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--build-args", action="store_true")
    mode.add_argument("--export", type=Path, nargs="+")
    mode.add_argument("--final", action="store_true")
    parser.add_argument("--manifest", type=Path, default=Path("/opt/opengent/runtime.json"))
    parser.add_argument("--migrations-file", type=Path, default=Path("/opt/t3/MIGRATIONS.json"))
    args = parser.parse_args()
    if args.build_args:
        emit_build_args()
        return
    if args.final:
        if not os.getenv("RUNTIME_MANIFEST_SHA256"):
            raise ValueError("missing runtime metadata. Use make runtime-image or make runtime-image-multiarch")
        labels = verify(args.manifest, args.migrations_file)
    else:
        labels = None
        for directory in args.export:
            current = verify(directory / "runtime.json", directory / "MIGRATIONS.json")
            if labels and current != labels:
                field = next(key for key in labels if labels[key] != current[key])
                raise ValueError(f"{field} differs across platforms ({directory.name})")
            labels = current
    for key, value in labels.items():
        supplied = os.getenv(key, "")
        if not args.final and not supplied:
            continue
        if key == "T3_V2_MIGRATIONS" and not args.final:
            supplied = migration_override(supplied)
        if supplied != value:
            raise ValueError(f"{key} differs from seed evidence")
    if not args.final:
        for key, value in labels.items():
            print(f"{key}={value}")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, KeyError, RecursionError) as exc:
        raise SystemExit(f"runtime metadata: {exc}") from None
