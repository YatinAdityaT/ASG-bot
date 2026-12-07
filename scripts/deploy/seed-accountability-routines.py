#!/usr/bin/env python3
import argparse
import json
import sqlite3
import time
from pathlib import Path


TEMPLATES = (
    ("Walk to office", 1, 8 * 60 + 30, 60, 30),
    ("Walk home", 1, 17 * 60 + 30, 60, 30),
    ("Gym", 2, 16 * 60, 120, 30),
    ("Walk to office", 3, 8 * 60 + 30, 60, 30),
    ("Walk home", 3, 17 * 60 + 30, 60, 30),
    ("Gym", 4, 16 * 60, 120, 30),
    ("Walk to office", 5, 8 * 60 + 30, 60, 30),
    ("Walk home", 5, 17 * 60 + 30, 60, 30),
    ("Swimming", 6, 7 * 60, 60, 30),
    ("Swimming", 0, 7 * 60, 60, 30),
    ("Daily correctives", 0, 6 * 60, 30, 0),
    ("Daily correctives", 1, 6 * 60, 30, 0),
    ("Daily correctives", 2, 6 * 60, 30, 0),
    ("Daily correctives", 3, 6 * 60, 30, 0),
    ("Daily correctives", 4, 6 * 60, 30, 0),
    ("Daily correctives", 5, 6 * 60, 30, 0),
    ("Daily correctives", 6, 6 * 60, 30, 0),
)


def resolve_database(config_path, deploy_root):
    config = json.loads(config_path.read_text(encoding="utf-8-sig"))
    configured = Path(str(config.get("dbPath", "")).strip() or "whatsmeow.db")
    if configured.is_absolute():
        return configured
    return deploy_root / configured


def person_id(connection, username):
    row = connection.execute(
        "SELECT id FROM people WHERE username = ? COLLATE NOCASE",
        (username,),
    ).fetchone()
    if not row:
        raise ValueError(f"No identity mapping exists for @{username}")
    return row[0]


def seed_routines(database_path, chat_id, owner_username, buddy_username):
    connection = sqlite3.connect(database_path, timeout=30)
    connection.execute("PRAGMA foreign_keys = ON")
    try:
        connection.execute("BEGIN IMMEDIATE")
        owner_id = person_id(connection, owner_username)
        buddy_id = person_id(connection, buddy_username)
        now = time.time_ns()
        for (
            name,
            weekday,
            start_minutes,
            duration_minutes,
            preparation_minutes,
        ) in TEMPLATES:
            connection.execute(
                """
                INSERT INTO accountability_routines (
                    chat_id, owner_person_id, buddy_person_id, name,
                    weekday, local_start_minutes, timezone,
                    preparation_minutes, followup_minutes,
                    duration_minutes, active, created_at, updated_at
                ) VALUES (?, ?, ?, ?, ?, ?, 'Asia/Kolkata', ?, 15, ?, 1, ?, ?)
                ON CONFLICT (
                    chat_id, owner_person_id, name, weekday,
                    local_start_minutes
                ) DO UPDATE SET
                    buddy_person_id = excluded.buddy_person_id,
                    timezone = excluded.timezone,
                    preparation_minutes = excluded.preparation_minutes,
                    followup_minutes = excluded.followup_minutes,
                    duration_minutes = excluded.duration_minutes,
                    active = 1,
                    updated_at = excluded.updated_at
                """,
                (
                    chat_id,
                    owner_id,
                    buddy_id,
                    name,
                    weekday,
                    start_minutes,
                    preparation_minutes,
                    duration_minutes,
                    now,
                    now,
                ),
            )
        connection.commit()
    except Exception:
        connection.rollback()
        raise
    finally:
        connection.close()
    return len(TEMPLATES)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", required=True, type=Path)
    parser.add_argument("--deploy-root", required=True, type=Path)
    parser.add_argument("--chat-id", required=True)
    parser.add_argument("--owner", default="yatin")
    parser.add_argument("--buddy", default="disha")
    parser.add_argument("--result", type=Path)
    args = parser.parse_args()

    database_path = resolve_database(args.config, args.deploy_root)
    count = seed_routines(
        database_path,
        args.chat_id,
        args.owner,
        args.buddy,
    )
    result = {
        "ok": True,
        "database": str(database_path),
        "chatID": args.chat_id,
        "owner": args.owner,
        "buddy": args.buddy,
        "routines": count,
    }
    if args.result:
        args.result.write_text(json.dumps(result, indent=2), encoding="utf-8")
    print(
        f"Seeded {count} weekly routines for @{args.owner} "
        f"with @{args.buddy} as buddy."
    )


if __name__ == "__main__":
    main()
