"""Summarize expenses by category using only Python's standard library."""

import argparse
import csv
from decimal import Decimal


def summarize(rows):
    totals = {}
    for row in rows:
        category = row["category"]
        totals[category] = totals.get(category, Decimal("0")) + Decimal(row["amount"])
    return totals


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("csv_file", help="CSV with date, category, description, amount")
    args = parser.parse_args()
    with open(args.csv_file, newline="", encoding="utf-8") as source:
        totals = summarize(csv.DictReader(source))
    for category, amount in sorted(totals.items()):
        print(f"{category}: {amount:.2f}")
    print(f"total: {sum(totals.values(), Decimal('0')):.2f}")


if __name__ == "__main__":
    main()
