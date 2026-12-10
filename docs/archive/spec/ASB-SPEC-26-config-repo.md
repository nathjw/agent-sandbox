# ASB-SPEC-26: Centralized configuration repo (profiles/agents from git)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## Goal

A user centralizes their asb configuration (profiles + agents) in a git repo.
asb pulls it into the state root so every machine runs from the same config.

## Behavior contract

1. **Configure**: `asb config set <owner/repo | url | local-path>`.
   - GitHub `owner/repo` shorthand expands to `https://github.com/owner/repo`
     (full URLs, scp-like ssh, and local paths ride verbatim; `.git` suffix
     stripped).
   - Access is verified BEFORE persisting via the host `git` binary
     (`git ls-remote <url> main`) — the user's existing credential chain
     (gh auth / credential manager) applies; private repos work as-is.
   - On success the repo is pulled immediately + the config persisted.
2. **Repo shape**: `agents/` and `profiles/` folders at the repo root, `main`
   branch. Missing folder → hard error (never silently ignored).
3. **Pull semantics**: the repo replaces/adds files under
   `<stateRoot>/profiles` and `<stateRoot>/agents` including nested folders.
   Local files NOT tracked by the repo are never deleted. An existing file is
   replaced (tmp + rename; crash-safe).
4. **Record**: `<stateRoot>/config-repo.json` stores `{"url", "lastCommit"}`
   — the commit of the last successful pull. Always targets `main`.
5. **Change check**: on every verb (root PersistentPreRunE, BEFORE first-run
   seeding so repo files land first — seeds only fill gaps), a cheap
   `git ls-remote <url> main` compares the remote main head to the recorded
   commit. Unchanged → no-op (no fetch, no copy). Moved → fetch + mirror +
   re-record, announced with a warning line.
6. **Failure model**: transport/auth failure of the AUTO check → warning +
   continue with the local copies (a broken connection must not brick every
   command). The same failure on `asb config set/pull` → hard error.
7. **Verbs** (gate-free — no Hyper-V required):
   - `asb config set <repo>` — verify + persist + immediate force pull
   - `asb config show` — url + last commit
   - `asb config pull` — force re-pull (also repairs local hand edits)
   - `asb config remove` — forget the repo (local profiles/agents stay)
   - `config` verbs skip the auto check themselves (no recursion).

## Implementation

- `internal/configrepo`: state load/save, ExpandURL, HeadSHA (ls-remote),
  Sync(stateRoot, url, lastCommit, force) — force re-copies even when
  unchanged (repair); change-check failure → ErrUnreachable sentinel;
  refreshCache (fetch --depth 1 + reset --hard + clean; corrupted cache
  re-cloned); mirrorTree (add/replace, never delete).
- CLI: `cmd/asb/verbs_config.go` (4 subcommands, gate-free subtree);
  auto-sync hook in root.go PersistentPreRunE (skipped for the config
  subtree).
- Clone cache: `<stateRoot>/config-repo` (shallow, main-only).

## Testing

- Unit (`internal/configrepo`): real local git repos — mirror/replace/
  no-delete, no-op check, change pull, missing-folder contract,
  unreachable → ErrUnreachable, force repair, URL expansion, state
  round-trip.
- cmd (`cmd/asb`): full verb flow vs a local bare remote (set → mirror →
  show → auto no-op → change → auto-pull → repair → remove), unconfigured
  paths, gate-free assertions.
- e2e (`asb-e2e -suite=config`, part of `all`): the same flow driven through
  the real binary against a local bare repo; asserts mirror contents,
  config-repo.json commit recording, no-op mtime stability, auto-pull on
  change, untracked survival, force repair, seeded-profile replacement.
