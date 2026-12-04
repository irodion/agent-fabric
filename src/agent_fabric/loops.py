"""Open loops and the flags behind them, in `state.db` (docs/design.md §4.8).

A flag is what a rule found in a session; a loop is the key `(workspace, project, rule, subject)` that the flags of
the rules marked "opens loop" share, whichever session or agent raised them. A flag's text is the agent's, so it's
redacted and cut before it's kept, and listed only under an untrusted header. A claim's loop closes when its own
session's tests later pass; every other loop only when a person dismisses it, as whether a marker is gone from every
checkout it was in is more than kb can see. A loop closed or dismissed reopens on another session's flag; a dismissed
claim never does, as only its own session can raise it.
"""

import json
import sqlite3
from collections.abc import Sequence
from dataclasses import asdict, dataclass, field, replace
from datetime import UTC, datetime
from pathlib import Path

from agent_fabric.secretgate import redact

MAX_LINE = 200  # characters of a marked line or a command a rule keeps
MAX_TEXT = 300  # characters of a flag's subject and detail kept
LOOP_RULES = frozenset(  # the rules whose flags open a loop (§4.8)
    {
        "test-disabled",
        "test-focused",
        "test-weakened",
        "lint-suppressed",
        "debt-marker",
        "safety-bypass",
        "claimed-success",
        "docs-drift",
    }
)

SCHEMA = """
CREATE TABLE IF NOT EXISTS flags (
    id INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL,
    agent TEXT NOT NULL,
    workspace TEXT NOT NULL,      -- its root, '' for the default workspace
    project TEXT NOT NULL,
    rule TEXT NOT NULL,
    subject TEXT NOT NULL,        -- redacted, like the detail
    detail TEXT NOT NULL,         -- where it fired: a file and line with the line's text, or the command
    ordinal INTEGER NOT NULL,     -- its evidence, in the session
    at TEXT NOT NULL,             -- in UTC, when kb first saw it
    once TEXT NOT NULL,           -- '' but for a claim, each its own: its ordinal
    UNIQUE (session_id, rule, subject, once)  -- a session's diff shows a marker at each turn end: kept once
);
CREATE INDEX IF NOT EXISTS flags_by_key ON flags (workspace, project, rule, subject);  -- a loop's evidence
CREATE INDEX IF NOT EXISTS flags_by_time ON flags (at, id);  -- the panel's feed, newest first (§4.8)
CREATE TABLE IF NOT EXISTS loops (
    id INTEGER PRIMARY KEY,
    workspace TEXT NOT NULL,
    project TEXT NOT NULL,
    rule TEXT NOT NULL,
    subject TEXT NOT NULL,
    opened_in TEXT NOT NULL,      -- the session whose flag opened it
    status TEXT NOT NULL,         -- open | closed | dismissed
    changed_at TEXT NOT NULL,     -- in UTC: when it opened, closed or was dismissed last
    reason TEXT,                  -- the agent's stated reason, a verbatim quote, once the SLM links one
    UNIQUE (workspace, project, rule, subject)
);
CREATE TABLE IF NOT EXISTS drift (
    session_id TEXT PRIMARY KEY,
    found TEXT NOT NULL           -- JSON: its docs-drift flags at its latest snapshot, raised once it finalizes
);
"""


@dataclass(frozen=True)
class Flag:
    """What a rule found (`rules.flags`)."""

    rule: str
    subject: str  # the loop's key within its project and rule (§4.8)
    detail: str  # where it fired: a file and line with the line's text, or the command
    ordinal: int  # the message that is its evidence
    file: str = ""  # the file a rule on the diff found it in; '' for a command or a claim
    # the whole line or command it was found in, uncut, for gitleaks to vet before it's kept (§7); never kept itself
    source: str = field(default="", compare=False, repr=False)


def normalised(text: str) -> str:
    """A line or a command as a flag keeps it: redacted whole, as a cut can hide what makes a secret recognisable
    (§7), then its whitespace collapsed, as lines move and get reindented, and cut."""
    return " ".join(redact(text).split())[:MAX_LINE]


def open_state(path: Path, *, write: bool = False) -> sqlite3.Connection:
    """`state.db` for kb's commands: read-only to list, as from an agent's sandbox, which can't write it. With no
    `-wal` beside it, no writer has it open, and SQLite would have to make the `-shm` file that a folder it can't
    write refuses, so it's read as immutable."""
    idle = not path.with_name(path.name + "-wal").exists()
    target = str(path) if write else f"{path.as_uri()}?{'immutable=1' if idle else 'mode=ro'}"
    db = sqlite3.connect(target, uri=not write, timeout=30)
    db.row_factory = sqlite3.Row
    return db


@dataclass(frozen=True)
class Seen:
    """The session a flag came from, and what it did that closes loops."""

    session_id: str
    agent: str
    workspace: str  # its root, '' for the default workspace
    project: str
    passed: int | None = None  # where its last test run passed: that run's ordinal


@dataclass(frozen=True)
class Evidence:
    session_id: str
    agent: str
    ordinal: int
    detail: str
    at: datetime


@dataclass(frozen=True)
class Loop:
    id: int
    rule: str
    subject: str
    status: str
    evidence: tuple[Evidence, ...]


