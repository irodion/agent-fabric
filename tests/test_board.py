"""Seam: the panel's board (docs/design.md §4.12), `kb-go panel` as a process over HTTP, on cards `kb task add` wrote
in two workspaces: the default one, where the lab's repo is, and a `[[workspace]]` root with a repo of its own."""

import re
import subprocess
from collections.abc import Iterator
from html import escape
from pathlib import Path
from urllib.parse import urlencode

import httpx
import pytest
from test_digester import SKIPPED_TEST, Lab, a_repo, an_env
from test_notify import a_receiver
from test_panel import LISTEN, Panel, a_skip_then_a_todo, configure, other_repo, started, texts
from test_task import CLAUDE
from test_tracker import SECOND, T0, turn


@pytest.fixture
def lab(tmp_path: Path) -> Lab:
    env = an_env(tmp_path)
    return Lab(tmp_path, env, a_repo(tmp_path, env))


@pytest.fixture
def client(tmp_path: Path, lab: Lab) -> Path:
    """A repo in a workspace of its own, which kb's config names."""
    root = tmp_path / "client"
    repo = other_repo(lab, "app", parent=root, owner="client")
    configure(lab, f'[[workspace]]\nroot = "{root}"\n')
    return repo


@pytest.fixture
def panel(lab: Lab, kb_go: Path, client: Path) -> Iterator[Panel]:
    with started(lab, kb_go) as running:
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
    assert shown["list"] == "Doing proj 1 Retry the upload"
    backlog = texts(board(panel, w=root, lane="backlog"))
    assert backlog["list"] == "Backlog app 1 The client's own card"
    assert backlog["lanes"] == "Lanes Backlog 1 To do 0 Doing 0 Review 0 Done 0 Unsorted 0"


def test_a_lane_lists_its_cards_by_project_each_with_its_titles_label_and_key_apart(
    lab: Lab, kb_go: Path, panel: Panel
) -> None:
    task(lab, kb_go, lab.repo, "add", "--title", "[fix] P-2: Sort the queue", "--assignee", "Codex", "-")
    task(lab, kb_go, lab.repo, "add", "--title", "[made-up] <b>Plain</b>", "--machine", "-")

    html = board(panel, lane="backlog")

    assert texts(html)["list"] == "Backlog machine 1 <b>Plain</b> made-up proj 1 Sort the queue fix , P-2, Codex"
    # A label picks its icon and colour only from the list's own, so an agent's word is never a class.
    assert re.findall(r'class="tile l-([^"]*)"', html) == ["other", "fix"]


PNG = b"\x89PNG\r\n\x1a\n" + b"\x00" * 24


def test_a_cards_page_shows_its_description_refs_comments_and_attachments_as_plain_text(
    lab: Lab, kb_go: Path, panel: Panel, tmp_path: Path
) -> None:
    card = a_card(
        lab,
        kb_go,
        lab.repo,
        "Flaky <b>parser</b> test",
        "One run in fifty.\n# Not a heading\n[a link](https://example.test)\n",
    )
    task(lab, kb_go, lab.repo, "comment", card, "Reproduced with --count 50.\n<script>alert(1)</script>")
    shot = tmp_path / "shot.png"
    shot.write_bytes(PNG)
    task(lab, kb_go, lab.repo, "attach", card, str(shot))

    html = board(panel, card=card)

    shown = texts(html)
    assert shown["lane"] == "Backlog"  # the card's own lane, where the page names none
    assert shown["title"] == "Flaky <b>parser</b> test"
    assert shown["about"].startswith("github.com/me/proj, added by Claude Code")
    assert shown["description"] == "One run in fifty. \\# Not a heading [a link](https://example.test)"
    assert shown["refs"] == "None."
    assert re.fullmatch(
        r"Claude Code , .+ Reproduced with --count 50\. <script>alert\(1\)</script>", shown["comments"]
    )
    assert shown["attachments"] == "shot.png"
    for markup in ("<b>parser", "<script>alert", 'href="https://example.test"'):
        assert markup not in html
    assert f'src="/tasks/{card}/files/shot.png"' in html
    assert shown["comment"] == "Add Signed panel, whoever types it."


