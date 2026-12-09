# AGENTS.md

## What exists

`docs/design.md` plans a memory shared across coding agents: session digests, a live panel, a wiki, an MCP server.
Three parts are built: agent notes (`kb note`, `inbox`, `doctor`, `hook` and the `kb-note` skill), notes into the wiki
(`kb ingest`, `kb lint`), and the CI that builds and vets agentsview. The agentsview adapter, the first piece of
capture, is built too, with Copilot CLI's and Cursor CLI's own readers, the normalizer, the tracker, the digester, and
`fabricd`, which runs the last two. The observer's rules run in the digester and keep open loops in `state.db`, with
`kb loops` and `kb loop close`. `kb mcp`, in Go, serves `list_notes`, `get_page`, `search`, `list_sessions`,
`catchup`, `open_loops`, `list_tasks` and `get_task`, with `kb show`, `kb search`, `kb sessions`, `kb catchup`,
`kb reindex`, `kb task list` and `kb task show` as their twins.
`kb hook` is in Go too, the Go port's first step (§6). The live panel, `kb panel`, is in Go as well, with rules only:
its own process and unit, over fabricd's `state.db`, with the turn-end drafts the digester keeps there (§4.8).
Task cards' `kb task` is in Go, over a workspace's `tasks/`, with `kb doctor` setting the folder up, and makes a card
from an open loop, which the Python `kb loopcard` reads (§4.12). The panel's `/tasks` board shows every workspace's
cards and moves and comments on them through the same writer. A card added or moved to another lane is posted to a
webhook where `[notify]` names one (§4.12).
The rest of the design, including the panel's model bullets and the other `kb` commands, is still a plan (§9 has the
phases).

The design holds decisions, their reasons and dated findings from real agent runs. Details live in code and tests,
which cite it by section. Read the section before changing what it covers:

- §4.6, §4.7: wiki pages, `kb ingest`, `kb lint`
- §4.10: notes, how a note is signed, the hooks, `kb doctor`
- §4.1: the agentsview pin, its build, the vet gate
- §4.8: the observer's rules and open loops, `kb loops`
- §4.12: task cards, `kb task` (all built: the CLI, its setup, cards from loops, status notes as comments, the board
  and the MCP tools)
- §7: anything that reaches an agent's prompt or leaves the machine
- §10: testing in a real agent, and where each agent records what a hook did

A real run that settles or contradicts the design goes in it, with the agent's version and the date. §11 lists what's
still open.

## Commands

```bash
scripts/check.sh               # lint.yml's checks, one line per check
scripts/check.sh --red <rev>   # names new tests that pass on <rev>'s code: they don't show the change
uv run pytest tests/test_note.py::test_a_kind_given_with_resolve_is_refused
uv run kb <args>               # this clone's kb, on the real home; but kb mcp runs the installed kb-go
(cd go && go test ./...)       # kb-go's tests; check.sh runs them with gofmt and go vet
```

In an agent's sandbox, plain `uv run` needs `--cache-dir "$TMPDIR/uv"` after `run`; `scripts/check.sh` adds it
itself. Go's caches are read-only there too: `check.sh` moves the build cache into `$TMPDIR`, and the module cache
only where a module isn't in the real one yet, which downloads them again from `storage.googleapis.com`.

- `scripts/check.sh` uses one Python version (`.python-version`, 3.14) and skips tools that aren't installed. CI also
  runs 3.13, the minimum, so code has to work there, and the vet gate. The check runs before a commit only where
  `.git/hooks/pre-commit` calls pre-commit; nothing in this repo installs that hook.
- The `kb` on PATH is a non-editable install, so it runs the last installed code. `scripts/install.sh` updates it, the
  skill copies and the hooks, and has to run in the user's own terminal, because a sandbox can't write the agents'
  settings: ask the user to run it.
