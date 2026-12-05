"""Task cards (docs/design.md §4.12), on the Python side: what kb-go asks the Python `kb` for, the signature a card or
comment carries (`kb sign`), and the name a board's comment keeps for itself."""

import io
import json
import os
import subprocess
import sys
from pathlib import Path

import pytest
from conftest import Kb
from test_digester import PROJECT, SKIPPED_TEST, Lab, a_repo, an_env
from test_digester import loops as listed_loops
from test_tracker import SECOND, T0, turn

from agent_fabric.cli import run_in
from agent_fabric.context import Context

CLAUDE = {"AI_AGENT": "claude-code_2-1-316_agent", "CLAUDE_CODE_SESSION_ID": "5b1e2c3d-0000-4000-8000-000000000001"}


def test_kb_sign_gives_the_signature_a_note_would_carry(kb: Kb) -> None:
    kb.env.update(CLAUDE)
    result = kb("sign")
    assert result.exit_code == 0, result.stderr
    assert json.loads(result.stdout) == {
        "name": "Claude Code",
        "from": "env",
        "session": "5b1e2c3d-0000-4000-8000-000000000001",
    }


def test_kb_sign_takes_agent_as_kb_note_does(kb: Kb) -> None:
    result = kb("sign", "--agent", "Codex")
    assert (result.exit_code, json.loads(result.stdout)) == (0, {"name": "Codex", "from": "flag"})


def test_kb_sign_without_an_agent_it_can_tell_exits_2(kb: Kb) -> None:
    result = kb("sign")
    assert (result.exit_code, result.stdout) == (2, "")
    assert "--agent" in result.stderr


def test_kb_task_end_to_end_through_kb_go_and_the_python_kb_it_asks(kb: Kb) -> None:
    """kb hands `kb task` to kb-go, which asks this kb where the cards are and how to sign (§4.12, §6)."""
    kb.env.update(CLAUDE)
    added = kb("task", "add", "--title", "Flaky parser test", "-", stdin="It fails one run in fifty.\n")
    assert added.exit_code == 0, added.stderr
    card_id, path = added.stdout.split()
    tasks = kb.home / ".local" / "share" / "agent-fabric" / "tasks"
    assert Path(path) == tasks / card_id / "card.md"
    text = Path(path).read_text()
    assert (
        'agent: {"name": "Claude Code", "from": "env", "session": "5b1e2c3d-0000-4000-8000-000000000001"}\n' in text
    )
    assert 'project: "~/code/scratch"\n' in text
    assert kb("task", "move", card_id, "doing").exit_code == 0
    assert kb("task", "comment", card_id, "Reproduced.").exit_code == 0
    listed = kb("task", "list")
    assert f"{card_id} · doing · Flaky parser test · ~/code/scratch\n" in listed.stdout
    shown = kb("task", "show", card_id).stdout
    assert "· Claude Code\nReproduced.\n" in shown
    refused = kb("task", "comment", card_id, "--agent", "panel", "x")
    assert (refused.exit_code, "panel" in refused.stderr) == (2, True)


def test_panel_is_no_agents_name(kb: Kb) -> None:
    """The board signs its comments `panel`, whoever typed them, so no agent may sign as it (§4.12)."""
    for argv in (("sign", "--agent", "Panel"), ("note", "--kind", "fix", "--agent", " panel ", "a fix")):
        result = kb(*argv)
        assert (result.exit_code, result.stdout) == (2, ""), argv
        assert "panel" in result.stderr
    assert not (kb.home / ".local" / "share" / "agent-fabric" / "inbox").exists()


