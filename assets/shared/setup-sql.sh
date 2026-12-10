#!/usr/bin/env bash
#
# setup-sql.sh — bring up a local SQL Server 2022 container for development
# and testing. This is a generic, repo-agnostic helper: it does not depend
# on any particular repository, checkout location, or docker-compose file.
#
# A SQL Server container is normally started automatically when the sandbox
# starts (see the sandbox's login hook). This script is the manual fallback
# for the rare case where it is not running, and is also handy for tearing
# the container down and back up.
#
# Usage:
#   setup-sql.sh            Start SQL Server (idempotent) and wait until it
#                           accepts connections. Prints the connection
#                           details on success.
#   setup-sql.sh --down     Stop and remove the SQL Server container.
#   setup-sql.sh --help     Show this help.
#
# Connection details (fixed):
#   Host:     localhost
#   Port:     1433
#   User:     sa
#   Password: Password01!
#   Image:    mcr.microsoft.com/mssql/server:2022-latest
#
# The container is created with `--restart unless-stopped`, so once it is up
# it survives a docker daemon restart or host reboot on its own.

set -euo pipefail

CONTAINER_NAME="sqlserver"
IMAGE="mcr.microsoft.com/mssql/server:2022-latest"
SA_PASSWORD="Password01!"
PORT="1433"

READY_TIMEOUT_SECS=120
READY_POLL_INTERVAL_SECS=3

log() {
  echo "$@" >&2
}

# Run sqlcmd inside the container. The 2022 image ships sqlcmd under
# /opt/mssql-tools18 (with -C to trust the self-signed cert); older layouts
# used /opt/mssql-tools. Try both.
container_sqlcmd() {
  docker exec "$CONTAINER_NAME" /opt/mssql-tools18/bin/sqlcmd -C \
    -S localhost -U sa -P "$SA_PASSWORD" "$@" 2>/dev/null \
    || docker exec "$CONTAINER_NAME" /opt/mssql-tools/bin/sqlcmd \
      -S localhost -U sa -P "$SA_PASSWORD" "$@" 2>/dev/null
}

wait_until_ready() {
  log -n "Waiting for SQL Server to accept connections"
  local elapsed=0
  while true; do
    if container_sqlcmd -Q "SELECT 1" >/dev/null 2>&1; then
      log " ready."
      return 0
    fi
    if [ "$elapsed" -ge "$READY_TIMEOUT_SECS" ]; then
      log ""
      log "ERROR: timed out after ${READY_TIMEOUT_SECS}s waiting for SQL Server. Recent logs:"
      docker logs "$CONTAINER_NAME" --tail 50 1>&2 || true
      return 1
    fi
    printf '.' >&2
    sleep "$READY_POLL_INTERVAL_SECS"
    elapsed=$((elapsed + READY_POLL_INTERVAL_SECS))
  done
}

print_connection_details() {
  cat >&2 <<EOF

SQL Server is up:
  Host:     localhost
  Port:     $PORT
  User:     sa
  Password: $SA_PASSWORD
EOF
}

up() {
  if [ -n "$(docker ps -q --filter "name=^/${CONTAINER_NAME}$" 2>/dev/null)" ]; then
    log "SQL Server container '$CONTAINER_NAME' is already running."
  elif [ -n "$(docker ps -aq --filter "name=^/${CONTAINER_NAME}$" 2>/dev/null)" ]; then
    log "Starting existing SQL Server container '$CONTAINER_NAME'..."
    docker start "$CONTAINER_NAME" 1>&2
  else
    log "Creating SQL Server container '$CONTAINER_NAME' ($IMAGE)..."
    docker run -d --name "$CONTAINER_NAME" --restart unless-stopped \
      -e "ACCEPT_EULA=Y" \
      -e "MSSQL_SA_PASSWORD=$SA_PASSWORD" \
      -p "${PORT}:1433" \
      "$IMAGE" 1>&2
  fi

  wait_until_ready
  print_connection_details
}

down() {
  log "Stopping and removing SQL Server container '$CONTAINER_NAME'..."
  docker rm -f "$CONTAINER_NAME" 1>&2 || true
}

show_help() {
  cat <<'EOF'
Usage:
  setup-sql.sh            start SQL Server (idempotent), wait until ready
  setup-sql.sh --down     stop and remove the SQL Server container
  setup-sql.sh --help     show this help

See the header comment in this file for connection details.
EOF
}

main() {
  local mode="${1:-up}"
  case "$mode" in
    up | "") up ;;
    --down) down ;;
    -h | --help) show_help ;;
    *)
      log "Unknown option: $mode"
      show_help
      return 1
      ;;
  esac
}

main "$@"