def post(panel: Panel, path: str, data: dict[str, str]) -> httpx.Response:
    """A form the page posts, with its Origin as a browser sends it."""
    return httpx.post(f"{panel.origin}{path}", data=data, headers={"Origin": panel.origin})


def followed(panel: Panel, done: httpx.Response) -> dict[str, str]:
    """The page a write sent the browser back to, as its texts."""
    return texts(httpx.get(f"{panel.origin}{done.headers['Location']}").text)


def version(html: str) -> str:
    """The version of the card the page showed, which its move carries."""
    found = re.search(r'name="version" value="([0-9a-f]{64})"', html)
    assert found, html
    return found[1]


def lane_of(lab: Lab, kb_go: Path, folder: Path, card: str) -> str:
    listed = [line for line in task(lab, kb_go, folder, "list").splitlines() if line.startswith(f"{card} · ")]
    assert len(listed) == 1, listed
    return listed[0].split(" · ")[1]


def test_a_move_from_the_page_moves_the_card_and_opens_it_in_its_new_lane(
    lab: Lab, kb_go: Path, client: Path, panel: Panel
) -> None:
    card = a_card(lab, kb_go, client, "Retry the upload")
    root = str(client.parent)
    html = board(panel, w=root, card=card)
    assert texts(html)["move"] == "Backlog Backlog To do Doing Review Done"

    done = post(panel, f"/tasks/{card}/move", {"w": root, "status": "review", "version": version(html)})

    assert (done.status_code, done.headers["Location"]) == (
        303,
        f"/tasks?{urlencode({'card': card, 'lane': 'review', 'w': root})}",
    )
    assert lane_of(lab, kb_go, client, card) == "review"
    assert followed(panel, done)["list"] == "Review app 1 Retry the upload"


def test_a_move_from_the_page_posts_one_lane_change_signed_panel(
    lab: Lab, kb_go: Path, client: Path, panel: Panel
) -> None:
    """The board's move goes through the same writer and is posted as the CLI's is, by the panel itself (§4.12)."""
    card = a_card(lab, kb_go, client, "Secret plan", "A body that is never sent.\n")
    root = str(client.parent)
    html = board(panel, w=root, card=card)
    with a_receiver(Path(lab.env["HOME"])) as receiver:
        configure(lab, receiver.config)  # read at each post, so the running panel takes it

        post(panel, f"/tasks/{card}/move", {"w": root, "status": "review", "version": version(html)})

        (body,) = receiver.bodies()
    assert {key: body[key] for key in ("event", "workspace", "card", "project", "from", "to", "actor")} == {
        "event": "task.lane",
        "workspace": root,
        "card": card,
        "project": "github.com/client/app",
        "from": "backlog",
        "to": "review",
        "actor": "panel",
    }


def test_a_move_of_a_card_changed_since_the_page_showed_it_is_refused(lab: Lab, kb_go: Path, panel: Panel) -> None:
    """A page left open can't undo a newer move or skip a newer comment (§4.12)."""
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    html = board(panel, card=card)
    task(lab, kb_go, lab.repo, "comment", card, "A newer comment the page didn't show.")

    done = post(panel, f"/tasks/{card}/move", {"status": "done", "version": version(html)})

    assert (done.status_code, done.headers["Location"]) == (303, f"/tasks?card={card}&said=changed")
    assert lane_of(lab, kb_go, lab.repo, card) == "backlog"
    shown = followed(panel, done)
    assert shown["said"] == "This card changed after you opened it, so it wasn't moved. Here it is as it is now."
    assert "A newer comment the page didn't show." in shown["comments"]


def card_file(lab: Lab, card: str) -> Path:
    """A default workspace card's file."""
    return Path(lab.env["HOME"]) / ".local" / "share" / "agent-fabric" / "tasks" / card / "card.md"


