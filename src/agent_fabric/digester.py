"""The digester: a digest for each session the tracker finalizes (docs/design.md §4.3-§4.5).

It reads the tracker's changes on from its own place in `state.db`. A session's folder is snapshotted through git when
it's first seen and at each of its turn ends, while the session is active, and the first and latest snapshots are kept
with it; its workspace is found once, when it's first seen. At each finalization its digest is rendered from the whole
transcript, read again, and those snapshots, and written where §4.5 says.

A digest that can't be written now stays due: the wiki not clean, gitleaks missing, its source not answering. It's
tried again a minute later, then two, doubling up to an hour, and each new reason is logged once. One whose session
reopened meanwhile waits for the next finalization; one whose source no longer has the session, or is no longer
configured, is dropped and logged.
"""

import asyncio
import json
import logging
import re
import sqlite3
from collections.abc import Callable, Mapping, Sequence
from contextlib import suppress
from dataclasses import asdict, fields
from datetime import UTC, datetime, timedelta
from functools import partial
from pathlib import Path
from typing import Any, NoReturn

from agent_fabric import digest, normalize, rules, searchindex, snapshot, writer
from agent_fabric.capture import CaptureError, Message, SessionMeta
from agent_fabric.config import read_config
from agent_fabric.loops import Flag, Loops, Seen
from agent_fabric.secretgate import GateUnavailable, findings, redact
from agent_fabric.snapshot import Snapshot
from agent_fabric.tracker import IDLE, POLL, Change, Feed, Tracked, Tracker, connect
from agent_fabric.wikirepo import GitError
from agent_fabric.workspaces import Workspace, workspace_of

log = logging.getLogger(__name__)

RETRY = timedelta(minutes=1)  # after a failed write, doubling with each failure since
MAX_RETRY = timedelta(hours=1)
BATCH = 100  # changes read, and their place saved, at a time: a backlog after an outage is worked through in parts
DEFAULT = ""  # the default workspace, in the `workspace` column
SUMMARY_LINE = 200  # characters of a draft's goal and test line kept for the panel
DRAFTS_KEPT = timedelta(days=1)  # how long a draft outlives its turn end: the panel lists the last day's sessions

SCHEMA = """
CREATE TABLE IF NOT EXISTS digester (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    place INTEGER NOT NULL        -- the last of the tracker's changes it has read
);
CREATE TABLE IF NOT EXISTS digests (
    session_id TEXT PRIMARY KEY,
    first_seen TEXT NOT NULL,     -- in UTC; the session's commits are those made since
    workspace TEXT,               -- its root, '' for the default; NULL until found
    first TEXT,                   -- its first snapshot, as JSON; NULL until one is taken
    last TEXT,                    -- its latest
    path TEXT,                    -- its digest's, fixed at the first write, so a reopened session keeps its file
    due INTEGER NOT NULL,         -- finalized, and its digest not written since
    retry_at TEXT,                -- in UTC: when to try a write that failed again
    failures INTEGER NOT NULL DEFAULT 0,  -- in a row
    error TEXT                    -- why the last failed, logged once
);
CREATE TABLE IF NOT EXISTS drafts (  -- the panel's, never committed (§4.3, §4.8)
    session_id TEXT PRIMARY KEY,
    at TEXT NOT NULL,             -- the turn end it was rendered at: its change's `at`, as the tracker wrote it
    goal TEXT NOT NULL,           -- its summary, redacted like its text: the first prompt's first line
    tests TEXT NOT NULL,          -- and the last test run's line, '' with none
    text TEXT NOT NULL            -- the digest as it would be written now, redacted
);
"""


