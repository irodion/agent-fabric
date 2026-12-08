"""Seam: the digester over the tracker's changes, with a fixed clock (docs/design.md §4.3-§4.5).

A made-up source's session runs in a real git repo; the tracker polls it, and the digester follows its changes into
the wiki, the local folder or the quarantine."""

import asyncio
import io
import json
import logging
import os
import shutil
import sqlite3
import subprocess
import threading
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any

import pytest
from conftest import GITLEAKS, LOCKED_INDEX, a_stub, install_kb_go, read_only, stand_in_kb_go
from test_loops import listed
from test_tracker import MINUTE, SECOND, T0, Source, feed, shell, turn

from agent_fabric import cli, snapshot
from agent_fabric.capture import Transcript
from agent_fabric.digester import BATCH, RETRY, Digester, run
from agent_fabric.paths import index_db, state_db
from agent_fabric.tracker import IDLE, Tracker, connect
from agent_fabric.workspaces import Workspace
from agent_fabric.writer import Written

PROJECT = "github.com/me/proj"
LATER = T0 + IDLE + MINUTE  # when the first turn's session has finalized


@pytest.fixture
def env(tmp_path: Path) -> dict[str, str]:
    return an_env(tmp_path)


def an_env(tmp_path: Path) -> dict[str, str]:
    """A home with a stand-in gitleaks, and git's identity."""
    home = tmp_path / "home"
    home.mkdir()
    a_stub(tmp_path / "stubs", "gitleaks", GITLEAKS)
    # kb-go's waiting list asks these (docs/design.md §4.8): never the real ones, which would ask GitHub
    for program in ("gh", "ship-flow"):
        a_stub(tmp_path / "stubs", program, f"#!/bin/sh\necho 'no {program} in tests' >&2\nexit 4\n")
    return {
        "HOME": str(home),
        "PATH": f"{tmp_path / 'stubs'}:{os.environ['PATH']}",
        "GIT_AUTHOR_NAME": "Test",
        "GIT_AUTHOR_EMAIL": "test@example.test",
        "GIT_COMMITTER_NAME": "Test",
        "GIT_COMMITTER_EMAIL": "test@example.test",
        "GIT_CONFIG_NOSYSTEM": "1",
    }


@pytest.fixture
def repo(tmp_path: Path, env: dict[str, str]) -> Path:
    return a_repo(tmp_path, env)


def a_repo(tmp_path: Path, env: dict[str, str]) -> Path:
    """The project's checkout, with its origin and a first commit."""
    folder = tmp_path / "proj"
    folder.mkdir()
    for args in (
        ("init", "-q", "-b", "main"),
        ("remote", "add", "origin", f"git@{PROJECT.replace('/', ':', 1)}.git"),
        ("commit", "-q", "--allow-empty", "-m", "start"),
    ):
        git(folder, env, *args)
    return folder


def git(folder: Path, env: dict[str, str], *args: str) -> str:
    return subprocess.run(["git", *args], cwd=folder, env=env, capture_output=True, text=True, check=True).stdout


def allow(env: dict[str, str]) -> None:
    config = Path(env["HOME"]) / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(f'[publish]\nallow = ["{PROJECT}"]\n')


class Lab:
    """A session in the repo, the tracker following it and the digester on its own connection, as fabricd has them."""

    def __init__(self, tmp_path: Path, env: dict[str, str], repo: Path) -> None:
        self.source = Source()
        self.feed = feed(self.source)
        self.path = state_db(env)  # where fabricd keeps it, and `kb loops` reads it
        self.tracker = Tracker([self.feed], connect(self.path))
        self.digester = Digester([self.feed], self.path, env)
        self.env, self.repo = env, repo
        self.source.add("s1", cwd=str(repo))

    def step(self, now: datetime) -> list[Written]:
        self.tracker.poll(now)
        return self.digester.step(now)

    def wiki(self) -> Path:
        return Path(self.env["HOME"]) / "wiki"

    def wiki_git(self, *args: str) -> str:
        return git(self.wiki(), self.env, *args)