class Loops:
    def __init__(self, db: sqlite3.Connection) -> None:
        """On `state.db`, the tracker's connection or one of its own; read-only for listing."""
        self._db = db

    def create(self) -> None:
        self._db.executescript(SCHEMA)

    def observe(self, seen: Seen, found: Sequence[Flag], now: datetime) -> None:
        """A session's flags: the loops they open or attach to, then those its tests close. In that order, as one
        read of a transcript can hold a claim and the passing run after it."""
        self.create()
        stamp = now.astimezone(UTC).isoformat()
        with self._db:
            for flag in found:
                self._record(seen, flag, stamp)
            self._close(seen, stamp)

    def keep_drift(self, session_id: str, found: Sequence[Flag]) -> None:
        """The session's `docs-drift` flags at a snapshot, while its checkout is still its own: at its end, the
        checkout may have moved on."""
        with self._db:
            self._db.execute(
                "INSERT OR REPLACE INTO drift (session_id, found) VALUES (?, ?)",
                (session_id, json.dumps([asdict(replace(flag, source="")) for flag in found])),
            )

    def drift(self, session_id: str) -> list[Flag]:
        row = self._db.execute("SELECT found FROM drift WHERE session_id = ?", (session_id,)).fetchone()
        return [Flag(**values) for values in json.loads(row["found"])] if row else []

    def dismiss(self, loop_id: int, workspace: str, now: datetime) -> bool:
        """Dismissed by a person: False where the workspace has no such loop."""
        with self._db:
            done = self._db.execute(
                "UPDATE loops SET status = 'dismissed', changed_at = ? WHERE id = ? AND workspace = ?",
                (now.astimezone(UTC).isoformat(), loop_id, workspace),
            )
        return done.rowcount == 1

    def one(self, loop_id: int, workspace: str) -> dict[str, object] | None:
        """A loop of the workspace, as `kb loop show` gives it for a card (docs/design.md §4.12); None without one."""
        row = self._db.execute(
            "SELECT id, project, rule, subject, status FROM loops WHERE id = ? AND workspace = ?",
            (loop_id, workspace),
        ).fetchone()
        return dict(row) if row else None

    def listed(self, workspace: str, project: str, *, everything: bool = False) -> list[Loop]:
        """The project's open loops in the workspace, oldest first; with `everything`, closed and dismissed too."""
        rows = self._db.execute(
            "SELECT * FROM loops WHERE workspace = ? AND project = ?"
            + ("" if everything else " AND status = 'open'")
            + " ORDER BY id",
            (workspace, project),
        ).fetchall()
        return [
            Loop(row["id"], row["rule"], row["subject"], row["status"], tuple(self._evidence(row))) for row in rows
        ]

    def flags(self, workspace: str, project: str, limit: int = 20) -> list[tuple[str, Evidence]]:
        """The project's latest flags of the rules that open no loop, newest last."""
        rows = self._db.execute(
            "SELECT * FROM flags WHERE workspace = ? AND project = ? AND rule NOT IN ("
            + ",".join("?" * len(LOOP_RULES))
            + ") ORDER BY at DESC, id DESC LIMIT ?",
            (workspace, project, *sorted(LOOP_RULES), limit),
        ).fetchall()
        return [(row["rule"], _evidence(row)) for row in reversed(rows)]

    def _evidence(self, loop: sqlite3.Row) -> list[Evidence]:
        rows = self._db.execute(
            "SELECT * FROM flags WHERE workspace = ? AND project = ? AND rule = ? AND subject = ? ORDER BY at, id",
            (loop["workspace"], loop["project"], loop["rule"], loop["subject"]),
        )
        return [_evidence(row) for row in rows]

    def _record(self, seen: Seen, flag: Flag, stamp: str) -> None:
        subject, detail = _kept(flag.subject), _kept(flag.detail)
        once = str(flag.ordinal) if flag.rule == "claimed-success" else ""
        added = self._db.execute(
            "INSERT OR IGNORE INTO flags"
            " (session_id, agent, workspace, project, rule, subject, detail, ordinal, at, once)"
            " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
            (
                seen.session_id,
                seen.agent,
                seen.workspace,
                seen.project,
                flag.rule,
                subject,
                detail,
                flag.ordinal,
                stamp,
                once,
            ),
        ).rowcount
        if flag.rule not in LOOP_RULES:
            return
        key = (seen.workspace, seen.project, flag.rule, subject)
        row = self._db.execute(
            "SELECT id, status FROM loops WHERE workspace = ? AND project = ? AND rule = ? AND subject = ?", key
        ).fetchone()
        if row is None:
            self._db.execute(
                "INSERT INTO loops (workspace, project, rule, subject, opened_in, status, changed_at)"
                " VALUES (?, ?, ?, ?, ?, 'open', ?)",
                (*key, seen.session_id, stamp),
            )
            return
        # A session's rules run over its whole transcript each time, so its old flag says nothing new: reopened by
        # another session's flag, never a dismissed claim, as only its session raises one.
        reopens = added and not (row["status"] == "dismissed" and flag.rule == "claimed-success")
        if row["status"] != "open" and reopens:
            self._db.execute("UPDATE loops SET status = 'open', changed_at = ? WHERE id = ?", (stamp, row["id"]))

    def _close(self, seen: Seen, stamp: str) -> None:
        """A claim's loop, by a passing run after it in its own session: another session's tests, on another branch
        or from before the claim, say nothing of this one's work. Every other loop waits for a person."""
        if seen.passed is None:
            return
        claim = self._db.execute(
            "SELECT MAX(ordinal) FROM flags WHERE session_id = ? AND rule = 'claimed-success'", (seen.session_id,)
        ).fetchone()[0]
        if claim is not None and seen.passed > claim:
            self._db.execute(
                "UPDATE loops SET status = 'closed', changed_at = ? WHERE workspace = ? AND project = ?"
                " AND rule = 'claimed-success' AND opened_in = ? AND status = 'open'",
                (stamp, seen.workspace, seen.project, seen.session_id),
            )


def _kept(text: str) -> str:
    return redact(text)[:MAX_TEXT]


def _evidence(row: sqlite3.Row) -> Evidence:
    return Evidence(row["session_id"], row["agent"], row["ordinal"], row["detail"], datetime.fromisoformat(row["at"]))
