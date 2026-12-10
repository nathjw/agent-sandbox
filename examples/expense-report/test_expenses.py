import subprocess
import sys
import unittest
from decimal import Decimal
from pathlib import Path

from expenses import summarize


class ExpenseTests(unittest.TestCase):
    def test_categories_and_decimal_precision(self):
        rows = [
            {"category": "travel", "amount": "0.10"},
            {"category": "travel", "amount": "0.20"},
            {"category": "food", "amount": "12.50"},
        ]
        self.assertEqual(summarize(rows), {"travel": Decimal("0.30"), "food": Decimal("12.50")})

    def test_empty_report(self):
        self.assertEqual(summarize([]), {})

    def test_sample_command(self):
        result = subprocess.run(
            [sys.executable, "expenses.py", "sample.csv"],
            cwd=Path(__file__).parent,
            capture_output=True,
            text=True,
            check=True,
        )
        self.assertEqual(result.stdout, "food: 12.50\ntravel: 27.50\ntotal: 40.00\n")


if __name__ == "__main__":
    unittest.main()
