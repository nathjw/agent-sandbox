#!/usr/bin/env python3
#
# list-claude-sessions.py — enumerate Claude Code sessions recorded in the sandbox's
# ~/.claude, for the `vm usage` session picker.
#
# Positional arguments (all required):
#   sys.argv[1]  claude_home — on-guest Claude home directory
#                (e.g. /home/agent/.claude), containing history.jsonl and projects/
#
# why:
#   * history.jsonl only records INTERACTIVELY-TYPED prompts. A session driven via
#     --resume/--continue, or non-interactively, has a transcript under
#     projects/*/*.jsonl but no history.jsonl line, so it was previously invisible to
#     this enumeration. This script unions both sources so every session with a
#     transcript is discoverable, while keeping history.jsonl's richer typed-prompt
#     display for sessions that have one.
#   * A missing or empty history file, or a missing/empty projects/ dir, is NOT an
#     error — it means the sandbox has recorded no prompts/transcripts yet, so this
#     prints `[]` rather than failing. The caller (ClaudeSessionLister) maps that
#     straight to an empty list.
#   * history.jsonl is one JSON object per line: {"display", "timestamp" (epoch-ms),
#     "project", "sessionId"}. A malformed line (invalid JSON, non-object, or missing
#     sessionId) is skipped rather than aborting the whole enumeration — one bad line
#     must not hide every other session.
#   * History lines are grouped by sessionId. For each group:
#       - summary      = "display" of the EARLIEST entry (by timestamp), collapsed to a
#                        single line and capped at SUMMARY_MAX_LEN chars (see make_summary)
#       - startedAt    = min timestamp across the group
#       - lastActivity = max timestamp across the group
#       - project      = "project" of the LATEST entry (by timestamp) — the session's
#                        most recently known working directory
#   * Sessions found ONLY as a projects/<dir>/<sessionId>.jsonl transcript (no
#     history.jsonl line) are derived from the transcript itself:
#       - sessionId    = the transcript file name stem
#       - summary      = the first human-typed prompt text found in the transcript
#                        (skipping meta/tool-result/sidechain entries), collapsed +
#                        capped the same way as the history path, else the sessionId
#                        itself
#       - startedAt/lastActivity = min/max of the transcript entries' "timestamp"
#                        fields (ISO-8601, converted to epoch-ms), falling back to the
#                        transcript file's mtime when no entry carries a timestamp
#       - project      = the transcript's containing directory
#   * A sessionId present in BOTH sources keeps its history.jsonl entry — history's
#     typed-prompt display is preferred over the transcript-derived fallback.
#   * A summary is ALWAYS a short single-line string (never the full, potentially huge,
#     first prompt) so the script's total stdout stays small regardless of input size —
#     see SUMMARY_MAX_LEN / make_summary below.
#   * Non-regular files matched by the projects/*/*.jsonl glob (directories, FIFOs,
#     sockets, dangling symlinks) are skipped rather than opened, so a stray non-regular
#     entry under projects/ can never block this script forever or masquerade as a
#     phantom session.
#   * Output is a single JSON array written to stdout, sorted by lastActivity
#     descending (most recently active session first), matching how a picker should
#     present sessions.

import glob, json, os, stat, sys
from datetime import datetime

claude_home = sys.argv[1]
history_path = os.path.join(claude_home, "history.jsonl")
projects_glob = os.path.join(claude_home, "projects", "*", "*.jsonl")

# A session-picker label is never more than a short line: cap every "summary" to a single-line,
# length-bounded string so the script's total stdout stays tiny (a few KB even for hundreds of
# sessions) regardless of how large a recorded prompt is. Without this, a single huge pasted
# prompt makes the whole enumeration's stdout unbounded, which can exceed what the multipass exec
# transport drains in one write and hang the call forever (see the guest-side write that never
# returns once the pipe backs up).
SUMMARY_MAX_LEN = 200


def make_summary(text):
    """Collapse `text` to a single-line string capped at SUMMARY_MAX_LEN characters (with a
    trailing ellipsis when truncated). Returns None/non-str input unchanged."""
    if not isinstance(text, str):
        return text
    collapsed = " ".join(text.split())
    if len(collapsed) <= SUMMARY_MAX_LEN:
        return collapsed
    return collapsed[: SUMMARY_MAX_LEN - 1].rstrip() + "…"

try:
    with open(history_path, "r") as f:
        history_lines = f.readlines()
