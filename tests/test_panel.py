"""Seam: `kb-go panel` as a process, over HTTP, on a `state.db` that the real tracker, digester and loops write
(docs/design.md §4.8). The page is layout C1: the feed across the top, the sessions down the left, the chosen
session's loops, flags and draft beside them."""

import json
import os
import re
import subprocess
import sys
import time
from collections.abc import Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from html.parser import HTMLParser
from pathlib import Path

import httpx
import pytest
from test_digester import LATER, SKIPPED_TEST, Lab, a_repo, an_env, git
from test_digester import loops as listed_loops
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

    @property
    def origin(self) -> str:
        return self.url.rstrip("/")

    def dismiss(self, loop: int, origin: str | None = None, host: str | None = None) -> httpx.Response:
        headers = {"Origin": self.origin if origin is None else origin} if origin != "" else {}
        if host:
            headers["Host"] = host
        return httpx.post(f"{self.origin}/loops/{loop}/dismiss", data={"s": "s2"}, headers=headers)


def configure(lab: Lab, text: str) -> None:
    config = Path(lab.env["HOME"]) / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text((config.read_text() if config.exists() else "") + text)


@pytest.fixture
def lab(tmp_path: Path) -> Lab:
    """test_digester's: a made-up source's sessions in a real repo, the tracker and the digester following them."""
    env = an_env(tmp_path)
    return Lab(tmp_path, env, a_repo(tmp_path, env))


@contextmanager
def started(lab: Lab, kb_go: Path, config: str = LISTEN) -> Iterator[Panel]:
    configure(lab, config)
    process = subprocess.Popen([str(kb_go), "panel"], env=lab.env, stderr=subprocess.PIPE, text=True)
    assert process.stderr is not None
    line = process.stderr.readline()
    assert line.startswith("kb panel: serving "), line
    try:
        yield Panel(line.removeprefix("kb panel: serving ").strip(), process)
    finally:
        process.terminate()
        process.wait(10)


@pytest.fixture
def panel(lab: Lab, kb_go: Path) -> Iterator[Panel]:
    with started(lab, kb_go) as running:
        yield running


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


def test_a_session_finished_in_the_last_day_is_listed_and_an_older_one_is_not(lab: Lab, panel: Panel) -> None:
    """On the real clock, which the panel reads: its sessions, messages and steps two hours ago, the others' days."""
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(LATER)  # s1 finalizes, days before now
    ago = datetime.now(UTC) - timedelta(hours=2)
    lab.source.add("s9", cwd=str(lab.repo))
    turn(lab.source, "s9", ago)
    lab.step(ago + 3 * SECOND)
    lab.step(ago + timedelta(hours=1))  # s9 finalizes an hour ago

    page = panel.page()

    assert "s9" in page["finished"]
    assert "s1" not in page["finished"]
    assert "s1" not in page["live"]


