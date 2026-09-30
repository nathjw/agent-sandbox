# 13 — dotClaude Config Bundle (merge + push)

Source: `ClaudeConfigBundleService.cs`, `DotClaudeMergeService.cs`, `JsonMergeHelper.cs`,
`ClaudeConfigExclusions.cs`, `VmConfigPusher.cs`.

## Layers & merge

- Source dirs: `ClaudeCode/dotClaude/` (base + `profiles/<name>/`) + `~/.claude-sbx/local/…`
  (local overrides; same structure). Profile `none` = base only.
- Merge = clean staging dir → copy base layer (excluding `profiles/`, `local/` subdirs and
  excluded files) → overlay profile layer → overlay local layer.
- **Overlay semantics**:
  - `settings.json` — JSON **deep merge** (objects merge recursively, overlay wins on scalars and
    on non-object values; arrays are replaced wholesale, not concatenated).
  - `agents/`, `skills/`, `commands/` dirs — file-by-file overlay (overlay file replaces same-name
    base file, others kept; `.gitkeep` skipped).
  - `status-line.py`, `CLAUDE.md` — whole-file replace when present in overlay.
  - Host `CLAUDE.md` (the workspace working dir's) is copied into the bundle **only when neither
    the base nor any profile layer provides one** (`IncludedHostClaudeMd`).
- **Security exclusion**: `.credentials.json` never copied into the bundle (skip at copy + final
  sweep of the staging dir + warning log). This is the one hard security rule of the bundle.
- Hash: SHA-256 over (ordered relative path bytes ∥ file content bytes) for every file sorted by
  relative path (ordinal, `/` separators) — drives the warm-run config-freshness gate.

## Push to guest (`VmConfigPusher`)

- Target: `~agent/.claude/` = `/home/agent/.claude`.
- **Ownership problem**: multipass exec/transfer run as `ubuntu`, which cannot write into
  `agent`'s home. Sequence per file: `sudo mkdir -p` parents → stage in `/tmp` (ubuntu-writable)
  → transfer → `sudo mv` into place → `sudo chown agent:agent`.
  (Go port with direct SSH as `agent` can write directly — keep a plain SFTP upload + mkdir.)
- After push: `.claude.json` defaults merge (`python3 -c merge-claude-json.py <path> <defaults>`
  with defaults `{"autoUpdates": true, "hasCompletedOnboarding": true}`, run as `sudo -u agent`,
  file rewritten 0600 indent=2, our keys win via dict.update) + SQL auto-start marker.

## Go notes

- Deep-merge in Go: unmarshal into `map[string]any`, recurse, arrays replaced. Write with 2-space
  indent. Simple.
- Hash: identical algorithm for byte-stable refresh gates.