except (FileNotFoundError, OSError):
    history_lines = []

history_groups = {}  # sessionId -> list of (timestamp, display, project), in file order

for line in history_lines:
    line = line.strip()
    if not line:
        continue
    try:
        entry = json.loads(line)
    except ValueError:
        continue
    if not isinstance(entry, dict):
        continue
    session_id = entry.get("sessionId")
    if not session_id:
        continue
    timestamp = entry.get("timestamp")
    if not isinstance(timestamp, (int, float)):
        timestamp = 0
    history_groups.setdefault(session_id, []).append((timestamp, entry.get("display"), entry.get("project")))

sessions_by_id = {}

for session_id, entries in history_groups.items():
    entries.sort(key=lambda e: e[0])
    earliest = entries[0]
    latest = entries[-1]
    sessions_by_id[session_id] = {
        "sessionId": session_id,
        "summary": make_summary(earliest[1]),
        "startedAt": earliest[0],
        "lastActivity": latest[0],
        "project": latest[2],
    }


def parse_iso_ms(value):
    """ISO-8601 transcript timestamp (e.g. "2026-06-26T03:49:44.947Z") -> epoch-ms, or None."""
    if not isinstance(value, str) or not value:
        return None
    try:
        normalised = value[:-1] + "+00:00" if value.endswith("Z") else value
        return int(datetime.fromisoformat(normalised).timestamp() * 1000)
    except ValueError:
        return None


def flatten_text(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        parts = [b["text"] for b in content if isinstance(b, dict) and isinstance(b.get("text"), str)]
        return "\n".join(parts)
    return None


def is_human_prompt(entry):
    """True if `entry` is a genuine, top-level human-typed prompt (not meta, not a
    tool result, not a sub-agent sidechain turn)."""
    if entry.get("type") != "user" or entry.get("isMeta") or entry.get("isSidechain"):
        return False
    if "toolUseResult" in entry or entry.get("sourceToolAssistantUUID"):
        return False
    message = entry.get("message")
    if not isinstance(message, dict) or message.get("role") != "user":
        return False
    content = message.get("content")
    if isinstance(content, list) and any(isinstance(b, dict) and b.get("type") == "tool_result" for b in content):
        return False
    return True


def derive_transcript_session(path, session_id):
    try:
        with open(path, "r", encoding="utf-8") as f:
            raw_lines = f.readlines()
    except OSError:
        raw_lines = []

    timestamps_ms = []
    summary = None
    for raw in raw_lines:
        raw = raw.strip()
        if not raw:
            continue
        try:
            entry = json.loads(raw)
        except ValueError:
            continue
        if not isinstance(entry, dict):
            continue

        ms = parse_iso_ms(entry.get("timestamp"))
        if ms is not None:
            timestamps_ms.append(ms)

        if summary is None and is_human_prompt(entry):
            text = flatten_text(entry["message"].get("content"))
            if text and text.strip():
                summary = make_summary(text.strip())

    if timestamps_ms:
        started_at, last_activity = min(timestamps_ms), max(timestamps_ms)
    else:
        try:
            mtime_ms = int(os.path.getmtime(path) * 1000)
        except OSError:
            mtime_ms = 0
        started_at = last_activity = mtime_ms

    return {
        "sessionId": session_id,
        "summary": summary or session_id,
        "startedAt": started_at,
        "lastActivity": last_activity,
        "project": os.path.dirname(path),
    }


for transcript_path in glob.glob(projects_glob):
    file_name = os.path.basename(transcript_path)
    if not file_name.endswith(".jsonl"):
        continue
    session_id = file_name[: -len(".jsonl")]
    if not session_id or session_id in sessions_by_id:
        continue
    try:
        # lstat (not stat) so a dangling symlink is skipped too, rather than following it. A FIFO,
        # socket, device, or directory named "<id>.jsonl" must never be open()ed here — a FIFO in
        # particular blocks forever on open()/read() with no writer, which would hang this script
        # (and, transitively, the multipass exec call driving it) indefinitely.
        if not stat.S_ISREG(os.lstat(transcript_path).st_mode):
            continue
    except OSError:
        # Gone or unreadable between glob() and lstat() — skip rather than fail the enumeration.
        continue
    sessions_by_id[session_id] = derive_transcript_session(transcript_path, session_id)

sessions = list(sessions_by_id.values())
sessions.sort(key=lambda s: s["lastActivity"], reverse=True)
print(json.dumps(sessions))
