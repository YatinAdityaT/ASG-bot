#!/usr/bin/env python3
import importlib.util
import sqlite3
import tempfile
import unittest
from pathlib import Path


SCRIPT_PATH = Path(__file__).with_name("seed-accountability-routines.py")
SPEC = importlib.util.spec_from_file_location("seed_accountability", SCRIPT_PATH)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class SeedAccountabilityRoutinesTest(unittest.TestCase):
    def test_seed_is_idempotent_and_uses_expected_weekly_schedule(self):
        with tempfile.TemporaryDirectory() as directory:
            database_path = Path(directory) / "bot.db"
            connection = sqlite3.connect(database_path)
            connection.executescript(
                """
                CREATE TABLE people (
                    id INTEGER PRIMARY KEY,
                    username TEXT NOT NULL COLLATE NOCASE UNIQUE
                );
                INSERT INTO people (id, username) VALUES (1, 'yatin');
                INSERT INTO people (id, username) VALUES (2, 'disha');
                CREATE TABLE accountability_routines (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    chat_id TEXT NOT NULL,
                    owner_person_id INTEGER NOT NULL,
                    buddy_person_id INTEGER,
                    name TEXT NOT NULL,
                    weekday INTEGER NOT NULL,
                    local_start_minutes INTEGER NOT NULL,
                    timezone TEXT NOT NULL,
                    preparation_minutes INTEGER NOT NULL,
                    followup_minutes INTEGER NOT NULL,
                    duration_minutes INTEGER NOT NULL,
                    active INTEGER NOT NULL,
                    created_at INTEGER NOT NULL,
                    updated_at INTEGER NOT NULL,
                    UNIQUE (
                        chat_id, owner_person_id, name, weekday,
                        local_start_minutes
                    )
                );
                """
            )
            connection.close()

            for _ in range(2):
                count = MODULE.seed_routines(
                    database_path,
                    "fitness@g.us",
                    "yatin",
                    "disha",
                )
                self.assertEqual(count, 17)

            connection = sqlite3.connect(database_path)
            rows = connection.execute(
                """
                SELECT name, weekday, local_start_minutes,
                    duration_minutes, preparation_minutes,
                    followup_minutes, timezone, buddy_person_id
                FROM accountability_routines
                ORDER BY weekday, local_start_minutes
                """
            ).fetchall()
            connection.close()

            self.assertEqual(len(rows), 17)
            for weekday in range(7):
                self.assertIn(
                    (
                        "Daily correctives",
                        weekday,
                        360,
                        30,
                        0,
                        15,
                        "Asia/Kolkata",
                        2,
                    ),
                    rows,
                )
            self.assertIn(("Swimming", 0, 420, 60, 30, 15, "Asia/Kolkata", 2), rows)
            self.assertIn(("Walk to office", 1, 510, 60, 30, 15, "Asia/Kolkata", 2), rows)
            self.assertIn(("Walk home", 5, 1050, 60, 30, 15, "Asia/Kolkata", 2), rows)
            self.assertIn(("Gym", 4, 960, 120, 30, 15, "Asia/Kolkata", 2), rows)


if __name__ == "__main__":
    unittest.main()