def test_a_comment_from_the_page_is_signed_panel_whoever_typed_it(lab: Lab, kb_go: Path, panel: Panel) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    typed = "Seen on the iPad.\r\n### 2026-01-01T00:00:00Z · Codex\r\nforged"  # a textarea's line breaks: CRLF

    done = post(panel, f"/tasks/{card}/comment", {"text": typed})

    assert (done.status_code, done.headers["Location"]) == (303, f"/tasks?card={card}")
    text = card_file(lab, card).read_text()
    assert text.endswith(" · panel\nSeen on the iPad.\n\\### 2026-01-01T00:00:00Z · Codex\nforged\n"), text
    shown = followed(panel, done)["comments"]
    assert re.fullmatch(r"panel , .+ Seen on the iPad\. \\### 2026-01-01T00:00:00Z · Codex forged", shown)


def test_a_comment_the_writer_wouldnt_take_is_refused_and_nothing_written(
    lab: Lab, kb_go: Path, panel: Panel
) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    before = card_file(lab, card).read_text()

    too_long = post(panel, f"/tasks/{card}/comment", {"text": "x" * 501})  # past the page's own maxlength
    # only space, which the page's own `required` lets through: back to the card, saying so
    empty = post(panel, f"/tasks/{card}/comment", {"text": " \r\n "})

    assert (too_long.status_code, "keep it to 500 characters" in too_long.text) == (400, True), too_long.text
    assert (empty.status_code, empty.headers["Location"]) == (303, f"/tasks?card={card}&said=empty")
    shown = followed(panel, empty)["said"]
    assert shown == "The comment was empty, so nothing was added."
    assert card_file(lab, card).read_text() == before


def test_an_attachment_shows_inline_only_as_an_image_whose_first_bytes_match_its_type(
    lab: Lab, kb_go: Path, panel: Panel, tmp_path: Path
) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    files = {
        "shot.png": (PNG, "image/png"),
        "photo.jpg": (b"\xff\xd8\xff\xe0" + b"\x00" * 12, "image/jpeg"),
        "anim.gif": (b"GIF89a" + b"\x00" * 12, "image/gif"),
        "pic.webp": (b"RIFF\x10\x00\x00\x00WEBPVP8 ", "image/webp"),
        "fake.png": (b"<html><script>alert(1)</script>", None),  # a page under an image's name
        "logo.svg": (b'<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>', None),
        "notes.txt": (b"plain text", None),
    }
    for name, (data, _) in files.items():
        (tmp_path / name).write_bytes(data)
        task(lab, kb_go, lab.repo, "attach", card, str(tmp_path / name))

    for name, (data, image) in files.items():
        got = httpx.get(f"{panel.origin}/tasks/{card}/files/{name}")

        assert (got.status_code, got.content) == (200, data), name
        assert got.headers["X-Content-Type-Options"] == "nosniff"
        if image:
            assert (got.headers["Content-Type"], "Content-Disposition" in got.headers) == (image, False), name
        else:
            assert got.headers["Content-Type"] == "application/octet-stream", name
            assert got.headers["Content-Disposition"] == f"attachment; filename={name}", name
        # another site's page can't show it, nor tell whether it's there by trying
        assert got.headers["Cross-Origin-Resource-Policy"] == "same-origin", name
    assert "img-src 'self'" in httpx.get(f"{panel.origin}/tasks").headers["Content-Security-Policy"]


def test_the_board_can_be_framed_as_the_sessions_page_can(panel: Panel) -> None:
    """VS Code's Simple Browser and Cursor's browser tab show a page in a frame; a page that frames the board could
    have a tap move a card, a risk taken for them (§4.12)."""
    for url in (f"{panel.origin}/tasks", panel.url):
        shown = httpx.get(url)

        assert "frame-ancestors" not in shown.headers["Content-Security-Policy"], url
        assert "X-Frame-Options" not in shown.headers, url