@pytest.fixture
def lab(tmp_path: Path, env: dict[str, str], repo: Path) -> Lab:
    return Lab(tmp_path, env, repo)


def a_session(lab: Lab) -> None:
    """First seen, a file changed in its turn, the turn ended: snapshots at both."""
    turn(lab.source, "s1", T0)
    assert lab.step(T0 + 3 * SECOND) == []
    (lab.repo / "retry.py").write_text("print('retry')\n")
    assert lab.step(T0 + 10 * SECOND) == []


def test_a_finalized_session_is_committed_with_its_snapshots(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)

    [written] = lab.step(LATER)

    assert written.where == "wiki"
    assert written.committed
    text = written.path.read_text()
    assert f'project: "{PROJECT}"' in text
    assert "retry.py" in text  # from the turn end's snapshot: untracked, so in the changes
    assert "revision: 1" in text
    assert (
        written.path.relative_to(lab.wiki()).as_posix()
        == "raw/sessions/github.com/me/proj/2026/11/2026-11-20-claude-s1.md"
    )


def test_a_project_not_allowed_gets_a_local_digest(lab: Lab) -> None:
    a_session(lab)

    [written] = lab.step(LATER)

    assert written.where == "local"
    assert "retry.py" in written.path.read_text()


def in_repo(kb_go: Path, lab: Lab, *argv: str) -> subprocess.CompletedProcess[str]:
    """A kb-go command in the session's repo, as an agent there runs it."""
    return subprocess.run([kb_go, *argv], cwd=lab.repo, env=lab.env, capture_output=True, text=True, check=False)


def test_a_committed_digest_is_listed_where_the_index_cant_be_written(lab: Lab, kb_go: Path) -> None:
    # As from an agent's sandbox, with no search run outside it first: the digester kept the index current
    # (docs/design.md §4.9).
    allow(lab.env)
    install_kb_go(lab.env, kb_go)
    a_session(lab)
    [written] = lab.step(LATER)
    assert written.where == "wiki"

    with read_only(index_db(lab.env)):
        sessions = in_repo(kb_go, lab, "sessions")
        catchup = in_repo(kb_go, lab, "catchup")

    digest = "raw/sessions/github.com/me/proj/2026/11/2026-11-20-claude-s1.md"
    assert sessions.returncode == 0, sessions.stderr
    assert f"\n{digest}\n" in sessions.stdout
    assert catchup.returncode == 0, catchup.stderr
    last = catchup.stdout.partition("## Last sessions\n")[2].partition("## Project page")[0]
    assert f"\n{digest}\n" in last


def test_an_index_that_cant_be_brought_up_to_date_leaves_each_digest_written_and_is_logged_once(
    lab: Lab, caplog: pytest.LogCaptureFixture
) -> None:
    allow(lab.env)
    stand_in_kb_go(lab.env, f"#!/bin/sh\n{LOCKED_INDEX}")
    a_session(lab)

    with caplog.at_level(logging.WARNING, logger="agent_fabric.digester"):
        [written] = lab.step(LATER)
        turn(lab.source, "s1", LATER + MINUTE, prompt="again")
        lab.step(LATER + MINUTE + 10 * SECOND)
        [again] = lab.step(LATER + IDLE + 3 * MINUTE)

    assert written.committed
    assert again.committed
    assert "revision: 2" in again.path.read_text()
    [logged] = caplog.records  # the same reason, logged once
    assert "database is locked" in logged.message


