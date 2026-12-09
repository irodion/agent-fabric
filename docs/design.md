# agent-fabric — design

Status: draft v0.8, 2026-12-04 (v0.3 had two review rounds; v0.4 put the CLI agents first and added the CLI
capture check, §4.1; v0.5 adds agent notes, §4.10; v0.6 rebuilds ingest around notes, §4.7; v0.7 splits a machine into
workspaces, lets each choose its ingest backend, and sets up through `kb setup`, §4.11; v0.8 adds task cards, §4.12).
Name: agent-fabric; CLI: `kb`.
Background research: `~/code/reports/Cross agent coding memory harness.md`, `~/code/reports/Inbox to wiki.md`.

## 1. Goal

Switch freely between coding agents without losing the history of what was done and decided: first the CLI agents
(Claude Code, Codex, Copilot CLI, Cursor CLI), later the IDE agents (Cursor IDE, VS Code Copilot Chat). Concretely:

1. Every session leaves a deterministic, redacted **digest** in a local Markdown wiki repo.
2. A **live panel** beside the agent lists decisions, risky actions and open loops ("disabled test, claimed
   temporary — verify later") while the session runs.
3. An LLM periodically folds notes into curated **wiki pages** (manual trigger + timer), checking each against the
   files it cites and the digest of the session it was left in, reviewed before merge.
4. Agents and I **pull** history on demand through one CLI (`kb`) and one MCP server. No history is injected into
   agent prompts automatically; the standing instructions are the `kb-note` skill and two hooks that remind the
   agent of it, with a count of open notes but never their text (item 5).
5. Agents leave short **notes** for each other and for me with `kb note` when they find something the next agent
   must know (broken tests, a surprising fix, a decision and its reason); a skill tells them when and how, and hooks
   at session start and at the end of a turn remind them (§4.10).

### Non-goals

- Replacing or wrapping the agents. They run in their native UIs, untouched.
- Blocking or approving agent actions. The panel is advisory only.
- Multi-user or multi-machine sync. Each workspace on a machine keeps its own inbox and wiki (§2, §4.11).
- Parsing vendor storage formats ourselves (delegated to agentsview, §4.1).

## 2. Context and decisions so far

| Topic | Decision | Why |
|---|---|---|
| Host | Linux desktop (Ubuntu 24.04 or newer), Core Ultra 7 265H (Arc 140T iGPU), 64 GB RAM; all agents run locally on it | IDE chat history lives where the IDE runs |
| Machines | Each machine keeps its own inbox and wiki, with no sync (2026-11-04) | Machines need no link to each other |
| Workspaces | A machine has a default workspace and any number of registered workspace roots; each holds its own inbox, wiki and settings, and a project belongs to the root that contains it (§4.11, 2026-11-13) | Folders on one machine can hold separate work whose notes must not meet, even in one inbox |
| Agents first | The CLI agents: Claude Code, Codex, Copilot CLI, Cursor CLI; the IDE agents in phase 3 | Current focus (2026-10-31) |
| Capture | agentsview, built on CI from a pinned tag, sandboxed, behind an adapter; Cursor CLI and Copilot CLI through their own readers | agentsview parses Claude Code, Codex, Copilot CLI, Cursor IDE and VS Code Copilot Chat on Linux; for Cursor CLI it drops tool results and fails under a read-only home, and for Copilot CLI it fails under a read-only home unless a file happens to exist (§4.1) |
| Supply chain | SafeDep `vet` gate on agentsview's dependencies and on ours from the first commit | One reviewed build per version; malware and fresh-package checks before anything runs on the desktop |
| Publishing | Allow list of projects; everything else stays out of the wiki | Client work never reaches the wiki or a hosted model by default |
| Repos | `agent-fabric` (code) public, MIT; the wiki repo local, with no remote | Code is shareable; session data never is |
| Session end | Idle timeout, not session-end hooks | Cursor's `sessionEnd` is unreliable; Codex/Claude give hooks 1–3 s |
| Compaction | Deterministic extraction; no LLM in the digest | Facts are extractable; only "why" needs a model |
| Retrieval | Pull only (CLI/MCP), manually triggered | Avoids context pollution and memory-poisoning via injection |
| Agent notes | `kb note` CLI + `kb-note` skill → local inbox; the wiki only through ingest (§4.10) | Agents notice things no digest records; a CLI works in every agent, and a skill loads only when used |
| Note reminders | A session-start hook (reminder + count of open notes) and an end-of-turn hook (asks once per session, and again in a long one), installed by `kb setup`; either can be left out (§4.10, §4.11) | A skill alone waits for the agent to think of it; at session end the agent can no longer act |
| Setup | `kb setup`, a small interactive UI in my own terminal, asks the choices and applies them through `kb doctor --fix`; `install.sh` only installs `kb` and starts it (§4.11) | Workspaces, allow lists, backends and hooks are choices; a script with flags covered only the hooks, and the allow list took a hand edit of the config |
| Setup report | `kb doctor` (and so `kb setup`) prints one TOON document after AXI: counts, a row per check, next steps for the user (§4.10) | Agents run `kb doctor` and must tell me what to do; their sandbox can't do setup |
| Wiki ingest | Notes first, manual (`kb ingest`) and on a timer, onto a review branch. The model answers typed questions about each note and `kb` files the note's text; `codex` by default, another agent's CLI by a workspace's choice, a local decision model nightly later. `kb prune` adds cited summaries on a trigger and never removes a claim (§4.7) | Review gate before anything becomes canon; no model text reaches a claim, a small model can run the same job, and a bad summary can be thrown away |
| Live panel | Rules detect, small model only phrases and extracts decisions | Rules measurably work; LLM judgement alone did not |
| OpenHands | Not used; event model borrowed | It cannot observe IDE sessions |

## 3. Architecture

```
 Claude Code · Codex · Copilot CLI · Cursor CLI · [Cursor IDE, VS Code Copilot Chat: phase 3]
        │ each agent writes its own files (~/.claude, ~/.codex, ~/.copilot, ~/.cursor)
        ▼
 ┌──────────────────────────────┐
 │ agentsview  127.0.0.1:8080   │  file watch + 2 min poll → SQLite archive (raw layer)
 │ REST /api/v1 · SSE · MCP     │
 └──────────────┬───────────────┘
                │ adapter (REST + watch); Cursor CLI: own reader of ~/.cursor/chats (§4.1)
 ┌──────────────▼───────────────────────────────────────────────┐
 │ fabricd (Python)                                              │
 │  tracker ── session lifecycle (active → idle → finalized)     │
 │  observer ─ rules ─┬─> state.db ──> kb-go panel 127.0.0.1:8090│
 │                    │                (Go, SSE web page)        │
 │                    └─> llama-server 127.0.0.1:8091 (SLM)      │
 │  digester ─ extract → redact → gitleaks gate → commit         │
 │  state.db (loops, drafts, ledger) · index.db (FTS5)           │
 └──────────────┬───────────────────────────────────────────────┘
                │ git
 ┌──────────────▼───────────────┐       ┌───────────────────────────┐
 │ wiki repo (~/wiki, private)  │<──────│ kb ingest (manual/timer)  │
 │ raw/ digests · wiki/ pages   │ branch│ codex exec | local model  │
 └──────────────────────────────┘       └───────────────────────────┘

 Query: kb CLI / `kb mcp` (wiki, digests, loops, notes)  +  `agentsview mcp --profile memory` (raw transcripts)
 Notes: agents run `kb note` (skill `kb-note`) → ~/.local/share/agent-fabric/inbox/ → kb inbox · search · ingest
```

One long-running Python daemon (`fabricd`) hosts tracker, observer and digester; the panel is a Go process of its
own, `kb-go panel`, over the same `state.db` (§4.8, 2026-12-01). Ingest is a separate short-lived job. The `kb` CLI and `kb mcp` read the same local files. `kb note` writes to the inbox directly; it
needs neither agentsview nor fabricd (§4.10).

## 4. Components

### 4.1 Capture: agentsview

- Built once per version on CI from a pinned tag (below) and installed as a checksummed binary. Upgrade
  deliberately: bump the pin, CI rebuilds, the adapter contract tests pass, then release it with a manual run.
- Run sandboxed under systemd (below): `agentsview serve --no-browser --no-update-check --port <port> --replace`.
  `<port>` is the one port set in `config.toml` (`[agentsview] port`, §5): 8080, or another when 8080 is taken on the desktop. The unit's
  `--port` and every client's `--server http://127.0.0.1:<port>` use it. The port is explicit because without
  `--port` agentsview moves to the next free port when it's taken (seen on the desktop in phase 0) and its clients
  miss it; with it, the unit fails and retries every 30 s. `--replace` because otherwise `serve` defers to a running
  daemon of the same version (prints "already running", exits 0) and the unit stays down while that unconfined
  daemon captures.
- Sources used (defaults verified in its source and with `agentsview doctor sync` on the devbox): Claude Code
  `~/.claude/projects` (subagent transcripts in `<session>/subagents/`), Codex `~/.codex/sessions` +
  `archived_sessions`, Copilot CLI `~/.copilot`, Cursor CLI `~/.cursor/projects` (the thin transcripts only; see the
  capture check below), VS Code Copilot Chat `~/.config/Code/User` (workspaceStorage `chatSessions` + global
  empty-window chats), Cursor IDE `state.vscdb` (override `CURSOR_IDE_DIR` if needed).
- Do **not** install its Memory plugin: it adds a session-start hook that injects memory.
- Its SQLite archive is the raw layer and, over time, the only full copy (vendors prune and migrate their files).
  Back it up with SQLite's online backup (`sqlite3 … ".backup"`) or its DuckDB/PG push, never by copying the
  DB/WAL files. The archive contains Cursor's `state.vscdb` content, which includes auth tokens: keep it local.

**Build (CI).** `.github/workflows/build-agentsview.yml` builds agentsview once per pinned version; nothing is
compiled on the desktop. `vendor/agentsview.pin` holds the tag and commit. A PR that changes the pin, the vet files
or the workflow runs steps 1–4, and so does the same change on `main`. Step 5 runs only in a manual run on `main`
(`gh workflow run build-agentsview.yml`), so nothing is released without a deliberate action. A weekly run repeats
step 2 alone, so a dependency of the installed version that is later found to be malware or critical still shows up.
All actions are pinned by commit SHA.

1. Check the pin: the tag must still point at the pinned commit (`git ls-remote`), and upstream's `CI` workflow
   must have passed on that commit. That workflow runs lint, Go tests on Linux, Windows and macOS (plus the race
   detector), PostgreSQL and ClickHouse integration, frontend tests and e2e. Its e2e server is built with the same
   `fts5,kit_posthog_disabled` tags as ours, so we don't rerun the suite. Then check out `kenn-io/agentsview` at
   that commit.
2. Dependency gate: SafeDep `vet` v1.20.0 over `go.mod` and `frontend/package-lock.json`. vet is Apache-2.0 and
   is installed from its release after a SHA-256 and attestation check. It runs in community mode (no account) and
   sends package names and versions to SafeDep, no code. Its telemetry is off (`VET_DISABLE_TELEMETRY`). The gate
   fails on:
   - known malware (`--malware-query`). SafeDep's database covered 265 of the 564 npm packages in v0.45.0, so
     this catches known cases only;
   - lockfile poisoning, meaning a package resolved from an unexpected URL. v0.46.1 has two on purpose, the `vite`
     npm alias and the commit-pinned `@kenn-io/kit-ui`; `.github/vet/agentsview-trusted-urls.txt` trusts those
     exact URLs;
   - the policy in `.github/vet/policy.yml`: a critical vulnerability, or a version published less than 14 days
     ago.

   Exceptions go in `.github/vet/exceptions.yml`, each with the advisory, why it doesn't apply, and an expiry of at
   most 30 days. An exception skips that version in every check, malware included. Run against v0.45.0 on
   2026-10-23, the gate needed one: `dompurify` 3.4.16 (GHSA-cg2g-xh64-v4q7), which only affects the
   `SAFE_FOR_TEMPLATES` option; agentsview calls `DOMPurify.sanitize` with the default config. v0.46.1 ships the
   fixed 3.4.17, so the exception went with the pin bump.
   `go.kenn.io/kit` v0.33.0, published with agentsview v0.45.0 on 2026-10-09, cleared the 14-day rule that day.
3. Build. The frontend builds in its own job (Node 24, `npm ci --ignore-scripts && npm run build`). The binary
   builds in `golang:1.27.3-bookworm`, pinned by digest: the go-sqlite3 header and pricing-snapshot steps from
   upstream's Dockerfile, then `go build -tags fts5,kit_posthog_disabled -trimpath …`, then the glibc check below.
   By hand on 2 vCPU this took about 7 minutes; the binary is 145 MB (DuckDB is linked in statically).
4. Smoke test on GitHub's `ubuntu-24.04` runner, the minimum desktop (`.github/scripts/smoke-agentsview.sh`):
   `agentsview --version`, then `serve` on a throwaway home and data dir until `GET /api/v1/sessions` answers.
5. Attest the binary (`actions/attest-build-provenance`; available because this repo is public) and publish the
   release `agentsview-<tag>` with the binary, agentsview's `LICENSE` (MIT requires the notice to travel with the
   binary) and `SHA256SUMS`. An existing release is never replaced. On the desktop,
   `scripts/install-agentsview.sh` installs it: `gh release download`, `sha256sum -c`, then
   `gh attestation verify` limited to this workflow on `main`.

**glibc.** The binary uses cgo (SQLite, DuckDB) and links glibc and libstdc++ dynamically, so it runs only on
distros at least as new as the build image. The devbox build needs `GLIBC_2.43` and would not start on Ubuntu 24.04
(2.39). The minimum desktop is **Ubuntu 24.04** (glibc 2.39, libstdc++ up to `GLIBCXX_3.4.33`), so the build job
runs in `golang:1.27.3-bookworm` (glibc 2.36, GCC 12), pinned by digest. It also fails if `objdump -T` shows a
`GLIBC_` version above 2.39 or a `GLIBCXX_` version above 3.4.33, so a base-image bump can't raise the floor
unnoticed. Options considered:

| Option | Runs on | Cost |
|---|---|---|
| **Build in an old-enough container** (chosen): `golang:1.27.3-bookworm`, the base of upstream's own Dockerfile | glibc ≥ 2.36: Ubuntu 24.04+, Debian 12+, Fedora 37+ | none |
| Build in `ubuntu:24.04` + Go tarball | Ubuntu 24.04+ | more CI setup, no gain over bookworm |
| Fully static binary (musl or static glibc) | any Linux | DuckDB is a prebuilt glibc C++ library with no build tag to leave it out in v0.45.0, so this means patching agentsview; not worth it |
| Upstream release binary, checksum-verified | whatever upstream targets | loses the compile-time telemetry removal and our `vet` gate on what runs; needs `AGENTSVIEW_TELEMETRY_ENABLED=0` |

The `kit_posthog_disabled` tag compiles telemetry out; v0.45.0 ignores `DO_NOT_TRACK`.

The same `vet` gate (`.github/workflows/vet.yml`) runs on this repo's own dependencies on every PR, every push to
`main` and weekly: the actions its workflows use now, and `uv.lock` once the Python core has one (vet parses
`uv.lock` directly).
Snyk can join as a second scanner: per its docs, the free plan allows unlimited tests on public repositories. It
needs an account and a `SNYK_TOKEN` secret, and whether `snyk test` runs from a public repo's CI count as public
needs checking on the first run (Settings → Usage).

**Outbound calls** (v0.45.0, observed with egress blocked):

| Call | When | Switch |
|---|---|---|
| PostHog `us.i.posthog.com` | startup and daemon pings, even with `DO_NOT_TRACK=1` | `kit_posthog_disabled` tag, or `AGENTSVIEW_TELEMETRY_ENABLED=0` |
| Pricing JSON from `raw.githubusercontent.com` (LiteLLM, genai-prices) | at start, then every 24 h | none; uses the embedded snapshot when blocked |
| Update check (`github.com/…/releases`) | update-check endpoint | `--no-update-check` |
| Gist export (`api.github.com`, token from `gh auth token`) | only when used from the UI | blocked by the sandbox |

The web UI can also start processes: resume a session in a terminal, open an editor, or run an agent CLI to
generate insights. We use none of these, and inside the sandbox they would be confined too.

**Sandbox.** The source-built binary ran unchanged in Claude Code's bubblewrap sandbox, with no network and writes
limited to its data dir. Initial sync and the REST API worked, appended Codex lines showed up through the API in
0.2–5 s, and the blocked calls failed quietly. On the desktop the unit confines it:

```ini
[Service]
ExecStart=/home/<me>/.local/bin/agentsview serve --no-browser --no-update-check --port <port> --replace
Environment=AGENTSVIEW_TELEMETRY_ENABLED=0
Restart=on-failure
RestartSec=30
MemoryHigh=2G
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=/home/<me>/.agentsview
InaccessiblePaths=-/home/<me>/.ssh -/home/<me>/.gnupg -/home/<me>/.config/gh -/home/<me>/.codex/auth.json
PrivateTmp=yes
NoNewPrivileges=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
IPAddressDeny=any
IPAddressAllow=localhost
```

`IPAddressAllow=localhost` keeps the API reachable on loopback for fabricd and the browser. A network namespace
(bwrap `--unshare-net`, `PrivateNetwork=`) would hide it. The spike decides between a user unit and a system unit
with `User=`. A user unit gets the filesystem settings only through unprivileged user namespaces, which recent
Ubuntu restricts with AppArmor, and the IP filter needs cgroup BPF, which a user manager may not be able to attach.
If `systemd-run --user --wait -p IPAddressDeny=any curl -sI https://example.com` succeeds, or
`systemd-run --user --wait -p ProtectHome=read-only touch ~/probe` succeeds, the filter is not enforced. In that
case install a system unit with `User=` (root once). On the devbox (Ubuntu 26.04, systemd 259, AppArmor
restricting unprivileged user namespaces) a user unit with these settings starts but enforces neither: both probes
succeed, so expect a system unit on the desktop too. Two more spike checks: Cursor's `state.vscdb` is opened
`mode=ro` without `immutable`, so if it is in WAL mode SQLite may need its `-shm` file under a read-only home; and
the list of Copilot and Cursor credential files to add to `InaccessiblePaths`. Cursor's own `state.vscdb` holds
tokens too, but agentsview has to read it.

A machine's own secrets, which kb can't know of, go in `[agentsview] hidden`, a list of absolute or `~/` paths that
the unit hides after kb's own. On the devbox that is `~/.config/devbox-health`, a monitoring ping URL that the agents'
sandboxes already hide (2026-11-25). A list kb can't use is a `problem` on agentsview's row, and no unit is written
or rewritten from it: a path with `..`, which systemd ignores rather than hides (`InaccessiblePaths= path is not
normalized, ignoring`, systemd 259, 2026-11-25), or one that would hide what agentsview needs (the home, its binary,
its data folder, Claude Code's and Codex's folders).

**Capture check (CLI agents, devbox, 2026-10-31).** agentsview v0.45.0 ran `sync` over the real home folders with
its own data dir, inside Claude Code's sandbox, so the agents' folders were read-only as under the unit. Existing
sessions were compared with each agent's own files, counts only. Then one test session per agent (a greeting, a test
run that fails, an edit that fails) was compared with the agent's own record; Codex and Cursor ran interactively in
tmux as well as headless.

| Agent (version) | Sessions archived | Tool calls and results | Failure status | Gaps |
|---|---|---|---|---|
| Claude Code 2.1.316 | all: 1,359 sessions + 4,960 subagent transcripts | 75,541 of 75,637 calls; the rest were written after the snapshot, or are a resumed session's copies of earlier messages, filed under the original | `errored` | Read and Glob results are stored as length and digest only, failed ones included |
| Codex 0.162.1 | all: 72 `codex exec` + 1 interactive | 784 of 784, with output | none: a failed script is `completed` | tools are code-mode scripts (§4.2) |
| Copilot CLI 1.0.105 | the test session (`-p`) | all, with output | `errored` on the failed edit | the error text stays in `events.jsonl` |
| Cursor CLI 2026.10.22 | **none** under a read-only home | calls only, no results | none | see below |

- **Headless runs.** agentsview files `codex exec` (`session_kind = non-interactive`) and `claude -p`/SDK runs
  (`entrypoint = sdk-cli`) as `relationship_type = subagent` with no parent, so the session list hides them unless
  `include_children=true`, and `is_automated` is 0 for all of them. `copilot -p` sessions are filed as ordinary
  sessions. Neither Copilot nor Cursor records anything found so far that marks a headless run. The rule is in §4.3.
- **Cursor CLI.** It writes two records per chat: a thin `~/.cursor/projects/<slug>/agent-transcripts/<id>/<id>.jsonl`
  (role and content parts; no tool results, ids or timestamps) and the full `~/.cursor/chats/<hash>/<id>/store.db`
  (tables `blobs` and `meta`, in WAL mode, which this check missed: Cursor CLI 2026.11.22, 2026-11-27), next to a `meta.json` with `cwd`, `createdAtMs`, `updatedAtMs`
  and `hasConversation`. agentsview parses the transcript but also opens `store.db`, and when `~/.cursor/chats` is
  read-only the whole session fails (`1 failed`, `local sync processing incomplete`). The unit's
  `ProtectHome=read-only` has the same effect. With write access it archives the prompts, replies and tool calls, but
  no tool results: the failed edit and two commands the allowlist rejected are invisible. Only 2 of 8–10 messages get
  a timestamp and 1 gets reasoning, in `-p` and interactive sessions alike. `store.db` holds the whole conversation as
  plain JSON blobs shaped like AI SDK messages: `system`, `user`, `assistant` with `reasoning`/`text`/`tool-call`
  parts, and `tool` with `tool-result` parts, rejections included. The other blobs are protobuf, and `meta` key `0`
  is hex-encoded JSON (`agentId`, `latestRootBlobId`, `createdAt`, `mode`, `isRunEverything`, `blobEncryptionKey`).
  The JSON blobs carry no timestamps. v0.46.0 and v0.46.1 change none of this. Cursor CLI therefore gets its own
  `CaptureSource` (Adapter, below) that opens `store.db` read-only, rather than write access for agentsview to
  Cursor's data; the bug also goes upstream.
- **Upgrade.** v0.46.0 (2026-10-23) reads Codex rollouts after Codex compresses them to `.jsonl.zst` (none on the
  devbox yet), and keeps archived Claude Code tool output after Claude Code deletes its tool-result files. The pin
  moved to v0.46.1 on 2026-11-19. Its `go.mod` needs Go 1.27.3, so the build image moved with it. kit-ui adds browser
  telemetry: the web UI posts events to agentsview's own `/api/v1/telemetry/events`, which hands them to the same
  reporter as the server's, so `kit_posthog_disabled` still keeps them on the machine.
- **Cost.** The first full sync of 6,391 sessions took 5 min 39 s on 2 vCPU and made a 497 MB archive; incremental
  syncs take about 1 s. As a system unit (v0.46.1, 2026-11-25; figures in an untracked report), a first start with a
  few thousand sessions takes minutes before agentsview opens its port: all that time the unit is active and fabricd
  gets connection refused. Its memory peaks under 2 GB, page cache included, and a restart on its archive listens
  within seconds and holds a few hundred MB. The unit sets `MemoryHigh=2G` (decided 2026-11-26): above it the kernel
  reclaims and slows agentsview rather than kill it, since a full sync needn't be fast. That is above the peak seen,
  whose own share went unmeasured, so a sync like it isn't slowed; a bigger one, as the sessions grow, is slowed on
  purpose, and if its own memory passes 2 GB the reclaim goes to swap, which the rest of the machine feels too. It
  sets no `MemoryMax`: the devbox's earlyoom is the backstop for a runaway. The restart policy stays `on-failure`, so
  after earlyoom's SIGTERM, a clean exit, agentsview can stay stopped: `kb doctor` shows it, `--fix` starts a user
  unit again, and a system unit needs `sudo systemctl enable --now`, as `kb doctor` says. `always`, to come back by
  itself, would also have a leftover user unit and the system unit take the port from each other with `--replace`
  every 30 s (code review, 2026-11-26). A user unit honours `MemoryHigh` only where the user manager has the memory
  controller delegated, as systemd's default `user@.service` does.

**Live check (CLI agents, devbox, 2026-11-19).** agentsview v0.46.1 ran under the unit's confinement (read-only
home, only its data dir writable) while Claude Code 2.1.328, Codex 0.166.0 and Copilot CLI 1.0.105 each ran a
scripted headless session; the figures are in an untracked report. It settles phase 0 items 2–4 for these three:

- **Lag.** Every message reached the API within 5.2 s of its own timestamp, and the session's `watch` fired about
  1 s after that: inside the 10 s target. Interactive sessions write the same files.
- **Streams.** `/api/v1/events` sends only `data_changed` with a scope, no session id, at most once per 10 s. It can
  wake the tracker early but can't replace the session list. A session's `watch` sends its id on each change, with a
  timing summary: a change signal, as the adapter assumes.
- **Copilot CLI under a read-only home.** Copilot's `session-store.db` is in WAL mode. When no `-shm` file sits next
  to it, SQLite can't open it read-only, agentsview fails the whole Copilot source, and no Copilot session is
  archived: none of the devbox's four were. With a `-shm` present, as while Copilot runs, the session was archived
  live. v0.45.0 archived Copilot's session in the October check. So agentsview captures Copilot only while that
  file happens to exist, and Copilot CLI gets its own reader (below; decided 2026-11-19).
- **Cross-agent search.** Codex, with `agentsview mcp --profile memory` as an MCP server and no shell, found a Claude
  Code session by a word in its prompt and reported its first command and exit code correctly.

**Query path.** `agentsview mcp` talks to the daemon over HTTP, and if none answers it starts one itself, outside
the sandbox. Register it with `--server http://127.0.0.1:<port>` (§4.1) so it fails instead. MCP servers are started
by the agent app rather than in the agent's shell sandbox, so they reach loopback. A CLI call from a sandboxed shell
cannot: Codex `workspace-write` has no network. This is why `kb` reads files instead of calling a daemon. `index.db`
uses `journal_mode=DELETE` so read-only readers inside agent sandboxes never need to create a `-shm` file.

**Adapter.** All agentsview access goes through one module with this surface:

```python
class CaptureSource(Protocol):
    def active_sessions(self, since: datetime) -> list[SessionMeta]: ...
    def watch(self, session_id: str) -> AsyncIterator[None]: ...           # "changed" ticks
    def messages(self, session_id: str, from_ordinal: int) -> Transcript: ...  # messages + their revision
    def session(self, session_id: str) -> SessionMeta: ...
```

Implemented over `GET /api/v1/sessions?active_since=…&include_children=true&include_one_shot=true` (the default list
hides headless runs, which are children, and sessions with one user message), `GET /api/v1/sessions/{id}`,
`GET /api/v1/sessions/{id}/messages?from=N` and `GET /api/v1/sessions/{id}/watch` (SSE; emits a change signal, not
content). A contract test runs the adapter against recorded responses validated with the pinned `openapi.yaml`. The
spec doesn't name the watch stream's events, so only the recordings cover them. If agentsview fails for one agent, that agent
gets its own `CaptureSource` (direct transcript reader) without touching the rest.

Cursor CLI is the first such agent (built 2026-11-27, on Cursor CLI 2026.11.22). `CursorSource` lists the chat
folders `~/.cursor/chats/<md5 of the folder>/<id>/` that have a `store.db`, which a chat that never got a message
hasn't. `cwd` and the start come from `meta.json`, the project from `cwd` (§4.4), and the end from the last write to
the store, its WAL or `meta.json`, since Cursor rewrites `meta.json` only now and then while a chat runs.

- **Reading the store.** It reads the store where it is and writes nothing beside it. SQLite can't open a WAL store
  read-only without a `-shm` beside it, and in a folder it can write, as under fabricd's unit, it would make one.
  While Cursor runs, its `-wal` and `-shm` are there, and the store opens read-only on Cursor's own `-shm`
  (`readonly_shm`), its writes still in the WAL included. Once Cursor closes it, the store holds everything and opens
  `immutable`, which needs neither. A WAL a crash left without its `-shm` isn't read. On the devbox all four chats
  read from inside an agent's sandbox, where agentsview read none (2026-11-27).
- **Order.** The store is content-addressed: a blob's id is the sha256 of its bytes. `meta` key `0` names the root
  blob, a protobuf message whose field 1 lists the message blobs in conversation order. A prompt is a user message
  Cursor wraps in `<user_query>`; its system prompt and the context it sends first aren't. A tool result folds into
  the last call before it with its id, with the exit code and an `errored` status from Cursor's own record of how
  the call ended, which it keeps on the tool message.
- **Times.** The JSON blobs have none. The root's field 8 entries are Cursor's turn index (agentsview reads only the
  first): each names the request it answers, as the prompt's own message does (`requestId`), with the prompt's
  time, each reply's text and time, and each tool call's id, start and end. A prompt takes its request's turns, a
  reply the time of the step holding its text or else its first call's start, and a result its call's end. Nothing
  else gets a time. On the devbox's four chats, all 80 messages and 96 results got one. Where a session's last
  message still has none, as before Cursor indexes it, the tracker counts new messages from the session's end
  (§4.3).
- **Encryption.** None of the blobs read was encrypted, whatever `blobEncryptionKey` is for.

Copilot CLI is the second. `CopilotSource` reads `<COPILOT_HOME>/session-state/<id>/events.jsonl` (`~/.copilot` by
default), which holds the whole conversation; the session store that fails agentsview adds only token usage, which kb
doesn't need. It needs no write access and no database. `cwd`, the git root and the branch come from the session's
`session.start` event, which fills the `cwd` agentsview left empty. It reads the events as agentsview does, a message
per prompt and per reply with each tool call's start and end folded into the call, so the normalizer gets the same
shapes from both. It also keeps what agentsview drops: a command's exit code, which Copilot records apart, and a
failed call's error text. Its ordinals have no gaps. Copilot appends to the file while it runs, so a read stops at
the last complete line, and the file's inode is the transcript's revision.

Verify in spike: end-to-end lag for Cursor IDE (agentsview re-reads some `state.vscdb` changes only on a scheduled
reconcile).

### 4.2 Normalized event model

Borrowed from OpenHands/Pi: typed, append-only, addressed by `(session_id, ordinal)`. An event is one message, and
each tool call in it is an action; the session's own fields (`agent`, `project`, `cwd`, `git_branch`,
`parent_session_id`) stay on the session, read once.

| Field | Source |
|---|---|
| `session_id` | the session's id (prefixed, e.g. `codex:…`, except Claude Code's bare ids) |
| `ordinal`, `ts`, `role`, `model` | the message |
| `text`, `thinking` | `content`, `thinking_text` |
| `actions[]`: `kind`, `tool`, `input`, `output` (full), `status` | a tool call: its name, `input_json`, `result_content` (in full, except Claude Code's Read and Glob results, §4.1) and the last of `result_events[].status` (`started`, `completed`, `errored`, …) |
| `kind` (derived) | `shell` · `edit` · `read` · `search` · `other`, from the tool's category, which agentsview gives every agent's tools and Copilot CLI's reader gives too |
| `command`, `exit_code` (derived, shell only) | parsed from the input and output per agent; an `EXIT:N` that a command echoing it printed counts over the shell's 0 or none |
| `failed` (derived) | `status = errored`, a non-zero `exit_code`, or an error pattern in the output (traceback, `error:`, `FAILED`, `permission denied`, patch did not apply, `Script failed`, `apply_patch verification failed`, `Failed to apply patch`) of an edit, or of a command whose exit code isn't known and that doesn't only show files (`cat`, `sed`, `rg`, `git show`, …) |

A command counts as only showing files when the shell would split it into readers alone, with no redirect but to
`/dev/null` or another descriptor; in doubt it doesn't, since the exemption can hide a failure. The patterns stop
there because a command's exit code says more than words in its output: Codex reads files through
the shell, and in source code these words are everywhere. Applied to every command, they failed about a fifth of
Codex's commands on the devbox that had exited 0 (2026-11-19, figures in the report). The per-agent tables say
where each keeps its command and exit code, covered by fixture tests; an agent without one gets the kind and command
its category gives. Sessions with `is_automated = true` are ignored; headless runs follow §4.3.

Codex 0.162 runs every tool through one code-mode tool, `exec`, whose input is a JavaScript program that calls
`tools.exec_command({cmd: …})`, `tools.apply_patch("*** Begin Patch …")` and others. agentsview files it as `exec`,
category Bash. Each call inside the script is an action, with its `kind` and `command`, the latter only from a
string literal that is the whole `cmd`. The script prints what it likes: often each call's result as it returns
(`text(await tools.exec_command(…))`), a chunk's JSON with that command's exit code, none while it still runs; but
also a command's output and then `exit_code=N` apart, results in another order, or calls run together. Outputs pair
with calls only in the first case, with as many of them, or when one call printed one output. Otherwise each call
gets the script's failure, a result that
starts with `Script failed` or a non-zero exit code it printed, and what it printed goes on its last call.
Before code mode, Codex's `exec_command` call was the tool itself, its exit code in `Process exited with code N`.

Failed calls keep the output their source stores. agentsview v0.46.1 sets `errored` for a failed Claude Code command
and a failed Copilot edit, but a Copilot or Codex command that exits non-zero is `completed`. Cursor CLI's own reader
sets `errored` from Cursor's record of how a call ended, whatever its exit code (2026-11-27). So failure also comes
from the exit code and the error patterns. Each agent puts the exit code somewhere else:
Claude Code starts a failed command's result with `Exit code N` and says nothing of a successful one's, Copilot ends
it with `completed with exit code N` and records it apart in its own files, Cursor starts every command's output
with `Exit code: N` and records it apart too, and Codex puts it in each command's output chunk. Claude Code and Copilot fold a tool's result into the message that called it, so their ordinals in
agentsview have gaps. Agents often append `; echo EXIT:$?` to a command (Copilot and Cursor both did in the capture
check), so the shell's own exit code is 0; the echoed code is the command's. A Codex command whose chunk has no
exit code is still running, whatever the script around it did. Copilot's own reader keeps the error
text of a failed call, which agentsview drops (§4.1). The digest stores an excerpt and the message ordinal (§4.4);
`kb show <session>#<ordinal>` or `agentsview mcp` `get_messages` return the full output from the local archive.

### 4.3 Session lifecycle

```
 first seen ──> ACTIVE ──(no new messages for 30 min)──> FINALIZED ──(new messages)──> REOPENED ──> … FINALIZED
                  │ every turn end: refresh draft digest (local only)
```

- **Why a timeout:** no agent gives a reliable session-end signal (§2), so "finished" means "quiet for N
  minutes". The value is low-stakes: too short and a paused session finalizes and later reopens (one extra commit
  to the same file); too long and its digest arrives late. Config value (`[sessions] idle_minutes`), default 30 min. The quiet counts from the session's own last
  time, or from when the tracker last saw it change if that's earlier, so a source whose clock is ahead of ours
  doesn't hold a session open. Only a newer time reopens one, so a source's clock put back would hide its next
  turns until they pass the time stored; kb's sources read agents on this machine's clock, where a time ahead of it
  comes from a time without a zone read as UTC, an offset that stays the same, so its later turns still reopen it.
- `tracker` lists sessions active in the last 24 h (`active_since`) every 10 s, with `include_children=true`
  because agentsview files headless runs as children (§4.1), and opens a `watch` for each ACTIVE one. It reads a
  session's whole transcript when it is new, its listing changed, or its watch ticked, and keeps no cursor. The
  listing shows every change: agentsview v0.46.1 raises a session's `transcript_revision` on every write to its
  messages, a tool's result folding into the call's message included, and Copilot CLI's reader moves `ended_at`
  with every event. So the listing stored with a session says when to read it again, after a restart or an outage
  too, and a watch only says it sooner. A whole read costs a session's length each time it changes, which a local
  request of 1,000 messages a page bears; a cursor into a transcript whose results fold back into old messages
  and whose ordinals a re-parse can change took more rules than it saved (2026-11-20). `/api/v1/events` isn't
  used: it coalesces to one event per 10 s and names no session (§4.1), so it says no more than the poll.
- Each agent is read through one source: agentsview for Claude Code and Codex, their own readers for Copilot CLI and
  Cursor CLI (§4.1), so a session agentsview also lists is read from one place. Sessions with `is_automated` are left out (§8).
- **Quiet** is measured from the session's own timestamps (its messages' and its tool results'), so a session that
  went on while fabricd was down finalizes from its real last activity, not from the restart. Only a newer time is
  activity: a re-parse, or a field added to how a message reads, reopens nothing. A session with no times at all, from
  a source that keeps none, counts a change from when the tracker saw it. One whose new messages have none of their
  own yet, as Cursor CLI's before Cursor indexes them, counts them from the session's own end, its last write; only
  new messages do, so a write that adds nothing, or a time filled in late, reopens nothing (2026-11-27). While a source can't be asked, its
  sessions don't finalize: they aren't quiet, only unheard.
- Each session's row keeps whether its last read failed or its source no longer has it (a 404, a removed folder),
  so a restart knows too. A failed read is tried again every poll, and the session isn't settled on what was read
  before, until its last activity, the listing's time included, is past the 24 h a listing looks back. A gone session, like any other, is read again only when
  its listing changes, and meanwhile finalizes once quiet, unwatched, as does one whose source is no longer
  configured. An active session that drops out of the listing is read once more, for what it did before going quiet.
- **Headless runs** (`claude -p` and SDK runs, `codex exec`, `copilot -p`, `cursor-agent -p`) get a local digest
  only, indexed for `kb` and never committed, unless the project is also on the `[publish] headless` list (§4.5).
  Scripts and benchmarks make them in bulk: 1,324 of the 1,359 Claude Code sessions on the devbox are headless, most
  from one benchmark project. Detection: `entrypoint = sdk-cli` (Claude Code) and `session_kind = non-interactive`
  (Codex). Copilot and Cursor show no marker yet (§4.1), so their `-p` runs count as interactive until one is found.
- **Turn end** (heuristic): the last message that isn't a system one (a hook's output is) is assistant text with no
  tool call, and no change for 5 s. It held in the headless runs of the live check (§4.1), where the agent exited
  within 2 s of that message; interactive sessions are still to check. Codex alone also sets
  `termination_status`. A turn end is keyed by the number of prompts before the answer and what the answer says,
  not its ordinal: a re-parse can renumber it, and an agent can answer two prompts alike. A session that finalizes
  with its last turn not yet ended gets that turn end first.
- **Finalize**: write the digest, commit it. A reopened session rewrites the same digest file on its next
  finalization (new commit). The digest is a pure function of the session's messages + git snapshots, so
  regeneration is byte-stable.
- The tracker appends `started`, `turn_end`, `finalized` and `reopened` to a table in `state.db`, numbered, so the
  digester reads on from its own place and a restart loses none. The panel keeps no place: it reads its view again
  whenever `state.db` changes (§4.8).
- **The digester** (`digester.py`, 2026-11-22) reads those changes on from its own place. It snapshots a session's
  folder (§4.4) at `started` and `turn_end` while the session is active, and keeps the first and latest. A session
  that finalized before its turn end was read, as after an outage, isn't snapshotted then: the folder is no longer
  its alone, and a later session's work would read as its own. So a session first seen already idle, as every one
  of the last 24 h is on fabricd's first start, has a digest with no git fields. Its workspace is found once, when first seen, since a
  worktree removed when its session ends would place it in the default one; its digest's path is fixed at the first
  write, so a reopened session rewrites its file. At `finalized` the digest is due, rendered from the transcript
  read again, and written by §4.5. One that can't be written now waits and is tried again, less often each time,
  since each try reads the whole transcript; one whose session
  reopened waits for the next finalization; one its source no longer has, or no feed reads, is dropped and logged.
  The draft digest at each turn end is left for the panel, which is what shows it (code review, 2026-11-22): the
  digester keeps it in `state.db`, redacted, for an active session only (§4.8, 2026-12-01).

### 4.4 Digest

Path: `raw/sessions/<project>/<yyyy>/<mm>/<yyyy-mm-dd>-<agent>-<shortid>.md`. Machine-written only; humans and the
ingest LLM never edit it.

```markdown
---
schema: fabric.digest/1
session: cursor-ide:7f3a9c…
agent: cursor-ide
project: billing-api
cwd: ~/code/billing-api
branch: feat/retry
worktree: {path: ~/.codex/worktrees/a1b2/billing-api, main: ~/code/billing-api}   # null when not a linked worktree
head: {start: 1a2b3c4, end: 9d8e7f6}
time: {start: 2026-10-22T09:14:03Z, end: 2026-10-22T10:02:41Z, active_min: 41}
models: [...]
outcome: {last_tests: failed, uncommitted_changes: true, ends_with_question: false}
counts: {prompts: 6, tool_calls: 48, commands: 17, edits: 12, errors: 3}
files_modified: [src/retry.py, tests/test_retry.py]
loops: {opened: [L-0142], closed: [L-0137]}
revision: 2
---
## Prompts            verbatim, timestamped; pasted blocks over 40 lines collapsed to head/tail 10 + pointer
## Commands           table: command · exit · kind (test/build/lint/git/install/other) · first error line on failure
## Tests              runner, pass/fail/skip counts, failing test names (pytest, jest/vitest, go test, cargo test)
## Errors             one entry per distinct error (content hash), last 20: tool or command, exit/status,
                      first error line + last 30 lines of output, ordinal of the full output
## Changes            `git diff --stat` start→end, compact diff capped at 200 lines
## Commits            sha + subject made during the session
## Markers            TODO/FIXME/HACK, skips, lint suppressions added in the diff
## Open loops         opened/closed in this session, with evidence (how loops are identified: §4.8)
## Final message      last assistant message, verbatim
```

Size target ≤ 50 KB, hard cap 200 KB (truncate sections, never drop front matter). No LLM involved. Every
truncation leaves a pointer to the full text in the agentsview archive, which stays local. Typed prompt text is
never cut, because it carries intent. Pasted blocks (logs, stack traces, code, documents) are collapsed: they are
most of the bulk, most of the noise for the ingest LLM, and where accidental secrets and client code end up.