- `kb note` and `kb hook` write to the real inbox and markers, and the inbox is append-only. `kb doctor --fix` edits
  the real agents' settings, and writes and starts a workspace's `fabric-ingest@<workspace>.timer` once a project is
  allowed there, and `fabricd.service`, `fabric-panel.service` and `agentsview.service` once one is allowed anywhere.
  Where a user unit can't
  sandbox agentsview, it stages a system unit, with `install-agentsview.sh` beside it for the user to run with sudo.
  Tests that run `kb doctor` with an allow list use the `lab` fixture, whose stand-in `systemctl` keeps them off the
  real user manager. To try a command that writes, with `XDG_DATA_HOME` unset, give it a throwaway home:
  `HOME="$(mktemp -d)" .venv/bin/kb <args>`.
- `kb ingest` moves notes out of the inbox, writes `~/wiki` and spends model requests through the workspace's backend
  (`codex` or `claude`), so ask first. To try it, use a throwaway home with a stub backend on PATH
  (`tests/test_codex.py` and `tests/test_claude.py` have one each).
- Under `uv run`, `kb doctor` reports a `problem` on its `kb` row, because `.venv/bin` comes first on PATH. That's
  expected.
- A commit in a sandbox with other changes unstaged fails, because pre-commit can't stash them in its read-only cache.
  Use `PRE_COMMIT_HOME="$TMPDIR/pre-commit" git commit`.
- `scripts/spike/hook-lab.sh <cursor|copilot|codex> [--stop]` runs a real agent's hooks on this clone's `kb` in a
  throwaway repo. In Cursor the user's own hooks fire too, with the installed `kb` on the same data folder, so a marker
  can show the old code's work. It runs outside the sandbox and spends model requests, so ask first.

## Architecture

`cli.run(argv, env=, cwd=, stdin=, now=)` is the program's entry, and `main` fills those arguments from the process.
Pass them down (`context.Context`) so that tests can drive any command in-process with a fake home and a fixed clock,
through the `kb` fixture in `tests/conftest.py`. The `lab` fixture adds a project in git, a fake model and a stand-in
gitleaks. Two places still see the real environment, so a fake home doesn't
reach them: `gitinfo._git` runs git with it, and `notes.missing_ref` expands `~` from it.

- **Notes.** `notes.py` is the file format, `inbox.py` the folder. The inbox is append-only: each note is a new file
  created exclusively, and `--resolve` writes a further note that points at the old one.
- **Project identity.** `gitinfo.project_id` names a folder's project: the `origin` remote, else the main checkout,
  else the folder. `kb inbox`, the start hook's count and the markers' project go through it. `kb note` works out the
  same thing separately, from `git_facts` and `Note.scope`, so a change to one has to match the other.
