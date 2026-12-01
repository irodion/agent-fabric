"""Seam: `kb-go panel` as a process, over HTTP, on a `state.db` that the real tracker, digester and loops write
(docs/design.md §4.8). The page is layout C1: the feed across the top, the sessions down the left, the chosen
session's loops, flags and draft beside them."""

import json
import subprocess
from collections.abc import Iterator
from dataclasses import dataclass
from datetime import datetime
from html.parser import HTMLParser
from pathlib import Path

import httpx
import pytest
from test_digester import LATER, Lab, a_repo, an_env, git
from test_tracker import SECOND, T0, shell, turn

LISTEN = '[panel]\nlisten = "127.0.0.1:0"\n'


class _Texts(HTMLParser):
    """The text inside each element that has an id, whitespace collapsed."""

    def __init__(self) -> None:
        super().__init__()
        self.open: list[tuple[str, str | None]] = []
        self.found: dict[str, list[str]] = {}

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        if tag in ("br", "input", "meta", "link"):
            return
        ident = dict(attrs).get("id")
        self.open.append((tag, ident))
        if ident:
            self.found.setdefault(ident, [])

    def handle_endtag(self, tag: str) -> None:
        while self.open:
            if self.open.pop()[0] == tag:
                break

    def handle_data(self, data: str) -> None:
        for _, ident in self.open:
            if ident:
                self.found[ident].append(data)


def texts(html: str) -> dict[str, str]:
    parser = _Texts()
    parser.feed(html)
    return {ident: " ".join(" ".join(parts).split()) for ident, parts in parser.found.items()}


@dataclass
class Panel:
    url: str
    process: subprocess.Popen[str]

    def html(self, session: str | None = None) -> str:
        done = httpx.get(self.url, params={"s": session} if session else None)
        assert done.status_code == 200, done.text
        return done.text

    def page(self, session: str | None = None) -> dict[str, str]:
        return texts(self.html(session))


def configure(lab: Lab, text: str) -> None:
    config = Path(lab.env["HOME"]) / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text((config.read_text() if config.exists() else "") + text)


@pytest.fixture
def lab(tmp_path: Path) -> Lab:
    """test_digester's: a made-up source's sessions in a real repo, the tracker and the digester following them."""
    env = an_env(tmp_path)
    return Lab(tmp_path, env, a_repo(tmp_path, env))


@pytest.fixture
def panel(lab: Lab, kb_go: Path) -> Iterator[Panel]:
    configure(lab, LISTEN)
    process = subprocess.Popen([str(kb_go), "panel"], env=lab.env, stderr=subprocess.PIPE, text=True)
    assert process.stderr is not None
    line = process.stderr.readline()
    assert line.startswith("kb panel: serving "), line
    try:
        yield Panel(line.removeprefix("kb panel: serving ").strip(), process)
    finally:
        process.terminate()
        process.wait(10)


def test_a_live_session_is_listed_and_a_headless_run_is_not(lab: Lab, panel: Panel) -> None:
    turn(lab.source, "s1", T0)
    lab.source.add("h1", cwd=str(lab.repo), entrypoint="sdk-cli")
    turn(lab.source, "h1", T0)
    lab.step(T0 + 3 * SECOND)

    page = panel.page()

    assert "github.com/me/proj" in page["live"]
    assert "claude" in page["live"]
    assert "s1" in page["live"]
    assert "h1" not in page["live"]


SKIPPED_TEST = 'import pytest\n\n\n@pytest.mark.skip(reason="flaky")\ndef test_retry():\n    assert True\n'


def other_repo(lab: Lab, name: str) -> Path:
    folder = lab.repo.parent / name
    folder.mkdir()
    for args in (
        ("init", "-q", "-b", "main"),
        ("remote", "add", "origin", f"git@github.com:me/{name}.git"),
        ("commit", "-q", "--allow-empty", "-m", "start"),
    ):
        git(folder, lab.env, *args)
    return folder