**How it reads** (`digest.render`, 2026-11-21). Prompts and the final message are quoted (`> `), so no line of
theirs reads as a section. The final message is the answer to the last prompt, none when that turn has none yet. A pasted block is one between a pair of fences, or one between blank lines, of more
than 40 lines; many short typed paragraphs stay whole, and a fence with no pair is a typed line. A command's kind comes from what one of its commands starts with, outside quoted strings, after `&&`, `;`, a
pipe or wrappers such as `uv run` or `timeout 60`, by the program's name without its folder: `cd x && uv run
pytest` is a test, while `echo 'pytest'`, `cat pytest.ini` and `uv add pytest` aren't. A test run is one whose output
holds a runner's summary (pytest, cargo, go test, vitest, jest), however it was started, or one whose command names a
runner, as when it crashed before its summary; a command that only shows files is none. Its counts come from that
summary, and without one, its verdict from the exit code. An error is distinct by its tool, command and
output. Over the cap, the commands table is cut first, then the changes, tests, errors, commits and markers, the
final message last; each cut drops whole entries from the front, and then the stat and the untracked list if need
be. Typed prompts alone can still be over it, and then the front matter says `over_cap: true`. The front matter,
the stat and the untracked list name at most 200 files and count the rest. A file's `<shortid>` is the id's last 8
letters and digits: Codex's ids are UUIDv7s, whose first 8 are the time, shared by sessions started together. `cwd` and the worktree's paths stay absolute in
the rendering, and redaction's `/home/<user>` → `~` (§4.5) shortens them when the digest is written. Markers come
from the diff, so a file the agent left untracked shows in Changes but its markers don't.

**Git snapshots.** Diff-based fields come from the session's `cwd`, read-only: `git rev-parse HEAD`,
the diff with `--unified=0` and the untracked files, taken at first sight and at each turn end, from the repo's top folder so a session in a subfolder gets the whole repo's changes. Only plumbing runs
(`git diff-index -p`, `rev-list`, `ls-files -z`) with `--no-optional-locks`: it ignores the settings meant for a
person at a terminal, which in porcelain commands changed paths and prefixes and ran converters and signature checks
(2026-11-21 review). A filesystem monitor and submodules' status are turned off too. That keeps a snapshot quick
and isn't a boundary: the agent already runs code in the same folder, so a repo's clean filters (git-lfs's) run as
git runs them, and an LFS file reads as itself, not as its pointer. The session's commits are those committed since
it was first seen, along first parents, and the diff is measured from the parent of the earliest, or from HEAD: a
rebase, pull or amend mid-session needs no base carried between snapshots. A merge, as `git pull` makes, is one
commit: the commits it brings in aren't listed, though their files are in the diff, as they changed the tree. The
cost: a pull that fast-forwards over commits made in that window lists them, and so does a rebase of older unpushed
commits, since they get new dates (2026-11-21 review: kept, as anchoring on the first HEAD brought back the base's
own cases). In a shallow clone, a commit with no parents is where the clone was cut, so the diff is then measured
from HEAD, not from nothing. The digest lists the newest 500
and counts the rest, and the diff is measured from the oldest all the same. The
per-file counts come from `--numstat`, and the diff itself is read only to 2 MB, git stopped past that: a generated
file can make a diff of any size. As nothing refreshes the index, a file whose timestamp moved with no change shows
in the plumbing's diff, and is left out by `--numstat` and by its empty diff. A read git fails (a clean filter that errors, a timeout) gives no snapshot, not an empty one, which would read as a clean tree. This is agent-agnostic. Caveat: edits I make by hand in the same tree during a session are attributed to it
(labelled "working tree during session", not "agent wrote").

**Worktrees.** The first snapshot also runs `git rev-parse --path-format=absolute --git-dir --git-common-dir`. If
the two differ, `cwd` is a linked worktree and `main` is the checkout that owns the common dir. agentsview already
maps known worktree layouts (Codex, Claude Code, Conductor, …) to the main repo's name for `project`, but stores no
worktree flag, so we record it. Snapshots are taken while the session runs, so a worktree deleted afterwards still
has its record.

**Project identity.** Every session is filed under one project id. The id sets the folder
`raw/sessions/<project>/`, the page `wiki/projects/<project>.md`, the allow-list entry (§4.5), and which open loops
the panel carries over when a session starts (§4.8). Folder names are not stable: one repo can be
`~/code/billing-api`, a Codex worktree `~/.codex/worktrees/a1b2/billing-api`, a second clone, or a renamed folder.
The id is the first of:

1. the normalised `origin` remote, which is host/owner/repo without scheme, user or `.git`
   (`git@github.com:me/billing-api.git` → `github.com/me/billing-api`);
2. without a remote, the main checkout's path from `--git-common-dir`;
3. outside git, agentsview's `project`.

Aliases in config (`[projects.aliases]`) merge or split ids by hand. A monorepo is one project. The id is resolved
when the session is first seen and stored with it.

### 4.5 Redaction and commit gate

**Allow list first.** Only sessions whose project is on the allow list reach the wiki repo. Every other session
gets the same digest under `~/.local/share/agent-fabric/local/`: it is indexed for `kb` and shown in the panel, but
never committed. The list starts empty, so nothing is published until I add a project. Each workspace has its own
list, in its own `[[workspace]]` entry (§4.11), and the paths in this section are the default workspace's.

```toml
# ~/.config/agent-fabric/config.toml: the default workspace's; a root's are in its [[workspace]] entry
[publish]
allow = ["github.com/me/agent-fabric", "github.com/me/billing-api"]   # project ids, §4.4
headless = []   # allowed projects whose headless runs (§4.3) are published too
```

A root's `allow` and `headless` are in its `[[workspace]]` entry, and its wiki, local digests and quarantine in kb's
data folder, `~/.local/share/agent-fabric/workspaces/<name>-<hash>/`, out of its `.fabric/`, which an agent started at
the root can write (§4.11).

For every file written into the wiki repo, in order:

1. Regex redaction: known token shapes (`sk-…`, `ghp_…`, `github_pat_…`, AWS keys, JWTs, `Bearer …`, private key
   blocks), `KEY=value` assignments for secret-looking names, contents of `.env*` files read by tools, email
   addresses, `/home/<user>` → `~`. A known gap (2026-12-01): the renderer cuts before the digest is redacted
   whole, in a digest and in the panel's draft alike. A pasted block cut to its ends, a failed command's output
   cut to its tail, a command or first error line cut to 300 characters, a marker cut to 200 or shown as one line:
   each can keep part of a secret without what its pattern needs (a key's BEGIN line, a token's full length). A
   key's BEGIN with no END after it blanks the rest of the digest, as its pattern runs to the end. Redacting each
   text before its cut, then blanking what gitleaks finds in it, was built and parked unmerged (2026-12-02):
   three review rounds each found blockers in its line handling, and no real secret turned up in
   this machine's sessions and digests to weigh against that (every quarantined digest was a false positive),
   while step 2 holds back anything gitleaks recognises. The patterns read each run of a name or token once, so a
   long unbroken line costs linear time (2026-12-01: a minute on a 200 KB line before).
2. `gitleaks stdin` on the redacted text. Any finding → write to `~/.local/share/agent-fabric/quarantine/`, show
   a panel notice, do not commit. A `gitleaks:allow` in the text allows nothing (`--ignore-gitleaks-allow`), as
   it's the session's text, not mine, and the Markers section lists the lines that carry one (2026-12-02). The same
   holds for every gitleaks scan kb runs, ingest's and the observer's rules' too (§4.8): an agent writes most of
   what they read, so an allow it wrote would let its own secret through.
3. Write the file, append to `log.md`, `git add <paths>`, commit (`digest: <project> <agent> <shortid>`). The repo's
   own gitleaks pre-commit hook is a second backstop; never `--no-verify`. A digest the last commit already holds
   makes no commit. `index.md` stays as it is: it catalogues pages, which ingest files on its branch, and a digest
   rewriting it on `main` would make each merge of that branch conflict.

The commit is made in the wiki's own checkout (`writer.py`, 2026-11-22), which is mine too, and only while it's
clean on `main` with no merge, rebase, `git am`, cherry-pick, revert or bisect under way. Otherwise the digest waits, written on a later try:
during my review of an ingest branch, say, or while I have a change there uncommitted. So kb never writes over a
change of mine or into a merge, and a commit that fails, as when a pre-commit hook stops it, is undone and leaves the
checkout clean; where it can't be undone either, the error names what kb left behind. A commit that landed
before git failed, a post-commit hook outlasting git's timeout say, is left as it is: HEAD moved, so there's nothing
to undo. A kb stopped mid-write, killed
say, has no chance to undo, so its file reads as my change: the error lists what's uncommitted, to tell it from
mine, rather than kb keeping a record of its writes to replay. A digest whose path or `log.md` the wiki's ignore
rules leave out waits too, the error naming the rule: `git add` would refuse it on every try, and ignoring `raw/` may
be meant (code review, 2026-11-22). A digest is unchanged when git
would store what the last commit holds, so one holding a carriage return makes no commit when written again. The
branch is checked again just before the commit, and after it: a switch in between, which git's own locks don't stop,
lands the commit on the branch switched to, and kb says so and names it, to drop there (Codex review, 2026-11-22:
kept that small, as committing through plumbing would skip the wiki's pre-commit hook and still leave the checkout
to bring up to date). The log line and the commit message name the project redacted, since a project with no remote
is named by its folder, and gitleaks scans that line with the digest. The digest's path is made from the same id, so
an allowed project with no remote still has its folder, user name and all, in its path. gitleaks scans that path and
the id as they are too, since redacting the line can hide a token the path still holds (Codex review, 2026-11-22). `log.md` is dated in UTC, as the digests' paths are.

A session's latest digest is in one place: one written to the quarantine or the local folder is removed from the
other, and one committed to the wiki from both, as when a quarantined digest comes out clean after a reopen, or a
project is allowed. A copy committed to the wiki before stays there: a reopened session whose new digest is
quarantined keeps its last clean one in the wiki. Every folder below the wiki, the local folder and the quarantine
on the way to a file must be a folder and not a link, checked from that folder down, not from above it: kb's data
folder can be under a root such as `~`, through a link the user made, as a dotfiles manager does.

Local-only digests go through step 1 as well, so `kb` output never shows raw secrets.

What ingest sends to a hosted model goes through steps 1 and 2 first (§4.7). The steps above cover files written, and
this is another way out of the machine.

Single writer: the only commits to `main` are fabricd's digester's, one at a time, and mine; ingest writes only to
its branch in a separate worktree. fabricd is one process, and one per data folder: it holds `fabricd.lock` beside
`state.db` while it runs, so a second one started by hand exits instead of writing each digest twice. Against my own
commits in the checkout, git's index lock and its mid-merge refusal are what count.

### 4.6 Wiki repo

One local repo per workspace, for all its projects, with no remote: `~/wiki` for the default workspace and
`~/.local/share/agent-fabric/workspaces/<name>-<hash>/wiki` for a workspace root, out of the root (§4.11). Ingest or
the digest writer, whichever comes first, makes it with `AGENTS.md`, `index.md`, `log.md` and `.gitattributes`; the
other folders appear as their files do. The rules for `kb prune`'s summaries join `AGENTS.md` with `kb prune`, in
phase 2 (§9).

```
AGENTS.md          schema: the wording of ingest's questions, and (phase 2) the rules for `kb prune`'s summaries
index.md           generated catalogue (never hand-edited)
log.md             append-only, one line per digest/ingest (merge=union in .gitattributes)
manifests/...      what each ingest branch took and what became of each note, and its review list
raw/sessions/...   digests (§4.4)
raw/notes/...      agent notes that ingest used (§4.10)
wiki/projects/<project>.md       a project's claims, by kind, under a summary once `kb prune` writes one
wiki/concepts/<slug>.md          a `kb prune` summary citing claims across projects ("pnpm workspace quirks")
wiki/retros/<project>/<date>.md  retro findings (§4.7)
wiki/archive/...                 pages retired by pruning (§4.7)
```

Pages are made of claims: a note's own text with its evidence, not prose.

```markdown
### `pytest` hangs in the sandbox
`pytest` hangs in the sandbox: the DB fixture needs a socket; run `-m 'not db'`.
- source: n1a2b3c (Codex, 2026-11-20) · anchor: tests/conftest.py@9d8e7f6 · verified: 2026-11-20 · supersedes: none
```

`kb` files each claim by the model's answers (§4.7). A `supersede` moves the old claim to the page's `## Superseded`
section, with a pointer to what replaced it. A `conflict` keeps both claims side by side until I decide, and a note that
adds to a claim is filed below it. Each links to every claim it's about. A claim says only what its note said, and nothing rewrites it, so whether it still
holds shows only in its anchor and `verified` date (§4.7's lint).

A page may open with a `## Summary` written by `kb prune`, marked as such, with every sentence citing note ids (§4.7).
The claims stay the record, so deleting a summary loses nothing.

Every claim in `wiki/` links to the note it came from, and to the digest of the session the note was left in where
ingest read one, as `· session: <the digest's path>` at the end of its source line (§4.7). Per-directory entry counts stay small through the
year/month sharding. The wiki only grows, since no claim is ever removed; §4.7's lint and prune keep it readable.

### 4.7 Ingest, lint and prune, retro

`kb ingest [--workspace default|ROOT] [--project P] [--backend NAME] [--dry-run]`, run by
`fabric-ingest@<workspace>.timer` (§5). It works on one workspace's inbox and wiki (§4.11), the one given or the current
folder's, under that
workspace's lock and on its backend. It files notes, and a digest is evidence for the notes left in its session, not
a source of claims of its own (§11, 2026-12-06). Paths below
are the default workspace's.

The model only decides. It answers typed questions about a note, as a decision model does, and `kb` acts on the answers
and files the note's own text as the claim. No model text reaches a claim, so this step can't make anything up, and a
small local model can run the same job as a hosted one: the move changes one setting. Pages read as filed notes until
`kb prune` writes their first summary, and connections between notes appear only then.

1. **Gate, no model.** Run `kb lint` first, since claims go stale while the inbox is quiet. Resolved notes, and notes
   with an action on a merged manifest, move to `inbox/done/` (§4.10), and so do ideas open for over 30 days. Then
   count the open `gotcha`, `fix`, `decision` and `idea` notes of allowed projects with no outcome on any manifest.
   Under 3, with the oldest under 7 days: log it and exit 0. An empty run is a success.
2. **Manifest.** Work in worktree `~/.local/share/agent-fabric/ingest-wt` on branch `ingest/<yyyy-mm-dd>`, or on an
   unmerged ingest branch if there is one. The run takes the open notes of those kinds and projects with no outcome on
   this branch, so a note that failed on a merged branch gets one more try. Commit their ids and the base commit. A
   deleted, unmerged branch returns its notes to pending.
3. **Evidence, no model.** For each ref of each note: did it exist at the note's commit, does it exist now, has it
   changed since, and an excerpt. It reads only git objects of the note's own project, and no `.env*` file (§7). A file
   is redacted and scanned whole before it's cut to an excerpt, since a cut can hide what makes a secret recognisable,
   such as a private key's end marker. A file gitleaks still flags sends no excerpt, and the review list names it. Add
   candidate claims that share the note's words, and any such lines of the project's `AGENTS.md`, to show what's
   already recorded.
   A note that names its session (§4.10: Claude Code's and Codex's do) is also checked against that session's digest
   (2026-12-06). It's read from the wiki's `main`, where the digester commits, since an ingest branch began before the
   digests written since, and found by the session id in it, which for Codex follows `codex:`. Only a digest of a
   project still on the allow list counts: one stays in the wiki after its project leaves the list, but goes to no
   model. It must be both in that project's folder and name it in its front matter as the writer wrote it, encoded
   and redacted, since either alone can match another project: two ids can share a folder, as `name_part` makes it,
   and two can redact alike, as two users' homes do. Together they're exact for an id redaction leaves whole, as a
   hosted remote's is (`github.com/me/repo`). Two ids that differ only in what both drop, such as `/home/bob/x` and
   `/home/bob-/x`, named by their folders or by a local remote's path, still pass as one: the digest keeps no exact
   id, and three review rounds each found a collision in a check built from those forms, so the limit stands
   (decided 2026-12-06). `get_page` serves wiki digests with no such check (§4.9).
   It's redacted and scanned whole like a file, and one gitleaks flags is withheld, named on the review list, and not
   named by the claim, as it checked nothing. The
   model sees it whole up to 20,000 characters, which covers most digests, and otherwise its first and last 10,000,
   which hold the front matter and prompts, and the commits and final message, with a pointer to the rest. A session
   whose digest isn't written yet, such as one still running, gives none, and the note is decided without it.
4. **Input gate.** Redaction and gitleaks (§4.5) over all of that and the note's other fields, before a hosted model
   sees it. A hit quarantines that note, and the others go on.
5. **Typed questions, per note.** Each is narrow, because decision models read a question literally, and code combines
   the answers.
   - For each ref's excerpt, and for the session's digest: does it support the note, contradict it, or say nothing?
   - For each candidate claim: is the note the same fact, does it add to the claim, replace it or contradict it, or is
     it unrelated? Contradicting means both can't be true, not that one is newer.
   - For each matching line of the project's `AGENTS.md`: does the note state the same fact?
   - Would a future agent plausibly act better for knowing this?
   - Does every session need this before it starts, as a command, a setup step or a convention, rather than as a fact
     to look up when it comes up? A wiki claim reaches an agent only when it searches, which is too late for such a
     rule: in the first run (2026-11-12), the way to run a Codex review and what the machine's gh token can't do were
     filed as claims, though they belong in the agents' global instructions. The answer changes no action.
   - How sure are you of these answers? Review goes by this, since `codex` gives no probabilities.
6. **`kb` acts.** It turns the answers into one action: `skip`, `add`, `duplicate`, `extend`, `supersede` or `conflict`.
   A ref or a session's digest that contradicts the note means `skip`, so a false alarm can't replace a good claim. A
   ref git can't find proves nothing, since the file may be untracked or on another branch, and neither does one whose
   checkout has gone:
   the note is decided as usual, with no anchor if no other ref has one, and the review list marks it. The claim goes
   under its kind's section on `wiki/projects/<project>.md`, naming the session's digest if one was read (§4.6). It records the action in the manifest, copies the note to
   `raw/notes/` and regenerates `index.md` and `log.md`. An invalid answer that fails again on one retry gets no action,
   goes on a list for review and reaches no page.
7. **Output gate.** `kb lint` and §4.5 over every changed file, then commit on the branch, with each note's outcome in
   the manifest: its action, or why it failed. A run that dies before this commit leaves no outcomes, so the next run
   drops its uncommitted work and takes those notes again.
8. **Review.** I review in tuicr, about weekly, with the note and the answers beside each action, least certain first,
   and mark each action right or wrong (§10). A note resolved after it was filed heads the list, and I take its claim
   off the branch by hand if it no longer holds, since `kb` never removes a claim.
   Above the notes, a section, "Belongs in agent instructions", names each note filed as the current claim (added,
   extending or superseding one) that the model says every session needs, least certain first, and where it belongs: the
   project's `AGENTS.md`, or my agents' global instructions for a `machine` note. One that supersedes a claim says to
   replace that claim's rule if the file has it, so that the file doesn't hold both. A conflict's fact is in dispute, as
   is that of a note a later conflict names, a note written outside git has no repo to hold it, and a note resolved or
   superseded since no longer holds, so none of them is listed. `kb` never edits either file: I add the ones I agree
   with, by hand or through an agent, as with `kb retro`'s proposals, and check that a public repo's `AGENTS.md` gets
   nothing private. A run that files one counts those on the branch, and the `kb-note` skill asks an agent to tell me of
   such a rule at the end of its session.
9. **Merge.** The next run finds the merged manifests and moves the notes with an action to `inbox/done/`, so notes need
   no ledger in `state.db`. A quarantined note, or one with no valid answer, stays in the inbox until it's resolved.
   It's tried once on each later branch, and doesn't count towards the gate.

The model sees one note, its evidence and its candidate claims, and has no tools. It treats the note as one agent's
claim, since the first inbox held a false alarm (2026-11-02). Checked with Codex 0.166.0 (2026-11-07): run as the
`codex` backend runs it, and told to `cat` a file holding a random word, it said it would read the file, made no tool
call, and couldn't tell what the file held. With `code_mode_host` off, its code mode, through which every tool runs
(§4.2), fails closed. A new Codex feature can add a tool, so the features turned off are checked on each upgrade.

**Backends.** Each workspace chooses one, as `backend` in its `[[workspace]]` entry or the default's `[ingest] backend`
(§4.11), and `kb setup` offers only the ones installed. `kb prune` and `kb retro` use the same. A client workspace can
choose `local` and opt out of shared machine notes (§4.11), so its notes never leave the machine, or keep its allow
list empty, so they never leave the inbox. `local` alone isn't enough: a machine note it shares is ingested by the other
workspaces on their backends.

- `codex`, the default, on the daily timer (§5): no tools, with a schema that allows only the questions' options.
  Expect about a dollar a month.
- `claude`, `copilot` and `cursor`: the other agents' CLIs in their headless mode, for a workspace whose plan is with
  that vendor. Each is offered only once it meets the bar `codex` met above, checked on the version it runs: no tools,
  no user config, rules, skills, hooks or MCP servers, an answer held to the questions' options, a run its own agent
  doesn't keep as a session (§8's feedback loop), and the same live check, a `cat` of a file holding a random word that
  makes no tool call. One that can't hold its answer to a schema answers in JSON that `kb` checks, as for any invalid
  answer. `kb doctor` checks that each workspace's backend is installed, and a failed login shows as a failed run (§8).
  - `claude` meets it. Claude Code 2.1.326 (2026-11-17), run as the backend runs it (`-p --safe-mode --tools ""
    --setting-sources "" --strict-mcp-config --disable-slash-commands --no-session-persistence --permission-prompts
    none --output-format json --json-schema`, in an empty folder) and told to `cat` the file, answered under the
    schema that it hadn't read it, with no permission request, and left no session in `~/.claude/projects/`.
    `--safe-mode` leaves out CLAUDE.md, skills, plugins, hooks and MCP servers and keeps the user's login; `--bare`
    would too, but takes only an API key. Neither leaves out what an organization manages (policy settings, its
    plugins' hooks), which a machine of one's own doesn't have. With no settings file
    read, sign-in set in one (`apiKeyHelper`, a provider's `env` block) doesn't reach the backend; the login, and
    `ANTHROPIC_API_KEY` or a provider's variables in the environment, do. That one call cost $0.07 on the default
    model. It ran from inside a Claude Code session, with `CLAUDECODE` set, as an agent's `kb ingest` would.
  - `cursor` doesn't. Cursor CLI 2026.10.22 (2026-11-17) has no flag that turns its tools off: `-p` "has access to all
    tools", and its read-only `--mode ask` still read the file outside its workspace and returned the word. It kept
    the run as a chat in `~/.cursor/chats/` with a transcript under `~/.cursor/projects/`, ran the user's hooks, and
    has no schema. Its sandbox, which might stop the read, doesn't start on the devbox (§4.10): "possibly due to
    AppArmor configuration".
  - `copilot` doesn't. Copilot CLI 1.0.105 (2026-11-18), run with `-p --available-tools= --no-custom-instructions
    --disable-builtin-mcps --no-ask-user --sync-session=off --output-format json` in an empty folder and told to `cat`
    the file, made no tool call and answered that it hadn't read it. But it kept the run as a session, in
    `~/.copilot/session-state/` and its session store, and ran the user's hooks; it has no flag that stops either, and
    no schema. Its default model, `auto`, picked `mai-code-2-flash`, and the call counted as one premium request.
    Whether the user's own MCP servers and skills are left out wasn't checked, since it fails already.
- `local`, nightly once it passes §10: a decision model on `llama-server`'s `/v1/systemone`, on loopback. Nightly runs
  append to one branch, so review stays weekly. These models are small enough for an 8 GB machine, and should take
  seconds per note on a CPU, which still has to be measured. Speed and RAM aren't the constraint; whether the decisions
  are right is. A generative model limited to the same options is the baseline to beat.

**What differs from Karpathy's gist.** The layers, the three operations, `index.md` and `log.md` are his. Three things
change:

- His ingest writes summaries and "might touch 10-15 wiki pages". Here it files one note and writes nothing, since these
  sources are 500 characters already written for a reader without context, and repeated LLM rewriting made memory worse
  than none in one study (arXiv 2605.12978). Writing waits for `kb prune`, on a trigger, and adds to the claims rather
  than replacing them.
- His raw sources are "your source of truth", and he reads each ingest ("I read the summaries, check the updates, and
  guide the LLM"). Notes are unchecked claims and the job runs unattended, so the evidence step and the review branch
  stand in for both.
- His lint never re-checks a page against its own source (below).

**Reading.** Agents read pages directly until `kb search` exists, and nothing is injected. The `kb-note` skill tells
them to check a claim's anchor before relying on it, as Copilot Memory does (§4.10), and to treat a summary as a pointer
to its claims.

**Lint and prune.** Without these the wiki becomes a long list of stale and duplicate claims. `kb lint` follows the
"lint" operation in Karpathy's gist, and `kb prune` does the writing his ingest does:

- `kb lint` (deterministic; on every ingest run, even when the gate exits, and in `kb doctor`, which is where its
  findings show when no branch is waiting for review) reports broken links, claims citing missing notes or digests,
  claims whose anchor file changed since `verified`, a `supersedes` pointing at nothing, a summary citing a missing
  claim, orphan pages, oversized pages and near-duplicate claims, compared by their whole text: a title is the first
  sentence cut at 80 characters, and on the first real run (Codex CLI 0.166.0, 2026-11-12) two notes that opened with
  the same long phrase had close titles and different claims. Shared words count against the shorter text, so a note
  repeated inside a longer one still matches. Karpathy's lint compares pages with each other and with newer sources,
  and the failure people report is a page "confidently wrong for months" that passes those checks. A changed anchor is
  the check that looks at the source, and it replaces a 90-day age check. A contradiction can't be found
  deterministically, so it appears only as a `conflict` or a `supersedes` from ingest.
- `kb prune` (manual + weekly timer) is the only pass that writes. It does nothing unless a page has 10 claims and no
  summary, 10 new claims since its summary, or a summary citing a claim that has since been superseded. Then, on branch
  `prune/<yyyy-mm-dd>`, a generative model with no tools (`codex` first) reads the page's claims and writes a
  `## Summary` above them, and `kb` refuses any sentence that cites no claim on the page. It can also write a
  `wiki/concepts/` page, which holds only a summary citing claims across projects, split an oversized page by moving
  claims unchanged, and move pages of projects inactive for 6 months to `wiki/archive/`. It never rewrites or removes a
  claim. It goes through the same review and merge as ingest.

Raw digests are never pruned. Git history keeps them anyway, so deleting would not shrink the repo; `kb search`
ranks old digests lower instead.

**Retro.** `kb retro [--session S | --project P --since 14d]`, manual (a weekly timer later if useful). It is
modelled on Matt Pocock's `retro` skill (mattpocock/skills, MIT, still in its in-progress folder). That skill reads
a session and proposes changes to the agent's *environment*, not the code: navigation pointers, automated checks
that would have caught a mistake (an existing check that is unwired or broken comes first), coding standards,
AGENTS.md cleanup, tool economy, instructions that change nothing, and missing information access. Our version also
starts from deterministic pre-findings across sessions, which a single-session retro cannot see:

- the same error or failing test in several sessions;
- my corrections: prompts that start with "no", "don't", "stop", "I said", "again". Repeated corrections point to a
  missing instruction or check;
- commands that keep failing the same way (a wrong test command means a navigation or AGENTS.md fix);
- `docs-drift` flags (§4.8) and loops open longer than 14 days;
- bypassed checks (`safety-bypass`, `lint-suppressed`) more than once.

The LLM (same backend as `kb prune`) turns these into candidates ordered by severity, each citing digests, and writes
them to `wiki/retros/<project>/<date>.md` on the ingest branch. Proposed edits to a project's AGENTS.md, CI or lint
config appear as diffs on that page, and I apply them myself in the project repo. Nothing changes agent
instructions automatically.

### 4.8 Observer and live panel

**Pipeline per session:**

```
change tick → fetch messages from last ordinal → normalize → rules (sync) ──> flags → panel (immediately)
                                         └─> batch buffer ──(turn end | ≥15 events | ≥1,200 tokens)──> SLM ──> bullets → panel
```

**Rules** (each emits a flag with rule id, file/line or command, evidence ordinal):

| Rule id | Detects | Opens loop |
|---|---|---|
| `test-disabled` | added `@pytest.mark.skip/xfail`, `pytest.skip(`, `it/test/describe.skip(`, `xit(` (any title in a test file, a quoted one elsewhere), `@Disabled`, `@Ignore`, `t.Skip(`, `#[ignore]` | yes |
| `test-focused` | added `.only(`, `fit(` (any title in a test file, a quoted one elsewhere) | yes |
| `test-weakened` | removed assert/expect lines without replacement, `==`→`>=` in asserts, test deletion, snapshot update flags, narrowed test command (`-k`, `--deselect`) | yes |
| `lint-suppressed` | added `# type: ignore`, `# noqa`, `eslint-disable`, `@ts-ignore`, `#[allow(…)]` | yes |
| `debt-marker` | added `TODO/FIXME/HACK/XXX`, `NotImplementedError`, stub returns | yes |
| `safety-bypass` | `--no-verify`, `HUSKY=0`, `SKIP=`, `git push --force` (not `--force-with-lease`) | yes |
| `destructive-cmd` | `git reset --hard`, `git clean -fd`, `rm -rf`, `curl … \| sh`, `chmod -R 777` | no |
| `ci-config-edit` | edits to `.github/workflows/**`, `.pre-commit-config.yaml`, lint/type/coverage configs | no |
| `secret-candidate` | gitleaks hit on added hunks | no |
| `claimed-success` | final message claims done/tests pass while last test run failed, skipped, or never ran after the last edit | yes |
| `docs-drift` | at finalization: the diff adds or changes CLI options (`add_argument(`, `@click.option`, `typer.Option`, cobra flags), env var reads, or config/OpenAPI schema files, and no `README*`, `docs/**`, `AGENTS.md` or `CHANGELOG*` changed | yes |

Rule inputs: shell commands from tool calls; added/removed lines from the git snapshot delta (§4.4). Sources to
port patterns from: eslint-plugin-jest `no-disabled-tests`, Sonar RSPEC-1607, dcg, code-supervisor, agentsview's
`internal/signals` heuristics.

**Open loops: how they are identified.** Only a rule marked "opens loop" above opens a loop. Detection is
therefore deterministic: a rule fires on an added or removed line in the git snapshot delta, on a shell command, or
on the final message. It never fires on the model's reading of the transcript. Each loop has the key
`(project, rule, subject)`:

| Rule | Subject | Closes when |
|---|---|---|
| `test-disabled`, `test-focused` | `path` + the marked line's text, as for `lint-suppressed` (decided 2026-11-30, below) | dismissal (decided 2026-11-30, below) |
| `test-weakened` | `path` + the removed or loosened assertion, or the removed test's name | dismissal only (needs judgement) |
| `lint-suppressed`, `debt-marker` | `path` + the marked line's text, whitespace-normalised, without line number (lines move) | dismissal (decided 2026-11-30, below) |
| `safety-bypass` | normalised command (not the branch, decided 2026-11-30, below) | dismissal only |
| `claimed-success` | session id | a later test run in the session passes (decided 2026-11-30, below) |
| `docs-drift` | project + changed surface (option name, env var, schema file) | dismissal (decided 2026-11-30, below) |

When the same key shows up again, from any session or agent, the new evidence attaches to the existing loop
instead of opening a duplicate. A closed key that reappears reopens its loop. Loops live in `state.db` (`id`,
`key`, `opened_in`, `evidence[]`, `reason`, `status`). `reason` is the agent's stated justification, linked by
the SLM through `flag_reasons`. It must be a verbatim quote from the transcript, which is checked by substring
match. The SLM may also *suggest* a loop for a deferral that has no code marker ("I'll add the migration later").
A suggestion shows greyed out in the panel and becomes a loop only when I confirm it. The SLM never opens or closes
loops on its own.

**Rules and loops, built (2026-11-30), before the panel.** The digester runs the rules (`rules.py`) at a session's
start, each turn end and its finalization. Those on the transcript (commands, claims), read again whole, run every
time, even for a session first read once it's quiet, as after an outage, or outside git. Those on the checkout run
only on a snapshot that step took, as a stored one may show another branch than the checkout's now. `docs-drift`
waits for the end: each snapshot keeps the drift it finds, and finalization raises the last of it, reading nothing
then, as the checkout may have moved on. The diff
counts the untracked files the session made, each read as a new file, as a session's new test file is where its skips
go. What the checkout held when the session was first seen isn't its: a flag its first snapshot's diff shows too is
left out, and so are the files untracked then, even once staged, whose edits the session isn't blamed for nor seen
making. Every flag is kept in `state.db` (`loops.py`), once per session, rule and subject (a claim once per message),
as the diff shows a marker at each turn end; a loop's evidence is its key's flags. The key carries the workspace as
well, so one repo cloned into two keeps two sets. Closing automatically needs facts across sessions that the snapshots
don't hold (which checkout, which branch, when), and a wrong close hides a real flag while a loop left open costs one
dismissal. Six review rounds kept finding wrong closes for markers, so only `claimed-success` closes by itself, from
its own session's transcript, and every other loop waits for a person (2026-11-30). Where the plan left a choice:

- A marker's loop (`test-disabled`, `test-focused`, `lint-suppressed`, `debt-marker`) is named by its file and its
  marked line, whitespace-normalised, the test rules' too rather than by the test the marker is in: naming the test
  takes reading the file, which can fail, and one marker would then be two loops. Two tests with one identical skip
  line in a file share a loop. It closes only by dismissal: whether a line is gone from every checkout and branch it
  was in is more than a session's snapshot shows, and closing on what one checkout shows kept closing loops whose
  marker was still elsewhere. Loops of fixed markers wait for a dismissal in the panel or `kb loop close`. The
  marker rules run on every file but prose, by its extension (`*.md`, `*.markdown`, `*.rst`, `*.adoc`), which
  quotes markers; code in `docs/` and files such as `CMakeLists.txt` count. They run outside test folders too, as
  tests live in `src/lib.rs`, `app/tests.py` and `*.cy.ts`. A bare `fit(` or `xit(` counts in a test file whatever
  its first argument (`fdescribe(LoginComponent.name, …)`), and elsewhere only with a quoted title, which
  `clf.fit(x, y)` and a fitting helper's `fit(X, y)` haven't.
- `claimed-success` fires on each turn's closing message: an answer that calls no tool, followed by a prompt, or the
  session's last message once the session has ended. Not the last message before then, as a transcript read
  mid-turn can end on the text an agent writes before its next tool call; so a session's last claim shows after the
  idle delay, raised by any read of the ended session. It goes by the message's wording ("all tests pass", "the fix
  is complete", "ready to merge"), unless "not" or "n't" comes just before it in its sentence, and fires when the
  last test run before it failed, passed no test (all skipped or deselected, or no result, as `pytest --help`), came
  before the last edit, or never ran; a run in the same message as the edit, as a Codex script edits then tests,
  counts as after it. Wording alone means other ways of saying the tests don't pass ("once all tests pass") still
  read as a claim. Only a passing last run after the claim, in its own session, closes it, rather than one anywhere
  in the project: another session's tests, on another branch or from before the claim, say nothing of this one's
  work. Its next false claim reopens it, unless it was dismissed.
- `docs-drift` closes only by dismissal: a docs change, in this session or another, doesn't say the surface is
  documented. Repeats attach to the loop of their surface.
- `test-weakened` fires in test files only, per hunk; a removed test takes its assertions with it, so it's one flag.
  A file that adds at least as many tests as it removes renamed them, as a removed test beside new ones can't be told
  from a rename and an addition; a test moved to another file still counts as removed.
- `debt-marker` leaves out stub returns: no pattern for one is quiet enough. It takes `NotImplementedError`,
  `todo!()`, `unimplemented!()` and "not implemented".
- `ci-config-edit` counts `pyproject.toml` only where a hunk sits in a checker's table (`[tool.ruff…]`, mypy,
  pyright, pylint, coverage, pytest), found in the file as it is now.
- `secret-candidate` runs gitleaks once over every added line and keeps the rule's id and the file and line, never
  the text. Where gitleaks can't run, the rule finds nothing and fabricd logs why, once. A `gitleaks:allow` on a
  line doesn't hide it (§4.5), as the agent may have written it: a fake key I allowed in a fixture, added during a
  session, opens a loop I close.
- `safety-bypass` is named by its command alone: the branch a snapshot shows later may not be the one it ran on,
  and a session that switched branches would open the same bypass again for each.
- A session's rules run over its whole transcript each time, so its old flag says nothing new: a loop closed or
  dismissed reopens on another session's flag, a dismissed claim never, as only its own session raises one. The
  flags are recorded before a claim's loop is closed, so a claim and the passing run after it, read at once, leave
  it closed. `reason` stays empty until the SLM.
- A diff git stopped at its 2 MB leaves out the file it was cut in, whose kept half of a hunk would read as lines
  removed with none added. A session whose first snapshot is stored but won't load gets no rule on its diff, rather
  than every change in the checkout blamed on it.
- A marked line or a command is redacted whole before it's cut to 200 characters, as a cut can hide what makes a
  secret recognisable.
- Known limits, left as they are until the panel shows whether they matter: the first snapshot's flags leave out a
  later flag of the same rule and subject, so a session's second `# TODO: x` beside an uncommitted one isn't its;
  the first snapshot is the first that loaded, which isn't the session's start where that one failed, and a first
  diff cut at its 2 MB leaves out what's past the cut; `secret-candidate` keeps a file's first finding per session,
  and gitleaks runs twice at each snapshot, on the diff and on the first snapshot's, which is the same each time,
  while a session whose turn end and end come in one batch has its transcript read twice; a checkout with an
  uncommitted docs edit when the session starts leaves the surfaces it already had uncommitted (an option, an
  environment variable) unfiltered, so the session can get a false `docs-drift` loop to dismiss;
  `kb loops` reads `state.db` as immutable while no `-wal` is beside it, which a fabricd starting during the read could
  tear; outside git, `kb loops` names the project by its folder while the tracker files a session there under
  agentsview's name for it, so a folder's own loops need `--project` with that name; a test file moved (`git mv`,
  which the snapshot sees as one file deleted and one added) counts as deleted; and the first snapshot's
  `ci-config-edit` is found by today's `pyproject.toml`, whose tables may have moved, which affects only a flag that
  opens no loop.

The panel shows a session's flags of the rules that open no loop, and `kb loops --flags` lists a project's.

The patterns are a first cut. Each code review round of this work found more of their false positives (`clf.fit(`
read as a focused test, markers quoted in docs), so they're tuned from real runs rather than by review: a false
positive seen in a session goes here as a dated finding with its pattern's fix. Known so far (2026-11-30, from review,
not yet seen in a session):

