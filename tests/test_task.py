"""Task cards (docs/design.md §4.12), on the Python side: what kb-go asks the Python `kb` for, the signature a card or
comment carries (`kb sign`), and the name a board's comment keeps for itself."""

import json
import subprocess
from pathlib import Path

from conftest import Kb
from test_digester import PROJECT, SKIPPED_TEST, Lab, a_repo, an_env
from test_digester import loops as listed_loops
from test_tracker import SECOND, T0, turn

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