class Digester:
    def __init__(self, feeds: Sequence[Feed], db: Path, env: Mapping[str, str], *, idle: timedelta = IDLE) -> None:
        """`db` is the tracker's `state.db`, which the digester opens on a connection of its own; `idle` is the
        tracker's."""
        self._idle = idle
        self._db = connect(db)
        self._loops = Loops(self._db)
        try:
            self._db.executescript(SCHEMA)
            self._loops.create()
        except BaseException:
            self._db.close()
            raise
        self._tracker = Tracker(feeds, self._db)  # only read: the sessions and their changes
        self._feeds = {feed.name: feed for feed in feeds}
        self._env = env
        self._gate_said: str | None = None  # why gitleaks couldn't scan, logged once
        self._index_said: dict[Workspace, str | None] = {}  # why each workspace's index last failed, logged once

    def step(self, now: datetime) -> list[writer.Written]:
        """Follow the changes recorded since the last step, then write what's due."""
        now = now.astimezone(UTC)
        while changes := self._tracker.changes(self._place(), limit=BATCH):
            self._follow(changes, now)
        try:
            self._prune(now)
        except Exception:  # as on a database locked too long: the next step tries again
            log.exception("pruning the drafts failed")
        found = []
        wrote: dict[Workspace, None] = {}
        for row in self._due(now):
            try:
                if (done := self._write(row, now)) is not None:
                    workspace, written = done
                    found.append(written)
                    wrote[workspace] = None
            except Exception:  # its bookkeeping failed, as on a database locked too long: the others go on
                log.exception("digest of %s failed", row["session_id"])
        for workspace in wrote:
            self._index(workspace)
        return found

    def close(self) -> None:
        self._db.close()

    def _place(self) -> int:
        found = self._db.execute("SELECT place FROM digester").fetchone()
        return int(found["place"]) if found else 0

    def _follow(self, changes: list[tuple[int, Change]], now: datetime) -> None:
        wanted: dict[str, None] = {}  # snapshotted once a batch, however many turns ended since the last
        with self._db:
            for _, change in changes:
                # First seen by its first change, `started`, which is read before the session's others.
                self._db.execute(
                    "INSERT OR IGNORE INTO digests (session_id, first_seen, due) VALUES (?, ?, 0)",
                    (change.session_id, change.at.astimezone(UTC).isoformat()),
                )
                if change.kind in ("started", "turn_end"):
                    wanted[change.session_id] = None
        finalized = list(dict.fromkeys(change.session_id for _, change in changes if change.kind == "finalized"))
        for session_id in wanted:
            try:
                self._snapshot(session_id, now)
            except Exception:  # one session's mustn't hold the place, and every digest after it, back
                log.exception("snapshot of %s failed", session_id)
        ended = {change.session_id: change.at for _, change in changes if change.kind == "turn_end"}  # the latest
        for session_id, at in ended.items():
            try:
                self._draft(session_id, at)
            except Exception:  # as for a snapshot: the panel goes without, and nothing else waits
                log.exception("draft of %s failed", session_id)
        for session_id in finalized:  # the rules on the whole session, and the drift its last snapshot found
            try:
                session = self._tracker.session(session_id)
                if session is not None and session.state != "active":
                    self._observe(session, now, None, finalized=True)
            except Exception:  # one session's mustn't hold the place, and every digest after it, back
                log.exception("the rules on %s at its end failed", session_id)
        with self._db:
            for session_id in finalized:
                self._db.execute(
                    "UPDATE digests SET due = 1, retry_at = NULL, failures = 0, error = NULL WHERE session_id = ?",
                    (session_id,),
                )
            self._db.execute("INSERT OR REPLACE INTO digester (id, place) VALUES (1, ?)", (changes[-1][0],))

    def _snapshot(self, session_id: str, now: datetime) -> None:
        session = self._tracker.session(session_id)
        row = self._row(session_id)
        if session is None or row is None:
            return
        with suppress(Exception):  # a config that can't be read now: found at the write, which reports it
            self._workspace(session, row)
        # Finalized before this step read its turn end, as after an outage, or idle long enough to be, as one first
        # seen on fabricd's first start is while the tracker reads the others before settling it: the folder is no
        # longer its alone, as a later session may have changed it. The test is the tracker's own.
        idle = now - min(session.active_at, session.changed_at) >= self._idle
        if session.state != "active" or idle or session.cwd is None or not Path(session.cwd).is_dir():
            self._observe(session, now, None)  # its transcript is still its own
            return
        taken = snapshot.take(Path(session.cwd), now, datetime.fromisoformat(row["first_seen"]))
        if taken is not None:  # else outside git, or git couldn't read it: the next turn end tries again
            with self._db:
                self._db.execute(
                    "UPDATE digests SET first = COALESCE(first, ?), last = ? WHERE session_id = ?",
                    (_dump(taken), _dump(taken), session_id),
                )
        self._observe(session, now, taken)

    def _observe(self, session: Tracked, now: datetime, taken: Snapshot | None, *, finalized: bool = False) -> None:
        """The observer's rules (docs/design.md §4.8). Those on the transcript, read again whole, run every time;
        those on the checkout only on a snapshot this step took, `taken`, against the session's first, as what the
        checkout held then isn't the session's: a stored one may show another branch than the checkout's now. At its
        end the `docs-drift` flags its last snapshot found are raised too. One that fails is logged, and holds back
        neither its digest nor the others."""
        feed, row = self._feeds.get(session.feed), self._row(session.id)
        if feed is None or row is None:
            return
        try:
            first = _stored(row, "first")
            if first is None and row["first"] is not None:
                taken = None  # its start can't be told from its work: no rule on the diff, rather than blame it all
            workspace = self._workspace(session, row)
            meta = feed.source.session(session.id)
            said = [message for message in feed.source.messages(session.id, 0).messages if not message.is_system]
            found = normalize.events(meta, said)
            top = taken.top if taken else None
            not_its = frozenset(first.untracked) if first else frozenset()
            turn = rules.Turn(
                events=found,
                diff=snapshot.with_untracked(taken, leave_out=not_its) if taken else "",
                ordinal=found[-1].ordinal if found else 0,
                **({"read": partial(snapshot.read_file, top)} if top else {}),
                scan=self._scan,
                before=snapshot.whole_files(first) if first else None,
                not_its=not_its,
                ended=finalized,
            )
            seen = Seen(
                session.id,
                session.agent,
                workspace.key,
                session.project,
                passed=rules.passing_run(found),
            )
            self._loops.observe(seen, [*rules.flags(turn), *(self._drift(session.id) if finalized else ())], now)
            if taken is not None:
                self._loops.keep_drift(session.id, rules.docs_drift(turn))
        except Exception:
            log.exception("the rules on %s failed", session.id)

    def _drift(self, session_id: str) -> list[Flag]:
        """The `docs-drift` flags its last snapshot kept; none where they can't be read, which mustn't cost the
        session's other flags at its end."""
        try:
            return self._loops.drift(session_id)
        except Exception:
            log.exception("the docs-drift of %s at its end couldn't be read", session_id)
            return []

    def _scan(self, text: str) -> list[tuple[str, int]]:
        """gitleaks for the rules: `secret-candidate`, and the vetting of every flag's text. Where it can't run, it
        says why once and raises, so that the flags' text is withheld (§7)."""
        try:
            return findings(text, self._env)
        except GateUnavailable as error:
            if str(error) != self._gate_said:
                log.warning("gitleaks can't run: secret-candidate is off, and flags' text is withheld: %s", error)
                self._gate_said = str(error)
            raise

    def _workspace(self, session: Tracked, row: sqlite3.Row) -> Workspace:
        """Found once, while its folder is likeliest still there: a worktree removed when its session ends would
        place it in the default workspace."""
        if row["workspace"] is not None:
            root = Path(row["workspace"]) if row["workspace"] != DEFAULT else None
            if root is None or root in read_config(self._env).folders:
                return Workspace(root)
            # A root no longer registered: found again, as kb no longer keeps that root's wiki.
        found = workspace_of(Path(session.cwd), self._env) if session.cwd else Workspace(None)
        with self._db:
            self._db.execute(
                "UPDATE digests SET workspace = ? WHERE session_id = ?",
                (found.key, session.id),
            )
        return found

    def _due(self, now: datetime) -> list[sqlite3.Row]:
        return list(
            self._db.execute(
                "SELECT * FROM digests WHERE due = 1 AND (retry_at IS NULL OR retry_at <= ?) ORDER BY session_id",
                (now.isoformat(),),
            )
        )

    def _index(self, workspace: Workspace) -> None:
        """Its search index brought up to date with the digests just written, for a search that can't write it, as
        in an agent's sandbox (§4.9). A failure leaves every digest as written, and is logged once a reason for each
        workspace: the next write, or a search outside a sandbox, catches the index up."""
        why = searchindex.update(workspace, self._env)
        if why is not None and why != self._index_said.get(workspace):
            log.warning("the search index %s wasn't brought up to date: %s", workspace.index(self._env), why)
        self._index_said[workspace] = why

    def _write(self, row: sqlite3.Row, now: datetime) -> tuple[Workspace, writer.Written] | None:
        session_id = row["session_id"]
        session = self._tracker.session(session_id)
        if session is not None and session.state == "active":
            self._done(session_id)  # reopened: it finalizes again
            return None
        feed = self._feeds.get(session.feed) if session else None
        if session is None or feed is None:
            why = "the tracker has no such session" if session is None else "no feed configured reads it"
            log.warning("no digest for %s: %s", session_id, why)
            self._done(session_id)
            return None
        try:
            meta, messages = _transcript(feed, session, row)
            seen = datetime.fromisoformat(row["first_seen"])
            text = digest.render(
                meta, messages, _snapshots(row), project=session.project, revision=session.finalizations
            )
            workspace = self._workspace(session, row)
            if row["path"] is None:
                start = digest.started(meta, messages) or seen
                with self._db:
                    self._db.execute(
                        "UPDATE digests SET path = ? WHERE session_id = ?",
                        (digest.path(meta, session.project, start), session_id),
                    )
                row = self._row(session_id) or row
            written = writer.write(
                workspace, self._env, now, writer.Digest(text, row["path"], session.project, session.headless)
            )
        except Exception as error:  # whatever stops one digest mustn't stop the others
            if isinstance(error, CaptureError) and error.gone:
                log.warning("no digest for %s: its source no longer has it: %s", session_id, error)
                self._done(session_id)
            else:
                self._failed(row, now, error)
            return None
        self._done(session_id)
        log.info("digest of %s: %s %s", session_id, written.where, written.path)
        return workspace, written

    def _draft(self, session_id: str, ended: datetime) -> None:
        """The draft digest at the turn end at `ended`, for the panel (§4.3): only while the session is active, so a
        backlog read on fabricd's first start doesn't render one beside each digest, and not for a headless run, which
        the panel doesn't list. Local only, so redacted as a local digest is: its text after the renderer's cuts, with
        their known gap (§4.5); the goal and the test line whole before their own cut."""
        session, row = self._tracker.session(session_id), self._row(session_id)
        feed = self._feeds.get(session.feed) if session else None
        if session is None or row is None or feed is None or session.state != "active" or session.headless:
            return
        meta, messages = _transcript(feed, session, row)
        text = digest.render(meta, messages, _snapshots(row), project=session.project, revision=session.finalizations)
        summary = digest.summary(meta, messages)
        with self._db:
            self._db.execute(
                "INSERT OR REPLACE INTO drafts (session_id, at, goal, tests, text) VALUES (?, ?, ?, ?, ?)",
                (
                    session_id,
                    ended.isoformat(),  # its turn end's own text, which the panel joins it to that turn end by
                    redact(summary.goal)[:SUMMARY_LINE],
                    redact(summary.tests)[:SUMMARY_LINE],
                    redact(text),
                ),
            )

    def _prune(self, now: datetime) -> None:
        """The drafts of finished sessions with no change for a day go, as the panel lists only the last day's
        finished sessions, and every active one. Read first, so a step with none to prune takes no write lock."""
        cutoff = (now - DRAFTS_KEPT).isoformat()
        stale = (
            "FROM drafts WHERE at < ? "
            "AND NOT EXISTS (SELECT 1 FROM changes c WHERE c.session_id = drafts.session_id AND c.at >= ?) "
            "AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.id = drafts.session_id AND s.state = 'active')"
        )
        if self._db.execute(f"SELECT 1 {stale} LIMIT 1", (cutoff, cutoff)).fetchone() is None:
            return
        with self._db:
            self._db.execute(f"DELETE {stale}", (cutoff, cutoff))

    def _failed(self, row: sqlite3.Row, now: datetime, error: Exception) -> None:
        reason = f"{type(error).__name__}: {error}"
        if _gist(reason) != _gist(row["error"] or ""):
            log.warning("digest of %s waits: %s", row["session_id"], reason, exc_info=_unexpected(error))
        wait = min(RETRY * 2 ** min(row["failures"], 10), MAX_RETRY)
        with self._db:
            self._db.execute(
                "UPDATE digests SET retry_at = ?, failures = failures + 1, error = ? WHERE session_id = ?",
                ((now + wait).isoformat(), reason, row["session_id"]),
            )

    def _done(self, session_id: str) -> None:
        with self._db:
            self._db.execute(
                "UPDATE digests SET due = 0, retry_at = NULL, failures = 0, error = NULL WHERE session_id = ?",
                (session_id,),
            )

    def _row(self, session_id: str) -> sqlite3.Row | None:
        found: sqlite3.Row | None = self._db.execute(
            "SELECT * FROM digests WHERE session_id = ?", (session_id,)
        ).fetchone()
        return found