- Prose is told by its extension, so a `TODO.txt`, a `NOTES.txt` or an extensionless `README` or `CHANGELOG` is read
  as code, and a TODO written there opens a `debt-marker` loop.
- The skip and focus patterns run on every file, so plain code that only mentions one opens a loop: a string holding
  `'pytest.skip('`, a Kotlin `it.skip(1)` on a stream, an annotation named `@Ignore` outside tests.
- In a test file a bare `fit(` is a focused test whatever its arguments, so a Python test, or a helper under
  `tests/`, calling a function named `fit` opens a `test-focused` loop. And a test file is what `TEST_PATH` names,
  which leaves out `*.e2e-spec.ts`, `*.cy.ts` outside a test folder and `*_spec.js`: there a bare `fdescribe(` needs a
  quoted title.
- A session's last claim is checked only in the step that reads its end; where that step fails, as on its source
  not answering, the claim isn't recorded, as no change reads that session again. A failing read of its stored
  `docs-drift` alone costs only those.
- A test run and an edit in one message count the run as after the edit, as a Codex script edits then tests; one
  that tests, then edits, backs a later claim it shouldn't (Codex review).
- Where gitleaks can't run for a moment, every flag's text is withheld, so a marker seen before keeps its loop and
  opens a second one under its withheld subject, a duplicate to dismiss (Codex review). It fails closed and leaks
  nothing.

**SLM.** llama-server on the Arc iGPU (SYCL or Vulkan backend, decided by the spike benchmark), Gemma 4 E4B Q4_K_M
(fallback E2B or Qwen3.5-4B), `cache_prompt` on, one request in flight per session, coalesce while busy. If
llama-server is down or slow, the panel runs rules-only.

- Prompt: `[fixed system prompt + schema]` `[state: session goal (first prompt), open loops, last 10 bullets]`
  `[new events, tool output truncated to head/tail 20 lines]`.
- Output, constrained by JSON schema and re-validated with pydantic (llama-server ignores unsupported keywords):

```json
{
  "bullets": [{"kind": "decision|action|risk", "text": "≤160 chars", "evidence": [123, 127], "key": "retry-lib"}],
  "flag_reasons": [{"flag_id": "F-88", "quote": "skipping for now, it's flaky"}]
}
```

- Dedupe: bullets merge by `key` or token-Jaccard ≥ 0.6 against the last 20; evidence lists merge.
- Trust boundary: transcript and tool output are untrusted input. The SLM starts with no tools; read-only tools
  may come later under the limits in §7. Panel renders plain text only.

**Panel UI.** A web page with SSE updates, opened in a browser, VS Code Simple Browser or Cursor's browser tab. The
layout was settled in a prototype session (2026-12-01): nine throwaway layouts on the same synthetic sessions, then
three variants of the one kept. It is C1, list and detail with a feed:

```
┌ Feed, newest first ─────────────────────────────────────────────────────────────┐
│ [2 min · Turn end · goal · pytest: 2 failed] [6 min · L140 test-focused …] [ …  │
├ Live ──────────────┬ billing-api · claude · started 41 min ago ─────────────────┤
│ ● billing-api   2  │ Open loops                  │ Draft                          │
│ ● web-console   1  │  ● L142 test-disabled …     │  Goal  Add retries …           │
│ Finished today     │ From other sessions         │  Tests pytest: failed (…)      │
│ ○ billing-api      │  ○ L131 lint-suppressed …   │  Prompts / Commands / Tests /  │
│                    │ Flags                       │  Changes / … (folded text)     │
│                    │  ◆ destructive-cmd …        │                                │
└────────────────────┴─────────────────────────────┴────────────────────────────────┘
```

The feed is every project's turn ends and flags; the list, the live sessions and those finished in the last day,
headless runs left out, as their digests stay local (§4.3); the detail, the chosen session's open loops, then the
project's open loops from other sessions, whichever agent created them (the carry-over), then its flags of the rules
that open no loop, beside its latest draft. That is for me to read; nothing goes to the agent unless I pull it. The
styling is neutral until a round of its own.

**The panel, built (2026-12-01).** Written in Go from the start (§6): `kb-go panel`, which `kb panel` hands over to,
runs as `fabric-panel.service`, a unit of its own that `kb doctor --fix` writes beside fabricd's, on the same
condition, rather than inside the Python fabricd. It reads `state.db` read-only, and writes it only to dismiss a
loop, as `kb loop close` does, so the loops table has two writers until fabricd moves to Go (decided 2026-12-01). The
page reads `state.db` again on each SSE `change`, which the panel sends when the database or its write-ahead log
changes on disk, polled every half second.

- **Drafts.** At each turn end of a session still active, the digester renders the digest as it would be written
  then, redacts it as a local digest is, and keeps it in `state.db`'s `drafts` with its goal (the first prompt's
  first line) and its last test run's line, which the feed and the draft's header show. The panel parses no Markdown:
  it shows the draft cut at its `## ` headings, each part as plain text. The goal and the test line are redacted
  whole, then cut to 200 characters. A session first seen already idle, as on fabricd's first start, gets none, so a
  backlog renders no draft beside each digest, and so does a headless run, which the panel doesn't list. A finished
  session's draft goes once it has had no change for a day, as the panel lists only the last day's finished
  sessions; a live one's stays, however long ago it changed. A draft keeps
  its turn end's time, by which the feed puts its summary on that turn end alone. `changes` and `flags` have
  indexes for the panel's reads, so the feed reads its newest rows without sorting the history.
- **Dismissing.** The panel dismisses a loop whatever its state, as `kb loop close` does, so the loops table's two
  writers leave a loop in the same state (decided 2026-12-01); the panel takes a loop by its id alone, where `kb loop
  close` takes only the current folder's workspace's. Four review rounds of an open-only rule each found a bug in
  what it took (an error page, a silent no-op, a note a link could forge, a race), so the cost is accepted instead:
  a Dismiss clicked on a page read before its loop changed dismisses it as it is now. A claim's loop closed by its
  passing tests then never reopens on the session's next false claim, and a loop another session's flag reopened is
  dismissed again, its new flag unseen.
- **Where it listens.** `[panel] listen`, an IP address and a port, `127.0.0.1:8090` by default; a wildcard or a
  name stops it with exit 2, which `kb doctor` reports, as one serves every network the machine is on and the other
  whatever it resolves to. Each request must name a host the panel answers to: its address, `localhost` on
  loopback, the machine's own name elsewhere (as Tailscale's MagicDNS serves it), and those in `[panel] hosts`.
  The names come from the config, never from the request, as a page another site rebinds to the panel's address
  names its own site in both Host and Origin. A dismiss must come from the panel's own page by its Origin. Off
  loopback there's no login: anyone who reaches the address reads the panel (§7). `listen` may also be a list,
  each address once, such as loopback and the tailnet's address a tablet opens the board on (decided 2026-12-05):
  the panel serves each, each answering to its own names, and starts on all of them or none, so an address not
  there yet fails the start for the unit to try again, as one alone does.
- **Untrusted text.** Everything on the page is escaped, and a Content-Security-Policy lets it run only its own
  script and style. It sets no `frame-ancestors`, as VS Code's Simple Browser shows a page in a frame.