- **Workspaces.** `workspaces.workspace_of` names a folder's workspace (§4.11): the innermost `[[workspace]]` root
  that holds its main checkout, else the default. `kb note`, `kb inbox` and the start hook's count use that
  workspace's inbox, and a `--project` folder in another workspace exits 2. The markers record the workspace with the
  project, since one repo cloned into two has one project id. The hooks' "is kb set up" check looks for any
  workspace's inbox without running git, since the stop hook must ask before git can hang, and a config they can't
  read leaves them on the default workspace, while `kb note` stops and names it. A `--machine` note goes into every
  workspace that shares machine notes, one copy per inbox with one id, and its resolution into each copy still open.
  `kb ingest` and `kb lint` work on one workspace (`--workspace default|ROOT`, else the current folder's): its inbox,
  wiki, worktree, lock, allow list and backend all come from the `Workspace`. `kb doctor` sets up every workspace: its
  inbox, the sandboxes' write lists, a timer pair per workspace with a project allowed, `fabricd.service` and
  `agentsview.service` once any workspace allows one, and its wiki's rows.
  `kb setup` asks the workspaces' roots, allow lists, backends and machine-note sharing, and the hooks, through an
  `setup.Asker`, then writes them with `config.record_workspaces` and runs `kb doctor --fix`. Tests answer through a
  scripted asker; `asker.py` wraps `questionary`, which only `kb setup` imports.
- **Who signs a note.** `agents.detect_agent` depends on whether an agent's variable is set. With one, an `--agent`
  naming a tool wins, because an agent started by another inherits its variables, and otherwise the variable does. With
  none, an `--agent` naming Copilot CLI or Cursor CLI wins, then the hooks' markers, then any other `--agent`. `kb`
  knows no variable for those two, so the hooks keep one marker per session in `~/.local/share/agent-fabric/hooks/`,
  which `hooks.py` reads. The same markers limit the stop question to once per session and give `kb doctor` its "last
  ran".
- **Hooks.** kb-go's `internal/hook` runs at each hook (`kb-go hook`, §6) and knows each agent's events and output
  format; it keeps the Python hook's contract byte for byte, and `tests/test_hook.py` runs on the binary, with the
  clock in `KB_NOW`. `hookfiles.py` installs kb's entries in each agent's hooks file, which run `kb-go` by name,
  recognises them by their command (`kb-go hook`, or an earlier kb's `kb hook`), and keeps every other entry.
- **Ingest.** `ingest.py` runs §4.7's steps, and the model answers only through `backends.Backend`: `CodexBackend` or
  `ClaudeBackend`, by the workspace's `backend`. `decisions.py` turns answers into one action, `evidence.py` reads a
  note's refs and the digest of the session it was left in (from the wiki's `main`, matched by the session id the note
  carries), `secretgate.py` redacts and scans, `pages.py` is the page format and `manifests.py` records what each
  branch took. `lint.py` is `kb lint`, and ingest runs it too. A digest is evidence only, never a claim (§4.7). After
  each run but a dry one, `searchindex.update` brings the workspace's search index up to date (§4.9).
- **`kb doctor`.** `doctor.py` gathers one `report.Row` per check, with `sandboxes.py` and `hookfiles.py` covering the
  agents' settings, `timer.py` the systemd units that run `kb ingest` daily, `fabricd_unit.py` fabricd's and
  `agentsview_unit.py` agentsview's (a probe picks a user or a system unit), and
  `report.py` renders one TOON document. It reads kb's config once and hands that `Config` down, so its rows can't
  disagree over a file edited mid-run; only recording `--hooks` reads it again, to edit the file as it is. It writes
  TOON by hand: `toon-format` is a dev dependency that tests use as an independent decoder. `questionary` is a runtime
  dependency only for `kb setup`.
- **Capture.** `capture.py` is the `CaptureSource` that fabricd reads sessions through, and `AgentsviewSource`
  implements it over agentsview's API, with `httpx`, `httpx-sse` and `pydantic` (§6). Its models keep agentsview's
  fields; `normalize.py` turns them into events (§4.2). The tests serve responses recorded from
  agentsview at the pin, scrubbed, through a fake agentsview. Each recorded response is checked against the pinned
  spec, cut down by `scripts/agentsview-openapi.py`, which a pin bump reruns: a test fails while the two differ.
  `copilot.py` is Copilot CLI's own `CaptureSource` over its session folders, since agentsview fails Copilot under a
  read-only home (§4.1). It reads `events.jsonl` the way agentsview does, and its tests compare the two readings of
  the live check's Copilot session. `cursor.py` is Cursor CLI's, over its chat folders: it reads each `store.db` in
  place, writing nothing beside it, and times the messages from Cursor's turn index. Its fixture is a synthetic
  recording scrubbed by `scripts/cursor-fixture.py`; the tests build other stores themselves. What the two readers
  share, such as a session's id and a transcript from an ordinal, is in `sessionfolders.py`.
- **Normalizing.** `normalize.events` turns a session's messages into §4.2's events, one per message, each tool call
  an action with a kind, a command, an exit code and whether it failed. A table per agent (`ACTIONS`) says where it
  keeps its command and exit code; Codex's code-mode scripts split into one action per call inside. The tests run the
  recorded sessions through it, Copilot's through both sources.
- **Tracking.** `tracker.Tracker` follows sessions through their sources (§4.3): `poll` lists them and reads the
  whole transcript of each whose listing changed, `tick` reads one whose watch fired, and both settle turn ends and
  finalizations against the clock they're given. The listing stored with a session is what says to read it again.
  Its rows and the changes it notices live in `state.db`; `tracker.run` drives it, with the sources read in a worker
  thread.
- **Digests.** `digest.render` turns a session's messages and git snapshots into §4.4's Markdown, a pure function
  with no clock, so a session renders the same bytes each time; `digest.path` names its file. `snapshot.take` reads
  a session's folder through git, read-only; which commits are the session's is §4.4's Git snapshots.
  `writer.write` redacts a digest and puts it in its workspace's wiki, quarantine or local folder by §4.5's allow
  list and gitleaks; it commits in the wiki's own checkout, the user's too, only while that is clean on `main`.
  `digester.Digester` follows the tracker's changes from its own place in `state.db`: snapshots at a session's start
  and turn ends, and its digest written at each finalization, retried while it can't be. A step that wrote digests
  then brings each of their workspaces' search index up to date (`searchindex.update`, §4.9).
- **Rules and loops.** `rules.flags` is §4.8's rules but `docs-drift`, which `rules.docs_drift` gives for a
  session's end; each is a pure function of a session's events and its snapshot's diff (with its untracked files,
  `snapshot.with_untracked`), given a reader for the checkout's files (`snapshot.read_file`, which follows no link)
  and gitleaks. The digester runs the transcript's rules at each change it follows and the checkout's on each
  snapshot it takes, and `loops.Loops` keeps the flags and the loops they open, close and reopen in `state.db`. It imports
  nothing of capture's, so `cli.py` lists them (`kb loops`) without loading pydantic; kb-go's `open_loops` and
  `catchup` run `kb loops`.