async def run(
    digester: Digester,
    *,
    wake: asyncio.Event | None = None,
    clock: Callable[[], datetime] = lambda: datetime.now(UTC),
    every: float = POLL,
) -> NoReturn:
    """A step every `every` seconds, or sooner when `wake` is set, as the tracker's `emit` can, so a turn end's
    snapshot is taken close to it. Steps run in a worker thread, one at a time, which the database goes with.
    Cancelled during a step, it returns once the step is done: a worker thread can't be stopped, and one still
    writing the database or committing to a wiki mustn't overlap a step started after."""
    wake = wake or asyncio.Event()
    while True:
        wake.clear()
        job = asyncio.ensure_future(asyncio.to_thread(lambda: digester.step(clock())))
        try:
            await asyncio.shield(job)
        except asyncio.CancelledError:
            while not job.done():  # cancelled again meanwhile, it still waits
                with suppress(asyncio.CancelledError):
                    await asyncio.wait([job])
            raise
        except Exception:
            log.exception("digester step failed")
        with suppress(TimeoutError):
            await asyncio.wait_for(wake.wait(), every)


def _transcript(feed: Feed, session: Tracked, row: sqlite3.Row) -> tuple[SessionMeta, list[Message]]:
    meta = feed.source.session(session.id)
    if meta.started_at is None:
        # No times at all, as from a source that keeps none: it began when kb first saw it, and ended at its last
        # change the tracker saw.
        seen = datetime.fromisoformat(row["first_seen"])
        meta = meta.model_copy(update={"started_at": seen, "ended_at": meta.ended_at or session.active_at})
    return meta, list(feed.source.messages(session.id, 0).messages)