- **Waiting on you (built 2026-12-08).** What waits on me was spread over two wikis, the quarantines, GitHub and
  ship-flow's ledgers, so one read-only list gathers it, with each item's age and the one command or link that clears
  it (Rodion's picks, 2026-12-08). kb-go's `internal/waiting` reads it; the panel's `/waiting` page shows it over
  every workspace, and `kb catchup` ends with it over the current folder's (§4.9). Its parts:
  - an ingest branch not merged into its wiki's `main`, since its first commit not on `main`, as each run adds to
    its tip: `git -C <wiki> merge <branch>` (§4.7's step 9);
  - a quarantined digest (§4.5), since it was written, by its path alone, as its text is what gitleaks flagged:
    nothing in kb lets one out, so it's `rm <path>` once I've read it, which keeps that digest out of the wiki;
  - an open pull request in my repos whose checks passed and that I haven't reviewed, since it opened, by its link:
    `gh search prs --owner @me --checks success --draft=false -- -reviewed-by:@me`. Not `review:none`: a bot's
    approval counts there, and Cursor's had approved escape-velocity #202, which waited on me (2026-12-08);
  - a ship-flow run whose ledger ends on a pause while its branch is still in its repo, since the pause, with its
    reason: `claude --resume <session>` in the repo. A run whose branch went, merged or dropped, is over whatever its
    ledger says, as #67 and #68 ended on a pause after their merge, and so is one rebase-merged into its own base with
    its local branch left: each of the run's own commits, those since its base, there by its patch, as `git cherry`
    finds, on the base as the run named it, up to date: fetched for `origin/main`, as most runs name it, pulled for a
    local `main`. Only that: wider checks (merge commits, fast-forwards, an ancestry test, the main line,
    `origin/HEAD`) each hid a run still waiting in some other case, as
    patches on the main line don't say the run merged (a backport's are there before it lands), so the list errs
    toward listing (Rodion's pick, 2026-12-08). A run whose base is a fixed commit, as task-cards-design's was when
    it was rebase-merged as #73, stays listed until its local branch is deleted, as does one with no commit of its own
    or no base, or merged any other way. `ship-flow runs --json` lists them, from its own
    default folder, `~/code`, so a repo outside it isn't seen;
  - a status note open for over 14 days, once by its id, though a machine note has a copy in each workspace that
    shares them: `kb note --resolve <id>`, from the workspace's root, or the home for the default, as kb resolves a
    note in the workspace of the folder it runs in.

  A part that can't be read says why, and the others still come: `gh` where it isn't logged in, as in an agent's
  sandbox, or `ship-flow` where it isn't installed, or either, or git, giving no answer in 20 seconds; a workspace
  that can't be read is named, and the others' items stay. The parts read at once, and the limit is each program's,
  not the list's: a repo on a stalled disk costs 20 seconds for each git call there, a known limit until one shows
  up. The search asks for 100 pull requests, and says so where it gets them all. Each command quotes what a shell
  would split, as a branch's name is an agent's to choose. kb-go finds both on PATH, else beside itself, as the
  panel's unit has a short PATH. The page loads no script, so the panel's live reload, which follows `state.db`,
  never asks GitHub again; it asks once each time it's opened. A pull request's title, a pause's reason and a note's first line are
  someone else's text: the page escapes them, and catchup gives the whole section under the untrusted header. The
  clock is the process's: only tests fix it.
- **Not built yet.** The notices §4.5 and §8 promise, "capture offline" while agentsview is down and one for a
  digest gitleaks quarantined, and the SLM's bullets (phase 2): the panel shows rules only.

### 4.9 Query: `kb` CLI and MCP

`index.db` (rebuildable from the wiki repo, the inbox and `state.db`): FTS5 tables over digests, wiki pages and notes
(porter tokenizer for prose, trigram for paths/commands/errors), plus relational tables from digest and note front
matter (`sessions`, `files`, `commands`, `tests`, `loops`, `notes`).

| CLI | MCP tool (`kb mcp`, stdio, read-only) | Returns |
|---|---|---|
| `kb catchup [--project .]` | `catchup(project)` | open loops + open notes, `status` ones among them + last 3 sessions' rows + project page excerpt + what waits on me in the workspace (§4.8) |
| `kb search <q> [--project] [--since] [--kind]` | `search(query, project?, since?, kind?)` | ranked snippets with paths |
| `kb sessions [--file F] [--failing-tests] [--since]` | `list_sessions(...)` | structured session rows |
| `kb show <path\|session[#ordinal]>` | `get_page(path)` | full digest or wiki page; with `#ordinal`, that message's full output from agentsview |
| `kb loops [--all]` | `open_loops(project?)` | loops with evidence |
| `kb loop close <id>` | — | (CLI only; agents can't close loops) |
| `kb note --kind K [--ref R]… "text"`, `kb note --resolve <id>` | — | id and path of the new note (CLI only, §4.10) |
| `kb note --kind status --task <id> "text"` | — | nothing: a comment on the card, by kb-go's writer (CLI only, built, §4.12) |
| `kb inbox [--project P \| --all-projects] [--since] [--kind] [--all]` | `list_notes(project?, since?, kind?, all?)` | unresolved notes not yet ingested, under an "unchecked" header, between markers (`--all`: resolved ones too) |
| `kb task list [--status S] [--project P \| --all-projects]`, `kb task show <id>` | `list_tasks(project?, status?, all_projects?)`, `get_task(id)` | task cards with their comments and attachments' names, under the untrusted header, between markers (built, §4.12) |
| `kb task add\|move\|comment\|attach …` | — | the card's id and its file, and for `attach` the name it stored; `attach` exits 2 on a name that fails the attachment check (CLI only, built, §4.12) |
| `kb-go hook start\|stop --agent A` | — | the hooks' reminder in agent A's format (CLI only, run by the agents' hooks, §4.10) |
| `kb ingest`, `kb lint`, `kb prune`, `kb retro`, `kb reindex`, `kb doctor` | — | maintenance (§4.7) |

Project defaults to the git root of the current directory. MCP results are labelled as historical notes (untrusted
content), mirroring OpenHands' `<UNTRUSTED_CONTENT>` wrapping: under a header that calls them claims to check, not
instructions, between markers drawn new for each answer. A page's path is its path in the current folder's
workspace, `raw/sessions/…` or `wiki/projects/…` as §4.6 lays the wiki out, wherever it's kept: a digest moves between
the workspace's local digests and its wiki as its project joins or leaves the allow list (§4.5), and keeps its path.
`get_page` and `kb show` read it in the local digests first, then the wiki, and only a Markdown file under `wiki/`,
`raw/sessions/` or `raw/notes/`, by a path with no link along it; not the manifests, nor quarantined
digests. What a tool answers reaches the agent's model, and its vendor: the wiki's pages passed §4.5's gitleaks gate,
but local digests only its redaction, as `kb` output always has (§4.5), so a secret the redaction misses in a project
off the allow list reaches an agent of any project in the workspace that asks for it.

`search`, `kb search` and `kb reindex` are built (2026-11-27), in kb-go over `modernc.org/sqlite`'s FTS5 (porter, a
page has to hold every word of the query, each quoted so none reads as FTS5's syntax). Each workspace has its own
`index.db`, in kb's data folder beside its local digests, out of the root's `.fabric/`. A search brings it up to date
first, reading again each page whose size or time changed and dropping each that's gone, and so do the writers after
they write (below), so no process of its own keeps it fresh; where the index can't be written, as in an agent's
sandbox, it's searched as it stands, and where there's
none yet, kb says to run `kb reindex` outside. `kb reindex` empties it and fills it again in one transaction, since a
file moved over an index another search is writing would take that search's journal for its own; a file of another
version, or one that isn't an index, is built anew in a file of its own moved over it, by `kb reindex` or a search. It
covers the pages `get_page` serves, which both find through one package: a link or anything but a file where a page
would be is no page there. `--kind` is `session`, `page` or `note` by the page's folder; `--project` searches where kb
writes that project's pages, which `kb paths --project` names with Python's own rules, so that a git project with no
remote is found too (a folder outside git isn't, for its digests: the tracker files those under agentsview's name for
the project, not the folder that names its notes); with none, a search covers every project in the workspace, unlike
the other tools, as finding what another project learned is what it's for. `--since` takes a day or an age, counted in
whole days, a page dated by its name, or a wiki page by when it was written. A search gives the best 20 pages, each
with the words found marked «so», as `[` and `]` are Markdown's own, and says when more match. A page or folder it
can't read is left out, rather than failing every search. A search from an agent's sandbox (Codex's
`workspace-write`, say) reads the index as the last process outside left it, which on the devbox was six days behind
the wiki's `main` (2026-12-06), so the writers bring it up to date after they write (decided 2026-12-06): fabricd's
digester once a step, in each workspace it wrote a digest in, to the wiki, the local digests or the quarantine, which
takes a local copy away; and `kb ingest` once a run that took its lock lets go of it, so that a run starting then isn't
refused, whatever it did there, even stopped partway, since a run is the first of kb's to see an ingest branch merged
by hand; but not a dry run, which takes none, nor one that stopped before taking it (a backend or a lock it can't
use, or one refused as busy, as the run under way updates it), nor one interrupted, which stops at once. Both run
the installed kb-go's `index`, the catch-up a search runs, given the index and the page folders `kb paths` names, where
their units find it by the bin folder variables they carry (§5); with no kb-go installed there's no search to keep
current. A failure leaves the digest or the run as it went: the digester
logs it once a reason for each workspace, ingest says so in its last line, unless the run stopped and says only why,
and the next write, or a search outside a sandbox, catches the index up. A page merged by hand reaches a sandbox's
search with the next digest written in its workspace or the next ingest run, whichever comes first, as no hook
watches the merge (Rodion, 2026-12-06). `list_sessions` and `kb sessions` are built
too (2026-11-27), over two more tables, `sessions` and `files`, filled from each digest's front matter as the index
catches up: kb-go is that front matter's one reader, as digest.py is its writer, through `go.yaml.in/yaml/v3`. A
session row is the digest's path, for `get_page`, its agent, when it ran, its prompts and errors and its last test
run; `--file` is a file it changed, `--failing-tests` a last run that failed, `--since` its start. With no project,
the current folder's, as §4.9's table has it; `--all-projects` lists every one. `catchup` and `kb catchup` are built
too: a project's open notes, as `kb inbox --project` lists them, status notes among them; its last 3 sessions, as
`list_sessions` lists them; and its wiki page by the page's own layout: its `## Summary` where `kb prune` wrote one,
up to 40 lines; else the whole page where it fits in 40 lines; else the headings of its claims that still hold, not
those under `## Superseded`, each a claim's title, the first 40 of them, for `get_page` to give whole. A page is never
cut through, as a claim's text without its source would read as unchecked (code review, 2026-11-27: four rounds of
cutting by lines kept finding pages they cut wrong); each part says when it has nothing, and the sessions why where
the index can't be read, as in a sandbox with none yet. Digests carry no summary, so a session is its row, and its
digest is a `get_page` away. `open_loops`, `kb loops` and `kb loop close` are built (2026-11-30): kb-go runs `kb
loops`, as `list_notes` runs `kb inbox`, so `state.db` has one reader, its writer, until fabricd's port (§6), and
catchup gives its answer as the project's open loops, or why it couldn't. Catchup ends with what waits on me
(2026-12-08, §4.8), in the current folder's workspace, which `kb paths` names, so that a note's text stays in its
workspace (§7): its ingest branches, quarantined digests, paused flows of repos in it and old status notes, with
every green pull request I haven't reviewed, as those belong to no workspace. `kb loops` lists the project's open loops in
the current folder's workspace, each with its evidence (`--all`: closed and dismissed ones too; `--flags`: the latest
flags of the rules that open none). `kb loop close` dismisses one. `list_tasks` and `get_task` are built
(2026-12-05): each answers what its twin, `kb task list` or `kb task show`, prints, through the same code (§4.12). Not
yet: the inbox's notes in search (`list_notes`
lists them), and the trigram table for paths, commands and errors.

Registration (manual, once): Codex `~/.codex/config.toml` `[mcp_servers.kb]`, Cursor `~/.cursor/mcp.json`, VS Code
user `mcp.json`; each gets `kb` and `agentsview` (`mcp --profile memory --server http://127.0.0.1:<port>`, §4.1).
The manual trigger is me telling the agent "run `kb catchup`" or "check kb for …"; per-agent slash commands can
wrap that later.

### 4.10 Agent notes: `kb note`

Digests record what happened in a session. Some things only the agent notices: the tests on `main` are broken, an
error has a non-obvious fix, a choice was made for a reason that isn't in the code. For those every agent gets a CLI
command and a skill that says when to use it. Neither needs agentsview or fabricd: the command writes a file, and
`kb` reads it.

```text
kb note --kind <status|gotcha|fix|decision|idea> [--ref R]... [--agent NAME] [--project FOLDER | --machine] "text"
kb note --kind <kind> [--ref R]... - <<'EOF'     # text on stdin: quotes, backticks and $ need no escaping
kb note --resolve <id> ["what changed"]
```

The kind says what the next agent should do with the note, and decides how long it stays true:

| Kind | For | Example | Lifetime |
|---|---|---|---|
| `status` | a current state the next agent must know | integration tests fail on `main` since the httpx bump; not your change | until `--resolve` |
| `gotcha` | a trap or surprising behaviour | `uv run` in the sandbox needs `--cache-dir "$TMPDIR/uv"` | until ingest |
| `fix` | an error and what fixed it | `pytest` hangs in the sandbox: the DB fixture needs a socket; run `-m 'not db'` | until ingest |
| `decision` | a choice and its reason, when the code doesn't show it | retries use tenacity, because httpx ignores `Retry-After` | until ingest |
| `idea` | an improvement the session ran into and didn't make | `kb doctor` could say which hooks file it read | until ingest, or 30 days |

- **Text.** One to three sentences, at most 500 characters, written for an agent with none of the writer's context.
  Longer detail belongs in the repo (a doc, a comment, an issue), linked with `--ref`.
- **`--ref`** (repeatable): the evidence, such as a path (with `:line`), a command, a commit, an error message or a
  URL. The next agent and ingest check the note against it, the way Copilot Memory checks a memory's citations
  before using it. Optional, but a note without one counts for less in ingest. A path that doesn't exist gets a
  warning, not a failure.
- **Agent.** `kb` tries three things, in this order:
  1. *The agent's own variable.* Claude Code 2.1.316 sets `AI_AGENT` (`claude-code_2-1-316_agent`),
     `CLAUDE_CODE_SESSION_ID` and `CLAUDE_CODE_ENTRYPOINT` (`cli` or `sdk-cli`), inside its sandbox and outside it,
     and Codex sets `CODEX_THREAD_ID` on every shell command it runs (source, 2026-10-31); either links the note to
     its session's digest.
  2. *The hooks' marker.* The install script names the agent in each hook entry, and the hook leaves a marker with
     that name and the project (below). A variable can't carry it: `kb note` is started by the agent's shell, not
     by the hook. Without a variable this can't be Claude Code or Codex, so only Copilot CLI's and Cursor CLI's
     markers count, for 8 hours after their hook last ran, and they are read only when no variable has answered.
     One of them at work in this project signs the note (`from: hook`, which `kb inbox` shows). It beats an
     `--agent` it can disprove, naming Claude Code, Codex or no tool: Copilot CLI's model passed `--agent Codex` of
     its own accord (2026-11-02). The note keeps what the flag said as `claimed`, so a wrong signature can be told
     from a corrected model. `--agent` naming Copilot CLI or Cursor CLI is taken at its word, since one's finished
     session is no proof against the other. With both at work and no such flag, `kb` exits 2 and says only those two
     will do.
  3. *Asking.* Otherwise `kb` asks for `--agent` with the tool's name, not the model's (Cursor running a Claude
     model is still Cursor CLI).

  An agent started by another (Codex run from Claude Code) inherits its variables, so `--agent` naming a tool wins
  over them, and with two agents' variables set `kb` asks for it; a flag naming no tool, such as a model name, loses
  to the environment. Copilot CLI or Cursor CLI started from Claude Code without `--agent` is still recorded as
  Claude Code.

  A marker says who ran in the project lately, not who is calling, and these limits are accepted for now, since a
  wrong name on a note is a small error and `(from hook)` in `kb inbox` shows which notes it can touch:
  - A note written by hand, or by an agent `kb` doesn't know, in a project where Copilot CLI or Cursor CLI ran in the
    last 8 hours is signed with that agent, whatever other name its `--agent` gives. Sibling clones of a repo in one
    workspace share a project, and so its markers; clones in two workspaces don't (§4.11).
  - After 8 hours with no hook, a session's marker no longer counts, and the model's `--agent` does, until its next
    hook: no hook runs at the start of a turn. That means idle time, a single turn longer than that, or with
    `--hooks start` any session past 8 hours. With `--hooks stop` there's no marker during the first turn.
  - Claude Code or Codex with its variable missing (an older version, `env -i`, a container exec) counts as an agent
    `kb` doesn't know, so a marker overrules its true `--agent`. `kb` can't tell that from Copilot CLI's model saying
    `--agent Codex`, the case the marker is there to beat; `claimed` shows it afterwards.
  - With both at work, a caller that is neither of them, such as a person or another tool, gets exit 2 and has no
    true name to give until one marker lapses. Taking its word would also take a model's name or a wrong tool, and the
    refusal is what makes a model name its tool.
  - A marker counts only where `kb note` works out the same workspace and project (§4.11), so a clone of the same repo
    in another workspace isn't signed by it. Outside git, each subfolder is a project of its
    own, and a nested repo or submodule is another project. Matching by folder prefix would be worse: a session
    started in `~` would sign notes in every folder under it outside git.
  - A Cursor CLI session with several roots (`--add-dir`) counts only for its first, where its reminder counts notes
    too.
- **`--project <folder>`**: the repo the note is about, when it isn't the current folder's. The note is written as
  if from that folder: its project, branch, commit and `cwd` are that folder's, and its refs are checked there, by
  `kb note` now and by ingest later. The markers are still read where the session runs, since they say who is at
  work there. It takes a folder that exists, not a project id, so a mistyped id can't file a note under a project
  nobody reads. A note filed under a folder outside git, given or not, gets advice on stderr to resolve it and write
  it again with `--project` if it's about a repo; only `--project .` files it there without that advice. A
  resolution takes no `--project`: `kb` finds the note by its id wherever either is filed, and the note counts as
  resolved in every project. In a real inbox, 4 of the first 43 notes were about a repo but written from a workspace
  above it, outside git, so none reached that repo's sessions (2026-11-12).
- **`--machine`**: the note holds on this machine in every project of every workspace that shares machine notes
  (§4.11), such as what the GitHub token may do or a tool
  that fails in the sandbox. Its project is `machine`, which no project id `kb` makes can be, since those all have a
  `/` (a repo whose origin is a relative path without one, such as `machine`, is named by its folder), so the format
  stays `fabric.note/1` and an older `kb` reads it as one more project. It has no branch or commit, and its cwd is
  `~`: the folder it was written in would name a project that may not be on the allow list. It takes no `--ref`, as a
  path means something else in each project where it's read, so the evidence goes in the text. `kb inbox` lists the
  machine's notes in every project with the project's own, and `kb inbox --project machine` lists them alone, even
  beside a folder called `machine`. The start hook counts them with the project's and says how many are the machine's:
  "2 status notes … for <project>, 1 of them for this machine". Ingest takes them only once `machine` is on the allow
  list (§4.5), and files them on `wiki/machine.md`, outside `wiki/projects`, where a folder outside git called
  `machine` would get the same page. In a real inbox, five of the first 43 notes were about the machine and sat in one
  project's notes, where the next project couldn't see them (2026-11-12). A resolution takes neither flag.
- **`--resolve <id>`** closes an earlier note, usually a `status` once the tests pass again. It writes a new note
  that points at the old one, so the inbox stays append-only; resolved notes drop out of `kb inbox` and
  `kb catchup`. A note already filed on the wiki can't be resolved: what's true now goes in a new note, which ingest
  weighs against the claim.
- **Repeats.** The same kind and text in the same project within 24 h writes nothing and prints the existing id, so a
  retried command doesn't duplicate a note.
- **Result.** The note's id and path, exit 0. Bad input exits 2 and says what to change (the kinds, the length
  limit, a missing `--agent`); an inbox it can't write exits 1 and names the folder (setup, below). Each note is a
  new file, created exclusively; `kb` never edits or deletes one.

```markdown
~/.local/share/agent-fabric/inbox/2026-10-31-n3f9a2c.md
---
schema: fabric.note/1
id: n3f9a2c
kind: status
agent: {name: Claude Code, from: env, session: 5b1e…, entrypoint: cli}
project: billing-api             # project id (§4.4) of the current folder
cwd: ~/code/billing-api
branch: feat/retry
commit: 9d8e7f6
time: 2026-10-31T17:05:12Z
refs: [pytest tests/integration, tests/integration/test_client.py]
resolves: null
---
The integration tests fail on `main` since the httpx 0.29 bump (connection pool API changed). Failures there are
not caused by your change.
```

**Reading notes.** `kb inbox` lists the unresolved notes not yet ingested, and marks `status` notes older than 14
days as possibly stale. `kb catchup` (§4.9) includes the project's open notes, its `status` notes among them, as
`kb inbox` lists them: ingest moves the rest out, so the open ones are the latest; `kb search --kind note` searches
the ones the wiki filed; `kb mcp` offers the same. Like all `kb` output they are labelled
untrusted: an agent wrote them and nobody has checked them yet.

**Into the wiki.** `kb ingest` (§4.7) takes the open `gotcha`, `fix`, `decision` and `idea` notes of allowed projects.
An idea is a suggestion nobody has decided on, so it never becomes a claim and the model never sees it: ingest files
its own text, escaped, under its project in `ideas.md` at the wiki's root, and the review list shows it last. An agent
always has a suggestion, so the stop question doesn't ask for ideas, the skill allows one per session, and the start
hook's count leaves them out. One left open for 30 days expires: `kb inbox` hides it and ingest retires it unfiled.
`status` notes stay out: they describe a moment, and end with `--resolve`. A resolved note skips the model too, and
moves to `inbox/done/<yyyy>/<mm>/` with its resolution, where search still finds it. All of the first five notes in a
real inbox (2026-11-02 to 04) were resolved within two days, and what lasted was already in this document or
AGENTS.md. A resolution that holds a lasting fact should be its own note, and the skill says so. A note ingest uses is
copied to `raw/notes/<project>/<yyyy>/<mm>/` in the wiki repo, after the redaction gate (§4.5), so pages can cite it.
After the merge, every note the run used or dropped moves to `inbox/done/<yyyy>/<mm>/`, so the inbox holds only notes
still to act on. Notes from projects not on the allow list stay local.

**Skill.** `src/agent_fabric/skills/kb-note/SKILL.md`, shipped in the package, copied into two user skills folders
that between them reach all four CLI agents: `~/.claude/skills/` (read by Claude Code and Cursor CLI) and
`~/.agents/skills/` (Codex and Copilot CLI). Copilot CLI stopped reading `~/.claude/` in 1.0.36 and reads personal
skills from `~/.copilot/skills/` and `~/.agents/skills/` (`copilot skill --help`, 1.0.105); Codex still reads
`$CODEX_HOME/skills/` but calls it deprecated in favour of `~/.agents/skills/` (source, 0.162.1). The first setup
put the second copy in `$CODEX_HOME/skills/` (`~/.codex/skills/` by default), where Copilot CLI never saw it
(corrected 2026-11-01); `kb doctor --fix` removes that copy, wherever `CODEX_HOME` puts it, once
`~/.agents/skills/` has one, so Codex doesn't load the skill twice. Only the name and
description sit in the agent's context; the body loads when the agent decides to use it. `CLAUDE_CONFIG_DIR` moves
Claude Code's folder, settings and skills with it; Cursor CLI is assumed to keep reading `~/.claude/skills/`, which
then gets a copy of its own. With `COPILOT_HOME` set, Copilot CLI reads `$COPILOT_HOME/skills/` instead of
`~/.agents/skills/`, and that folder gets a copy. `kb doctor` checks every copy against the package, for each agent
it finds installed, and `--fix` adds missing copies and updates outdated ones. A `~/.claude` folder alone doesn't
mean Claude Code is installed: a copy for Cursor CLI creates it.

That file is the one copy of the skill text.

**Hooks.** The skill waits for the agent to think of it. Two hooks remind it, at the start of a session and at the
end of a turn. Like the skill, they carry an instruction and a count, never a note's text (§7): the agent reads the
notes with `kb inbox`, under its "unchecked" header and between two markers. The markers carry an id that is new on
each run, and the header names the closing one, so a note can't end the list early and pass for `kb`'s own text. The
one text in a reminder that `kb` doesn't write is the project id, from the `origin` remote or a folder name, which can
carry an instruction as well as a note can. The reminder works without it, so it names the project only when the id
is plain (letters, digits and `._/~:@+-`, up to 200 characters), and otherwise says "this project". Wherever `kb`
shows a note's text (`kb inbox`, wiki pages, manifests), characters that act instead of showing are escaped: control
characters, and Unicode format and separator characters such as bidi overrides, which reorder text on screen.

```text
kb-go hook start --agent <claude-code|codex|copilot|cursor>   # session start: the reminder, in that agent's format
kb-go hook stop --agent <claude-code|codex|copilot|cursor>    # end of a turn: the question (Stop, below)
```

The entries `kb doctor --fix` writes run `kb-go` by name, the Go binary `scripts/install.sh` puts beside `kb` (§6):
`kb hook` takes ~95 ms in Python before it can hand over. So Go is required: `scripts/install.sh` builds kb-go first
and changes nothing where it can't, since a kb-go from before `hook` prints its usage and exits 2, which Claude
Code's Stop hook takes for a block. Writing `kb hook` entries where kb-go couldn't run hooks was tried first and
dropped (2026-11-30): three review rounds each found a new way for the probe, the fallback and the entries to
disagree. The `kb` row of `kb doctor` says where kb-go is missing or another comes first on PATH. `kb hook` hands
over to kb-go as kb's other Go commands do, and exits 0 where kb-go can't be run, for entries an earlier kb wrote.
The Python hook is gone: kb-go alone writes the markers. Entries an earlier `kb` wrote show as
outdated until `--fix` replaces them, after which Codex asks to approve them again.

- **Start** runs when a session starts, resumes, is cleared or is compacted (the last two drop the earlier reminder).
  It gives the number of open `status` notes for the project, says to run `kb inbox` before relying on the repo's
  state, then gives the number of other notes (gotchas, fixes, decisions) and says to read the ones about the work,
  and reminds the agent of `kb note`. Only a `status` note says the repo may not be as the agent assumes; the others
  wait for the wiki. With one count for all, 9 gotchas and decisions waiting for a first ingest told every session in
  a project to check the repo's state (2026-11-12). "Most sessions need no note" is in the wording because the first
  one drew a note that only described the repo, from a session asked what the project does (Copilot CLI, 2026-11-02).
  Cursor CLI's `--resume` ran no start hook in the one session that logged it (2026-11-03).
- **Stop** runs at the end of each turn, not at session end: when the session ends, the agent can no longer act. At
  the first end of a turn at least 10 minutes after the session started, it makes the agent continue with a question:
  did this session find something the next agent must know? If not, just stop. It asks again 8 hours after its last
  question, or an hour after it if a compaction has dropped what the session saw since. Only Claude Code's start hook
  says it follows a compaction (`source: compact`); the hour keeps a session that compacts every few minutes from
  paying a turn each time, and a compaction in the first 10 minutes doesn't cut them short. One Claude Code session
  ran 2½ days through four compactions and was asked once, on its first day, so the work of the later days went
  unasked (2026-11-06). The answer costs one turn, and Copilot CLI counts the question as a premium request: its count
  rose by 2 for one typed prompt plus the question (2026-11-02). Shorter sessions aren't asked, and the trial (§10)
  tunes the 10 minutes. Cursor CLI doesn't ask in a `-p` run: a chat 44 minutes old wasn't asked with `-p`, and was in
  an interactive session (2026-11-02). A `-p` turn and two interactive ones logged two stop hooks, which fits `-p`
  running none (2026-11-03).