def other_repo(lab: Lab, name: str, parent: Path | None = None, owner: str = "me") -> Path:
    folder = (parent or lab.repo.parent) / name
    folder.mkdir(parents=True)
    for args in (
        ("init", "-q", "-b", "main"),
        ("remote", "add", "origin", f"git@github.com:{owner}/{name}.git"),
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


def loops(lab: Lab) -> list[str]:
    """`kb loops --all` in the project, as a person reads them."""
    return listed_loops(lab, "--all")


def test_dismissing_a_loop_closes_it_and_takes_it_off_the_page(lab: Lab, panel: Panel) -> None:
    a_skip_then_a_todo(lab)
    assert "L1  open  test-disabled" in loops(lab)[0]

    done = panel.dismiss(1)

    assert done.status_code == 303
    assert done.headers["Location"] == "/?s=s2"
    assert "L1  dismissed  test-disabled" in loops(lab)[0]
    assert "test-disabled" not in panel.page("s2")["carried"]


def test_dismissing_a_loop_again_returns_to_the_page(lab: Lab, panel: Panel) -> None:
    """A second click, or the browser sending the form again."""
    a_skip_then_a_todo(lab)
    assert panel.dismiss(1).status_code == 303
    before = loops(lab)

    done = panel.dismiss(1)

    assert done.status_code == 303
    assert done.headers["Location"] == "/?s=s2"
    assert loops(lab) == before


PYTEST_PASSED = "....\n=========== 4 passed in 0.12s ===========\n"


def test_a_closed_claim_dismissed_from_the_panel_ends_as_kb_loop_close_leaves_it(lab: Lab, panel: Panel) -> None:
    """As from a page read before it closed: the panel dismisses whatever the loop's state, as `kb loop close` does,
    so the claim no longer reopens on its session's next false claim (a cost accepted 2026-12-01, §4.8)."""
    a_failing_test_run(lab, "s1", T0)  # claims "All tests pass." after a failing run
    lab.source.say("s1", "user", "fix it then", T0 + 10 * SECOND)  # a prompt after it makes it the turn's claim
    call = shell(PYTEST_PASSED, "completed") | {"input_json": json.dumps({"command": "uv run pytest"})}
    lab.source.say("s1", "assistant", None, T0 + 11 * SECOND, tool_calls=[call])
    lab.source.say("s1", "assistant", "Fixed.", T0 + 12 * SECOND)
    lab.step(T0 + 13 * SECOND)
    lab.step(T0 + 20 * SECOND)
    [claim] = [line for line in loops(lab) if "claimed-success" in line]
    assert "  closed  " in claim
    loop = int(claim.split()[0].removeprefix("L"))

    done = panel.dismiss(loop)

    assert done.status_code == 303
    dismissed = claim.replace("  closed  ", "  dismissed  ")
    assert [line for line in loops(lab) if "claimed-success" in line] == [dismissed]


@pytest.mark.parametrize("origin", ["http://evil.example", "null", ""])
def test_a_dismiss_from_another_page_is_refused(lab: Lab, panel: Panel, origin: str) -> None:
    a_skip_then_a_todo(lab)

    done = panel.dismiss(1, origin=origin)

    assert done.status_code == 403
    assert "L1  open  test-disabled" in loops(lab)[0]


def test_a_request_named_for_another_host_is_refused(lab: Lab, panel: Panel) -> None:
    """As a page another site rebinds to the panel's address would send it: its own name, in Host and Origin."""
    a_skip_then_a_todo(lab)
    port = panel.origin.rsplit(":", 1)[1]
    host = f"evil.example:{port}"

    assert httpx.get(panel.url, headers={"Host": host}).status_code == 403
    assert httpx.get(f"{panel.origin}/events", headers={"Host": host}).status_code == 403
    assert panel.dismiss(1, origin=f"http://{host}", host=host).status_code == 403
    assert "L1  open  test-disabled" in loops(lab)[0]


def test_a_loopback_panel_answers_to_localhost(lab: Lab, panel: Panel) -> None:
    port = panel.origin.rsplit(":", 1)[1]

    assert httpx.get(panel.url, headers={"Host": f"localhost:{port}"}).status_code == 200


def test_a_host_listed_in_the_config_is_served(lab: Lab, kb_go: Path) -> None:
    a_skip_then_a_todo(lab)
    config = '[panel]\nlisten = "127.0.0.1:0"\nhosts = ["devbox.example.ts.net"]\n'
    with started(lab, kb_go, config) as running:
        host = f"devbox.example.ts.net:{running.origin.rsplit(':', 1)[1]}"

        assert httpx.get(running.url, headers={"Host": host}).status_code == 200
        assert running.dismiss(1, origin=f"http://{host}", host=host).status_code == 303
    assert "L1  dismissed  test-disabled" in loops(lab)[0]


def test_a_panel_listens_on_each_address_its_config_lists(lab: Lab, kb_go: Path) -> None:
    """Loopback for the machine itself and a tailnet's address for a tablet, both at once (§4.8, 2026-12-05)."""
    with started(lab, kb_go, '[panel]\nlisten = ["127.0.0.1:0", "127.0.0.2:0"]\n') as running:
        assert running.process.stderr is not None
        second = running.process.stderr.readline()
        assert second.startswith("kb panel: serving "), second
        urls = [running.url, second.removeprefix("kb panel: serving ").strip()]

        assert [url.split(":")[1] for url in urls] == ["//127.0.0.1", "//127.0.0.2"], urls
        with httpx.Client(trust_env=False) as direct:  # no proxy a sandbox sets, which knows 127.0.0.1 alone as local
            for url in urls:
                assert direct.get(url).status_code == 200, url
            # each address's own names: not the other's address with this one's port
            other = f"127.0.0.1:{urls[1].rstrip('/').rsplit(':', 1)[1]}"
            assert direct.get(urls[1], headers={"Host": other}).status_code == 403


@pytest.mark.parametrize(
    ("config", "said"),
    [
        ('[panel]\nlisten = "0.0.0.0:8090"\n', "[panel] listen"),
        ('[panel]\nlisten = "[::]:8090"\n', "[panel] listen"),
        ('[panel]\nlisten = ":8090"\n', "[panel] listen"),
        ('[panel]\nlisten = "devbox:8090"\n', "[panel] listen"),
        ('[panel]\nlisten = "127.0.0.1:+8090"\n', "[panel] listen"),
        ('[panel]\nlisten = "[fe80::1%lo]:8090"\n', "[panel] listen"),
        ("[panel]\nlisten = 8090\n", "[panel] listen"),
        ("[panel]\nlisten = []\n", "[panel] listen"),
        ('[panel]\nlisten = ["127.0.0.1:0", "0.0.0.0:0"]\n', "[panel] listen"),
        ('[panel]\nlisten = ["127.0.0.1:0", 8091]\n', "[panel] listen"),
        ('[panel]\nlisten = ["127.0.0.1:8090", "127.0.0.1:8090"]\n', "[panel] listen"),
        ('[panel]\nlisten = ["[::1]:8090", "[0::1]:08090"]\n', "[panel] listen"),  # one socket, written two ways
        ('[panel]\nlisten = ["127.0.0.1:8090", "[::ffff:127.0.0.1]:8090"]\n', "[panel] listen"),  # IPv4, mapped
        ('[panel]\nhosts = "devbox"\n', "[panel] hosts"),
        ("[panel\n", "config.toml"),
    ],
)
def test_a_panel_setting_it_cant_use_stops_it_with_exit_2(lab: Lab, kb_go: Path, config: str, said: str) -> None:
    """A wildcard would serve every network the machine is on; a name, whatever it resolves to (§7)."""
    configure(lab, config)

    done = subprocess.run([str(kb_go), "panel"], env=lab.env, capture_output=True, text=True, timeout=30, check=False)

    assert done.returncode == 2
    assert said in done.stderr


def test_the_page_runs_only_its_own_script_and_style(panel: Panel) -> None:
    """A session's text is the agent's, untrusted (§7): escaped, and nothing on the page loads from elsewhere."""
    done = httpx.get(panel.url)

    policy = done.headers["Content-Security-Policy"]
    assert "default-src 'none'" in policy
    assert "script-src 'self'" in policy
    assert "unsafe-inline" not in policy
    assert done.headers["X-Content-Type-Options"] == "nosniff"
    # A browser sends the page's own Origin with its dismiss only where the policy lets the page's origin through.
    assert done.headers["Referrer-Policy"] == "same-origin"
    for asset, kind in (("panel.js", "text/javascript"), ("panel.css", "text/css")):
        served = httpx.get(f"{panel.origin}/{asset}")
        assert served.status_code == 200
        assert served.headers["Content-Type"].startswith(kind)
        assert f"/{asset}" in done.text


def test_an_agents_text_is_escaped(lab: Lab, panel: Panel) -> None:
    lab.source.say("s1", "user", "<script>alert(1)</script> fix it", T0)
    lab.source.say("s1", "assistant", "Done.", T0 + SECOND)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    html = panel.html("s1")

    assert "<script>alert(1)</script>" not in html
    assert "&lt;script&gt;alert(1)&lt;/script&gt; fix it" in html


def test_kb_panel_runs_kb_go_panel_in_its_place(tmp_path: Path) -> None:
    stub = tmp_path / "kb-go"
    stub.write_text('#!/bin/sh\necho "kb-go $*"\n')
    stub.chmod(0o755)
    kb = [sys.executable, "-c", "from agent_fabric.cli import main; main()"]

    env = {"PATH": str(tmp_path), "HOME": "/", "PYTHONPATH": os.environ.get("PYTHONPATH", "")}  # the kb under test

    done = subprocess.run([*kb, "panel"], capture_output=True, text=True, check=False, env=env)

    assert (done.returncode, done.stdout) == (0, "kb-go panel\n")


def next_event(lines: Iterator[str]) -> str:
    return next(line for line in lines if line.startswith("event: "))


def test_the_page_hears_of_each_change_to_state_db(lab: Lab, panel: Panel) -> None:
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    with httpx.stream("GET", f"{panel.origin}/events", timeout=10) as stream:
        assert stream.headers["Content-Type"] == "text/event-stream"
        lines = stream.iter_lines()
        assert next_event(lines) == "event: ready"

        lab.step(T0 + 10 * SECOND)  # its turn ends: the tracker and digester write

        assert next_event(lines) == "event: change"


def test_a_change_since_the_page_was_read_comes_when_its_stream_connects(lab: Lab, panel: Panel) -> None:
    """As a page whose stream connects late, or again after the panel restarted, would miss it."""
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    read = re.search(r'data-version="([^"]+)"', panel.html())
    assert read is not None
    lab.step(T0 + 10 * SECOND)  # its turn ends
    now = re.search(r'data-version="([^"]+)"', panel.html())
    assert now is not None
    assert now[1] != read[1]

    with httpx.stream("GET", f"{panel.origin}/events", params={"since": read[1]}, timeout=10) as stream:
        lines = stream.iter_lines()
        assert next_event(lines) == "event: ready"
        assert next_event(lines) == "event: change"
    with httpx.stream("GET", f"{panel.origin}/events", params={"since": now[1]}, timeout=2) as stream:
        lines = stream.iter_lines()
        assert next_event(lines) == "event: ready"
        with pytest.raises(httpx.ReadTimeout):
            next_event(lines)


def test_the_panels_own_first_read_sends_no_change(lab: Lab, panel: Panel) -> None:
    """With no writer holding state.db, its write-ahead log is gone, and the panel's read makes an empty one."""
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.digester.close()
    lab.tracker._db.close()  # fabricd stopped: the last connection removes the log
    wal = Path(lab.env["HOME"]) / ".local" / "share" / "agent-fabric" / "state.db-wal"
    assert not wal.exists()
    read = re.search(r'data-version="([^"]+)"', panel.html())
    assert read is not None
    assert wal.exists()

    with httpx.stream("GET", f"{panel.origin}/events", params={"since": read[1]}, timeout=2) as stream:
        lines = stream.iter_lines()
        assert next_event(lines) == "event: ready"
        with pytest.raises(httpx.ReadTimeout):
            next_event(lines)


def test_a_step_that_changes_nothing_sends_no_change(lab: Lab, panel: Panel) -> None:
    """Else every open page would read itself again at each of fabricd's steps."""
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)
    with httpx.stream("GET", f"{panel.origin}/events", timeout=2) as stream:
        lines = stream.iter_lines()
        assert next_event(lines) == "event: ready"

        lab.step(T0 + 11 * SECOND)  # nothing new

        with pytest.raises(httpx.ReadTimeout):
            next_event(lines)