def _gist(reason: str) -> str:
    """The reason without what's in brackets, such as the files a wiki has changed, which change between tries."""
    return re.sub(r"\([^)]*\)", "()", reason)


def _unexpected(error: Exception) -> bool:
    """Not one of the reasons `writer.write` and the sources give for a digest to wait: worth its traceback."""
    return not isinstance(error, GitError | GateUnavailable | OSError | ValueError | CaptureError)


def _snapshots(row: sqlite3.Row) -> list[Snapshot]:
    """The stored snapshots that still load: one stored by a version whose `Snapshot` differs is left out."""
    return [found for column in ("first", "last") if (found := _stored(row, column)) is not None]


def _stored(row: sqlite3.Row, column: str) -> Snapshot | None:
    """The snapshot in that column; None where there's none, or it doesn't load."""
    if row[column] is None:
        return None
    try:
        return _load(row[column])
    except (KeyError, TypeError, ValueError):
        return None


def _dump(taken: Snapshot) -> str:
    values: dict[str, Any] = asdict(taken)
    values |= {
        "at": taken.at.isoformat(),
        "worktree": str(taken.worktree) if taken.worktree else None,
        "main": str(taken.main) if taken.main else None,
        "top": str(taken.top) if taken.top else None,
    }
    return json.dumps(values)


def _load(text: str) -> Snapshot:
    values = json.loads(text)
    values.setdefault("top", None)  # stored before snapshots named their repo's top
    for field in fields(Snapshot):
        if isinstance(values[field.name], list):
            values[field.name] = tuple(values[field.name])
    values |= {
        "at": datetime.fromisoformat(values["at"]),
        "worktree": Path(values["worktree"]) if values["worktree"] else None,
        "main": Path(values["main"]) if values["main"] else None,
        "top": Path(values["top"]) if values["top"] else None,
    }
    return Snapshot(**values)