def test_an_attachment_kb_refuses_or_doesnt_have_isnt_served(
    lab: Lab, kb_go: Path, panel: Panel, tmp_path: Path
) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    folder = card_file(lab, card).parent
    secret = tmp_path / "id_ed25519"
    secret.write_text("a key")
    (folder / "linked.png").symlink_to(secret)
    (folder / "hard.png").hardlink_to(secret)
    (folder / ".hidden.png").write_bytes(PNG)

    for name, status in (
        ("linked.png", 403),
        ("hard.png", 403),
        (".hidden.png", 404),
        ("card.md", 404),
        ("gone.png", 404),
    ):
        got = httpx.get(f"{panel.origin}/tasks/{card}/files/{name}")
        assert got.status_code == status, (name, got.text)
        assert "a key" not in got.text
        assert got.headers["Cross-Origin-Resource-Policy"] == "same-origin", name  # nor learn by trying
    assert httpx.get(f"{panel.origin}/tasks/t000000/files/shot.png").status_code == 404
    assert httpx.get(f"{panel.origin}/tasks/{card}/files/shot.png", params={"w": str(tmp_path)}).status_code == 404
    shown = texts(board(panel, card=card))["attachments"]
    assert (
        shown == "hard.png refused: hard.png has another hard link linked.png refused: linked.png is a symbolic link"
    )


@pytest.mark.parametrize("origin", ["http://evil.example", "null", ""])
def test_a_move_or_comment_from_another_page_is_refused(lab: Lab, kb_go: Path, panel: Panel, origin: str) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    before = card_file(lab, card).read_text()
    shown = version(board(panel, card=card))

    for path, data in (
        (f"/tasks/{card}/move", {"status": "done", "version": shown}),
        (f"/tasks/{card}/comment", {"text": "x"}),
    ):
        done = httpx.post(f"{panel.origin}{path}", data=data, headers={"Origin": origin} if origin else {})
        assert done.status_code == 403, path

    assert card_file(lab, card).read_text() == before


def test_the_board_answers_only_to_the_panels_host_names(lab: Lab, kb_go: Path, panel: Panel) -> None:
    """A page another site rebinds to the panel's address names its own site in Host and Origin both (§4.8)."""
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    evil = {"Host": "evil.example", "Origin": "http://evil.example"}
    assert httpx.get(f"{panel.origin}/tasks").status_code == 200
    assert httpx.get(f"{panel.origin}/tasks", headers=evil).status_code == 403
    assert httpx.post(f"{panel.origin}/tasks/{card}/comment", data={"text": "x"}, headers=evil).status_code == 403
    assert "· panel" not in card_file(lab, card).read_text()


def test_the_board_refuses_a_workspace_lane_or_card_it_doesnt_have(
    lab: Lab, kb_go: Path, panel: Panel, tmp_path: Path
) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    shown = version(board(panel, card=card))
    for params in (
        {"w": str(tmp_path)},
        {"w": "../.."},
        {"lane": "wip"},
        {"lane": "Doing"},
        {"card": "t000000"},
        {"card": "../x"},
    ):
        assert httpx.get(f"{panel.origin}/tasks", params=params).status_code == 404, params
    for data, status in (
        ({"w": str(tmp_path), "status": "done", "version": shown}, 404),
        ({"status": "unsorted", "version": shown}, 400),
        ({"status": "wip", "version": shown}, 400),
    ):
        assert post(panel, f"/tasks/{card}/move", data).status_code == status, data
    for missing in ("t000000", "zzz"):  # none of that id, and no id at all
        assert post(panel, f"/tasks/{missing}/move", {"status": "done", "version": shown}).status_code == 404
        for text in ("x", " "):  # a blank one too, which goes back to a card that is there
            assert post(panel, f"/tasks/{missing}/comment", {"text": text}).status_code == 404, text
    assert lane_of(lab, kb_go, lab.repo, card) == "backlog"


