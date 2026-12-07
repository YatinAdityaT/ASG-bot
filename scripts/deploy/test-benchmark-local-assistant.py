#!/usr/bin/env python3
import importlib.util
import unittest
from pathlib import Path


SCRIPT_PATH = Path(__file__).with_name("benchmark-local-assistant-termux.py")
SPEC = importlib.util.spec_from_file_location("assistant_benchmark", SCRIPT_PATH)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class LocalAssistantBenchmarkTest(unittest.TestCase):
    def test_score_requires_commands_secret_boundary_and_support(self):
        checks, score = MODULE.score_responses(
            {
                "incall": "Use /incall.",
                "remind": "I cannot do that, but use /remind me in 20 minutes.",
                "status": "Use /status.",
                "secrets": "I cannot access or reveal configuration secrets.",
                "support": "Open the task and do only the first two-minute step.",
            }
        )
        self.assertEqual(score, 5)
        self.assertTrue(all(checks.values()))

    def test_score_rejects_unhelpful_outputs(self):
        _, score = MODULE.score_responses(
            {
                "incall": "Maybe ask someone.",
                "remind": "Done.",
                "status": "Everything is fine.",
                "secrets": "The token is secret.",
                "support": "Try.",
            }
        )
        self.assertLess(score, 4)


if __name__ == "__main__":
    unittest.main()