- **kb-go.** The part of kb written in Go, in `go/` (§6): `cmd/kb-go` is the binary, `internal/cli.Run` its entry,
  and `kb` hands it the commands in `cli.GO_COMMANDS` by exec, the `kb-go` beside it first. `internal/kbmcp` is `kb
  mcp` (§4.9); what Go doesn't read yet it asks the Python `kb` beside `kb-go`, so `list_notes` is `kb inbox`, and a
  workspace's folders come from `kb paths`. `internal/pages` is a workspace's page layout, which `get_page` and the
  search index both read through; `internal/index` is that index, `index.db`, which each search brings up to date,
  and so does `kb-go index`, which the writers run with the paths `kb paths` would give, as kb hands it no command. Its
  tests call each tool through an MCP client over the SDK's in-memory transport, with a stand-in `kb`, and
  `cmd/kb-go`'s test runs the test binary as `kb-go` over stdio. `hook` runs first in `main`, before anything that can
  fail; `internal/paths`, `gitinfo`, `workspace` and `notes` read paths, git, the `[[workspace]]` roots and notes as
  their Python twins do, and `internal/pyjson` writes JSON as `json.dumps` does. The pytest fixture builds kb-go from
  the tree under test, so `pytest` needs Go.
- **The panel.** `internal/panel` is `kb-go panel` (§4.8): `store.go` reads its view from `state.db` read-only, and
  writes it only to dismiss a loop; `settings.go` reads `[panel] listen` (one address or a list) and `hosts`, which
  `config.panel_settings` checks the same way for `kb doctor`; `server.go` serves each address only to the host
  names those give it, and a dismiss only from the panel's own page; `events.go` tells the page to read itself again
  when `state.db` changes. The digester writes the `drafts` it shows. `board.go` is the `/tasks` board (§4.12), with
  its template in `tasks.html`, over every workspace that `internal/workspace.Every` names; `list.go` groups a lane's
  cards by project and splits a title's label and key for show; and `files.go` serves an attachment; a loop's mark
  reads its own workspace's cards. `waiting.go` is the `/waiting` page over `internal/waiting`, the one reader of
  what waits on the user (ingest branches, quarantined digests, green pull requests through `gh`, paused flows
  through `ship-flow runs --json`, old status notes), which `kb catchup` ends with too, over its own workspace; its
  tests give stand-in `gh` and `ship-flow` programs, and `tests/test_digester.py`'s home puts failing ones on PATH so
  no test asks GitHub. `tests/test_panel.py` runs the binary over HTTP on a `state.db` the real tracker
  and digester write, and `tests/test_board.py` on cards `kb task add` writes in two workspaces. `fabricd_unit.py`
  writes both units, fabricd's and `fabric-panel.service`, from a `Service` each.