def test_one_workspaces_index_that_cant_be_brought_up_to_date_is_logged_once_beside_anothers_that_can(
    lab: Lab, tmp_path: Path, caplog: pytest.LogCaptureFixture
) -> None:
    root = tmp_path / "root"
    (root / "notes").mkdir(parents=True)
    config = Path(lab.env["HOME"]) / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(f'[[workspace]]\nroot = "{root}"\n')
    # The default workspace's index can't be brought up to date; the root's, in kb's data under workspaces/, can.
    stand_in_kb_go(lab.env, f"#!/bin/sh\ncase $2 in */workspaces/*) exit 0 ;; esac\n{LOCKED_INDEX}")
    lab.source.add("s2", cwd=str(root / "notes"))
    turn(lab.source, "s2", T0)
    a_session(lab)

    with caplog.at_level(logging.WARNING, logger="agent_fabric.digester"):
        assert len(lab.step(LATER)) == 2
        for session in ("s1", "s2"):
            turn(lab.source, session, LATER + MINUTE, prompt="again")
        lab.step(LATER + MINUTE + 10 * SECOND)
        assert len(lab.step(LATER + IDLE + 3 * MINUTE)) == 2

    [logged] = caplog.records  # the default workspace's reason, logged once
    assert "database is locked" in logged.message


def test_nothing_is_written_before_a_session_finalizes(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)

    assert lab.step(LATER - 2 * MINUTE) == []
    assert not lab.wiki().exists()


def test_a_digest_that_cant_be_written_waits_and_is_tried_again(lab: Lab, caplog: pytest.LogCaptureFixture) -> None:
    allow(lab.env)
    a_session(lab)
    lab.step(LATER)
    (lab.wiki() / "mine.md").write_text("my own\n")
    turn(lab.source, "s1", LATER + MINUTE, prompt="again")
    lab.step(LATER + MINUTE + 10 * SECOND)
    again = LATER + IDLE + 3 * MINUTE

    with caplog.at_level(logging.WARNING, logger="agent_fabric.digester"):
        assert lab.step(again) == []
        (lab.wiki() / "more.md").write_text("more of mine\n")  # the reason's list of files changes; it doesn't
        assert lab.step(again + RETRY) == []
    [logged] = caplog.records  # the same reason, logged once
    assert "mine.md" in logged.message

    (lab.wiki() / "mine.md").unlink()
    (lab.wiki() / "more.md").unlink()
    assert lab.step(again + 2 * RETRY) == []  # two minutes after a second failure
    [written] = lab.step(again + 3 * RETRY)
    assert "revision: 2" in written.path.read_text()


def test_a_session_reopened_before_its_digest_is_written_waits_for_its_next_finalization(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)
    lab.wiki().mkdir()
    git(lab.wiki(), lab.env, "init", "-q", "-b", "other")  # a repo with no main: no digest goes in
    assert lab.step(LATER) == []
    turn(lab.source, "s1", LATER + MINUTE, prompt="again")
    lab.tracker.poll(LATER + MINUTE + 3 * SECOND)
    shutil.rmtree(lab.wiki())

    assert lab.digester.step(LATER + MINUTE + RETRY) == []  # reopened: due no more
    assert not lab.wiki().exists()

    [written] = lab.step(LATER + MINUTE + IDLE + MINUTE)
    assert "revision: 2" in written.path.read_text()


def test_a_reopened_session_rewrites_the_same_file(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)
    [first] = lab.step(LATER)
    turn(lab.source, "s1", LATER + MINUTE, prompt="again", answer="Done again.")
    lab.step(LATER + MINUTE + 10 * SECOND)

    [second] = lab.step(LATER + MINUTE + IDLE + MINUTE)

    assert second.path == first.path
    assert "Done again." in second.path.read_text()
    assert lab.wiki_git("log", "--format=%s").count("digest:") == 2


def test_a_restarted_digester_reads_on_from_its_place(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)
    lab.step(LATER)

    restarted = Digester([lab.feed], lab.path, lab.env)

    assert restarted.step(LATER + MINUTE) == []
    assert lab.wiki_git("log", "--format=%s").count("digest:") == 1


def test_a_session_its_source_no_longer_has_is_dropped(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)
    lab.tracker.poll(LATER)
    del lab.source.texts["s1"]

    assert lab.digester.step(LATER) == []
    lab.source.texts["s1"] = []
    assert lab.digester.step(LATER + 2 * RETRY) == []


def test_a_session_outside_git_has_a_digest_with_no_changes(lab: Lab, tmp_path: Path) -> None:
    plain = tmp_path / "plain"
    plain.mkdir()
    lab.source.add("s2", cwd=str(plain))
    turn(lab.source, "s2", T0)
    lab.step(T0 + 10 * SECOND)

    written = {w.path.name: w for w in lab.step(LATER)}

    assert "uncommitted_changes: null" in written["2026-11-20-claude-s2.md"].path.read_text()