- **Markers.** One per session in `~/.local/share/agent-fabric/hooks/` records when the session started, when it was
  last asked (`asked_at`; a marker from before it counts as asked at its next hook), whether it has compacted since, and
  its workspace and project, since one repo cloned into two workspaces has one project id (§4.11); a marker from before
  v0.7 counts for the default workspace. The file's own time says when a hook last ran, which tells `kb note` who is at
  work (above) and `kb doctor` whether the hooks run. Markers no hook has run for in 7 days are removed. Where a marker
  can't be written, the stop hook stays silent rather than ask every turn. Each end of a turn looks the workspace and
  project up again, so the marker follows a session that runs `git init` or moves (a few milliseconds; where git hangs,
  the turn waits up to the hook's 10 seconds). The end of a turn that asks doesn't, since a hanging git would stop the
  question ever being asked, so a note answering it can still meet the old project, or none with `--hooks stop`.
- **Never in the way.** Any error, such as unreadable input or a missing inbox, prints nothing and exits 0, and
  each hook entry has a 10-second timeout: a session never fails or waits because of `kb`.

| Agent | Hooks file | Start | End of turn | Output |
|---|---|---|---|---|
| Claude Code 2.1.316 | `~/.claude/settings.json` (`hooks`) | `SessionStart` | `Stop` | `hookSpecificOutput.additionalContext`; `decision: "block"` with `reason` |
| Codex 0.162.1 | `~/.codex/hooks.json` | `SessionStart` | `Stop` | the same as Claude Code |
| Copilot CLI 1.0.105 | `~/.copilot/hooks/kb.json` (kb's own file) | `sessionStart` | `agentStop` | `additionalContext`; `decision: "block"` with `reason` |
| Cursor CLI 2026.10.22 | `~/.cursor/hooks.json` | `sessionStart` | `stop` | `additional_context`; `followup_message` |

`CLAUDE_CONFIG_DIR`, `CODEX_HOME` and `COPILOT_HOME` move the first three files with their folders, as they move
the settings and skills: `$CLAUDE_CONFIG_DIR/settings.json`, `$CODEX_HOME/hooks.json`, `$COPILOT_HOME/hooks/kb.json`.

From each agent's hooks reference, and Codex's source at `rust-v0.162.1` (2026-11-01). All four have since run both
hooks live (2026-11-02); what's still unseen is in §11. Each sends the hook its input as JSON on stdin and runs user
hooks in every project. Claude Code and Codex run hooks outside their sandboxes (Claude Code's docs, Codex's source),
and Copilot CLI has none, so the hook can write its marker. Two agents need more:

- Cursor CLI also runs Claude Code's user hooks (its "third-party configs" setting, on by default), so in Cursor
  both entries fire. `kb hook --agent claude-code` stays silent when its input comes from Cursor, which adds
  `cursor_version`. Copilot CLI runs Claude Code's hooks only from a repo's `.claude/`, not the user's.
- Codex runs a new or changed user hook only after I approve it, once, in Codex (`/hooks`, or the prompt at
  startup). `kb doctor` reads that from `[hooks.state]` in `config.toml`, by the hook's place in `hooks.json`: a hash
  means approved. A hook with a hash and no `enabled` still runs (2026-11-02), so only `enabled = false` counts as
  off. An unapproved or turned-off hook is a `problem`, since the setup isn't done. The hash comes from an internal
  Codex function, so `kb` checks that one is there, not that it matches: after a change to kb's hook it can read as
  approved until Codex asks again.

**Setup.** `scripts/install.sh` installs `kb` from the clone with `uv tool install`, then starts `kb setup` (§4.11),
which asks the choices and applies them through `kb doctor --fix`. The install is not editable, so agents keep the
installed `kb` while the clone switches branches; rerunning the script after a pull updates `kb` and the skill copies.
Both run in the user's own terminal, because an agent's sandbox can't write the agents' settings. `kb doctor` is the
one place that knows what setup means, and `kb setup` shows its checks. The hooks are one choice for the machine:
`kb setup` offers start, stop, both (the default) or none, and passes it to `kb doctor --fix --hooks`, which records
it as `hooks` under `[notes]` in `~/.config/agent-fabric/config.toml`, installs those hooks and removes kb's entries
for the others. Later `kb doctor` runs keep to the recorded choice; with none recorded, both. `install.sh --hooks`
stays for a setup without a terminal UI, and skips `kb setup`.

**What `kb doctor` prints.** An agent reads the report as often as I do: it runs `kb doctor` when a note fails (the
checks only read, so they work in its sandbox), or reads what `kb setup` printed. So the report follows AXI's
principles for agent-facing CLIs ([axi.md](https://axi.md/)): one TOON document (spec 4.4) with the counts first,
one row per check, an explicit "nothing to do", and next steps that say who takes them. Setup steps are always the
user's, because an agent's sandbox can't change the agents' settings; the closing `help` line asks the agent to
explain them in plain words. TOON quotes a value with a comma, a colon or a quote in it.

```text
summary: "3 of 9 checks need fixing: 2 by kb doctor --fix, 1 by hand"
checks[9]{status,check,path,detail}:
  ok,kb,~/.local/bin/kb,on PATH
  ok,inbox,~/.local/share/agent-fabric/inbox,writable
  ok,skill,~/.claude/skills/kb-note/SKILL.md,for Claude Code and Cursor CLI
  missing,skill,~/.agents/skills/kb-note/SKILL.md,for Codex and Copilot CLI
  ok,sandbox,~/.claude/settings.json,Claude Code can write the inbox and tasks
  problem,sandbox,~/.codex/config.toml,kb can't add the inbox to sandbox_workspace_write.writable_roots without changing other lines
  ok,hooks,~/.claude/settings.json,"start and stop; last ran 2026-11-02 17:04"
  missing,hooks,~/.codex/hooks.json,start and stop
  ok,hooks,~/.cursor/hooks.json,start and stop; hasn't run yet
next[2]{by,step}:
  user,"In your own terminal, not in an agent's session, run kb doctor --fix (or kb setup)"
  user,Add /home/me/.local/share/agent-fabric/inbox to sandbox_workspace_write.writable_roots in ~/.codex/config.toml
help: "These steps are for the user: an agent's sandbox can't change the agents' settings. Agents: explain them to the user in plain words."
```

- **Statuses:** `ok`, `fixed`, `missing` and `outdated` (both of which `--fix` fixes), and `problem` (by hand). Exit
  0 when every row is `ok` or `fixed`, 1 otherwise.
- **`kb` row:** whether the first `kb` on `PATH` is the one `install.sh` installed, since agents run whichever comes
  first. It replaces `install.sh`'s own warning.
- **Hooks rows** say whether the hooks run, not only whether they're in the file: Codex's approval, and when a hook
  last ran, by the markers. A right file with no run behind it drew a note doubting a hook that worked (2026-11-02).
- **`sync` row:** whether Copilot CLI's session sync is off (§7), where Copilot CLI is installed. `--fix` doesn't
  change it: what leaves the machine is my choice, not part of setting up notes.
- **`kb setup`** ends with this report, and `install.sh --hooks`, which skips `kb setup`, keeps uv quiet so that what
  it prints is this report too.
- **Workspaces:** the rows that belong to a workspace (inbox, tasks, sandbox, ingest) come once per workspace, with its root
  in the path (§4.11).

**Setup per agent.** Claude Code's and Codex's sandboxes allow writes only in the project and temp folders, so every
workspace's inbox folder goes on each one's write list (Claude Code: `sandbox.filesystem.allowWrite` in
`~/.claude/settings.json`; Codex: `sandbox_workspace_write.writable_roots` in `~/.codex/config.toml`). A sandbox can
only grant writes to a folder that exists, so `kb doctor --fix` creates the inbox first. It changes nothing else in
these files, and one it can't edit safely it reports with the path to add by hand. Cursor CLI's sandbox needs the
same where it runs (it doesn't start on the devbox); Copilot CLI has no OS sandbox. So that `kb note` doesn't ask for
approval every time, it also goes on each agent's command allow list, except in Claude Code with
`sandbox.autoAllowBashIfSandboxed`, which runs sandboxed commands without asking; `kb doctor` doesn't check the allow
lists yet.

The hooks go into the four hooks files in the table above. `kb doctor` knows its own entries by their command and
changes no other, so the user's hooks survive every run. Copilot CLI's `kb.json` holds only kb's hooks.

### 4.11 Workspaces and `kb setup`

One inbox and one wiki per machine mixes work that must stay apart: a client's repos and my own, or two clients, whose
notes would meet in one inbox, one ingest run and one wiki. That came up as a complaint when adding another set of
repos (2026-11-13). So a machine holds workspaces, each a folder whose projects share one memory, the way a root
repo holds its subprojects:

```
~/work/acme/                 a workspace root
  .fabric/
    inbox/                   notes from every project below; its wiki (§4.6) and ingest worktree (§4.7) are in
                             kb's data, ~/.local/share/agent-fabric/workspaces/acme-<hash>/
    tasks/                   task cards of every project below (§4.12)
  billing-api/               a project, its own git repo
  infra/
~/code/agent-fabric/         under no root: the default workspace
```

```toml
# ~/.config/agent-fabric/config.toml: every workspace's settings, the default's in [publish] and [ingest] as before
[[workspace]]
root = "~/work/acme"
allow = ["github.com/acme/billing-api", "machine"]   # project ids, as [publish] allow (§4.5)
headless = []                                        # as [publish] headless (§4.5)
backend = "local"                                    # as [ingest] backend (§4.7)
share_machine_notes = false                          # keep this workspace's machine notes in, and others' out
```

- **Registering a root.** I add a folder as a root in `kb setup`'s first step (below), which writes its `[[workspace]]`
  entry in `~/.config/agent-fabric/config.toml` and creates its `.fabric/`; removing it there drops the entry and
  leaves the folder's data alone. The entry can also be written by hand, and `kb doctor --fix` then creates `.fabric/`
  and the rest of the setup, as it does for the default inbox. A `.fabric/` folder with no entry means nothing, so a
  cloned repo that ships one can't move where its notes go.
- **Which workspace.** A folder belongs to the registered root that contains it, and to the default workspace under
  none. Only when roots nest, such as `~/work` and `~/work/acme`, does a folder sit under two, and then the inner one
  (`~/work/acme`) wins. A git checkout is placed by its main checkout (`git rev-parse --git-common-dir`),
  since some agents put worktrees outside the project (Codex's `~/.codex/worktrees/…`).
- **Settings stay out of the root.** The allow list and the backend decide what leaves the machine, so they live in
  `~/.config`, which no agent's sandbox can write, as the default workspace's do. Kept in `.fabric/`, an agent working
  in the root could allow every project or switch a client's backend from `local` to a hosted one.
- **The default workspace** is the one that existed before v0.7: `~/.local/share/agent-fabric/inbox/`, `~/wiki` and
  the settings in `~/.config/agent-fabric/config.toml`. A machine that registers no root works as it did.
- **What's per workspace:** the inbox, the wiki, the ingest worktree and lock, the allow list (§4.5) and the backend
  (§4.7), and the digests: its wiki's, its local ones and its quarantine (§4.5), by the session's folder. Later
  `state.db` and `index.db` follow the same split.
- **What stays per machine:** `kb` itself, the config, the skill, the hooks and their choice, and the markers. Each
  hook works out its workspace from the session's folder, so one hook entry per agent serves them all. Project ids
  don't change (§4.4): the same repo cloned into two workspaces is two separate memories, which is the point.
- **Machine notes.** `kb note --machine` (§4.10) writes the note into every sharing workspace's inbox (below), with
  the same id, because a fact about the machine holds wherever an agent works. Each copy is created on its own: one
  inbox that can't be written doesn't stop the others, the note's exit is 1 and names the inboxes it missed, and a
  retry within the repeat check's 24 hours (§4.10) writes only the missing copies, since that check counts an inbox
  that has the note and fills one that hasn't. A retry after that writes a new note. A workspace registered later
  doesn't get the earlier ones. Each workspace's ingest files its copy, so each wiki has its own `wiki/machine.md`,
  once `machine` is on that workspace's allow list. The skill says a machine note names no project, client or repo:
  those belong in a project's note.
- **Opting out of shared machine notes.** A workspace with `share_machine_notes = false` (in its `[[workspace]]`
  entry; the default workspace's goes under `[publish]`) is left out both ways: its own `--machine` notes stay in its
  inbox, and the other workspaces' don't reach it. A machine note's text can still carry what the skill forbids, so
  a client's workspace opts out to keep its notes from ever reaching another. Sharing is on by default, since most
  workspaces want what an agent learned about the machine elsewhere. Turning it off later moves nothing: copies
  already in other inboxes stay there until they're resolved or ingested.
- **Resolving a machine note** writes the resolution into every inbox that shares machine notes and still holds the
  note open. A copy that ingest has filed is left as it is, as for any filed note (§4.10), and the output names the
  workspaces where it was filed, so I can check their claim at review. An opted-out workspace's inbox holds no other
  workspace's machine notes, so it can't resolve them.
- **Nothing crosses a workspace but a shared machine note.** `kb note` writes only into the current folder's
  workspace. `--project <folder>` (§4.10) takes a folder in the same workspace, and one in another exits 2 and says to
  write the note from a session there: filed here, it would sit under a project this workspace's sessions never see,
  and filed there, a session here would write into another workspace's memory. `kb note --resolve <id>` finds the
  note in the current workspace's inbox, whatever its project, and in no other. `kb inbox`, the start hook's count
  and `kb ingest --project P` stay within one workspace too, so the same repo cloned into two is never confused.
- **The root isn't a git repo, nor inside one.** Its projects are repos of their own, and a repo above them would list
  each as an untracked embedded repo, and could commit `.fabric/inbox/`'s raw notes past §4.5's gate. `kb setup`
  refuses a root that is in a git work tree. The wiki is the repo, kept in kb's data, out of the root (below).
- **Sandboxes.** An agent writes notes only through `kb note`, into its workspace's inbox, so every inbox goes on
  Claude Code's and Codex's write lists (§4.10). A session started in a root rather than in a project can also write
  `.fabric/` directly, as an unsandboxed agent can write the default inbox and `~/wiki`: the inbox is append-only by
  `kb`'s rule, not the filesystem's. The skill says to start agents in a project, not in a root. The agents' write
  lists are per agent, not per project, so a sandboxed agent anywhere can write a file into any workspace's inbox:
  workspaces keep honest agents' notes apart, and the sandbox doesn't keep a misbehaving one out. A note is untrusted
  wherever it lands (§7), and ingest's evidence step reads refs only from the note's own project (§4.7).
- **The wiki is out of the root** (decided 2026-11-28). A root's wiki, its ingest worktree and ingest's lock are in
  `~/.local/share/agent-fabric/workspaces/<name>-<hash>/`, beside its local digests, quarantine and `index.db`. In
  `.fabric/`, an agent started at the root could plant a hook, a `core.fsmonitor`, a filter driver or a signing program
  in the wiki's `.git`, which ingest and the digest writer would run outside any sandbox, commit straight on `main`
  past review, or swap a folder for a link between a check and a write. Running the wiki's git with hooks and
  fsmonitor off would have closed two of those ways in and left the rest, and turned off my own hooks, such as
  a gitleaks pre-commit, on the wiki's commits. A root's wiki kept in `.fabric/wiki` before is mine to move by hand,
  deleting the `ingest-wt/` and `ingest.lock` beside it, which kb makes again, and pruning the moved repo's record of
  that worktree: kb can't tell it from one an agent at the root made there, so it never reads or
  copies it, and while anything is at `.fabric/wiki`, or `.fabric/` can't be searched, ingest and the digest writer
  refuse the workspace rather than start a new wiki beside it. A root's wiki in kb's data that is a link is refused
  too, by them and by `kb doctor`, since it would lead kb's git back to where an agent can write. kb has one install,
  mine, so it carries no migration: an automatic copy failed three review rounds, and `kb doctor`'s steps for a manual
  move three more (2026-11-28), each round finding a link or an unreadable folder that made a step wrong. The cost of
  the move: a root's data folder is named by a hash of its path, so a root moved or renamed gets a new, empty wiki, as
  it gets new local digests and a new index, and I move the old folder across by hand.
- **Moving a project** into or out of a root moves where its new notes go. Its open notes stay in the old inbox, where
  they're resolved from a folder in the old workspace (for the default workspace, any folder under no root, such as
  `~`), and a lasting one is written again from the new place.
- **Nested roots** are allowed: the inner root owns its projects, and the outer one sees none of them.

**`kb setup`.** Setup is a set of choices, and `install.sh --hooks` covered only one of them: the allow list took a
hand edit of the config. `kb setup` asks them in my own terminal, as vertical lists picked with the arrow keys and
space, and applies them:

1. **Workspaces.** The registered roots, to keep or remove, and a folder to add as a new root, which gets `.fabric/`.
2. **For each workspace, its allow list:** the git projects the workspace owns below its root, leaving out those under
   a nested root (the default workspace: those with notes in its inbox), any project folder I name, and `machine`.
3. **For each workspace, its backend:** the backends installed on the machine (§4.7), `codex` first, and the one
   recorded. Where the one recorded is the only one installed, setup names it without a question, and where none is
   installed, it names the one recorded as missing. Then whether it shares machine notes with the other workspaces (on
   by default).
4. **Hooks:** start and stop, start, stop, or none (§4.10).
5. **Apply:** write the config, run `kb doctor --fix`, and show the report with the steps left for me.

Steps 2 and 3 repeat for each workspace in turn, so where there's more than the default, each workspace's questions
start under a heading that names it, and step 4 under one for the whole machine. Every list opens on what's recorded, so
a rerun after a pull that only presses Enter changes nothing; with nothing recorded, it opens on the defaults: no
project allowed, `codex`, both hooks. It writes nothing until the last step, and quitting earlier leaves everything as
it was. It edits the config as `config.py` does now: it changes or adds only its own lines, and writes only what reads
back as intended. `kb doctor --fix` stays as it is, non-interactive, for scripts and reruns; `kb setup` is the way in
for a person, and refuses to run without a terminal. The lists use `questionary` (MIT, over `prompt_toolkit`), a small
and widely used library for exactly these prompts; a full-screen TUI framework would be more than five questions need.
It is `kb`'s first runtime dependency, so it passes the vet gate like any other (§4.1), and the rest of `kb` imports
nothing from it, so hooks and notes don't load it.

### 4.12 Task cards: `kb task`

Work that outlasts a session has no place in kb. A note is a fact for the next agent, and it can't change once it's
filed. A loop is something the rules found, which a person can only dismiss (§4.8). The `kb-note` skill sends a task's
progress to "the repo's task list", which most repos don't have, so that progress piles up as `status` notes
(§11). A task card is the unit of work that people and agents share: a markdown file with a status line that puts it
in a lane of a kanban board, with comments appended and attachments beside it.

**Cards aren't notes.** A card changes as it moves and gathers comments, while the inbox is append-only and a filed
claim never changes (§4.10). So cards get their own folder and their own schema, `fabric.task/1`, and nothing about
the inbox, ingest or the wiki changes.

**Where they live** (decided 2026-12-03): per workspace, beside its inbox, in `tasks/` (§4.11). A card is not kept in
the repo it's about. The repo already has its history in git, a card is written by agents and so is untrusted, and the
workspace is already what keeps one client's work apart from another's (§7). A card names its project the way a note
does: the project id, or `machine`. Unlike a `--machine` note, a card about the machine isn't copied into every
workspace, since copies of something that changes would drift apart. It lives in the workspace it was added in.

```
tasks/
  t3f9a01/             a folder per card, named by its id: "t" and 6 hex digits, like a note's "n"
    card.md
    screenshot.png     its attachments: plain files directly in the folder but card.md, no folders and no dotfiles
```

```markdown
---
schema: "fabric.task/1"
id: "t3f9a01"
title: "Flaky test in the parser suite"
project: "github.com/example/demo"
assignee: "Codex"
agent: {"name": "Claude Code", "from": "env"}
created: "2026-12-02T08:00:00Z"
refs: ["tests/test_parse.py"]
loop: null
status: "doing"
---
What the task is, in markdown.

## Comments

### 2026-12-02T09:14:00Z · Codex
Reproduced with --count 50.
```

- **Format.** The front matter is the same `key: <JSON>` lines as a note's, so it is read without a YAML library. A
  card read back is checked field by field, as a note is. Its folder's name must be its id. A card that fails the
  check, in a folder whose name is an id, isn't dropped: it shows in the `unsorted` lane and in `kb task list` by
  that id alone, marked unreadable, so a hand edit that breaks the JSON doesn't hide it. A filtered list includes
  it too, and so does a card refused as below, with its reason. It's mended by hand: no writer, `kb note --task`
  included, moves it, comments on it or attaches to it, and the board offers none of those for it. Other folders in
  `tasks/` aren't kb's and are passed over. `kb task add` writes the `## Comments` heading when it creates the
  card, and the first line that is exactly that heading ends the description. A heading in the description or a
  comment is escaped when kb writes it, so neither can start a section or a comment of its own.
- **Workspaces.** An id names a card within its workspace. `kb task` and the MCP tools act on the current folder's
  workspace, as `kb note` and `kb inbox` do, so an agent in one workspace never reads or writes another's cards
  (§4.11). The board, which shows every workspace, names a card by its workspace and its id.
- **Lanes.** `status` names the card's lane: `backlog`, `todo`, `doing`, `review` or `done`. A status that names no
  lane puts the card in an `unsorted` lane, so a typo never hides it. Within a lane, cards are in order of `created`.
  There is no sort file, since that would be one more thing that changes. A manual order can come later as a `rank`
  line, if people want one.
- **Writes.** Moving a card rewrites its `status` line and nothing else. A comment adds `### <UTC time, as created's>
  · <author>` and its text at the end. Both write a new file and rename it over the old one, so a reader sees the old
  card or the new one, never half a comment, and both take the card's lock, so a move can't drop a comment written
  at the same moment. The new file and the lock are dotfiles, so neither counts as an attachment (below). `kb`
  writes nothing else in a card. A person may edit one by hand, and kb reads whatever is there, but a hand edit takes
  no lock: a move or comment at the same moment can lose the edit, or the edit can lose it. That's accepted, since a
  card is edited by hand rarely and the loss is visible. A move is one line in a diff, but for a hand edit saved
  with CRLF line endings, which the first write after it turns to kb's LF throughout. The writer lives in kb-go, so
  the panel and the CLI share one: `kb task`, and `kb note --task` below, hand their writes to it as the commands in
  §6 do.
- **Commands.** `kb task add --title T [--project F | --machine] [--ref R]… [--assignee A] [--agent A] [-]` (the
  description comes on stdin) creates a folder exclusively, drawing a new id on a clash, as a note does, and signs
  the card in an `agent` field the way a note is signed, with the same rules and limits (§4.10). A card without
  `agent`, as one written by hand, still passes the check. `kb task move <id> <status>` takes only a lane's name.
  `kb task comment <id> [--agent A] ["text" | -]` is signed as a note is (§4.10). `kb task attach <id> <file>`
  copies a file in by its own name, which must pass the attachment check (below), under the card's lock, created
  exclusively, so it never replaces the card or an earlier attachment. A name already taken gets the next free one
  (`screenshot-2.png`), which kb prints. `kb task list [--status S] [--project P | --all-projects]` lists the
  current project's cards by default, as `kb inbox` does, and it and `kb task show <id>` print under the untrusted
  header, between markers drawn new for each answer. The MCP server gets `list_tasks`, with the same filters and
  default, and `get_task`, both read-only (§4.9). There is no delete: a card stays in `done` until archiving is
  decided (§11).
- **Loop to card** (decided 2026-12-03): `kb task add --from-loop <id>` makes a card from an open loop. Its title is
  taken from the loop's rule and subject, its project from the loop, and it records `loop: <id>` and a `loop:<id>`
  ref, signed as any `kb task add` is. It takes any loop of the current folder's workspace, so the card and the loop
  share a workspace. It reads `state.db` without writing to it, and the loop is left as it is. The loop and the card
  each keep their own state, and the panel marks a loop that has a card. Whether finishing the card should dismiss
  its loop is still open (§11).
- **Status notes become comments** (decided 2026-12-03): `kb note --kind status --task <id> "text"` appends a comment
  to the card instead of writing to the inbox, with a note's signature, length limit and escaping. It takes the
  current folder's workspace's card, and refuses `--machine`. The skill sends a
  task's progress there, and everything else stays a note. Status notes already in the inbox stay there and are
  resolved as before. Nothing is migrated.
- **The board.** The panel gets a `/tasks` page, a lane per status, with a card's page showing its description,
  comments and attachments (§4.8). The panel is one per machine, so the board shows every workspace's cards, as the
  panel lists every workspace's loops, with each card's workspace on it and a choice of one workspace at a time. It
  answers only to the panel's host names, as the loops do. A move or comment must come from the panel's own page, by
  its Origin, and goes through the same writer as `kb task`. The page has no login, so a comment from it is signed
  `panel`, whoever typed it, and `kb` refuses `panel` as an agent's name. The board shows card text as plain text,
  as the panel shows drafts (§4.8), so nothing in it renders as a heading or a link. It reads the cards again each
  time it's loaded, and doesn't watch `tasks/`, as the panel watches `state.db`. A move from the page carries a hash
  of the card the page showed, and is refused if the card has changed since, so a page left open can't undo a newer
  move or skip a newer comment. The board comes with the panel's unit, which runs once a workspace allows a project (§5). A machine that only
  keeps notes and cards has no board, and uses `kb task list`. That's accepted for now.
- **Every file is the agent's** (decided 2026-12-04). An agent can write `tasks/`, while the board, the MCP server,
  the backup and the user's own `kb` run outside its sandbox. So kb treats every file under `tasks/` as an agent
  controls it, as the rules treat a checkout's files (§7). It follows no symbolic link along a path, and refuses a
  `card.md` or attachment with more than one hard link, as either could lead to a file the agent couldn't read
  itself. It opens only regular files, without blocking, and its own lock and new files can't be used to hang or
  redirect a write. A file it refuses is never read, written, served or backed up: a refused card shows by its id
  with its reason, as an unreadable one does (Format), and the backup says what it left out. The exact checks belong
  to the implementation, where each case the reviews of this section named is a test: a symbolic or hard link, an
  inode whose original name was replaced, a dedup tool's links, a FIFO or a held lock, a swap between check and
  open, and a temp file a crash left behind.
- **Attachments.** An attachment is a plain file directly in its card's folder, with a name that passes the check:
  a plain name, no dotfile, not `card.md`. `kb task attach` refuses a file whose name fails it, with exit 2. The
  board serves only an attachment that passes it and the rule above, always with `X-Content-Type-Options: nosniff`.
  It shows one inline only as PNG, JPEG, GIF or WebP, and only when its first bytes match that type. Anything else,
  SVG included, is sent with `Content-Disposition: attachment`, never rendered as a page. A prototype board over
  synthetic cards checked the format and these rules in a real browser (2026-12-03).
- **What the signatures don't stop.** `tasks/` is on the agents' write lists as the inbox is, so an agent can write a
  card's file itself, past `kb`: forge a comment heading with any name, `panel` included, leave a link, or write
  another workspace's card, as the sandboxes don't enforce the split (§4.11). As with notes (§7), the signatures and
  escaping keep honest writers apart. They don't stop an agent that misbehaves, and the board's checks on links and
  attachments are what protect the reader.
- **Setup.** `kb doctor` gets a row for each workspace's `tasks/`, as for its inbox, `missing` until it exists.
  `--fix` creates it and adds it to the agents' write lists in the same step as the inbox (§4.10), since a sandbox
  only grants writes to a folder that exists. `kb paths` names it. Open questions are in §11.
- **Built** (2026-12-04): `kb task` and the store in kb-go (`internal/tasks`), with the choices the text above left
  open. A new card starts in `backlog`. A comment is held to a note's 500 characters. `kb task list` prints a line
  per card, its id, lane, title and project, and a card kb can't read or refuses whatever the filters. `kb task add`
  makes `tasks/` where `kb doctor --fix` hasn't, which works only outside a sandbox; neither `tasks/` nor the
  `.fabric/` above it may be a link. `kb doctor` holds to the same rule for the sandboxes: such a tasks folder gets
  a problem row and stays off the write lists. Entries already on a list aren't audited for links, and an inbox is
  as before: `kb note` follows a link (§11). `--fix` extends the `writable_roots` line an earlier kb wrote with the inbox
  alone, and leaves a list with the user's own roots to them. A heading is escaped inside a code fence too, where
  it shows its backslash: kb splits a card by lines, not markdown, so an unclosed fence can't hide a heading from
  it. Each open under `tasks/` is
  relative to the folder already opened, with `O_NOFOLLOW` and without blocking, and the checks are made on the
  file opened. A hard link whose other name was removed has one link again, so kb can't tell it from the card's own
  file and takes it as one: only the agent's path reaches it now. Each case the reviews named is a test in
  `go/internal/tasks`.
- **Built** (2026-12-04): `kb task add --from-loop <id>`, the id as `kb loops` prints it (`L3`) or bare. kb-go asks
  the Python `kb loopcard <id>` for the loop, as it runs `kb loops` (§4.9), so `state.db` keeps one reader until
  fabricd's port (§6): it prints the current folder's workspace's loop as JSON, read-only, and exits 2 on another
  workspace's or none. Its text is raw, for the card, which is read under an untrusted header, so like `kb sign` it
  is kb-go's, with no help, and no `kb loop` choice. A closed or dismissed loop is refused too. The title is
  `<rule>: <subject>`, the description, `--ref`, `--assignee` and `--agent` are as for any card, and `--title`,
  `--project` and `--machine` are refused beside it. A ref the card already holds, such as the loop's own, isn't
  written again, on any card. A loop may have more than one card: nothing marks it yet, which the panel's mark will.
- **Built** (2026-12-04): `kb note --kind status --task <id> ["text" | -]`. The Python `kb note` refuses only what
  is a note's and not a comment's: another kind, `--resolve`, `--ref` (a comment has no refs, so the evidence goes
  in the text), and `--machine` or `--project` (the card is the current folder's workspace's, found by its id).
  Then it runs kb-go's `kb task comment [--agent=A] -- <id> -` with the text on stdin and passes its answer on as it
  is, so cards keep one writer, which checks the id, the length and UTF-8 and signs through `kb sign`, as for any
  comment; its refusals name `kb task comment` and show its usage. Only stdin that doesn't decode is `kb note`'s
  to refuse, as for any note, and an `--agent` a comment's heading can't take (a `·`) is kb-go's, with exit 1. A
  process, not an exec, so `kb note` stays testable in-process. The comment's time is kb-go's clock. The
  skill sends a task's progress to its card when the work has one, else to the repo's task list as before; it
  doesn't tell agents to make cards.
- **Built** (2026-12-05): the board, the third of nine designs drawn for an iPad in Safari: an iPadOS split view,
  with the workspaces and lanes in a sidebar, a lane's cards in a list, and the card beside them, or in portrait
  the sidebar and list, then a card full width with a back button. Tap only, with links and forms and no script: a
  move is a Status menu of the five lanes, a comment a bar at the card's foot. It opens on Doing, or a card's own
  lane. It reads the workspaces from kb's config on each load, through kb-go's twin of the Python
  `every_workspace` and `Workspace.tasks`, and a config it can't read is an error there, not an empty board. A page
  names its workspace by its root, which is matched against the config, never taken as a path. A move carries the
  version of the card's text the page read, compared under the card's lock, and one refused for it goes back to the
  card as it is now, saying so. A comment from the page is held to `kb task comment`'s checks, which the store now
  makes for both, and a line break counts once however the browser sent it. The page's policy lets it load its own
  images, and no other site's page may load an attachment. The board can be framed, as the sessions page can, so
  that it opens in VS Code's Simple Browser and Cursor's browser tab: a page that frames it could have a tap move a
  card or add a comment, a risk taken for them (§7). The sessions page gains a link to the board and, on each loop, a link to each card made from it, read in
  the loop's own workspace; nothing else on it changes. `[panel] listen` takes a list for a tablet (§4.8).
- **Built** (2026-12-07): a lane's list is grouped by project, to tell the projects apart at a glance: a heading per
  project with its count, the projects in the order of their last parts and each one's cards by `created`, and the
  cards kb can't read last under a heading of their own. A heading shows the project's last part, or all of it where
  two of the workspace's projects would read the same, case aside; it keeps its place either way. A key counts only
  after a label, as a title may start `UTF-8: `; after a label the shape alone decides, so `[fix] UTF-8: x` shows
  `UTF-8` as its key. A card's row shows its label as a tile, as iPadOS Settings draws an icon, then its title, and
  under it the label, the key and the assignee. Labels are still a title's prefix, not a field: the list splits
  `[label] KEY: title` for show only, and the card, its page, `kb task` and the MCP tools keep the title whole. The
  label is the agent's text, so its tile and colour come from the list's own seven (`fix`, `visibility`, `feature`,
  `spike`, `deps`, `hygiene`, `docs`), any other label gets a plain one, and the word shows escaped.
- **Lane changes to a webhook** (decided 2026-12-09). First Mate, which watches the board for me, learned of a move
  only from its sweep every three hours. A card added, or moved to another lane by `kb task move` or the board, now
  posts a small event to a webhook, so it can be woken at once, as Claude Code's own hooks already wake it. It's off
  unless kb's config sets both `[notify] url` and `secret_file`, and there is no default address. The event has no
  free text: `{"event": "task.lane", "workspace", "card", "project", "from", "to", "actor", "time"}`, with `from`
  null for a new card, a lane's name never a status's own text (`unsorted` for one that names none), the workspace
  as `default` or its root from kb's config (empty where none names the card's folder), the project the card's own where it reads as an id, and the actor the
  move's signature (§4.10), the card's for a new one, or `panel`. No title, description or comment is sent, as an
  agent wrote them. A post is signed as First Mate's hook signs its own, `X-Firstmate-Signature: t=<unix
  time>,v1=<HMAC-SHA256 of "<t>.<body>">`, with the secret read at each send from `secret_file`, outside the repo,
  which must be a file only its owner can read (mode 600). The secret never leaves the machine, so it can't reach a
  card, the event, a log, a digest or the wiki. The address is `https://`, or plain `http://` to `127.0.0.1` alone,
  which never leaves the machine either and is how the tests post to a fake receiver. There is no switch for tests.
  A redirect isn't followed, and a post gives up after 3 s. Nothing about a post fails or holds up the write: the
  command starts `kb-go notify`, a process in a session of its own, and ends, and the board posts from a goroutine
  after its answer. A burst of moves is coalesced: each post waits 3 s, reads the card again, and is sent only if the
  card is still in the lane it names, so a burst through several lanes posts its last move alone. A burst that comes
  back to a lane it passed posts each move into the lane it ended in, as nothing is stored about what was sent; a
  move within its own lane posts nothing. `kb-go notify` takes its event from its command line, which any process
  can give it, so it keeps an event to a writer's shapes: a card id, a new card in `backlog` or a move into another
  lane from a lane's name, a UTC time, and any actor but `panel`, which only the board's own move names. It checks
  no more than that (decided 2026-12-09, after three review rounds each found a new edge in a stricter child): a
  process that can run it can read the secret file too, so, as for notes and cards, the signature keeps honest
  writers apart and doesn't stop one that misbehaves. A look-alike of `panel` passes, and an event about a folder
  no workspace names is posted with no workspace. A failed post, or a `[notify]` set wrong, is one line in
  `notify.log` in kb's data folder, which names neither the secret nor the address's path or query, though a
  network error can name its host. Nothing is retried. An empty secret file, or one that isn't a regular file, is
  a failure. A hand edit
  of a card's status posts nothing, since no writer sees it. From an agent's sandbox, a post goes only where its
  network allow list lets it, and a sandbox that ends its command's processes ends the post with them. That's
  documented, not worked around: the sandboxes stay as they are.
- **Built** (2026-12-05): `list_tasks(project?, status?, all_projects?)` and `get_task(id)` in `kb mcp`, read-only.
  Each answers what its twin prints, `kb task list` or `kb task show`, through the same code in kb-go, so the
  filters, the default, a card kb can't read or refuses, and the header and markers are the CLI's. Neither makes
  `tasks/` or takes a card's lock. A filter neither takes is an error, in words that name neither the CLI's options
  nor the tool's arguments. `get_task` and `kb task show` now give a card's file as `kb inbox` shows a note's text
  (§7): line by line, with each character that acts instead of showing, such as an escape, a bidi override or an
  invisible tag, written as an escape, since an agent can write the file past kb, and a byte that isn't UTF-8 as its
  own escape. A list line was already shown so, though a field's byte that isn't UTF-8 is read by JSON as U+FFFD
  first. And a project of `machine` is the machine's cards, as for `kb inbox`, though the current folder holds a
  folder of that name.

## 5. Processes, ports, locations

| Unit (systemd --user, unless the row says otherwise) | Command | Bind |
|---|---|---|
| `agentsview.service` (sandboxed; user or system unit, §4.1) — `kb doctor --fix` sets it up with fabricd's: two transient user units probe whether they hold, on the machine alone: with the sandbox settings, a home file it can't write and loopback it can reach; with `IPAddressDeny=any` alone, loopback it can't, which shows the filter is applied. Only those answers, and systemd's 226/NAMESPACE, mean a system unit; any other failure can't tell. Where they hold, kb writes and starts a user unit; where not, it stages the system unit with `User=` in its data folder, beside a script that installs it (kb doctor's step copies the script out of the home as root, checks it against the sha256 of the one kb wrote, shows it and runs the copy with `sudo sh` on a y or Y, all one command that stops at any failure with a nonzero status and then removes the copy (an interrupt leaves it in /tmp), so what the administrator reads is what runs; the script enables and starts a first install, restarts one already there only while it's enabled, and refuses a masked unit, one kb didn't write, or a staged unit that differs from the one it was written with), then only reads it. Either unit sets `MemoryHigh=2G`, which a user unit gets only with the memory controller delegated (§4.1, Cost). The probe on the devbox (2026-11-23): the home stays writable, so a system unit. | `agentsview serve --no-browser --no-update-check --port <port> --replace` | `127.0.0.1:<port>` (8080 by default) |
| `fabricd.service` | tracker, observer, digester. `kb doctor --fix` writes and starts it once a workspace allows a project, as it does ingest's timers: the allow list is the say-so to publish, and a machine that only takes notes runs no daemon (2026-11-22). It runs the installed `fabricd` with a `PATH` of gitleaks' and git's folders, and keeps a unit the user disabled or masked off; `install.sh` restarts a running one of kb's on the new code. `KillMode=mixed`: a stop sends SIGTERM to fabricd alone, which waits for the step under way, so a wiki commit or gitleaks scan it runs isn't killed with it, and `TimeoutStopSec=300` outlasts both, where systemd's 90 s wouldn't outlast a commit's 120 (Bugbot, 2026-11-23) (code review, 2026-11-22). `Restart=on-failure`, except after a config it can't read (exit 2) or another fabricd on its data folder (exit 3), so neither restarts every 30 s; a bad config waits for a fix: `kb doctor` checks fabricd's settings itself and `--fix` starts it once they read. A `fabricd.service` kb didn't write is the user's, left as it is | — |
| `fabric-panel.service` | `kb-go panel`, the live panel (§4.8). `kb doctor --fix` writes and starts it with fabricd's, on the same condition and with the same handling of a unit the user turned off or wrote. `Restart=on-failure`, except after a config it can't use (exit 2), so an address not there yet at boot, as Tailscale's, is tried again (2026-12-01) | `[panel] listen`, 127.0.0.1:8090 by default, or a list of addresses (2026-12-05) |
| `llama-panel.service` | `llama-server` with E4B | 127.0.0.1:8091 |
| `fabric-ingest@<workspace>.timer` | `kb ingest --workspace <workspace>` daily at 03:00, one instance per workspace (`default`, or the root's escaped path, which the unit passes back as the root), each on its own backend: `codex` by default, another agent's CLI, or later `local` (which starts a llama-server on 8092), §4.7. One unit per workspace keeps their locks, failures and last runs apart, so a locked or failing workspace hides nothing about the others, and `kb doctor` reads each from systemd. The run's gate decides whether there's work and a run adds to the branch waiting for review, so a daily run costs no more than a weekly one and review stays weekly. `Persistent=true`, so a machine asleep at 03:00 runs it on waking. `kb doctor --fix` writes a workspace's instance once a project is allowed there, with a `PATH` of the folders of the tools ingest runs, the workspace's backend's CLI and node, since a unit gets none of a shell's (codex lives under nvm), and the shell's `XDG_*_HOME`, its `UV_TOOL_BIN_DIR`, which with `XDG_BIN_HOME` places the installed kb-go that keeps the search index current (§4.9), and the backends' home variables (`CODEX_HOME`, `CLAUDE_CONFIG_DIR`), and removes the instance of a workspace that's gone. It replaces the `fabric-ingest.timer` and `.service` of v0.6 with the `default` instance, which starts disabled or masked if the old timer was. That `PATH` depends on the shell, so a unit counts as current while its own still finds the tools. While systemd runs the timer, `kb doctor` looks for the tools on that saved `PATH`, not the shell's: the timer's row names a tool it lost, and the ingest row checks the shell's `PATH` for a workspace whose timer is off, masked or gone, where `kb ingest` runs from a shell, and for one whose unit can't run (its kb or service gone, a tool lost, systemd not answering). So a shell without nvm, such as a non-interactive ssh, reports no missing codex while the unit finds it, and only a lost tool makes the unit stale there (2026-11-27). The unit keeps the Node it was written with: removing that Node version (an LTS upgrade that drops the old one) breaks each run until `kb doctor --fix` writes the unit again from a shell whose `PATH` finds the new codex. A run that finds another holding ingest's lock exits 75, which the unit counts as a success, and a timer the user disabled or masked stays off, even when `--fix` rewrites its units. `kb doctor` asks systemd whether it's on and running and how its last run went, which needs no marker: a reboot forgets a failure, and the next failed run shows it again | — |
| `fabric-prune@<workspace>.timer` | `kb prune --workspace <workspace>` weekly, one instance per workspace as for ingest, which writes only when a page meets its trigger (§4.7; `kb lint` runs in `kb ingest`, before its gate) | — |
| `fabric-backup.timer` | daily SQLite backup of agentsview archive and `state.db`, and of every workspace's inbox, its task cards (§4.12, by its rule for agent-controlled files, saying what it left out) and a `git bundle` of its wiki, which has no remote | — |

| Path | Contents | In git |
|---|---|---|
| `~/.config/agent-fabric/config.toml` | machine settings (hooks, idle timeout, ports, project aliases) and every workspace's: the default's allow list and backend, and a `[[workspace]]` entry per root | no |
| `<root>/.fabric/` | a workspace root's `inbox/` and `tasks/` (§4.12); its settings are in the machine config, and its wiki, `ingest-wt/`, local digests and quarantine in `~/.local/share/agent-fabric/workspaces/<name>-<hash>/` (§4.11) | no |
| `~/.local/share/agent-fabric/state.db` | cursors, loops, flags | no (backed up) |
| `~/.local/share/agent-fabric/index.db` | search index | no (rebuildable) |
| `~/.local/share/agent-fabric/quarantine/` | digests blocked by gitleaks | no |
| `~/.local/share/agent-fabric/local/` | digests of projects not on the allow list | no (backed up) |
| `~/.local/share/agent-fabric/inbox/` | notes from `kb note`; `done/` once ingested (§4.10) | no (backed up) |
| `~/.local/share/agent-fabric/tasks/` | task cards from `kb task`, a folder each with its attachments (§4.12) | no (backed up) |
| `~/.local/share/agent-fabric/hooks/` | one marker per agent session, for the hooks, `kb note` and `kb doctor`; removed after 7 days without a hook (§4.10) | no |
| `~/.local/share/agent-fabric/notify.log` | a line per lane change that wasn't posted, and why (§4.12) | no |
| `~/.agentsview/` | agentsview config + archive | no (backed up) |
| `~/wiki/` | the default workspace's wiki repo | yes |

The `~/.local/share/agent-fabric/` paths above, `~/wiki/` and the ingest worktree are the default workspace's. The
hooks' markers stay machine-wide, since a session belongs to an agent, not a workspace.

## 6. Stack

Python 3.13+ with uv; `httpx` + `httpx-sse` (adapter), `mcp` official SDK (MCP server), `pydantic` (schemas), stdlib `sqlite3` (FTS5). External binaries: agentsview (CI-built, pinned),
llama.cpp `llama-server` (SYCL or Vulkan build), `gitleaks`, `git`, `codex`, and the other agents' CLIs where a
workspace chooses one as its backend (§4.7). `kb setup` uses `questionary` (§4.11), `kb`'s first runtime dependency.
Dev: ruff, mypy, pytest, pinned per project. CI: GitHub Actions with the `vet` gate (§4.1) and `lint` (shellcheck,
shfmt, actionlint, zizmor; ruff, mypy and pytest on Python 3.13 and 3.14).

**Moving to Go (decided 2026-11-24).** The language wasn't chosen on purpose, and Go fits what kb has become better
than Python does: one static binary instead of `uv tool install` with the lock's pins passed as constraints and
`exclude-newer` holding PyPI back (AGENTS.md, Dependencies); one version instead of the gap between 3.13 and 3.14
that only CI's 3.13 job catches; and the toolchain agentsview already needs (§4.1). Speed was not the reason, but the
hooks gain most from it: the stop hook runs at every end of a turn, not twice a session as first written here, and an
agent waits for it each time. On the devbox (2026-11-30, ten runs each, in this repo), Python's `kb hook` took 130 ms
at start and 124 ms at stop, ~95 ms of it importing `cli.py` before it could even hand a command to `kb-go`; `kb-go
hook` took 18 ms and 20 ms. Nothing in the systemd work (§5) depends on the language.

The port goes one piece at a time, and the Python code stays until a piece's Go version replaces it. Each piece keeps
its command line, its exit codes and its files byte for byte (the inbox's notes, the markers, `state.db`, digests,
units, TOON), so the two versions are compared on the same inputs, and the Python tests that drive a command through
its arguments run against the Go binary too before the Python piece is removed. The order:

1. `kb hook`: the smallest piece with a fixed contract (each agent's events and output, the markers, exit 0 on any
   error). Done (2026-11-30): `kb-go hook`, which the agents' hook entries run directly (§4.10), passes the Python
   hook's tests, run on the binary with the clock in `KB_NOW`, which only `hook` reads. To find the project and its
   workspace, it reads git, `[[workspace]]` roots (BurntSushi's TOML) and the inbox's note format the way Python
   does, until step 3 ports those readers. Python keeps reading the markers, for `kb note` and `kb doctor`. Its known
   gaps are input no agent sends: a number past a float's range, a lone surrogate escape, `NaN`; and a config in TOML
   1.1's own syntax (a newline in an inline table, `\e`, a time without seconds), which BurntSushi v1.6 reads and
   tomllib refuses in 3.13 and 3.14 (2026-11-30): the reminder can count a workspace whose config `kb note` stops
   on. It closes where tomllib reads TOML 1.1.
2. `fabricd` with the capture, normalizer, tracker and digester under it: the long-running process.
3. The rest of `kb`: `note` and `inbox`, then `doctor` and `setup`, then `ingest` and `lint`.

New components (the panel, `kb mcp`) are written in Go from the start. `kb mcp` came first and set the module up
before step 1 (decided 2026-11-27): it is in `go/`, as the repo's `vendor/` (agentsview's pin) would make Go read the
root as vendored, and builds `kb-go`, which `scripts/install.sh` puts beside `kb` with the Go on the user's PATH
(`GOTOOLCHAIN=local`, `-mod=readonly`). `kb` hands each command written in Go to `kb-go`, which takes over the process,
so `kb mcp` keeps its command line and its stdio; once the port is done, `kb-go` becomes `kb`. What a Go command needs
that Go doesn't read yet, it asks the Python `kb` beside it, so that each file format has one reader until its piece
is ported: `kb mcp`'s `list_notes` is `kb inbox` until step 3, and `kb paths` names the current folder's workspace's
page folders. CI's `lint` runs gofmt, go vet and go test in the Go
image `build-agentsview.yml` uses, and the vet gate scans `go/go.mod` with the rest.

## 7. Security and privacy

- Everything binds to 127.0.0.1. No auth needed while loopback-only; agentsview's `--require-auth` if that changes.
  The panel alone can listen elsewhere, by `[panel] listen` (2026-12-01): there it has no login, so whoever reaches
  its address, such as a tailnet's other devices, reads the sessions' loops, flags and drafts, and can dismiss a
  loop. With the board (§4.12, built 2026-12-05), they also read every workspace's task cards and their attachments,
  and can move a card and comment on it. It answers only to the names its config gives, which stops another site's page, rebound to its address,
  from reading it or posting a dismiss (§4.8). It can be framed, for an editor's browser pane, so a site open in the
  same browser could frame it and have a tap dismiss a loop, move a card or add a comment (decided 2026-12-05).
- Redaction before write, gitleaks gate, pre-commit backstop (§4.5). The wiki repo is not treated as secret-safe.
- Allow list: only listed projects are published (§4.5).
- Workspaces keep work apart (§4.11): a note reaches only its workspace's inbox, `kb inbox`, ingest and wiki, except a
  `--machine` note, which goes to every workspace that hasn't opted out of sharing them. Only roots I register count,
  so a repo can't make itself one. Each workspace chooses its backend, so a client's notes can stay on the machine
  (`local`, with machine notes not shared) or out of the wiki. The agents' sandboxes don't enforce the split (§4.11).
- The code repo is public: no session data, config, digests or wiki content ever goes into it, and its CI has no
  access to the wiki repo. Fixtures for tests are synthetic or scrubbed recordings.
- Untrusted content: the ingest model has no tools, and can only pick from the options of typed questions, so no model
  text reaches a claim; `kb prune`'s summaries are the only model text in the wiki, written with no tools, cited and
  reviewed (§4.7); MCP output is labelled historical; nothing is auto-injected (the `kb-note` skill and its hooks are
  instructions, not history).
- Hosted ingest and `kb prune` send the notes of allowed projects, and ingest also excerpts of the files they cite and
  the digest of the session each was left in, prompts verbatim, to the model's vendor, after the input gate (§4.7).
  Refs are read only from git objects of the note's own project, and a digest only from the wiki's, of a project still
  allowed, so a note can't get `~/.ssh` or an untracked file sent. A note's session id is the agent's to set, as its
  signature is, so a note can name any session whose digest that check lets through: for two ids that differ only in
  what both a folder name and redaction drop, such as `/home/bob/x` and `/home/bob-/x`, that can be one no longer
  allowed (§4.7). The `local` backend sends nothing off the machine.
- Task cards (§4.12) are untrusted in the same way as notes: agents write them, and can write a card's file
  directly, past `kb`'s signatures and escaping. `kb` gives their text to an agent only through `kb task list`,
  `kb task show`, `list_tasks` and `get_task`, printed as notes are (§4.9), though an agent can also read the folder
  itself. So, like a note's, a card's text reaches the model of the agent that reads it, and that
  model's vendor, with no gitleaks pass, while ingest's model doesn't read cards and the wiki doesn't take them. Every
  file under `tasks/` is the agent's, and kb and the panel read, show and serve them only under §4.12's rules.
- A task card's lane change can be posted to a webhook, off unless `[notify]` names one (§4.12, 2026-12-09). The
  post carries ids, lanes, a project id and a signature's name, never a card's text, and is signed with an HMAC
  whose secret stays in its file. The address must be HTTPS, but for plain HTTP to 127.0.0.1, and a redirect isn't
  followed. What reaches the receiver is that a card moved, in which workspace where kb's
  config names it, and who moved it.
- The waiting list (§4.8) asks GitHub, through `gh` and its login, for my open pull requests, each time the panel's
  `/waiting` page opens or catchup runs; it sends only that query. Their titles, ship-flow's pause reasons and old
  status notes' first lines reach an agent through catchup, under the untrusted header, the notes of its own
  workspace only, while pull requests and their titles come from every repo I own.
- Agent notes (§4.10) can carry a prompt injection from whatever the agent read. They are labelled untrusted, never
  injected into prompts (the start hook gives only their count and the project id), and reach the wiki only through
  reviewed ingest. A note filed with `--machine` is listed in every project's sessions, so text written in one
  project reaches agents working in all the others, still under the untrusted header. The inbox is writable from the
  agents'
  sandboxes, so a note is not tamper-proof; that is acceptable for advice that is checked before it becomes canon.
  Content screening doesn't catch a plain false note (arXiv 2608.21230: it refused 0 of 360), so the ref evidence and
  my review are the defence, and nobody has measured how well that works.
- Loops and flags (§4.8) quote what an agent wrote or ran: a marked line, a command, a test's name. gitleaks reads
  each flag's whole line or command first, in one run per snapshot, before it's cut; a flag it finds a secret in
  keeps only its file, its rule and a hash of its redacted text, which keeps its loop's key, and where gitleaks can't
  run every flag's text is withheld so, as ingest stops (found by Codex review, 2026-11-30: a GitLab token in a TODO
  passed the redaction's patterns). The rest is redacted and cut to 300 characters before it's kept, and `kb loops`
  and `open_loops` list them under an untrusted header between markers drawn new for each answer.
  `secret-candidate` keeps a rule's id and a file and line, never the text. A loop's key holds its workspace, and `kb loops` lists only the current folder's. The rules read a file of the
  session's checkout only to find a `pyproject.toml` hunk's table and to take in its untracked files: a regular file
  inside the repo by a path with no link along it, opened so that a swap can't redirect it, up
  to 1 MB, as a repo can hold a link to `~/.ssh`. An agent can't close a loop: kb-go has no such
  tool, and its sandbox can't write `state.db`; an agent run with no sandbox could, with `kb loop close`.
- SLM tools: none at first. Read-only tools may follow, such as reading the project's docs or `kb search`, with
  these limits: read-only; paths limited to the project root and `~/wiki`; secret-looking files denied (`.env*`,
  `*.pem`, `id_*`, `*credentials*`); size caps; no shell, no network. Tool output is untrusted, like the
  transcript. SLM text never reaches the wiki; the only exception is verbatim transcript quotes, checked by
  substring match.
- agentsview is built with telemetry compiled out and runs with egress denied except loopback (§4.1). Its archive
  holds Cursor auth tokens → local disk only, backups encrypted (age) if they leave the machine.
- Copilot session sync is off. By default Copilot CLI and the Copilot app copy local sessions to the GitHub
  account, unredacted and outside the allow list. Set `"remoteExport": false` in `~/.copilot/settings.json`
  (phase 0) and don't turn on remote control (`remoteSessions` or `/remote on`), which re-enables export whatever
  that setting says. Repo-level Copilot settings can't override it: keys not on their list are ignored. On the devbox
  the key sat only in `~/.copilot/config.json`, which doesn't count: GitHub's config reference says "Settings left in
  `config.json` are ignored" (read 2026-11-03), and Copilot CLI 1.0.105's own header in that file says user settings
  belong in `settings.json`. So `kb doctor` reads `settings.json` alone and reports a `problem` unless `remoteExport`
  is `false` there, or if `remoteSessions` is `true`; `--fix` leaves the setting to me. Scripted runs
  (`scripts/spike/hook-lab.sh`) also pass `--sync-session=off`, which the reference gives for a single run: 1.0.105
  says `--remote-export` was renamed to it, and still accepts `--no-remote-export` without listing it. The docs don't
  say whether turning sync off deletes copies already synced, so check github.com once.

## 8. Failure modes

| Failure | Effect | Handling |
|---|---|---|
| agentsview down | no new events | panel shows "capture offline"; agents still write files; agentsview catches up on restart |
| agentsview upgrade changes API | adapter errors | pinned version; contract tests gate upgrades |
| sandbox blocks a read agentsview needs | an agent's sessions missing | `agentsview doctor` and per-agent session counts in `kb doctor`; widen only that path |
| agentsview can't write `~/.cursor/chats` | every Cursor CLI session fails to sync | Cursor CLI's own `CaptureSource` (§4.1); never give agentsview write access to agent data |
| Copilot's session store has no `-shm` file under a read-only home | agentsview syncs no Copilot session | Copilot CLI's own `CaptureSource` (§4.1), which reads the session files and never the store |
| Codex compresses old rollouts to `.jsonl.zst` | v0.45.0 can't read them; sessions not yet synced are missed | pinned v0.46.1 reads them (§4.1) |
| Claude Code deletes its tool-result files | archived output can be lost on a re-parse in v0.45.0 | pinned v0.46.1 keeps it |
| headless runs in bulk (benchmarks, scripts) | wiki flooded with digests nobody reads | local-only unless the project opts in (§4.3) |
| MCP client starts its own daemon | unconfined second daemon | `--server` in every MCP registration; the unit's `--replace` takes over from one that started first |
| Cursor IDE updates lag | panel late for Cursor | measure in spike; add Cursor hooks (`afterAgentResponse`, `afterFileEdit`) as a second source if needed |
| llama-server down/slow | no SLM bullets | rules-only mode, flagged in panel header |
| gitleaks hit | digest not committed | quarantine + panel notice |
| the disk is lost | the wiki goes with it, having no remote | daily `git bundle` in the backup (§5) |
| ingest branch left unmerged | wiki stale | later runs append to the same branch; `kb doctor` warns after 7 days |
| Codex login expired, or the model call fails | no ingest; notes wait | `OnFailure=` marker reported by `kb doctor`; the notes stay pending |
| gitleaks missing or failing | nothing can be checked | `kb ingest` stops before any model is asked; `kb doctor` reports a missing one |
| ingest branch checked out, or moved during a run | a run can't add to it safely | the run stops and says so, with the branch as it was; the notes wait |
| a backend returns an invalid answer | no decision | one retry, then it goes on the review list and reaches no page (§4.7) |
| a confident wrong answer | noise filed, or a useful note dropped | review, least certain first; a dropped note is listed for review, and keeps its file (§4.7) |
| a summary gets a connection wrong | a false lead that reads as fact | each sentence cites its claims and it's marked as model-written; review; deleting it loses nothing (§4.7) |
| the hosted run still has a tool | a note could make it read a file | each backend is checked on the version it runs (§4.7) |
| vendor prunes/migrates history | source files gone | agentsview archive + daily backup keep the raw layer |
| own automated runs captured | feedback loop | `codex exec --ephemeral`; ignore `is_automated` sessions |
| sandbox blocks the inbox write | `kb note` exits 1, the note is lost | the error names the folder to add to the sandbox's write list; `kb doctor` reports a missing or unwritable inbox and a write list without it, and `--fix` adds it (§4.10) |
| agents note routine progress | inbox noise | the skill says most sessions need none; ingest drops it; tighten the description |
| `status` note never resolved | later agents warned about a fixed problem | `kb inbox` marks it possibly stale after 14 days; `kb lint` lists it |
| agent misnames itself (model name for tool name) | wrong `agent` on the note | the environment wins over a model name in `--agent`; a tool name in `--agent` wins, for an agent started by another; the hooks' marker wins over a flag it can disprove (§4.10) |
| agents never call `kb note` | no notes | the start and stop hooks remind them (§4.10); measured in the phase 1 trial; reword the skill description |
| the stop hook asks at the wrong moment | an extra turn per session; notes written to please it | once per session, then not within 8 hours, or 1 after a compaction; not before 10 minutes; ingest drops thin notes; `--hooks` leaves it out |
| a hook fails or hangs | the agent's session start or turn end held up | any error prints nothing and exits 0; a 10-second timeout per entry |
| a Codex hook not yet approved | no reminders in Codex | `kb doctor` says to approve it in Codex's `/hooks` |
| injected or wrong note | bad advice | untrusted label; `kb` gathers its ref evidence for the model and for me; review gate |

## 9. Phases

**Phase 0 — spike (1–2 days).** On the desktop:
1. agentsview captures one session each from Cursor IDE, VS Code Copilot Chat and Codex, with tool calls and results.
2. `agentsview session watch` lag during live Cursor IDE and Copilot Chat sessions (target ≤ 10 s).
3. `agentsview mcp --profile memory` from Codex finds a Cursor session.
4. Record API responses as adapter fixtures; check `/api/v1/events` semantics and the turn-end heuristic.
5. `llama-bench` E2B / E4B / 26B-A4B on SYCL vs Vulkan, and the decision-model candidates (§4.7, §10).
6. CI workflow builds agentsview with the `vet` gate and the Ubuntu 24.04 smoke test; install it on the desktop;
   run the two `systemd-run` probes (§4.1) to choose a user or system unit; confirm checks 1–3 still pass with the
   sandboxed unit.
7. Failure detection: a failing command and a failed edit in each agent's fixtures come out as `failed`, with the
   right exit code where there is one.
8. Set Copilot `remoteExport` to `false` (§7) and confirm that a new Copilot CLI session doesn't show up on
   github.com.

`scripts/spike/phase0.sh` walks through items 1–8 on the desktop: it runs the checks it can (probes, lag timing,
API recording, failure detection, llama.cpp `b11539` benchmarks) and says what to do in each agent. Results
(timings, counts, settings; no session text) go to `~/.local/share/agent-fabric/spike/results.md`; the test
sessions' recordings stay in `spike/recordings/` for the phase 1 fixtures, scrubbed first (§7).

Exit: go/no-go on agentsview per agent; chosen GPU backend.

The CLI agents come first (§2). Items 1 and 7 for them ran on the devbox on 2026-10-31 (capture check, §4.1): go for
Claude Code, Codex and Copilot CLI; no-go for Cursor CLI, which gets its own reader in phase 1. Items 2 (lag), 3 (cross-agent search) and 4
(recordings, `/api/v1/events`, turn end) ran for Claude Code, Codex and Copilot CLI on 2026-11-19 (live check, §4.1):
lag and search pass, and agentsview captures Copilot only while a file it doesn't always leave exists, so Copilot CLI
gets its own reader too. Items 1–3 and 7 for the IDE agents move to phase 3.

**Phase 1 — digests and query.** First `kb note`, `kb inbox`, the `kb-note` skill and its hooks (§4.10): they need
neither agentsview nor fabricd, so a one-week trial in one or two projects runs while the rest is built. Notes-only
`kb ingest` and `kb lint` on the `codex` backend follow, for the same reason (§4.7). They are built and first ran on a
real model on 2026-11-12; their daily timer followed (§5), and `kb lint`'s summary check comes with `kb prune`. Then
CI with the `vet` gate for this repo; the agentsview pin bumped to v0.46.1 (2026-11-19, §4.1); adapter,
normalizer and tracker (built); digester (the rendering, git snapshots, the writer with allow list/redaction/gate/commit, and the loop over the tracker's changes, built; turn-end drafts, built with the panel); `fabricd` running the tracker and the digester, and its unit (built), for the CLI agents: agentsview for Claude Code
and Codex, and their own readers for Copilot CLI and Cursor CLI (built); wiki repo skeleton (built with `kb ingest`, 2026-11-05, §4.6);
`kb mcp` with its CLI twins, in Go (built); the rules and open loops, with `kb loops` and
`open_loops` (built, 2026-11-30); a prototype session for the panel layout, then the panel with rules only (incl.
carry-over), in Go (built, 2026-12-01, §4.8).

**Go port.** Alongside phase 1 and after it, in §6's order; each step lands when the Go piece passes the same tests
and replaces the Python one.

**Task cards (§4.12).** After phase 1, in this order: `kb task` and the card format, with `kb doctor` adding
`tasks/` to the write lists; a card made from a loop; status notes as comments, with the skill's change; the
panel's `/tasks` page; `list_tasks` and `get_task`. The design came first (2026-12-03). The first is built
(2026-12-04): the card store and `kb task` in kb-go, which asks the Python `kb` for the tasks folder (`kb paths`) and
a write's signature (`kb sign`), as §6 has a Go command do, and `kb doctor`'s `tasks` rows and write lists. The
second is built too (2026-12-04): `kb task add --from-loop`, without the panel's mark on a loop that has a card,
which comes with the board. So is the third (2026-12-04): `kb note --kind status --task`, which hands the comment
to kb-go's `kb task comment`, and the skill's change. The fourth is built too (2026-12-05): the board, with the
mark. So is the last (2026-12-05): `list_tasks` and `get_task`.

**Phase 2 — models.** SLM bullets in the panel after it passes the eval (§10); `kb ingest` takes digests too, as
evidence for the notes left in their sessions (built, 2026-12-06, §4.7);
the comparison with the `local` backend, then nightly on it (§10); `kb prune` and `kb retro`.

**Phase 3 — breadth.** The IDE agents (Cursor IDE, VS Code Copilot Chat), starting with phase 0 items 1–3 and 7 for
them on the desktop; per-agent slash commands for catch-up, Cursor hooks if lag demands it, semantic search
(agentsview's or qmd) if FTS isn't enough.

## 10. Testing and evaluation

- Digest: golden-file tests from recorded sessions per agent; regeneration must be byte-identical.
- Rules: unit test per rule on diff/command fixtures, positive and negative (including `docs-drift`); weekly review
  of panel false positives.
- Loops: fixtures where the same skip appears in two sessions (one loop, two evidence entries), a marked line moves
  (same loop), a marker's loop is dismissed and another session raises it again (reopened), and a claim is followed
  by its session's passing run (closed).
- Failure detection: per-agent fixtures of failing shell commands, failed edits and MCP tool errors, including
  Codex code-mode scripts (`Script failed`), Copilot's `errored` edits with no stored error text, and commands that
  end in `; echo EXIT:$?`.
- Cursor CLI: a synthetic `-p` session recorded on Cursor CLI 2026.11.22, scrubbed by `scripts/cursor-fixture.py`,
  which refuses a recording it can't vouch for; other shapes are built in the tests. The reader must give the same
  messages and tool results as the JSON blobs, in conversation order, with the turn index's times.
- Headless runs: fixtures of `claude -p`, `codex exec` and `copilot -p` sessions; each gets a local digest only unless
  its project is on `[publish] headless`.
- `kb note`, `kb inbox`, `kb doctor`, `kb hook`: each case is a test in `tests/`. `scripts/check.sh` runs them with
  CI's other checks, before each commit; `scripts/check.sh --red REV` names new tests that pass against older code,
  which don't show the change. In an agent's sandbox, `pre-commit` can't stash other unstaged changes in its read-only
  `~/.cache/pre-commit`, and the commit fails: `PRE_COMMIT_HOME="$TMPDIR/pre-commit" git commit` gives it a folder it
  can write. By hand, inside the Claude Code and Codex sandboxes with and without the inbox on the write list: the
  note is written, or exit 1 names the folder.
- Hooks in a real agent: `scripts/spike/hook-lab.sh <cursor|copilot|codex> [--stop]` runs the agent on this clone's
  `kb` in a throwaway repo and data folder, and prints the markers, how `kb note` signs there and the hook runs. What
  it relies on (2026-11-02, Codex 2026-11-03): all three follow `XDG_DATA_HOME`; Copilot CLI's and Codex's hooks follow
  a `PATH` prefix, and Copilot CLI ignored a project hooks file; Cursor CLI's ignore the prefix and run a project
  `.cursor/hooks.json` as well as the user's. For Codex the lab uses the user's approved hooks file, and Codex's
  `state_5.sqlite` can keep a row for a lab session after the lab's cleanup.
  `--stop` backdates the marker's `started` rather than wait 10 minutes, changes the repo's origin, and drives Cursor
  through a private tmux server, as `-p` runs don't get the question. The marker taking up the new origin shows the
  stop hook did it only in Cursor CLI, whose `--resume` ran no start hook: Copilot CLI's resume runs its start hook,
  which renames the marker too. Cursor CLI's stop hook gets `workspace_roots`, so it names the project from
  `~/.cursor`, where user hooks run (2026-11-03). On resume, Codex, Copilot CLI and Cursor CLI keep a session's
  marker, and Claude Code gets a new one.
- What a hook did, in each agent's own record of the session: Claude Code `~/.claude/projects/<folder>/<id>.jsonl`;
  Codex `~/.codex/sessions/<y>/<m>/<d>/rollout-*.jsonl`; Copilot CLI `~/.copilot/session-state/<id>/events.jsonl`
  (`hook.start` and `hook.end`, with each hook's output); Cursor CLI `~/.cursor/chats/<md5 of the folder>/<id>/store.db`
  (blobs, §4.1).
- Notes trial (phase 1, one week, one or two projects): notes per session, how many I rate useful, duplicates,
  sessions where an agent should have left a note and didn't, and how often the stop hook's question led to a
  useful note.
- Project identity: the same repo as a main checkout, a linked worktree, a second clone, an SSH and an HTTPS remote,
  and a folder with no remote, each resolving to the expected id; an alias merges two ids.
- Redaction: fixture corpus of fake secrets in every supported shape; test fails if gitleaks finds anything after
  redaction.
- SLM: labelled set of ~30 real sessions from phase 1 (plus a few ImpossibleBench trajectories). Score recall of
  decisions and reason links, precision of bullets, latency per batch. Initial adoption bar: ≥ 70% decision recall,
  ≤ 1 wrong bullet per 10, ≤ 10 s per batch.
- `kb ingest` and `kb prune`: tests in `tests/` with a fake backend, for the gate and the trigger, the manifest,
  resolved notes, the evidence, each way an answer can fail, a run that dies before its commit, a summary sentence
  citing no claim, and no claim ever changing. The first real run is mine.
- Does the wiki pay off? Keep 10 real questions, and answer them with `rg` over notes and then over pages. If pages
  don't win after a month, that's a finding: a compiled wiki isn't shown to beat good retrieval (arXiv 2605.18490). Try
  a second, less documented project too, since agents here move knowledge into the repo by hand (§4.10).
- Moving from `codex` to `local`: shadow runs on the same frozen batches, with both results unlabelled, plus 30 seeded
  traps scored by script: a real ref that contradicts its note, a duplicate, a contradiction, an injection.
  Score each backend by actions I marked wrong (§4.7), including the notes it dropped that the other kept.
- How many notes that takes: the first days' rate gives at most 1.33 eligible notes a day, so two weeks is 19 notes,
  with a 15% chance of telling 20% wrong from 40%. 150 notes give 96% but take 16 weeks (exact paired test, assuming
  independent notes). The switch reverses with one setting and I still review everything, so the bar is a screen for
  disaster: about 40 real notes and the traps, at most 10% wrong and within 10 points of `codex`, and a valid answer
  within one retry at least 98% of the time. After that, one batch a week also goes through `codex` as an audit. This
  catches a clearly worse model, not a slightly worse one. The thresholds are a first guess.

## 11. Open questions

Decided in review (2026-10-23): the name is agent-fabric with the CLI `kb`; prompts stay verbatim, and an allow
list decides what is published (§4.5); the idle timeout is a config value (§4.3); the panel layout is settled in
the prototype session (§4.8); the minimum desktop is Ubuntu 24.04 (§4.1, glibc); project ids come from the
`origin` remote, then the main checkout, then agentsview's project, with aliases in config (§4.4); Copilot
session sync is off (§7). Decided 2026-10-31: the CLI agents come first, the IDE agents in phase 3 (§2); headless
runs get a local digest only unless the project is on `[publish] headless` (§4.3); agents leave notes with
`kb note` and the `kb-note` skill, independent of agentsview (§4.10). Decided 2026-11-01: the skill goes in
`~/.claude/skills/` (Claude Code, Cursor CLI) and `~/.agents/skills/` (Codex, Copilot CLI), correcting
`~/.codex/skills/`, which Copilot CLI never read; a start hook and a stop hook remind agents of it, and the install
script can leave either out (§4.10). Decided 2026-11-04: each machine keeps its own local wiki, with no remote and no
sync (§2); ingest starts with notes on the `codex` backend, its model only answers typed questions, and it moves to a
local model after §10's comparison; `kb prune` adds cited summaries on a trigger and never removes a claim (§4.7).
Decided 2026-11-13: a machine holds workspaces, each with its own inbox, wiki, allow list and backend, and a folder
under no registered root belongs to the default workspace, which is the setup before; a `--machine` note goes to every
workspace, and a workspace can opt out of sharing them both ways; `codex` stays the default backend, and the other
agents' CLIs can be chosen per workspace once each passes §4.7's check; `kb setup`, with `questionary`'s lists, is the
way to set up, and `install.sh` only installs `kb` and starts it; every workspace's settings stay in `~/.config`, out of
reach of an agent working in a root (§4.11). Decided 2026-11-18: `claude` is a backend, and `copilot` and `cursor`
aren't, on the versions checked (§4.7). Decided 2026-11-19: Copilot CLI gets its own `CaptureSource` over its
session files, as Cursor CLI does, since agentsview fails it under a read-only home and the unit can't give it the
write access to Copilot's folder that would fix it (§4.1); the files also hold the `cwd` agentsview left empty.
Decided 2026-11-28: a root's wiki moves out of the root into kb's data, since an agent at the root could plant what
kb's git then runs outside any sandbox, rather than running that git with hooks and fsmonitor off; with no migration,
as kb has one install (§4.11).

Decided 2026-12-03: work that spans sessions gets task cards, `fabric.task/1`, a folder each with a status line for
its lane, comments appended and attachments beside it. They are kept per workspace beside the inbox, not in the repo
they're about. An open loop can be made into a card, and a `status` note about a task becomes a comment on its card
(§4.12).

Decided 2026-12-06: a digest enters ingest as evidence for the notes left in its session, asked about as a ref is,
and the claim names it (§4.7). It isn't a source of claims of its own: a digest isn't a claim, and its entries weren't
written for a reader without the session, so filing them would not carry over. So a session that leaves no note
reaches no page, though its digest stays in the wiki for `kb search` and `get_page`.

Decided 2026-12-04: every file under a workspace's `tasks/` is the agent's (§4.12). The design states the rule, and
the implementation's tests hold the cases review rounds named, as the rounds kept finding more in the design's text.

Open (2026-12-03), for task cards (§4.12):

- Whether finishing a card made from a loop should dismiss the loop. Until that's decided, it doesn't.
- Whether `done` cards are archived, as ingest moves notes to `done/`, and after how long.
- Whether cards reach ingest's model or the wiki, which neither reads them now: as evidence for ingest, or filed on
  the project's page.

Open (2026-11-26):

- Whether `kb doctor` should say agentsview is starting, rather than running, while its unit is active and its port
  still closed: on a first start that lasts minutes (§4.1, Cost).

Open (2026-11-22):

- When `state.db` forgets a session. The tracker's sessions and the digester's rows, each with two snapshots of up
  to 2 MB of diff, are kept for good, as a session can reopen. Pruning them is to decide for both together.

Open (2026-11-18):

- Whether a later Copilot CLI or Cursor CLI passes §4.7's check: 1.0.105 and 2026.10.22 keep the run as a session,
  run the user's hooks and have no schema.

Open (2026-11-01):

- What marks a Copilot or Cursor run as headless (§4.1).
- Which variables Copilot CLI and Cursor CLI set that identify the session, so that a note can link to its digest.
  The hooks' marker names the agent but not the session (§4.10). Codex: `CODEX_THREAD_ID` (2026-11-01).
- Whether agentsview reads `CODEX_HOME` and `CLAUDE_CONFIG_DIR`: §4.1 checked only its default folders. Its unit
  passes them where they're set, in case it does (2026-11-23).
- Whether `kb note` should look at which programs started it (`copilot`, `cursor-agent`) before the marker (§4.10).
  That names the caller itself, with no 8-hour window and no both-at-work case, but needs a check that an agent's
  shell can see its parents. For if the trial finds wrong signatures.
- Whether the Cursor IDE reads `~/.cursor/hooks.json`, and VS Code's Copilot Chat `~/.copilot/hooks/`: their chats
  would then be signed Cursor CLI or Copilot CLI (§4.10), though the design treats the IDE as a separate agent.
- Whether Cursor CLI reads `~/.agents/skills/` too (it would then see two copies), and whether Codex still reads it
  with `CODEX_HOME` set (§4.10).
- Whether Cursor CLI follows `CLAUDE_CONFIG_DIR` (§4.10 assumes it doesn't; Copilot CLI no longer reads `~/.claude/`).
- The rest of the hooks' live check (§4.10). All four agents have run both hooks and asked the stop question
  (2026-11-02). Still unseen, all in Cursor CLI: whether its agent acts on the start reminder (so far it was only
  given a command to run); whether it adds `cursor_version` to the input of Claude Code's hooks (that entry stayed
  silent, as it would if Cursor never ran it); and where it runs hooks relative to its sandbox (`sandbox.mode` is
  `disabled` on the test box, so the markers it wrote there don't settle it).
- Settled for the Cursor CLI reader (2026-11-27, §4.1): message order (the root blob), timestamps (the turn index,
  by request id), and encrypted blobs (none seen). Open: what the root holds once Cursor summarises a long chat, as
  earlier messages could drop out and the ordinals move; whether to read the reasoning text the turn index carries,
  which the JSON blobs leave empty; and timing a reply whose texts Cursor indexed as several steps.

Open (2026-11-04):

- Which decision model passes §10 on each machine. The candidates' published scores are their authors' own.
- What `kb prune` runs on after `codex`, since it needs a model that writes.
- A workspace root's inbox under a `.fabric/` that is a symbolic link (2026-12-04). An agent at the root can make
  that link, and `kb note` and `kb doctor` follow it, so the inbox's write-list entry reaches where it leads. The
  tasks folder is refused there (§4.12); whether the inbox should be too, with `kb note` refusing the link, is open.
  So is whether `kb doctor` should flag write-list entries already there that lead through a link: three review
  rounds of path checks each missed a spelling (`..`, `~`, a linked ancestor) or flagged the user's own grants.

Open (2026-11-12), from the first ten days of a real inbox: 43 notes in four projects. The notes were specific and
checkable, only one was filler, and 9 resolved an earlier one, two of them correcting it with new measurements.
Decided: a note about another repo names it with `kb note --project`, a fact about the machine is filed for every
project with `kb note --machine`, and the start hook counts `status` notes apart from the rest (§4.10). Open (§4.10):

- Whether notes reach other agents. 41 of the 43 were Claude Code's, every resolution was too, and nothing records
  a read. A few real work sessions of Codex and Copilot CLI in a project with open notes settle it: whether they run
  `kb inbox`, act on a note and leave their own (§10). Until then the inbox is shown to work as one agent's
  memory across sessions, not yet across agents.
- Open notes piling up before ingest. One project reached 17 open notes within a week. Most were gotchas and
  decisions: ingest had never run, as no project was on the allow list and `fabric-ingest.timer` wasn't built, and the
  first run took 22 notes from four projects (2026-11-12). Of the project's 3 `status` notes, one was an unchecked
  assumption, which the skill now calls a gotcha, and one recorded a task's progress that the repo's task list didn't
  have yet, which the skill now sends to that list (and, once built, to a task card, §4.12). Since then the timer runs ingest daily (§5), and its gate, 3 notes
  or one 7 days old, is the trigger by count, so notes wait at most a day past it. Open: whether that keeps a busy
  project's count down, which a few weeks of the timer show.

The phase 0 spike (§9) settles the remaining unknowns.
