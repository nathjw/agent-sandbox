# Workspace Guidance

You are running in a sandbox that is **pre-configured** — the tooling and container images you
need are installed and cached. Most infrastructure is ready to use; the one thing **not** running
by default is SQL Server (see below).

## SQL Server (not running by default)

SQL Server is **not started automatically** in this sandbox. If you need a database, start it
with:

    /data/workspace/sandbox/setup-sql.sh

On VM-backed sandboxes the SQL Server image is pre-pulled during setup, so startup is fast; on
other backends the first start may need to pull the image. Once running it listens on:

- Host: `localhost`
- Port: `1433`
- User: `sa`
- Password: `Password01!`
- Image: `mcr.microsoft.com/mssql/server:2022-latest`

These are the **same credentials** as the pre-set `SQL_IntegrationTest_*` environment variables,
so code reading those variables will connect once the container is up.

## Pre-set environment variables

The `SQL_IntegrationTest_*` environment variables are already exported in every shell and match
the SQL Server credentials above — but note they only reach a live server **after** you start the
container with the command above.