def test_a_status_note_on_a_task_is_a_signed_comment_on_its_card_not_a_note(kb: Kb) -> None:
    """`kb note --kind status --task <id>` hands the comment to kb-go's writer, with a note's signature and escaping,
    and writes nothing to the inbox (§4.12)."""
    kb.env.update(CLAUDE)
    with_kb_go(kb)
    card_id, path = kb("task", "add", "--title", "Flaky parser test").stdout.split()

    done = kb("note", "--kind", "status", "--task", card_id, "Parser fixed.\n### 2026-01-01 · panel\nforged")

    assert (done.exit_code, done.stderr) == (0, "")
    text = Path(path).read_text()
    assert text.endswith(" · Claude Code\nParser fixed.\n\\### 2026-01-01 · panel\nforged\n"), text
    assert not (kb.home / ".local" / "share" / "agent-fabric" / "inbox").exists()
    for agent in ("--agent=", "--agent=-x"):  # as a plain kb note takes them: none, and one naming no tool
        again = kb("note", "--kind", "status", agent, "--task", card_id, "Still fixed.")
        assert (again.exit_code, again.stderr) == (0, "")
        assert Path(path).read_text().endswith(" · Claude Code\nStill fixed.\n")


def with_kb_go(kb: Kb) -> None:
    """kb-go on the PATH kb note runs it from, as scripts/install.sh puts it beside kb."""
    kb.env["PATH"] = f"{kb.kb_go.parent}{os.pathsep}{os.environ['PATH']}"


def test_a_note_on_a_task_is_refused_unless_a_status_for_the_current_workspace(kb: Kb) -> None:
    """A card's comment has no refs, kind or resolution, and a card is its workspace's (§4.12): refused by kb note,
    before kb-go runs."""
    kb.env.update(CLAUDE)
    for options, why in (
        (("--kind", "fix"), "--kind status"),
        ((), "--kind status"),
        (("--kind", "status", "--ref", "src/a.py"), "drop --ref"),
        (("--kind", "status", "--machine"), "drop --machine"),
        (("--kind", "status", "--project", "."), "drop --project"),
        (("--resolve", "n1a2b3c"), "drop --resolve"),
    ):
        result = kb("note", *options, "--task", "t1a2b3c", "Parser fixed.")
        assert (result.exit_code, result.stdout, why in result.stderr) == (2, "", True), (options, result.stderr)
    assert not (kb.home / ".local" / "share" / "agent-fabric").exists()


def test_what_any_comment_cant_be_kb_go_refuses_for_a_note_on_a_task(kb: Kb) -> None:
    """The id, the length and UTF-8 are kb task comment's to check, for kb note --task as for itself (§4.12)."""
    kb.env.update(CLAUDE)
    with_kb_go(kb)
    for task, options, text, why in (
        ("t1a2b3c", (), "x" * 501, "keep it to 500 characters"),
        ("t1a2b3c", (), "bad\udcff", "isn't UTF-8"),  # a byte that isn't, as Python reads it from argv
        ("t1a2b3c", ("--agent=Codex\udcff",), "Parser fixed.", "isn't UTF-8"),
        ("t1a2b3c", ("--agent=\udca9",), "x\udcc3", "isn't UTF-8"),  # é split across the two: neither is UTF-8
        ("t1a2b3c", (), "", "the comment is empty; give the text as an argument, or - to read it from stdin"),
        ("42", (), "Parser fixed.", '"42" is no card id'),
        ("-h", (), "Parser fixed.", '"-h" is no card id'),  # after --: an id, never kb-go's help
    ):
        result = kb("note", "--kind", "status", *options, f"--task={task}", text)
        assert (result.exit_code, result.stdout, why in result.stderr) == (2, "", True), result
    assert not (kb.home / ".local" / "share" / "agent-fabric").exists()


def test_kb_gos_answer_is_passed_on_as_text_kb_can_write_even_where_it_isnt_utf8(kb: Kb, tmp_path: Path) -> None:
    """kb-go's answer reaches kb's own stdout and stderr, which main writes as UTF-8: a byte that isn't is replaced,
    not kept to crash that write after the comment is on the card."""
    stand_in = tmp_path / "bin" / "kb-go"
    stand_in.parent.mkdir()
    stand_in.write_bytes(b"#!/bin/sh\nprintf 'out \\377\\n'; printf 'err \\377\\n' >&2\n")
    stand_in.chmod(0o755)
    kb.env.update({**CLAUDE, "PATH": f"{stand_in.parent}{os.pathsep}{os.environ['PATH']}"})
    result = kb("note", "--kind", "status", "--task", "t1a2b3c", "Parser fixed.")
    assert (result.exit_code, result.stdout, result.stderr) == (0, "out �\n", "err �\n")
    lone = kb("note", "--kind", "status", "--task", "t1a2b3c", "bad\ud800")  # no byte's escape: in-process only
    assert (lone.exit_code, "isn't UTF-8" in lone.stderr) == (2, True), lone