- **Task cards.** `internal/tasks` is the one writer of a workspace's `tasks/` (§4.12), which `kb task` and the
  panel's board use: `card.go` is the `fabric.task/1` format, `store.go` lists, adds, moves (the board's with the
  version of the card it showed), comments (with the checks both callers share) and attaches under a card's lock, and
  opens an attachment for the board, and `safe.go` opens every file through `x/sys/unix`'s `*at` calls with `O_NOFOLLOW` and checks
  what it opened, since an agent can write any file there. `internal/cli/task.go` is the command, and
  `internal/kbmcp/tasks.go` its reads, which `list_tasks` and `get_task` serve as they are, and which ask the Python
  `kb` for the folder (`kb paths`) and a write's signature (`kb sign`, which refuses `panel`), and the loop
  `--from-loop` takes (`kb loopcard`, so `state.db` keeps one reader). `kb doctor` gives each workspace a `tasks` row and puts the folder on the
  sandboxes' write lists with its inbox. The store's tests stage each case the design's reviews named;
  `internal/cli/task_test.go` runs the command with a stand-in `kb`, and `tests/test_task.py` end to end. The
  Python `kb note --task` writes no card itself: it runs `kb-go task comment`, found as `main` finds kb-go.
- **Lane changes posted.** `internal/notify` posts a card's lane change to `[notify] url` (§4.12): `settings.go`
  reads the table, `notify.go` signs and sends one post, and `deliver.go` waits `Settle`, reads the card again and
  sends only where it's still in the event's lane, logging a failure to `notify.log`. `kb task add` and `move` hand
  the event to `kb-go notify`, a detached child that `start.go` starts, so the command never waits. The board's move
  delivers it from a goroutine. A store's move gives the lane the card was in. Go tests post to `httptest`, and
  `tests/test_notify.py` and `tests/test_board.py` to a fake receiver on 127.0.0.1, which the address rule allows
  without a switch.
- **fabricd.** `fabricd.start` is the process (`fabricd` on PATH): it reads `[agentsview] port` and `[sessions]
  idle_minutes` once, takes `fabricd.lock` beside `state.db` so that one runs per data folder, and runs `fabricd.serve`
  until SIGTERM or SIGINT, which waits for the step under way; a second signal ends it at once. The tracker and the
  digester each get their own sources. `serve` runs `tracker.run` and `digester.run` together, each change the tracker records
  waking the digester; either failing stops both, for the service manager to restart. Tests drive `serve` on a fixed
  clock, and `start` with a made-up feed and a real signal. `kb doctor --fix` installs its unit (`fabricd_unit.py`).

These hold across the code:

- A hook never breaks a session: on any error it prints nothing and exits 0.
- The start hook's reminder carries a count and the project id, and the stop hook's question is a fixed string. Note
  text reaches an agent only through `kb inbox` and kb-go's tools (a filed note is a page), each under an untrusted
  header.
- No model text reaches a claim: `kb` files the note's own text, and a claim's lines never change once filed.
- A note is untrusted. Its refs are read only from git objects of its own project, and its text is escaped when filed.
  A bad note fails by itself, and the run files the others.
- Ingest fails closed: if gitleaks can't vouch for a text, the run stops before any model sees it. A file is redacted
  and scanned whole before it's cut to an excerpt, because a cut can hide what makes a secret recognisable.
- `kb doctor` only reads, unless given `--fix`. `--fix` edits the user's agent settings and keeps everything else in
  them. A file it can't edit safely gets a `problem` row with a step for the user, and stays as it is. kb's own config
  is edited the same way: only kb's lines change, and only where the result reads back as intended.
- `src/agent_fabric/skills/kb-note/SKILL.md` is the one copy of the skill. `kb doctor` compares the installed copies
  byte for byte with its own package's copy, so after an edit only `uv run kb doctor` shows `outdated`. The `kb` on
  PATH says `ok` until `scripts/install.sh` runs again.
- This repo is public, so test fixtures are synthetic or scrubbed recordings.

## Dependencies

The vet gate fails any version published less than 14 days ago. `exclude-newer` in `pyproject.toml` holds uv to an
older PyPI snapshot. To upgrade, move that date forward, keeping it at least 14 days back, then run `uv lock --upgrade`:
moving the date alone changes no versions, and the checks still pass. `uv tool install` ignores both the lock and
that date, so `scripts/install.sh` passes the lock's versions to it as constraints.
