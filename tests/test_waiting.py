"""Seam: kb-go as a process, the panel's /waiting page and `kb catchup`'s last section, over a home with something
waiting and stand-in `gh` and `ship-flow` on PATH (docs/design.md §4.8). On the real clock, which kb-go reads: the
note here is years old."""

from pathlib import Path

import httpx
import pytest
from conftest import a_stub
from test_digester import Lab, a_repo, an_env, in_repo
from test_panel import started, texts

PR = (
    '[{"url": "https://github.com/me/web/pull/202", "title": "Deploy now", "createdAt": "2020-01-02T08:00:00Z", '
    '"number": 202, "repository": {"nameWithOwner": "me/web"}}]'
)


@pytest.fixture
def lab(tmp_path: Path) -> Lab:
    """test_digester's home and repo, whose PATH starts with its stand-ins' folder."""
    env = an_env(tmp_path)
    return Lab(tmp_path, env, a_repo(tmp_path, env))


def something_waiting(lab: Lab) -> None:
    """An old status note in the default workspace's inbox, a green pull request, and no paused flow."""
    inbox = Path(lab.env["HOME"]) / ".local" / "share" / "agent-fabric" / "inbox"
    inbox.mkdir(parents=True)
    (inbox / "2020-01-01-n0a0b0c.md").write_text(
        '---\nschema: "fabric.note/1"\nid: "n0a0b0c"\nkind: "status"\nagent: {"name": "Codex"}\n'
        'project: "github.com/me/proj"\ncwd: "~/proj"\nbranch: null\ncommit: null\ntime: "2020-01-01T08:00:00Z"\n'
        "refs: []\nresolves: null\n---\nthe staging key waits on a renewal\n"
    )
    stubs = Path(lab.env["PATH"].split(":")[0])
    a_stub(stubs, "gh", f"#!/bin/sh\ncat <<'EOF'\n{PR}\nEOF\n")
    a_stub(stubs, "ship-flow", "#!/bin/sh\necho '[]'\n")


def test_the_panel_links_to_its_waiting_page_which_lists_what_waits(lab: Lab, kb_go: Path) -> None:
    something_waiting(lab)
    with started(lab, kb_go) as panel:
        assert 'href="/waiting"' in panel.html()
        done = httpx.get(panel.url + "waiting")

    assert done.status_code == 200, done.text
    page = texts(done.text)["waiting"]
    assert "n0a0b0c, github.com/me/proj default, waiting" in page
    assert "the staging key waits on a renewal cd ~ && kb note --resolve n0a0b0c" in page
    assert "me/web#202 waiting" in page
    assert "Deploy now https://github.com/me/web/pull/202" in page
    assert "Paused flows 0 None." in page


def test_kb_catchup_ends_with_what_waits_in_its_workspace(lab: Lab, kb_go: Path) -> None:
    something_waiting(lab)

    done = in_repo(kb_go, lab, "catchup")

    assert done.returncode == 0, done.stderr
    section = done.stdout.partition("## Waiting on you\n")[2]
    assert "\n### Status notes open over 14 days\n- n0a0b0c, github.com/me/proj, waiting " in section
    assert ": cd ~ && kb note --resolve n0a0b0c\n  the staging key waits on a renewal\n" in section
    assert ": https://github.com/me/web/pull/202\n  Deploy now\n" in section
    assert "\n### Paused flows\nnone\n" in section
