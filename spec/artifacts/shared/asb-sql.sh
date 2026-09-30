# ── Ensure the local SQL Server (Docker) container is running (always-on) ──
# Every sandbox runs SQL Server; it starts on login (backgrounded because first run pulls the
# image, ~1.5GB — the template pre-pulls so clones usually start instantly). Best-effort: this
# hook must NEVER break or error a login shell, so every step is guarded and failures are
# swallowed. `docker start` resumes the SAME container (data intact) after a stop.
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

# ── Stage the SQL helper script + workspace CLAUDE.md into the persistent /data disk ──
# /data is mounted per-sandbox AFTER the template clone boots, so this cannot happen at
# template-build time (write_files/runcmd) — do it here, on first login, once /data/workspace
# exists. Best-effort throughout: never break a login (e.g. a non-root login that can create
# but not chown). setup-sql.sh is existence-guarded (copy once, never overwritten — it's a
# fallback script the agent may edit); CLAUDE.md is tool-owned and REFRESHED every login (see
# below) so its message never goes stale.
if [ -d /data/workspace ]; then
    mkdir -p /data/workspace/sandbox 2>/dev/null || true
    if [ ! -f /data/workspace/sandbox/setup-sql.sh ]; then
        cp /usr/local/share/asb/setup-sql.sh /data/workspace/sandbox/setup-sql.sh 2>/dev/null || true
        chmod 0755 /data/workspace/sandbox/setup-sql.sh 2>/dev/null || true
    fi
    # CLAUDE.md is tool-owned guidance (unlike setup-sql.sh above) and must REFRESH on every
    # login rather than copy-once, so its message about the SQL Server state never goes stale.
    # There is a single variant: SQL Server is always-on.
    cp /usr/local/share/asb/workspace-CLAUDE.md /data/workspace/CLAUDE.md 2>/dev/null || true
    chown agent:agent /data/workspace/sandbox/setup-sql.sh /data/workspace/CLAUDE.md 2>/dev/null || true
fi
