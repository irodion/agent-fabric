"""A task card's lane change posted to a webhook (docs/design.md §4.12): through the kb-go binary, to a fake receiver
on 127.0.0.1, which the HTTPS rule lets plain HTTP reach. No real network."""

import contextlib
import hashlib
import hmac
import json
import queue
import threading
import time
from collections.abc import Iterator
from datetime import UTC, datetime, timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest
from conftest import Kb
from test_task import CLAUDE

SETTLE = 3  # notify.Settle: each post waits this long to see where its card settles
SECRET = "s3cret-for-tests"


class Receiver:
    """A webhook on 127.0.0.1 that keeps each post's body, and waits `delay` seconds before it answers."""

    def __init__(self) -> None:
        self.posts: queue.Queue[dict[str, object]] = queue.Queue()
        self.delay = 0.0
        receiver = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                body = self.rfile.read(int(self.headers["Content-Length"]))
                stamp, _, mac = str(self.headers["X-Firstmate-Signature"]).removeprefix("t=").partition(",v1=")
                signed = hmac.new(SECRET.encode(), f"{stamp}.".encode() + body, hashlib.sha256).hexdigest()
                receiver.posts.put({"body": body.decode(), "signed": hmac.compare_digest(mac, signed)})
                time.sleep(receiver.delay)
                self.send_response(200)
                self.end_headers()

            def log_message(self, *args: object) -> None:
                pass

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}/hook"
        self.config = ""

    def bodies(self, quiet: float = 1.5) -> list[dict[str, object]]:
        """Every post that arrives until none has for `quiet` seconds, once the posts' wait is over, each signed with
        the secret, as the receiver checks it."""
        found = [self.posts.get(timeout=SETTLE + 7)]
        while True:
            try:
                found.append(self.posts.get(timeout=quiet))
            except queue.Empty:
                assert all(post["signed"] for post in found)
                return [json.loads(str(post["body"])) for post in found]


@contextlib.contextmanager
def a_receiver(home: Path) -> Iterator[Receiver]:
    """A receiver serving, with a secret in the home only its owner can read, and `config`, the [notify] table that
    posts to it."""
    found = Receiver()
    thread = threading.Thread(target=found.server.serve_forever, daemon=True)
    thread.start()
    secret = home / ".config" / "firstmate" / "webhook_secret"
    secret.parent.mkdir(parents=True)
    secret.write_text(SECRET + "\n")
    secret.chmod(0o600)
    found.config = f'[notify]\nurl = "{found.url}"\nsecret_file = "~/.config/firstmate/webhook_secret"\n'
    try:
        yield found
    finally:
        found.server.shutdown()


@pytest.fixture
def receiver(kb: Kb) -> Iterator[Receiver]:
    """A receiver, and kb's config posting to it."""
    with a_receiver(kb.home) as found:
        config = kb.home / ".config" / "agent-fabric" / "config.toml"
        config.parent.mkdir(parents=True)
        config.write_text(found.config)
        kb.env.update(CLAUDE)
        yield found


def add(kb: Kb) -> str:
    added = kb("task", "add", "--title", "Secret plan", "-", stdin="A body that is never sent.\n")
    assert added.exit_code == 0, added.stderr
    return added.stdout.split()[0]


def test_a_move_from_the_cli_posts_one_event_with_no_title_or_body(kb: Kb, receiver: Receiver) -> None:
    card = add(kb)
    moved = kb("task", "move", card, "todo")
    assert (moved.exit_code, moved.stdout, moved.stderr) == (0, "", "")

    bodies = receiver.bodies()

    moved_at = datetime.strptime(str(bodies[0].pop("time")), "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=UTC)
    assert abs(datetime.now(UTC) - moved_at) < timedelta(seconds=SETTLE + 10)  # kb-go's clock: KB_NOW is the hook's
    assert bodies == [
        {
            "event": "task.lane",
            "workspace": "default",
            "card": card,
            "project": "~/code/scratch",
            "from": "backlog",
            "to": "todo",
            "actor": "Claude Code",
        }
    ]  # the card's creation, moved on within the wait, posts nothing of its own


def test_a_new_card_posts_its_creation(kb: Kb, receiver: Receiver) -> None:
    card = add(kb)

    (body,) = receiver.bodies()

    assert (body["card"], body["from"], body["to"]) == (card, None, "backlog")


def test_a_burst_of_moves_posts_once_where_the_card_settled(kb: Kb, receiver: Receiver) -> None:
    card = add(kb)
    for lane in ("todo", "doing", "review"):
        assert kb("task", "move", card, lane).exit_code == 0

    (body,) = receiver.bodies()

    assert (body["from"], body["to"]) == ("doing", "review")


def test_a_move_within_its_own_lane_posts_nothing(kb: Kb, receiver: Receiver) -> None:
    card = add(kb)
    receiver.bodies()  # its creation
    assert kb("task", "move", card, "backlog").exit_code == 0

    with pytest.raises(queue.Empty):
        receiver.posts.get(timeout=SETTLE + 2)


def test_a_hung_webhook_doesnt_hold_the_move_up(kb: Kb, receiver: Receiver) -> None:
    receiver.delay = 30
    card = add(kb)

    start = time.monotonic()
    moved = kb("task", "move", card, "todo")

    assert moved.exit_code == 0
    assert time.monotonic() - start < 2  # the post is a process of its own, which the move doesn't wait for
    receiver.bodies()


def test_a_failed_post_is_logged_without_the_address_or_the_secret(kb: Kb, receiver: Receiver) -> None:
    receiver.server.shutdown()
    receiver.server.server_close()  # down: nothing listens there
    card = add(kb)
    log = kb.home / ".local" / "share" / "agent-fabric" / "notify.log"

    deadline = time.monotonic() + SETTLE + 7
    while not log.exists() and time.monotonic() < deadline:
        time.sleep(0.2)

    text = log.read_text()
    assert card in text
    assert text.count("\n") == 1
    for kept in ("/hook", SECRET, "Secret plan"):
        assert kept not in text


def test_without_notify_a_move_posts_nothing_and_logs_nothing(kb: Kb) -> None:
    kb.env.update(CLAUDE)
    card = add(kb)

    assert kb("task", "move", card, "todo").exit_code == 0

    time.sleep(SETTLE + 1)
    assert not (kb.home / ".local" / "share" / "agent-fabric" / "notify.log").exists()
