# Workspace Guidance

You are running in a sandbox that is **pre-configured** — infrastructure is installed and
running. You should not need to run any setup steps yourself.

## SQL Server (running in Docker)

A SQL Server 2022 container starts automatically and is ready to use:

- Host: `localhost`
- Port: `1433`
- User: `sa`
- Password: `Password01!`
- Image: `mcr.microsoft.com/mssql/server:2022-latest`

Fallback: if it's ever not running, start it with `/data/workspace/sandbox/setup-sql.sh`.

## Pre-set environment variables

The `SQL_IntegrationTest_*` environment variables are already exported in every shell and
point at the SQL Server above — no configuration needed.