def a_skip_then_a_todo(lab: Lab) -> None:
    """s1 skips a test and finishes; s2, live, leaves a TODO; o1, in another project, skips one there."""
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    elsewhere = other_repo(lab, "other")
    lab.source.add("o1", cwd=str(elsewhere))
    turn(lab.source, "o1", T0 + 20 * SECOND)
    lab.step(T0 + 23 * SECOND)
    (elsewhere / "tests").mkdir()
    (elsewhere / "tests" / "test_other.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 30 * SECOND)
    lab.step(LATER)  # s1 and o1 finalize
    lab.source.add("s2", cwd=str(lab.repo))
    turn(lab.source, "s2", LATER)
    lab.step(LATER + 3 * SECOND)
    (lab.repo / "retry.py").write_text("# TODO: cap the backoff\n")
    lab.step(LATER + 10 * SECOND)


def test_a_session_shows_its_own_loops_and_those_carried_over_from_its_project(lab: Lab, panel: Panel) -> None:
    a_skip_then_a_todo(lab)

    page = panel.page("s2")

    assert "debt-marker" in page["own"]
    assert "# TODO: cap the backoff" in page["own"]
    assert "test-disabled" not in page["own"]
    assert "test-disabled" in page["carried"]
    assert '@pytest.mark.skip(reason="flaky")' in page["carried"]
    assert "test_other.py" not in page["carried"]  # another project's
    assert "debt-marker" not in page["carried"]


def test_the_feed_shows_every_projects_flags_and_turn_ends_newest_first(lab: Lab, panel: Panel) -> None:
    a_skip_then_a_todo(lab)

    feed = panel.page("s2")["feed"]

    todo, other, skip = (feed.index(text) for text in ("# TODO: cap the backoff", "test_other.py", "test_retry.py"))
    assert todo < other < skip  # s2's TODO, then o1's skip, then s1's
    assert "debt-marker" in feed
    assert "github.com/me/other" in feed
    assert feed.count("Turn end") == 3  # s1's, o1's and s2's
    assert feed.index("Turn end") < todo  # s2's, the newest, read with its TODO


def a_command(lab: Lab, sid: str, at: datetime, command: str) -> None:
    """A prompt, one shell command, and the agent's answer."""
    lab.source.say(sid, "user", "clean up", at)
    call = shell("ok", "completed") | {"input_json": json.dumps({"command": command})}
    lab.source.say(sid, "assistant", None, at + SECOND, tool_calls=[call])
    lab.source.say(sid, "assistant", "Done.", at + 2 * SECOND)


TOKEN = "ghp_" + "a" * 30
PYTEST_OUT = "F...\n=========== 1 failed, 3 passed in 0.12s ===========\n"


def a_failing_test_run(lab: Lab, sid: str, at: datetime) -> None:
    lab.source.say(sid, "user", f"Add retries to the client; the token is {TOKEN}", at)
    call = shell(PYTEST_OUT, "completed") | {"input_json": json.dumps({"command": "uv run pytest"})}
    lab.source.say(sid, "assistant", None, at + SECOND, tool_calls=[call])
    lab.source.say(sid, "assistant", "All tests pass.", at + 2 * SECOND)


def test_a_turn_end_leaves_a_redacted_draft_with_its_goal_and_last_test_run(lab: Lab, panel: Panel) -> None:
    a_failing_test_run(lab, "s1", T0)
    lab.step(T0 + 3 * SECOND)  # started
    lab.step(T0 + 10 * SECOND)  # its turn ended

    page = panel.page("s1")

    assert "Add retries to the client" in page["goal"]
    assert page["tests"] == "#1 pytest: failed (3 passed, 1 failed, 0 skipped)"
    assert "Prompts" in page["draft"]
    assert "Final message > All tests pass." in page["draft"]
    assert "[redacted]" in page["draft"]
    assert TOKEN not in panel.html("s1")


def test_a_session_first_seen_already_finished_has_no_draft(lab: Lab, panel: Panel) -> None:
    a_failing_test_run(lab, "s1", T0)
    lab.step(LATER)  # first seen idle, as on fabricd's first start: its turn end is read, then it finalizes

    page = panel.page("s1")

    assert "Add retries" not in page["detail"]
    assert "No draft" in page["draft"]


def test_a_session_shows_its_flags_that_open_no_loop(lab: Lab, panel: Panel) -> None:
    a_command(lab, "s1", T0, "git reset --hard origin/main")
    lab.source.add("s2", cwd=str(lab.repo))
    a_command(lab, "s2", T0, "rm -rf build")
    lab.step(T0 + 10 * SECOND)

    page = panel.page("s1")

    assert "destructive-cmd" in page["flags"]
    assert "git reset --hard origin/main" in page["flags"]
    assert "rm -rf" not in page["flags"]  # s2's
    assert "destructive-cmd" not in page["own"]  # opens no loop
