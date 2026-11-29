#!/usr/bin/env python3
import importlib.util
import json
import sqlite3
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).with_name("import-identity-mappings.py")
SPEC = importlib.util.spec_from_file_location("mapping_import", SCRIPT)
MAPPING_IMPORT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MAPPING_IMPORT)


SCHEMA = """
CREATE TABLE people (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    canonical_name TEXT NOT NULL,
    whatsapp_jid TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE meet_aliases (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL,
    alias TEXT NOT NULL,
    normalized_alias TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    FOREIGN KEY (person_id) REFERENCES people(id) ON DELETE CASCADE
);
"""


class MappingImportTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = Path(self.temporary.name)
        self.database = self.root / "runtime.db"
        connection = sqlite3.connect(self.database)
        connection.executescript(SCHEMA)
        connection.execute(
            """
            INSERT INTO people
                (username, canonical_name, whatsapp_jid, created_at, updated_at)
            VALUES ('yatin', 'Old Name', 'old@s.whatsapp.net', 1, 1)
            """
        )
        connection.execute(
            """
            INSERT INTO meet_aliases
                (person_id, alias, normalized_alias, created_at)
            VALUES (1, 'Yatin T', 'yatin t', 1)
            """
        )
        connection.commit()
        connection.close()

    def tearDown(self):
        self.temporary.cleanup()

    def write_export(self, people):
        path = self.root / "mappings.json"
        path.write_text(
            json.dumps({"version": 1, "people": people}),
            encoding="utf-8",
        )
        return path

    def test_merges_people_and_aliases_without_deleting_existing_aliases(self):
        export = self.write_export([
            {
                "username": "yatin",
                "canonicalName": "Yatin",
                "whatsappJID": "916355442207@s.whatsapp.net",
                "meetAliases": ["Yatin T", "Yatin"],
            },
            {
                "username": "disha",
                "canonicalName": "Disha",
                "whatsappJID": "139659468390447@lid",
                "meetAliases": ["Disha"],
            },
        ])

        people = MAPPING_IMPORT.load_people(export)
        aliases = MAPPING_IMPORT.import_people(self.database, people)

        self.assertEqual(aliases, 2)
        connection = sqlite3.connect(self.database)
        self.assertEqual(
            connection.execute(
                """
                SELECT canonical_name, whatsapp_jid
                FROM people
                WHERE username = 'yatin'
                """
            ).fetchone(),
            ("Yatin", "916355442207@s.whatsapp.net"),
        )
        self.assertEqual(
            connection.execute("SELECT COUNT(*) FROM people").fetchone()[0],
            2,
        )
        self.assertEqual(
            connection.execute("SELECT COUNT(*) FROM meet_aliases").fetchone()[0],
            3,
        )
        connection.close()

    def test_conflict_rolls_back_the_complete_import(self):
        export = self.write_export([
            {
                "username": "disha",
                "canonicalName": "Disha",
                "whatsappJID": "139659468390447@lid",
                "meetAliases": ["Yatin T"],
            },
        ])

        with self.assertRaisesRegex(ValueError, "belongs to another mapping"):
            MAPPING_IMPORT.import_people(
                self.database,
                MAPPING_IMPORT.load_people(export),
            )

        connection = sqlite3.connect(self.database)
        self.assertEqual(
            connection.execute("SELECT COUNT(*) FROM people").fetchone()[0],
            1,
        )
        connection.close()


if __name__ == "__main__":
    unittest.main()
