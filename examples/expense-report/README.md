# Expense report demo

A deliberately small project for trying a coding agent in Agent Sandbox.
Requires Python 3; there are no packages to install.

```sh
python3 expenses.py sample.csv
python3 -m unittest -v
```

The starting report prints `food: 12.50`, `travel: 27.50`, and `total: 40.00`.
Suggested task: add `--category` filtering and tests without changing the
unfiltered output. An unknown category should produce `total: 0.00`.

Use synthetic data for the exercise. The agent may send project content to
its model provider. This example is MIT licensed; see `LICENSE`.