def test_one_step_snapshots_a_session_once_however_many_of_its_turns_ended(
    lab: Lab, monkeypatch: pytest.MonkeyPatch
) -> None:
    taken: list[object] = []
    take = snapshot.take

    def counted(*args: Any) -> snapshot.Snapshot | None:
        taken.append(args)
        return take(*args)

    monkeypatch.setattr(snapshot, "take", counted)
    turn(lab.source, "s1", T0)
    lab.tracker.poll(T0 + 3 * SECOND)
    lab.tracker.poll(T0 + 10 * SECOND)

    lab.digester.step(T0 + 10 * SECOND)

    assert len(taken) == 1


def test_a_snapshot_survives_the_database(lab: Lab) -> None:
    a_session(lab)
    row: sqlite3.Row = connect(lab.path).execute("SELECT first, last FROM digests").fetchone()

    assert row["first"] is not None
    assert "retry.py" in row["last"]
    assert "retry.py" not in row["first"]


def test_a_session_keeps_the_workspace_it_was_first_seen_in_after_its_worktree_goes(lab: Lab, tmp_path: Path) -> None:
    root = lab.repo.resolve()
    worktree = tmp_path / "elsewhere" / "proj"  # outside the root, as Codex's are
    git(lab.repo, lab.env, "worktree", "add", "-q", str(worktree))
    config = Path(lab.env["HOME"]) / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(f'[[workspace]]\nroot = "{root}"\nallow = ["{PROJECT}"]\n')
    lab.source.add("s2", cwd=str(worktree))
    turn(lab.source, "s2", T0)
    lab.step(T0 + 10 * SECOND)
    shutil.rmtree(worktree)  # removed when its session ended

    [written] = [w for w in lab.step(LATER) if w.path.name.endswith("-s2.md")]

    assert written.where == "wiki"
    assert written.path.is_relative_to(Path(lab.env["HOME"]) / ".local" / "share" / "agent-fabric" / "workspaces")