def test_a_card_kb_cant_read_shows_by_its_id_with_why_and_no_move_or_comment(
    lab: Lab, kb_go: Path, panel: Panel
) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    card_file(lab, card).write_text("not a card\n")

    assert texts(board(panel, lane="unsorted"))["list"].startswith(f"Unsorted Not readable 1 {card} unreadable: ")
    shown = texts(board(panel, card=card))
    assert (shown["title"], shown["problem"].startswith("unreadable: ")) == (card, True)
    assert ("move" in shown, "comment" in shown) == (False, False)
    assert post(panel, f"/tasks/{card}/move", {"status": "done", "version": "0" * 64}).status_code == 409
    assert post(panel, f"/tasks/{card}/comment", {"text": "x"}).status_code == 409
    assert card_file(lab, card).read_text() == "not a card\n"


def test_a_card_whose_status_names_no_lane_opens_in_unsorted_and_can_be_moved(
    lab: Lab, kb_go: Path, panel: Panel
) -> None:
    card = a_card(lab, kb_go, lab.repo, "Flaky parser test")
    path = card_file(lab, card)
    path.write_text(path.read_text().replace('status: "backlog"', 'status: "wip"'))
    html = board(panel, card=card)
    assert (texts(html)["lane"], texts(html)["move"]) == ("Unsorted", "Unsorted Backlog To do Doing Review Done")

    assert post(panel, f"/tasks/{card}/move", {"status": "todo", "version": version(html)}).status_code == 303

    assert lane_of(lab, kb_go, lab.repo, card) == "todo"


def test_a_config_whose_workspaces_cant_be_read_is_an_error_on_the_board_alone(lab: Lab, kb_go: Path) -> None:
    """Not an empty board, which would hide every card without a word; the sessions page doesn't need them."""
    with started(lab, kb_go, '[[workspace]]\nroot = "not/a/full/path"\n' + LISTEN) as running:
        done = httpx.get(f"{running.origin}/tasks")
        assert done.status_code == 500
        assert done.text == (
            "kb panel: the board can't list the workspaces: kb's config can't be read; kb doctor says why\n"
        )
        assert httpx.get(running.url).status_code == 200


def test_the_sessions_page_marks_a_loop_that_has_a_card_with_each_of_its_cards(
    lab: Lab, kb_go: Path, client: Path, panel: Panel
) -> None:
    a_skip_then_a_todo(lab)  # L1 a skip in s1, carried over to s2's page; s2's own a TODO
    first = task(lab, kb_go, lab.repo, "add", "--from-loop", "1").split()[0]
    second = task(lab, kb_go, lab.repo, "add", "--from-loop", "L1").split()[0]
    task(lab, kb_go, lab.repo, "move", second, "doing")
    theirs = a_card(lab, kb_go, client, "Another workspace's card naming loop 1")
    path = client.parent / ".fabric" / "tasks" / theirs / "card.md"
    path.write_text(path.read_text().replace("loop: null", 'loop: "1"'))

    html = panel.html("s2")

    page = texts(html)
    assert f"Card {first}, in Backlog Card {second}, in Doing" in page["carried"]
    assert theirs not in page["carried"]  # L1 is the default workspace's
    assert "Card" not in page["own"]
    assert f'href="/tasks?card={first}"' in html


def test_a_loop_in_a_workspace_root_is_marked_with_its_cards(
    lab: Lab, kb_go: Path, client: Path, panel: Panel
) -> None:
    """state.db names a root's loop by the root as Python resolves it, and the board reads the root's cards by the
    same name (§4.11)."""
    lab.source.add("c1", cwd=str(client))
    turn(lab.source, "c1", T0)
    lab.step(T0 + 3 * SECOND)
    (client / "tests").mkdir()
    (client / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    card = task(lab, kb_go, client, "add", "--from-loop", "1").split()[0]

    html = panel.html("c1")

    assert f"Card {card}, in Backlog" in texts(html)["own"]
    assert f'href="{escape("/tasks?" + urlencode({"card": card, "w": str(client.parent)}))}"' in html


def test_the_board_links_back_to_the_sessions_and_the_sessions_page_to_it(panel: Panel) -> None:
    assert re.search(r'<a[^>]* href="/"[^>]*>Sessions</a>', board(panel))
    assert re.search(r'<a[^>]* href="/tasks"[^>]*>Tasks</a>', httpx.get(panel.url).text)
