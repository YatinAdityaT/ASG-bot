#!/usr/bin/env python3
import argparse
import json
import re
import sqlite3
import time
from pathlib import Path


USERNAME_PATTERN = re.compile(r"^[a-z0-9][a-z0-9_]{1,31}$")


def normalized_alias(value):
    return " ".join(value.split()).lower()


def load_people(path):
    payload = json.loads(path.read_text(encoding="utf-8-sig"))
    if payload.get("version") != 1 or not isinstance(payload.get("people"), list):
        raise ValueError("mapping export must contain version 1 and a people list")

    people = []
    usernames = set()
    whatsapp_jids = set()
    aliases = set()
    for entry in payload["people"]:
        if not isinstance(entry, dict):
            raise ValueError("each mapping must be an object")
        username = str(entry.get("username", "")).strip().lower()
        canonical_name = " ".join(str(entry.get("canonicalName", "")).split())
        whatsapp_jid = str(entry.get("whatsappJID", "")).strip()
        meet_aliases = entry.get("meetAliases", [])
        if not USERNAME_PATTERN.fullmatch(username):
            raise ValueError(f"invalid username: {username!r}")
        if not canonical_name or not whatsapp_jid:
            raise ValueError(f"missing name or WhatsApp identity for @{username}")
        if not isinstance(meet_aliases, list):
            raise ValueError(f"Meet aliases for @{username} must be a list")
        if username in usernames:
            raise ValueError(f"duplicate username: @{username}")
        if whatsapp_jid in whatsapp_jids:
            raise ValueError(f"duplicate WhatsApp identity: {whatsapp_jid}")
        usernames.add(username)
        whatsapp_jids.add(whatsapp_jid)

        cleaned_aliases = []
        for raw_alias in meet_aliases:
            alias = " ".join(str(raw_alias).split())
            normalized = normalized_alias(alias)
            if not alias:
                raise ValueError(f"empty Meet alias for @{username}")
            if normalized in aliases:
                raise ValueError(f"duplicate Meet alias: {alias}")
            aliases.add(normalized)
            cleaned_aliases.append(alias)
        people.append((username, canonical_name, whatsapp_jid, cleaned_aliases))
    return people


def resolve_database(config_path, deploy_root):
    config = json.loads(config_path.read_text(encoding="utf-8-sig"))
    configured = Path(str(config.get("dbPath", "")).strip())
    if not str(configured):
        configured = Path("whatsmeow.db")
    if configured.is_absolute():
        return configured
    return deploy_root / configured


def import_people(database_path, people):
    connection = sqlite3.connect(database_path, timeout=30)
    connection.execute("PRAGMA foreign_keys = ON")
    try:
        connection.execute("BEGIN IMMEDIATE")
        now = time.time_ns()
        imported_aliases = 0
        for username, canonical_name, whatsapp_jid, meet_aliases in people:
            existing = connection.execute(
                "SELECT id FROM people WHERE username = ? COLLATE NOCASE",
                (username,),
            ).fetchone()
            jid_owner = connection.execute(
                "SELECT id, username FROM people WHERE whatsapp_jid = ?",
                (whatsapp_jid,),
            ).fetchone()
            if jid_owner and (not existing or jid_owner[0] != existing[0]):
                raise ValueError(
                    f"WhatsApp identity {whatsapp_jid} belongs to @{jid_owner[1]}"
                )

            if existing:
                person_id = existing[0]
                connection.execute(
                    """
                    UPDATE people
                    SET canonical_name = ?, whatsapp_jid = ?, updated_at = ?
                    WHERE id = ?
                    """,
                    (canonical_name, whatsapp_jid, now, person_id),
                )
            else:
                cursor = connection.execute(
                    """
                    INSERT INTO people
                        (username, canonical_name, whatsapp_jid, created_at, updated_at)
                    VALUES (?, ?, ?, ?, ?)
                    """,
                    (username, canonical_name, whatsapp_jid, now, now),
                )
                person_id = cursor.lastrowid

            for alias in meet_aliases:
                normalized = normalized_alias(alias)
                owner = connection.execute(
                    """
                    SELECT person_id
                    FROM meet_aliases
                    WHERE normalized_alias = ?
                    """,
                    (normalized,),
                ).fetchone()
                if owner and owner[0] != person_id:
                    raise ValueError(f"Meet alias {alias!r} belongs to another mapping")
                if not owner:
                    connection.execute(
                        """
                        INSERT INTO meet_aliases
                            (person_id, alias, normalized_alias, created_at)
                        VALUES (?, ?, ?, ?)
                        """,
                        (person_id, alias, normalized, now),
                    )
                    imported_aliases += 1
        connection.commit()
        return imported_aliases
    except Exception:
        connection.rollback()
        raise
    finally:
        connection.close()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", required=True, type=Path)
    parser.add_argument("--deploy-root", required=True, type=Path)
    parser.add_argument("--input", required=True, type=Path)
    args = parser.parse_args()

    people = load_people(args.input)
    database_path = resolve_database(args.config, args.deploy_root)
    aliases = import_people(database_path, people)
    print(f"Imported {len(people)} people and {aliases} new Meet aliases.")


if __name__ == "__main__":
    main()