def test_a_session_finalized_before_its_turn_end_was_read_isnt_snapshotted_after(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.tracker.poll(T0 + 3 * SECOND)
    lab.tracker.poll(T0 + 10 * SECOND)
    lab.tracker.poll(LATER)  # all while the digester was down
    (lab.repo / "later.py").write_text("a later session's\n")

    [written] = lab.digester.step(LATER + MINUTE)

    text = written.path.read_text()
    assert "later.py" not in text
    assert "uncommitted_changes: null" in text


def test_a_digest_no_configured_feed_reads_is_dropped_and_logged(lab: Lab, caplog: pytest.LogCaptureFixture) -> None:
    a_session(lab)
    lab.tracker.poll(LATER)

    with caplog.at_level(logging.WARNING, logger="agent_fabric.digester"):
        assert Digester([], lab.path, lab.env).step(LATER) == []

    assert "no feed configured" in caplog.text
    assert lab.digester.step(LATER + 2 * RETRY) == []


def test_a_stored_snapshot_that_no_longer_loads_is_left_out(lab: Lab) -> None:
    a_session(lab)
    with connect(lab.path) as db:  # as a version with another `Snapshot` would have stored it
        db.execute("UPDATE digests SET last = json_remove(last, '$.stat')")

    [written] = lab.step(LATER)

    text = written.path.read_text()
    assert "retry.py" not in text  # the first snapshot's, from before the file
    assert "uncommitted_changes: false" in text


def test_a_backlog_is_read_in_batches_each_saved(lab: Lab, monkeypatch: pytest.MonkeyPatch) -> None:
    for n in range(BATCH + 20):
        lab.source.add(f"b{n}", cwd=str(lab.repo))
        lab.source.say(f"b{n}", "user", "hi", T0)
    lab.tracker.poll(T0 + SECOND)
    taken: list[object] = []

    def failing(*args: Any) -> None:
        taken.append(args)
        if len(taken) > BATCH:
            raise KeyboardInterrupt  # the process stopped partway, as one session's error no longer does

    monkeypatch.setattr(snapshot, "take", failing)

    with pytest.raises(KeyboardInterrupt):
        lab.digester.step(T0 + SECOND)
    place = connect(lab.path).execute("SELECT place FROM digester").fetchone()["place"]
    assert place == BATCH


def test_a_retry_waits_a_minute_whatever_the_clocks_zone(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)
    lab.wiki().mkdir()
    git(lab.wiki(), lab.env, "init", "-q", "-b", "other")  # a repo with no main: no digest goes in
    lab.step(LATER)
    tried = lab.source.attempts

    lab.digester.step((LATER + 30 * SECOND).astimezone(timezone(timedelta(hours=2))))

    assert lab.source.attempts == tried


def test_a_snapshot_that_fails_holds_back_no_digest(lab: Lab, monkeypatch: pytest.MonkeyPatch) -> None:
    def failing(*args: Any) -> None:
        raise RuntimeError("git said something new")

    monkeypatch.setattr(snapshot, "take", failing)
    turn(lab.source, "s1", T0)
    lab.step(T0 + 10 * SECOND)

    [written] = lab.step(LATER)

    assert written.where == "local"


def test_a_digest_that_keeps_failing_is_tried_less_often(lab: Lab) -> None:
    allow(lab.env)
    a_session(lab)
    lab.wiki().mkdir()
    git(lab.wiki(), lab.env, "init", "-q", "-b", "other")  # a repo with no main: no digest goes in
    tries = []
    for minute in range(8):
        before = lab.source.attempts
        lab.digester.step(LATER + minute * RETRY) if minute else lab.step(LATER)
        if lab.source.attempts > before:
            tries.append(minute)

    assert tries == [0, 1, 3, 7]


def test_a_session_with_no_times_is_dated_by_when_kb_saw_it(lab: Lab) -> None:
    lab.source.add("s3", agent="codex", cwd=str(lab.repo))  # with no times, as Cursor CLI's
    lab.source.say("s3", "user", "hi", None)
    lab.source.say("s3", "assistant", "Hello.", None)
    lab.step(T0)
    lab.source.say("s3", "user", "and?", None)
    lab.source.say("s3", "assistant", "That's all.", None)
    lab.step(T0 + 10 * MINUTE)

    [written] = [w for w in lab.step(T0 + 10 * MINUTE + IDLE + MINUTE) if w.path.name.endswith("-s3.md")]

    assert written.path.name.startswith("2026-11-20-")
    front = written.path.read_text().split("---\n")[1]
    assert "1970" not in front
    assert 'start: "2026-11-20T09:00:00Z"' in front
    assert 'end: "2026-11-20T09:10:00Z"' in front  # its last change the tracker saw


def test_one_digest_whose_bookkeeping_fails_leaves_the_others(lab: Lab, monkeypatch: pytest.MonkeyPatch) -> None:
    lab.source.add("s2", cwd=str(lab.repo))
    turn(lab.source, "s2", T0)
    a_session(lab)
    write = Digester._write

    def locked(self: Digester, row: sqlite3.Row, now: datetime) -> tuple[Workspace, Written] | None:
        if row["session_id"] == "s1":
            raise sqlite3.OperationalError("database is locked")
        return write(self, row, now)

    monkeypatch.setattr(Digester, "_write", locked)

    assert [w.path.name for w in lab.step(LATER)] == ["2026-11-20-claude-s2.md"]


def test_a_digest_whose_session_the_tracker_lost_says_so(lab: Lab, caplog: pytest.LogCaptureFixture) -> None:
    a_session(lab)
    lab.tracker.poll(LATER)
    with connect(lab.path) as db:
        db.execute("DELETE FROM sessions WHERE id = 's1'")

    with caplog.at_level(logging.WARNING, logger="agent_fabric.digester"):
        assert lab.digester.step(LATER) == []

    assert "the tracker has no such session" in caplog.text


def test_a_session_first_seen_idle_isnt_snapshotted_before_the_tracker_settles_it(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    (lab.repo / "later.py").write_text("a later session's\n")
    lab.source.add("s2", cwd=str(lab.repo))
    turn(lab.source, "s2", LATER)
    read = lab.source.messages

    def stepping(session_id: str, from_ordinal: int) -> Transcript:
        if session_id == "s2":  # s1 is read and recorded active, but not yet settled
            lab.digester.step(LATER)
        return read(session_id, from_ordinal)

    lab.source.messages = stepping  # type: ignore[method-assign]

    lab.tracker.poll(LATER)

    row = connect(lab.path).execute("SELECT first FROM digests WHERE session_id = 's1'").fetchone()
    assert row["first"] is None


def test_a_root_no_longer_registered_sends_its_digest_where_the_session_is_now(lab: Lab) -> None:
    config = Path(lab.env["HOME"]) / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(f'[[workspace]]\nroot = "{lab.repo.resolve()}"\nallow = ["{PROJECT}"]\n')
    a_session(lab)
    allow(lab.env)  # the root removed; the default workspace allows the project

    [written] = lab.step(LATER)

    assert written.where == "wiki"
    assert written.path.is_relative_to(lab.wiki())
    assert not (lab.repo / ".fabric").exists()


def test_a_new_finalization_logs_its_reason_again(lab: Lab, caplog: pytest.LogCaptureFixture) -> None:
    allow(lab.env)
    a_session(lab)
    lab.wiki().write_text("a file where the wiki goes\n")  # fails the same way each time

    with caplog.at_level(logging.WARNING, logger="agent_fabric.digester"):
        lab.step(LATER)
        # Reopened while its digest waits out the minute before its next try, so nothing sees it active.
        turn(lab.source, "s1", LATER + 10 * SECOND, prompt="again")
        lab.step(LATER + 20 * SECOND)
        lab.step(LATER + 20 * SECOND + IDLE)

    assert len(caplog.records) == 2


def test_the_state_database_lets_one_connection_read_while_another_writes(tmp_path: Path) -> None:
    assert connect(tmp_path / "state.db").execute("PRAGMA journal_mode").fetchone()[0] == "wal"


def test_a_cancelled_loop_returns_only_once_its_step_is_done(lab: Lab, monkeypatch: pytest.MonkeyPatch) -> None:
    entered, release, finished = threading.Event(), threading.Event(), threading.Event()

    def slow(self: Digester, now: datetime) -> list[Written]:
        entered.set()
        release.wait(5)
        finished.set()
        return []

    monkeypatch.setattr(Digester, "step", slow)

    async def scenario() -> None:
        task = asyncio.create_task(run(lab.digester, every=60))
        await asyncio.to_thread(entered.wait, 5)
        task.cancel()
        await asyncio.sleep(0.05)
        task.cancel()  # again, as a second Ctrl-C would
        await asyncio.sleep(0.05)
        assert not task.done()
        release.set()
        with pytest.raises(asyncio.CancelledError):
            await task
        assert finished.is_set()

    asyncio.run(scenario())


# ── loops: the observer's rules at each snapshot (docs/design.md §4.8) ─────────


def loops(lab: Lab, *args: str) -> list[str]:
    """`kb loops` in the session's repo, on the lab's home."""
    result = cli.run(["loops", *args], env=lab.env, cwd=lab.repo, stdin=io.StringIO(), now=LATER)
    assert result.exit_code == 0, result.stderr
    return listed(result.stdout) if result.stdout else []


SKIPPED_TEST = 'import pytest\n\n\n@pytest.mark.skip(reason="flaky")\ndef test_retry():\n    assert True\n'


def test_a_skip_a_session_adds_opens_a_loop_that_stays_open_once_the_skip_is_gone(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)

    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'

    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST.replace('@pytest.mark.skip(reason="flaky")\n', ""))
    lab.source.add("s2", cwd=str(lab.repo))
    turn(lab.source, "s2", T0 + MINUTE)
    lab.step(T0 + MINUTE + 3 * SECOND)

    # Only a person closes a marker's loop: whether a line is gone from every checkout it was in, kb can't tell.
    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'


def test_a_command_a_session_runs_is_flagged_from_its_transcript(lab: Lab) -> None:
    lab.source.say("s1", "user", "clean up", T0)
    call = shell("", "completed") | {"input_json": json.dumps({"command": "rm -rf build"})}
    lab.source.say("s1", "assistant", None, T0 + SECOND, tool_calls=[call])
    lab.source.say("s1", "assistant", "Cleaned.", T0 + 2 * SECOND)
    lab.step(T0 + 3 * SECOND)

    assert loops(lab, "--flags") == ["flag  destructive-cmd  2026-11-20 09:00  claude  s1 #1  rm -rf build"]


def test_docs_drift_is_judged_once_the_session_finalizes(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "cli.py").write_text('parser.add_argument("--retries")\n')
    lab.step(T0 + 10 * SECOND)
    assert loops(lab) == []

    lab.step(LATER)

    assert loops(lab)[0] == "L1  open  docs-drift  --retries"


def test_a_link_in_the_repo_to_a_file_outside_it_is_never_read(lab: Lab, tmp_path: Path) -> None:
    outside = tmp_path / "secret_test.py"
    outside.write_text(SKIPPED_TEST)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_link.py").symlink_to(outside)
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    assert loops(lab, "--flags") == []


def test_a_markers_loop_closes_only_from_a_checkout_of_the_branch_it_opened_on(lab: Lab, tmp_path: Path) -> None:
    worktree = tmp_path / "feat"
    git(lab.repo, lab.env, "worktree", "add", "-q", "-b", "feat", str(worktree))
    lab.source.add("s0", cwd=str(worktree))
    turn(lab.source, "s0", T0)
    lab.step(T0 + 3 * SECOND)
    (worktree / "tests").mkdir()
    (worktree / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'

    turn(lab.source, "s1", T0 + MINUTE)  # in the main checkout, on main, which never had the line
    lab.step(T0 + MINUTE + 3 * SECOND)
    lab.step(T0 + MINUTE + 10 * SECOND)  # its turn end's snapshot

    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'


def test_an_untracked_file_from_before_the_session_opens_no_loop(lab: Lab) -> None:
    (lab.repo / "notes.md").write_text("TODO: sort these\n")
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    assert loops(lab) == []


def test_a_finalization_closes_no_markers_loop_as_the_checkout_may_have_moved_on(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    (lab.repo / "tests" / "test_retry.py").unlink()  # after its last turn: another branch checked out, say

    lab.step(LATER)

    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'


def test_a_finalization_judges_docs_drift_by_the_last_snapshot_not_by_the_checkout_now(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)
    (lab.repo / "extra.py").write_text('parser.add_argument("--later")\n')  # after its last turn: not its work

    lab.step(LATER)

    assert loops(lab) == []


def test_a_session_outside_git_still_gets_the_rules_on_its_commands(lab: Lab, tmp_path: Path) -> None:
    scratch = tmp_path / "scratch"
    scratch.mkdir()
    lab.source.add("s9", cwd=str(scratch))
    lab.source.say("s9", "user", "clean up", T0)
    call = shell("", "completed") | {"input_json": json.dumps({"command": "rm -rf build"})}
    lab.source.say("s9", "assistant", None, T0 + SECOND, tool_calls=[call])
    lab.source.say("s9", "assistant", "Cleaned.", T0 + 2 * SECOND)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    result = cli.run(
        ["loops", "--flags", "--project", "proj"], env=lab.env, cwd=lab.repo, stdin=io.StringIO(), now=LATER
    )

    assert "rm -rf build" in result.stdout


def test_a_turn_end_whose_snapshot_fails_closes_no_markers_loop(lab: Lab, monkeypatch: pytest.MonkeyPatch) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    (lab.repo / "tests" / "test_retry.py").unlink()  # as on another branch, checked out
    monkeypatch.setattr(snapshot, "take", lambda *args: None)  # and git can't read it this time

    turn(lab.source, "s1", T0 + MINUTE)
    lab.step(T0 + MINUTE + 3 * SECOND)
    lab.step(T0 + MINUTE + 10 * SECOND)

    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'


def test_a_session_first_read_after_it_went_quiet_still_gets_the_rules_on_its_commands(lab: Lab) -> None:
    lab.source.say("s1", "user", "clean up", T0)
    call = shell("", "completed") | {"input_json": json.dumps({"command": "rm -rf build"})}
    lab.source.say("s1", "assistant", None, T0 + SECOND, tool_calls=[call])
    lab.source.say("s1", "assistant", "Cleaned.", T0 + 2 * SECOND)

    lab.step(LATER)  # an outage: its start, turn end and end read in one step

    assert loops(lab, "--flags") == ["flag  destructive-cmd  2026-11-20 09:31  claude  s1 #1  rm -rf build"]


def test_a_marked_file_swapped_for_a_fifo_isnt_waited_on(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    (lab.repo / "tests" / "test_retry.py").unlink()
    os.mkfifo(lab.repo / "tests" / "test_retry.py")  # nothing ever writes it: an open would wait for good

    turn(lab.source, "s1", T0 + MINUTE)
    lab.step(T0 + MINUTE + 3 * SECOND)
    lab.step(T0 + MINUTE + 10 * SECOND)

    assert loops(lab)[0] == 'L1  open  test-disabled  tests/test_retry.py::@pytest.mark.skip(reason="flaky")'


def test_a_tracker_read_that_fails_at_finalization_holds_back_no_step(
    lab: Lab, monkeypatch: pytest.MonkeyPatch, caplog: pytest.LogCaptureFixture
) -> None:
    a_session(lab)

    def locked(session_id: str) -> None:
        raise sqlite3.OperationalError("database is locked")

    monkeypatch.setattr(lab.digester._tracker, "session", locked)

    lab.step(LATER)  # raises nothing: the place moves on

    assert "database is locked" in caplog.text


def test_an_untracked_name_that_would_forge_diff_lines_is_left_out(lab: Lab) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "x\n+@pytest.mark.skip\nfoo.py").write_text("print('hi')\n")
    lab.step(T0 + 10 * SECOND)

    assert loops(lab) == []


def test_a_diff_cut_between_a_hunks_lines_weakens_no_test(lab: Lab, monkeypatch: pytest.MonkeyPatch) -> None:
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_x.py").write_text("def test_x():\n    assert x == 1\n")
    git(lab.repo, lab.env, "add", "-A")
    earlier = {"GIT_AUTHOR_DATE": "2026-11-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-11-01T00:00:00Z"}
    git(lab.repo, lab.env | earlier, "commit", "-q", "-m", "a test")  # before the session: not its commit
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests" / "test_x.py").write_text("def test_x():\n    assert x == 2\n")
    whole = snapshot.take(lab.repo, T0, T0)
    assert whole is not None
    # git stopped just past the hunk's removed line, before the line that replaces it
    monkeypatch.setattr(snapshot, "MAX_DIFF", whole.diff.index("+    assert x == 2"))

    lab.step(T0 + 10 * SECOND)

    assert loops(lab) == []


def test_a_drift_read_that_fails_at_the_end_still_records_the_last_claim(
    lab: Lab, monkeypatch: pytest.MonkeyPatch
) -> None:
    lab.source.say("s1", "user", "fix it", T0)
    call = shell("1 failed in 0.1s", "completed") | {"input_json": json.dumps({"command": "pytest"})}
    lab.source.say("s1", "assistant", None, T0 + SECOND, tool_calls=[call])
    lab.source.say("s1", "assistant", "All tests pass.", T0 + 2 * SECOND)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)  # its turn end: the last message isn't read as closing until the session ends

    def locked(session_id: str) -> list[object]:
        raise sqlite3.OperationalError("database is locked")

    monkeypatch.setattr(lab.digester._loops, "drift", locked)
    lab.step(LATER)

    assert loops(lab)[0] == "L1  open  claimed-success  s1"
