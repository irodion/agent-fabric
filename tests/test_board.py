"""Seam: the panel's board (docs/design.md §4.12), `kb-go panel` as a process over HTTP, on cards `kb task add` wrote
in two workspaces: the default one, where the lab's repo is, and a `[[workspace]]` root with a repo of its own."""

import re
import subprocess
from collections.abc import Iterator
from pathlib import Path

import httpx
import pytest
from test_digester import Lab, a_repo, an_env, git
from test_panel import LISTEN, Panel, configure, started, texts
from test_task import CLAUDE


@pytest.fixture
def lab(tmp_path: Path) -> Lab:
    env = an_env(tmp_path)
    return Lab(tmp_path, env, a_repo(tmp_path, env))


@pytest.fixture
def client(tmp_path: Path, lab: Lab) -> Path:
    """A repo in a workspace of its own, which kb's config names."""
    root = tmp_path / "client"
    repo = root / "app"
    repo.mkdir(parents=True)
    for args in (
        ("init", "-q", "-b", "main"),
        ("remote", "add", "origin", "git@github.com:client/app.git"),
        ("commit", "-q", "--allow-empty", "-m", "start"),
    ):
        git(repo, lab.env, *args)
    configure(lab, f'[[workspace]]\nroot = "{root}"\n')
    return repo


@pytest.fixture
def panel(lab: Lab, kb_go: Path, client: Path) -> Iterator[Panel]:
    with started(lab, kb_go, LISTEN) as running:
        yield running


def task(lab: Lab, kb_go: Path, folder: Path, *args: str, stdin: str = "") -> str:
    """`kb task` in a folder, as an agent there runs it: its workspace's cards."""
    done = subprocess.run(
        [str(kb_go), "task", *args],
        cwd=folder,
        env={**lab.env, **CLAUDE},
        input=stdin,
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stderr
    return done.stdout


def a_card(lab: Lab, kb_go: Path, folder: Path, title: str, description: str = "") -> str:
    return task(lab, kb_go, folder, "add", "--title", title, "-", stdin=description).split()[0]


def board(panel: Panel, **params: str) -> str:
    done = httpx.get(f"{panel.origin}/tasks", params=params)
    assert done.status_code == 200, done.text
    return done.text


def test_the_board_shows_one_workspace_at_a_time_a_lane_per_status(
    lab: Lab, kb_go: Path, client: Path, panel: Panel
) -> None:
    a_card(lab, kb_go, lab.repo, "Flaky parser test")
    retry = a_card(lab, kb_go, lab.repo, "Retry the upload")
    task(lab, kb_go, lab.repo, "move", retry, "doing")
    a_card(lab, kb_go, client, "The client's own card")
    root = str(client.parent)

    shown = texts(board(panel))

    assert shown["workspaces"] == f"Workspace Default 2 {root} 1"
    assert shown["lanes"] == "Lanes Backlog 1 To do 0 Doing 1 Review 0 Done 0 Unsorted 0"
    assert shown["list"] == "Doing Retry the upload github.com/me/proj"
    backlog = texts(board(panel, w=root, lane="backlog"))
    assert backlog["list"] == "Backlog The client's own card github.com/client/app"
    assert backlog["lanes"] == "Lanes Backlog 1 To do 0 Doing 0 Review 0 Done 0 Unsorted 0"


def test_the_board_links_back_to_the_sessions_and_the_sessions_page_to_it(panel: Panel) -> None:
    assert re.search(r'<a[^>]* href="/"[^>]*>Sessions</a>', board(panel))
    assert re.search(r'<a[^>]* href="/tasks"[^>]*>Tasks</a>', httpx.get(panel.url).text)
