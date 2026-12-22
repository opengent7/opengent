#!/usr/bin/env python3
"""Fail-closed detector for T3 controlled-access v2 support.

Inspects either an unpacked runtime directory (--dir /opt/t3) or one or more
verified T3 release archives (--archive <tar.gz> ...). Scans both the bundled
T3 SEA executable ("t3") and JS bundle files (.js/.mjs/.cjs) using streaming
chunk reads, emitting "true" only when EVERY inspected target contains ALL
required controlled-access v2 markers; otherwise emits "false".
"""

import argparse
import os
import pathlib
import sys
import tarfile

MARKERS = (
    b"/api/opengent/pairing/abort",
    b"x-opengent-expected-grant",
)
VALID_SUFFIXES = (".js", ".mjs", ".cjs")
MAX_JS_BYTES = 32 * 1024 * 1024
MAX_BIN_BYTES = 512 * 1024 * 1024
CHUNK_BYTES = 4 * 1024 * 1024
OVERLAP_BYTES = max(len(m) for m in MARKERS) - 1


def _size_limit_for_name(name: str) -> int | None:
    base = os.path.basename(name)
    if base == "t3":
        return MAX_BIN_BYTES
    if base.endswith(VALID_SUFFIXES):
        return MAX_JS_BYTES
    return None


def _scan_stream(fh, found: set[bytes]) -> None:
    tail = b""
    while len(found) < len(MARKERS):
        chunk = fh.read(CHUNK_BYTES)
        if not chunk:
            break
        buf = tail + chunk.lower()
        for marker in MARKERS:
            if marker not in found and marker in buf:
                found.add(marker)
        if OVERLAP_BYTES > 0:
            tail = buf[-OVERLAP_BYTES:]


def detect_in_dir(root: pathlib.Path) -> bool:
    if not root.is_dir():
        return False
    found: set[bytes] = set()
    try:
        for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
            if len(found) == len(MARKERS):
                break
            dirnames[:] = [
                d for d in dirnames if not (pathlib.Path(dirpath) / d).is_symlink()
            ]
            for name in filenames:
                if len(found) == len(MARKERS):
                    break
                limit = _size_limit_for_name(name)
                if limit is None:
                    continue
                p = pathlib.Path(dirpath) / name
                if p.is_symlink() or not p.is_file():
                    continue
                try:
                    if p.stat().st_size > limit:
                        continue
                    with p.open("rb") as fh:
                        _scan_stream(fh, found)
                except OSError:
                    continue
    except OSError:
        return False
    return len(found) == len(MARKERS)


def detect_in_archive(archive_path: pathlib.Path) -> bool:
    if not archive_path.is_file():
        return False
    found: set[bytes] = set()
    try:
        with tarfile.open(archive_path, "r:gz") as tf:
            for member in tf.getmembers():
                if len(found) == len(MARKERS):
                    break
                if not member.isfile():
                    continue
                limit = _size_limit_for_name(member.name)
                if limit is None or member.size > limit:
                    continue
                fh = tf.extractfile(member)
                if fh is None:
                    continue
                with fh:
                    _scan_stream(fh, found)
    except Exception:
        return False
    return len(found) == len(MARKERS)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Detect T3 controlled-access v2 markers in a directory or archive set."
    )
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--dir", type=pathlib.Path, help="Unpacked T3 directory (e.g. /opt/t3)")
    group.add_argument(
        "--archive",
        action="append",
        type=pathlib.Path,
        help="Verified T3 .tar.gz archive (may be repeated; all must support v2)",
    )
    args = parser.parse_args(argv)
    if args.dir is not None:
        supported = detect_in_dir(args.dir)
    else:
        supported = bool(args.archive) and all(detect_in_archive(a) for a in args.archive)
    sys.stdout.write("true\n" if supported else "false\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
