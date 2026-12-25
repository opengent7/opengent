#!/usr/bin/env python3
"""Extract the migrations actually applied by the Runtime seed process."""

import json
from pathlib import Path
import sqlite3
import sys


def read_migrations(database: Path) -> list[int]:
    db = sqlite3.connect(database.resolve().as_uri() + "?mode=ro", uri=True)
    try:
        rows = db.execute("SELECT migration_id FROM effect_sql_migrations ORDER BY migration_id LIMIT 513")
        ids = [row[0] for row in rows]
    finally:
        db.close()
    if not 0 < len(ids) <= 512:
        raise SystemExit("expected 1..512 T3 migrations")
    if any(type(value) is not int or value <= 0 for value in ids) or len(ids) != len(set(ids)):
        raise SystemExit("T3 migration IDs must be unique positive integers")
    return ids


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: read-t3-migration-ids.py <statev2.sqlite>")
    print(json.dumps(read_migrations(Path(sys.argv[1]))))