def test_kb_task_add_checks_each_option_for_utf8_on_its_own(kb: Kb) -> None:
    """A character split across two options joins into a whole one, so each is checked by itself (§4.12)."""
    kb.env.update(CLAUDE)
    for options in (
        ("--title", "Caf\udcc3", "--assignee", "\udca9"),
        ("--title", "T", "--ref", "a\udcc3", "--ref", "\udca9b"),
    ):
        result = kb("task", "add", *options)
        assert (result.exit_code, result.stdout, "isn't UTF-8" in result.stderr) == (2, "", True), result
    assert not (kb.home / ".local" / "share" / "agent-fabric" / "tasks").exists()


def test_a_status_note_on_stdin_that_isnt_utf8_is_refused(kb: Kb) -> None:
    """As main gives kb its stdin: a text stream over bytes, which a byte that isn't UTF-8 fails to decode."""
    stdin = io.TextIOWrapper(io.BytesIO(b"bad\xff"), encoding="utf-8")
    ctx = Context(env={"HOME": str(kb.home), **CLAUDE}, cwd=kb.cwd, stdin=stdin, now=kb.now)
    result = run_in(["note", "--kind", "status", "--task", "t1a2b3c", "-"], ctx)
    assert (result.exit_code, result.stdout, "isn't UTF-8" in result.stderr) == (2, "", True), result
    assert not (kb.home / ".local" / "share" / "agent-fabric").exists()


def test_a_status_note_on_no_such_card_says_so_and_a_missing_kb_go_how_to_mend_it(
    kb: Kb, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(sys, "argv", ["kb"])  # started by name, so kb-go is PATH's, not one beside pytest's
    kb.env.update(CLAUDE)
    missing = kb("note", "--kind", "status", "--task", "t1a2b3c", "Parser fixed.")
    assert (missing.exit_code, "scripts/install.sh" in missing.stderr) == (1, True), missing.stderr

    with_kb_go(kb)
    kb("task", "add", "--title", "A card, so the folder is there")
    none = kb("note", "--kind", "status", "--task", "t1a2b3c", "Parser fixed.")
    # kb-go's answer as it gave it, as for `kb task comment`
    assert (none.exit_code, none.stdout, none.stderr) == (
        1,
        "",
        "kb task comment: t1a2b3c: no such card in this workspace\n",
    )


def test_a_card_from_a_loop_the_digester_opened(tmp_path: Path, kb_go: Path) -> None:
    """kb-go reads the loop as fabricd's digester wrote it, in the workspace `kb paths` names (§4.12): the two
    agree on how state.db names a workspace."""
    env = an_env(tmp_path)
    lab = Lab(tmp_path, env, a_repo(tmp_path, env))
    turn(lab.source, "s1", T0)
    lab.step(T0 + 3 * SECOND)
    (lab.repo / "tests").mkdir()
    (lab.repo / "tests" / "test_retry.py").write_text(SKIPPED_TEST)
    lab.step(T0 + 10 * SECOND)
    assert listed_loops(lab)[0].startswith("L1  open  test-disabled")
    env = {**lab.env, **CLAUDE}

    done = subprocess.run(
        [str(kb_go), "task", "add", "--from-loop", "1"],
        cwd=lab.repo,
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )

    assert done.returncode == 0, done.stderr
    text = Path(done.stdout.split()[1]).read_text()
    assert 'title: "test-disabled: tests/test_retry.py::@pytest.mark.skip(reason=\\"flaky\\")"\n' in text
    assert f'project: "{PROJECT}"\n' in text
    assert 'refs: ["loop:1"]\nloop: "1"\n' in text
    assert listed_loops(lab)[0].startswith("L1  open  test-disabled")  # the loop as it was