def test_a_live_sessions_draft_stays_however_long_ago_it_last_changed(lab: Lab, panel: Panel) -> None:
    """As when fabricd was down for days: the digester steps before the tracker finds the session idle."""
    a_failing_test_run(lab, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    lab.digester.step(T0 + timedelta(days=3))

    assert "Add retries" in panel.page("s1")["goal"]


def test_a_draft_stays_while_its_session_is_listed_and_goes_a_day_later(lab: Lab, panel: Panel) -> None:
    a_failing_test_run(lab, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)  # its turn ends: a draft
    lab.step(LATER)  # it finalizes, its last change
    lab.step(T0 + timedelta(days=1, minutes=10))  # a day after its turn end, not after its last change

    assert "Add retries" in panel.page("s1")["goal"]

    lab.step(LATER + timedelta(days=1, minutes=1))

    assert "No draft" in panel.page("s1")["draft"]


def test_an_open_event_stream_doesnt_hold_up_a_stop(lab: Lab, panel: Panel) -> None:
    with httpx.stream("GET", f"{panel.origin}/events", timeout=10) as stream:
        assert next_event(stream.iter_lines()) == "event: ready"
        began = time.monotonic()

        panel.process.terminate()

        assert panel.process.wait(10) == 0
        assert time.monotonic() - began < 3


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
    # and its turn end's card in the feed carries the same summary
    assert "Turn end Add retries to the client" in page["feed"]
    assert "#1 pytest: failed (3 passed, 1 failed, 0 skipped)" in page["feed"]


def test_a_secret_across_the_goals_cut_is_redacted_whole(lab: Lab, panel: Panel) -> None:
    """Cut first, the token would leave `ghp_` and a few characters, which no pattern knows."""
    lab.source.say("s1", "user", "x" * 185 + f" {TOKEN}", T0)
    lab.source.say("s1", "assistant", "Done.", T0 + SECOND)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    goal = panel.page("s1")["goal"]

    assert "ghp_" not in goal
    assert goal == "x" * 185 + " [redacted]"


def test_a_lone_surrogate_in_the_goal_keeps_its_draft(lab: Lab, panel: Panel) -> None:
    """Half an emoji an agent cut by UTF-16 length, which UTF-8, and so SQLite, can't hold."""
    lab.source.say("s1", "user", "Fix the parser \ud83d", T0)
    lab.source.say("s1", "assistant", "Done.", T0 + SECOND)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    assert panel.page("s1")["goal"].startswith("Fix the parser �")  # as the digest's own text cleans it


def test_a_headless_run_gets_no_draft(lab: Lab, panel: Panel) -> None:
    lab.source.add("h1", cwd=str(lab.repo), entrypoint="sdk-cli")
    a_failing_test_run(lab, "h1", T0)
    lab.step(T0 + 3 * SECOND)
    lab.step(T0 + 10 * SECOND)

    assert "No draft" in panel.page("h1")["draft"]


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
