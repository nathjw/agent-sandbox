# ── Ensure the local SQL Server (Docker) container is running (opt-in, per-sandbox) ──
# Gated on the per-sandbox marker the CLI pushes into every clone at `vm new`/`vm run`/
# `vm options` time (Claude.Sbx.Cli's SandboxConstants.SqlAutoStartMarkerPath) — the golden
# image is built once and cloned for every sandbox, so the per-sandbox auto-start choice
# cannot live in this baked hook itself and must be read from a side-channel file instead.
# Missing/empty/unreadable marker (e.g. a golden image or clone that pre-dates this feature)
# is treated as OFF (fail-open-to-OFF), matching the CLI's SqlAutoStartResolver.GlobalDefault.
# Backgrounded because first run pulls the image (~1.5GB). Best-effort: this hook must
# NEVER break or error a login shell, so every step is guarded and failures are swallowed.
if [ "$(cat /home/agent/.claude-sbx-sql-autostart 2>/dev/null)" = "1" ]; then
    if command -v docker &>/dev/null && docker info &>/dev/null 2>&1; then
        if ! docker ps -q --filter name=sqlserver 2>/dev/null | grep -q .; then
            ( docker run -d --name sqlserver --restart=unless-stopped \
                -e 'ACCEPT_EULA=Y' \
                -e 'MSSQL_SA_PASSWORD=Password01!' \
                -p 1433:1433 \
                mcr.microsoft.com/mssql/server:2022-latest 2>/dev/null || \
              docker start sqlserver 2>/dev/null ) &
        fi
    fi
else
    # Marker OFF (or missing/empty): stop the container if it's running, but do NOT remove it.
    # The flag can be toggled off after the container was already started (e.g. `vm options
    # --no-sql`); without this the container would linger, and `--restart=unless-stopped` would
    # even revive it across a VM reboot. A manual `docker stop` clears that restart intent, so it
    # stays down while the flag is off; the `docker start sqlserver` fallback above resumes this
    # SAME container (data intact) if the flag is turned back on. Backgrounded + fully fail-safe.
    if command -v docker &>/dev/null && docker info &>/dev/null 2>&1; then
        if docker ps -q --filter name=sqlserver 2>/dev/null | grep -q .; then
            ( docker stop sqlserver >/dev/null 2>&1 || true ) &
        fi
    fi
fi

# ── Stage the SQL helper script + workspace CLAUDE.md into the persistent /data disk ──
# /data is mounted per-sandbox AFTER the golden clone boots, so this cannot happen at
# golden-build time (write_files/runcmd) — do it here, on first login, once /data/workspace
# exists. Best-effort throughout: never break a login (e.g. a non-root login that can create
# but not chown). setup-sql.sh is existence-guarded (copy once, never overwritten — it's a
# fallback script the agent may edit); CLAUDE.md is tool-owned and REFRESHED every login (see
# below) so it never goes stale relative to the marker.
if [ -d /data/workspace ]; then
    mkdir -p /data/workspace/sandbox 2>/dev/null || true
    if [ ! -f /data/workspace/sandbox/setup-sql.sh ]; then
        cp /usr/local/share/claude-sbx/setup-sql.sh /data/workspace/sandbox/setup-sql.sh 2>/dev/null || true
        chmod 0755 /data/workspace/sandbox/setup-sql.sh 2>/dev/null || true
    fi
    # CLAUDE.md is tool-owned guidance (unlike setup-sql.sh above) and must REFRESH on every
    # login rather than copy-once: the SQL auto-start marker can change after the sandbox was
    # first created (e.g. via `vm options`), and a stale ON/OFF message would misdirect the
    # agent about whether SQL Server is actually running. Select the variant that matches the
    # marker read at the top of this file.
    if [ "$(cat /home/agent/.claude-sbx-sql-autostart 2>/dev/null)" = "1" ]; then
        cp /usr/local/share/claude-sbx/workspace-CLAUDE.md /data/workspace/CLAUDE.md 2>/dev/null || true
    else
        cp /usr/local/share/claude-sbx/workspace-CLAUDE.sql-off.md /data/workspace/CLAUDE.md 2>/dev/null || true
    fi
    chown agent:agent /data/workspace/sandbox/setup-sql.sh /data/workspace/CLAUDE.md 2>/dev/null || true
fi
