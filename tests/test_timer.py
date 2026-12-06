"""fabric-ingest@default.timer, which `kb doctor --fix` installs and `kb doctor` checks (docs/design.md §5)."""

import errno
import os
from pathlib import Path
from typing import Any

import pytest
import toon_format
from conftest import PROJECT, Kb, Lab, a_stub

from agent_fabric import timer

UNITS = Path(".config") / "systemd" / "user"
DAILY = "runs kb ingest daily at 03:00"


def installed_kb(kb: Kb, tool_dir: Path | None = None) -> Path:
    """The kb scripts/install.sh installs, which the service runs."""
    tools = tool_dir or kb.home / ".local" / "share" / "uv" / "tools"
    return a_stub(tools / "agent-fabric" / "bin", "kb", "#!/bin/sh\n")


@pytest.fixture(autouse=True)
def kb_installed(lab: Lab) -> None:
    installed_kb(lab.kb)


def doctor(kb: Kb, *argv: str) -> dict[str, Any]:
    decoded = toon_format.decode(kb("doctor", *argv).stdout)
    assert isinstance(decoded, dict)
    return decoded


def timer_rows(kb: Kb, *argv: str) -> list[tuple[str, str]]:
    return [(row["status"], row["detail"]) for row in doctor(kb, *argv)["checks"] if row["check"] == "timer"]


def steps(kb: Kb, *argv: str) -> list[str]:
    return [step["step"] for step in doctor(kb, *argv).get("next", [])]


def unit(kb: Kb, name: str) -> str:
    return (kb.home / UNITS / name).read_text()


def calls(kb: Kb) -> list[str]:
    log = kb.home / "systemctl.log"
    return log.read_text().splitlines() if log.exists() else []


def systemd_state(kb: Kb, name: str, text: str = "") -> None:
    (kb.home / "systemctl").mkdir(exist_ok=True)
    (kb.home / "systemctl" / name).write_text(text)


def test_no_timer_until_a_project_is_allowed(lab: Lab) -> None:
    (lab.kb.home / ".config" / "agent-fabric" / "config.toml").write_text("")

    assert timer_rows(lab.kb, "--fix") == []
    assert not (lab.kb.home / UNITS).exists()
    assert calls(lab.kb) == []


def test_doctor_reports_a_missing_timer_and_fix_installs_it(lab: Lab) -> None:
    assert timer_rows(lab.kb) == [("missing", "kb ingest doesn't run on its own")]
    assert calls(lab.kb) == []

    assert timer_rows(lab.kb, "--fix") == [("fixed", DAILY)]
    assert calls(lab.kb) == ["--user daemon-reload", "--user enable --now fabric-ingest@default.timer"]
    assert "OnCalendar=*-*-* 03:00:00\nPersistent=true\n" in unit(lab.kb, "fabric-ingest@default.timer")
    assert "WantedBy=timers.target" in unit(lab.kb, "fabric-ingest@default.timer")

    assert timer_rows(lab.kb) == [("ok", DAILY)]


def test_the_service_runs_the_installed_kb_with_the_folders_of_its_tools(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")

    service = unit(lab.kb, "fabric-ingest@default.service")
    kb = lab.kb.home / ".local" / "share" / "uv" / "tools" / "agent-fabric" / "bin" / "kb"
    assert f'ExecStart="{kb}" ingest --workspace "default"\n' in service
    # codex and gitleaks are the stubs here; git is the system's. A unit's PATH has none of a shell's additions.
    path = next(line for line in service.splitlines() if line.startswith("Environment="))
    assert path.startswith(f'Environment="PATH={tmp_path / "stubs"}:')
    assert "Type=oneshot" in service


def test_the_service_keeps_a_moved_data_folder(lab: Lab, tmp_path: Path) -> None:
    lab.kb.env["XDG_DATA_HOME"] = str(tmp_path / "data 100%")
    installed_kb(lab.kb, tmp_path / "data 100%" / "uv" / "tools")

    lab.kb("doctor", "--fix")

    assert f'Environment="XDG_DATA_HOME={tmp_path}/data 100%%"\n' in unit(lab.kb, "fabric-ingest@default.service")


def test_the_service_keeps_a_moved_bin_folder_where_it_finds_kb_go(lab: Lab, tmp_path: Path) -> None:
    # Which kb ingest runs to keep the search index current (docs/design.md §4.9).
    lab.kb.env |= {"UV_TOOL_BIN_DIR": str(tmp_path / "tools bin"), "XDG_BIN_HOME": str(tmp_path / "bin")}

    lab.kb("doctor", "--fix")

    service = unit(lab.kb, "fabric-ingest@default.service")
    assert f'Environment="UV_TOOL_BIN_DIR={tmp_path}/tools bin"\n' in service
    assert f'Environment="XDG_BIN_HOME={tmp_path}/bin"\n' in service


def test_a_unit_kb_did_not_write_this_way_is_outdated_and_fix_rewrites_it(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    timer = lab.kb.home / UNITS / "fabric-ingest@default.timer"
    written = timer.read_text()
    timer.write_text(written.replace("03:00:00", "Mon 03:00:00"))

    assert timer_rows(lab.kb) == [("outdated", "kb ingest runs from an old unit")]
    assert timer_rows(lab.kb, "--fix") == [("fixed", DAILY)]
    assert timer.read_text() == written


def test_doctor_reports_a_failed_run_and_where_to_read_why(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "result", "exit-code")

    assert timer_rows(lab.kb) == [("problem", "the last run failed (exit-code)")]
    assert any("journalctl --user -u fabric-ingest@default" in step for step in steps(lab.kb))
    assert lab.kb("doctor").exit_code == 1


def test_where_systemd_cannot_be_asked_doctor_checks_only_the_files(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "no-bus")
    systemd_state(lab.kb, "result", "exit-code")

    [(status, detail)] = timer_rows(lab.kb)

    assert status == "ok"
    assert "can't ask systemd" in detail


def test_fix_reports_a_timer_systemd_would_not_turn_on(lab: Lab) -> None:
    systemd_state(lab.kb, "cannot-enable")

    [(status, detail)] = timer_rows(lab.kb, "--fix")

    assert status == "problem"
    assert "Access denied" in detail
    assert any("systemctl --user enable --now fabric-ingest@default.timer" in step for step in steps(lab.kb, "--fix"))


def only_on_path(lab: Lab, tmp_path: Path, *tools: str) -> None:
    """A PATH with only these tools, as stubs: no systemctl or codex this machine may have."""
    for tool in tools:
        a_stub(tmp_path / "only", tool, "#!/bin/sh\n")
    lab.kb.env["PATH"] = str(tmp_path / "only")


def test_without_systemd_doctor_says_to_run_ingest_by_hand(lab: Lab, tmp_path: Path) -> None:
    only_on_path(lab, tmp_path, "codex", "gitleaks")

    assert timer_rows(lab.kb, "--fix") == [("ok", "no systemd here, so kb ingest runs only when you start it")]
    assert "Run kb ingest yourself every few days" in steps(lab.kb)
    assert lab.kb("doctor").exit_code == 1  # kb isn't on this PATH; the timer row alone wouldn't fail it
    assert not (lab.kb.home / UNITS).exists()


def test_codex_off_the_shells_path_is_no_problem_while_the_units_path_finds_it(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    written = unit(lab.kb, "fabric-ingest@default.service")
    only_on_path(lab, tmp_path, "gitleaks")  # a shell without nvm, such as ssh's
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    result = lab.kb("doctor", "--fix")

    assert timer_rows(lab.kb, "--fix") == [("ok", DAILY)]  # checked, not rewritten from a PATH without codex
    assert "codex isn't on PATH" not in result.stdout
    assert unit(lab.kb, "fabric-ingest@default.service") == written


def test_codex_off_the_shells_path_is_a_problem_while_the_timer_is_masked(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    timer_file = lab.kb.home / UNITS / "fabric-ingest@default.timer"
    timer_file.unlink()
    timer_file.symlink_to("/dev/null")  # no run uses the unit's PATH: ingest runs only from a shell
    only_on_path(lab, tmp_path, "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    assert "codex isn't on PATH" in lab.kb("doctor").stdout


def test_codex_off_the_shells_path_is_a_problem_while_the_timer_is_disabled(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "enabled", "disabled")  # ingest runs only from a shell
    only_on_path(lab, tmp_path, "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    assert "codex isn't on PATH" in lab.kb("doctor").stdout


def test_from_a_shell_without_codex_only_a_tool_the_unit_lost_counts(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    timer_file = lab.kb.home / UNITS / "fabric-ingest@default.timer"
    timer_file.write_text(timer_file.read_text().replace("03:00:00", "Mon 03:00:00"))
    only_on_path(lab, tmp_path, "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    # Such a shell may lack the variables the unit carries too; a shell with codex says it's old, and rewrites it.
    assert timer_rows(lab.kb, "--fix") == [("ok", DAILY)]


def test_from_a_shell_without_codex_a_unit_whose_kb_is_gone_is_a_problem(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    only_on_path(lab, tmp_path, "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())
    installed_kb(lab.kb).unlink()

    [(status, detail)] = timer_rows(lab.kb)

    assert (status, "isn't there" in detail) == ("problem", True)
    assert "codex isn't on PATH" in lab.kb("doctor").stdout  # no run finds it either


def test_codex_found_by_neither_the_shell_nor_the_unit_is_a_problem(lab: Lab, tmp_path: Path) -> None:
    only_on_path(lab, tmp_path, "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())
    codex = a_stub(tmp_path / "nvm-bin", "codex", "#!/bin/sh\n")
    lab.kb.env["PATH"] = f"{codex.parent}:{lab.kb.env['PATH']}"
    lab.kb("doctor", "--fix")
    assert str(codex.parent) in timer.saved_path(unit(lab.kb, "fabric-ingest@default.service")).split(":")
    codex.unlink()  # its node version removed

    result = lab.kb("doctor", "--fix")

    assert "codex isn't on PATH" in result.stdout
    assert timer_rows(lab.kb) == [("problem", "its PATH no longer finds codex, so each run fails")]
    assert "Run kb doctor --fix from a shell whose PATH finds codex" in steps(lab.kb)


def test_from_a_shell_without_node_a_unit_that_lost_codexs_node_is_a_problem(
    lab: Lab, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(timer, "BASE_PATH", ())  # a machine's own node, as on CI, would still be found there
    codex = a_stub(tmp_path / "codex-bin", "codex", "#!/usr/bin/env node\n")  # a script outside node's folder
    node = a_stub(tmp_path / "old-node", "node", "#!/bin/sh\n")
    only_on_path(lab, tmp_path, "gitleaks", "git")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())
    shell = lab.kb.env["PATH"]
    lab.kb.env["PATH"] = f"{codex.parent}:{node.parent}:{shell}"
    lab.kb("doctor", "--fix")
    node.unlink()  # as when nvm removes a version
    lab.kb.env["PATH"] = shell  # a shell without nvm, which has no node to show

    assert timer_rows(lab.kb) == [("problem", "its PATH no longer finds node, so each run fails")]


def test_fix_writes_no_unit_while_codexs_node_is_not_on_path(
    lab: Lab, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(timer, "BASE_PATH", ())  # a machine's own node, as on CI, would still be found there
    only_on_path(lab, tmp_path, "gitleaks", "git")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())
    a_stub(tmp_path / "only", "codex", "#!/usr/bin/env node\n")  # its node not on this PATH

    lab.kb("doctor", "--fix")

    assert not (lab.kb.home / UNITS / "fabric-ingest@default.service").exists()  # it would lack node at once
    assert ("problem", "node isn't on PATH, and codex runs on it") in [
        (row["status"], row["detail"]) for row in doctor(lab.kb)["checks"] if row["check"] == "ingest"
    ]


def test_a_root_that_isnt_there_needs_no_codex_from_the_shell(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    config = lab.kb.home / ".config" / "agent-fabric" / "config.toml"
    gone = tmp_path / "mnt" / "clientdisk"  # never made: a disk that isn't mounted
    config.write_text(config.read_text() + f'\n[[workspace]]\nroot = "{gone}"\nallow = ["{PROJECT}"]\n')
    only_on_path(lab, tmp_path, "gitleaks")  # a shell without nvm; the default workspace's timer finds codex
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    result = lab.kb("doctor")

    assert "a registered root that isn't there" in result.stdout
    assert "codex isn't on PATH" not in result.stdout


@pytest.mark.parametrize(
    ("first", "needs"),
    [
        ("#!/usr/bin/env node", True),
        ("#!/usr/bin/env -S node --flag", True),
        ("#!/opt/node/bin/node", False),
        ("#!/bin/sh", False),
    ],
)
def test_a_tool_needs_node_on_path_only_where_env_finds_it(tmp_path: Path, first: str, needs: bool) -> None:
    script = a_stub(tmp_path, "codex", f"{first}\n")

    assert timer.runs_on_node(str(script)) is needs


def test_from_a_shell_without_codex_a_timer_without_its_service_is_a_problem(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    (lab.kb.home / UNITS / "fabric-ingest@default.service").unlink()
    only_on_path(lab, tmp_path, "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    assert timer_rows(lab.kb) == [
        ("problem", "fabric-ingest@default.service isn't there, so the timer starts nothing")
    ]
    assert "codex isn't on PATH" in lab.kb("doctor").stdout


def test_a_timer_that_was_stopped_is_not_running_and_fix_starts_it(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "stopped")

    assert timer_rows(lab.kb) == [("missing", "installed but not running")]
    assert timer_rows(lab.kb, "--fix") == [("fixed", DAILY)]
    assert timer_rows(lab.kb) == [("ok", DAILY)]


def test_doctor_asks_systemd_once(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    before = len(calls(lab.kb))

    lab.kb("doctor")

    assert len(calls(lab.kb)) == before + 1


def test_a_unit_kb_cannot_read_is_a_problem_not_a_crash(lab: Lab) -> None:
    (lab.kb.home / UNITS / "fabric-ingest@default.service").mkdir(parents=True)

    [(status, detail)] = timer_rows(lab.kb, "--fix")

    assert status == "problem"
    assert detail.startswith("can't read the units")
    assert any(step.startswith("Look at ~/.config/systemd/user/fabric-ingest@default.*") for step in steps(lab.kb))


def _exists_as_in_313(self: Path, *, follow_symlinks: bool = True) -> bool:
    """Path.exists before Python 3.14: only a missing path reads as False, and a folder kb can't search raises."""
    try:
        os.stat(self, follow_symlinks=follow_symlinks)
    except OSError as e:
        if e.errno not in (errno.ENOENT, errno.ENOTDIR, errno.EBADF, errno.ELOOP):
            raise
        return False
    return True


@pytest.mark.parametrize("allowed", [True, False])
def test_a_units_folder_kb_cannot_read_is_not_a_crash(
    lab: Lab, allowed: bool, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(Path, "exists", _exists_as_in_313)  # so the test shows the crash on any Python
    if not allowed:
        (lab.kb.home / ".config" / "agent-fabric" / "config.toml").write_text("")
    folder = lab.kb.home / UNITS
    folder.mkdir(parents=True)
    folder.chmod(0o000)
    try:
        rows = timer_rows(lab.kb, "--fix")
    finally:
        folder.chmod(0o700)

    if allowed:
        [(status, detail)] = rows
        assert (status, detail.split(" (")[0]) == ("problem", "can't read the units")
    else:  # a notes-only machine, as fabricd's check: no units to read
        assert rows == []


def test_the_units_go_where_systemd_looks_whatever_kbs_config_folder(lab: Lab, tmp_path: Path) -> None:
    moved = tmp_path / "cfg"
    (moved / "agent-fabric").mkdir(parents=True)
    (moved / "agent-fabric" / "config.toml").write_text('[publish]\nallow = ["github.com/me/proj"]\n')
    lab.kb.env["XDG_CONFIG_HOME"] = str(moved)

    assert timer_rows(lab.kb, "--fix") == [("fixed", DAILY)]
    assert f'Environment="XDG_CONFIG_HOME={moved}"\n' in unit(lab.kb, "fabric-ingest@default.service")
    assert not (moved / "systemd").exists()


def test_the_service_gets_nodes_folder_and_codexs_home(lab: Lab, tmp_path: Path) -> None:
    node = a_stub(tmp_path / "node-bin", "node", "#!/bin/sh\n")
    lab.kb.env["PATH"] = f"{node.parent}:{lab.kb.env['PATH']}"
    lab.kb.env["CODEX_HOME"] = str(tmp_path / "codex-home")

    lab.kb("doctor", "--fix")

    service = unit(lab.kb, "fabric-ingest@default.service")
    path = next(line for line in service.splitlines() if line.startswith('Environment="PATH='))
    assert f":{node.parent}:" in path  # wherever git is found, which differs between machines
    assert f'Environment="CODEX_HOME={tmp_path}/codex-home"\n' in service


def test_a_dollar_in_kbs_path_is_not_expanded_by_systemd(lab: Lab, tmp_path: Path) -> None:
    lab.kb.env["UV_TOOL_DIR"] = str(tmp_path / "tools$HOME")
    installed_kb(lab.kb, tmp_path / "tools$HOME")

    lab.kb("doctor", "--fix")

    assert f'ExecStart="{tmp_path}/tools$$HOME/agent-fabric/bin/kb" ingest --workspace "default"\n' in unit(
        lab.kb, "fabric-ingest@default.service"
    )


def test_an_installed_timer_is_still_checked_once_no_project_is_allowed(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    written = unit(lab.kb, "fabric-ingest@default.timer")
    (lab.kb.home / ".config" / "agent-fabric" / "config.toml").write_text("")
    systemd_state(lab.kb, "result", "exit-code")

    assert timer_rows(lab.kb, "--fix") == [("problem", "the last run failed (exit-code)")]
    assert unit(lab.kb, "fabric-ingest@default.timer") == written


def test_a_unit_saved_from_another_shells_path_is_current_while_it_finds_the_tools(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    written = unit(lab.kb, "fabric-ingest@default.service")
    node = a_stub(tmp_path / "other-node", "node", "#!/bin/sh\n")  # as after an `nvm use`
    lab.kb.env["PATH"] = f"{node.parent}:{lab.kb.env['PATH']}"

    assert timer_rows(lab.kb, "--fix") == [("ok", DAILY)]
    assert unit(lab.kb, "fabric-ingest@default.service") == written


def test_a_unit_whose_saved_path_lost_codex_is_outdated(lab: Lab, tmp_path: Path) -> None:
    lab.kb.env["PATH"] = f"{tmp_path / 'stubs'}:/usr/bin:/bin"  # no codex but the stub
    lab.kb("doctor", "--fix")
    moved = a_stub(tmp_path / "moved", "codex", "#!/bin/sh\n")
    (tmp_path / "stubs" / "codex").unlink()
    lab.kb.env["PATH"] = f"{moved.parent}:{lab.kb.env['PATH']}"

    assert timer_rows(lab.kb) == [("outdated", "its PATH no longer finds codex, so each run fails")]
    assert timer_rows(lab.kb, "--fix") == [("fixed", DAILY)]
    assert str(moved.parent) in unit(lab.kb, "fabric-ingest@default.service")


def test_a_timer_the_user_turned_off_stays_off(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "enabled", "disabled")
    turned_off = "turned off (disabled); systemctl --user enable --now fabric-ingest@default.timer turns it back on"

    assert timer_rows(lab.kb, "--fix") == [("ok", turned_off)]
    assert calls(lab.kb)[-1].startswith("--user show")


def test_no_unit_runs_a_kb_that_is_not_installed(lab: Lab) -> None:
    installed_kb(lab.kb).unlink()

    [(status, detail)] = timer_rows(lab.kb, "--fix")

    assert (status, detail) == (
        "problem",
        "the service would run ~/.local/share/uv/tools/agent-fabric/bin/kb, which isn't there",
    )
    assert "Run scripts/install.sh, which installs that kb" in steps(lab.kb)
    assert not (lab.kb.home / UNITS).exists()


def test_a_relative_folder_on_path_goes_into_the_unit_absolute(
    lab: Lab, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    a_stub(tmp_path / "rel" / "bin", "codex", "#!/bin/sh\n")
    monkeypatch.chdir(tmp_path / "rel")
    lab.kb.env["PATH"] = f"bin:{lab.kb.env['PATH']}"

    lab.kb("doctor", "--fix")

    service = unit(lab.kb, "fabric-ingest@default.service")
    assert f":{tmp_path / 'rel' / 'bin'}:" in service
    assert ":bin:" not in service


def test_a_run_that_finds_another_running_is_not_a_failure(lab: Lab) -> None:
    lab.kb("doctor", "--fix")

    assert "SuccessExitStatus=75\n" in unit(lab.kb, "fabric-ingest@default.service")


def test_fix_rewrites_the_units_of_a_timer_the_user_turned_off_and_leaves_it_off(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    timer = lab.kb.home / UNITS / "fabric-ingest@default.timer"
    written = timer.read_text()
    timer.write_text(written.replace("03:00:00", "Mon 03:00:00"))
    systemd_state(lab.kb, "enabled", "disabled")

    [(status, detail)] = timer_rows(lab.kb, "--fix")

    assert (status, detail.split(";")[0]) == ("fixed", "rewrote the units")
    assert "turned off (disabled)" in detail
    assert timer.read_text() == written
    assert calls(lab.kb)[-1] == "--user daemon-reload"
    assert not list((lab.kb.home / UNITS).glob(".*kb-new"))


def test_a_masked_timer_stays_masked(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "enabled", "masked")
    before = len(calls(lab.kb))
    masked = (
        "turned off (masked); systemctl --user unmask fabric-ingest@default.timer && kb doctor --fix turns it back on"
    )

    assert timer_rows(lab.kb, "--fix") == [("ok", masked)]
    assert not any(call.startswith("--user enable") for call in calls(lab.kb)[before:])


def test_a_timer_disabled_without_now_still_fires_and_doctor_says_how_to_stop_it(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    systemd_state(lab.kb, "enabled", "disabled")
    systemd_state(lab.kb, "active", "active")

    [(status, detail)] = timer_rows(lab.kb)

    assert status == "ok"
    assert detail.endswith("but it still waits for its next run")
    assert "Run systemctl --user stop fabric-ingest@default.timer, or tonight's run still happens" in steps(lab.kb)


def test_a_unit_whose_saved_path_lost_node_is_outdated(
    lab: Lab, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setattr(timer, "BASE_PATH", ())  # a machine's own node, as on CI, would still be found there
    node = a_stub(tmp_path / "old-node", "node", "#!/bin/sh\n")
    git = a_stub(tmp_path / "git-only", "git", "#!/bin/sh\n").parent  # the folder of git, and nothing else
    lab.kb.env["PATH"] = f"{tmp_path / 'stubs'}:{node.parent}:{git}"
    lab.kb("doctor", "--fix")
    node.unlink()  # as when nvm removes a version
    lab.kb.env["PATH"] = f"{a_stub(tmp_path / 'new-node', 'node', '#!/bin/sh\n').parent}:{lab.kb.env['PATH']}"

    assert timer_rows(lab.kb) == [("outdated", "its PATH no longer finds node, so each run fails")]


def test_a_unit_kb_cannot_write_is_left_as_it_was(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    folder = lab.kb.home / UNITS
    timer = folder / "fabric-ingest@default.timer"
    timer.write_text(timer.read_text().replace("03:00:00", "Mon 03:00:00"))
    before = {path.name: path.read_text() for path in folder.iterdir()}
    folder.chmod(0o500)
    try:
        report = doctor(lab.kb, "--fix")
    finally:
        folder.chmod(0o700)

    [row] = [row for row in report["checks"] if row["check"] == "timer"]
    assert (row["status"], row["detail"].split(" (")[0]) == ("problem", "can't write it")
    assert {"by": "user", "step": "Make ~/.config/systemd/user writable, then run kb doctor --fix again"} in report[
        "next"
    ]
    assert {path.name: path.read_text() for path in folder.iterdir()} == before


def test_a_unit_masked_by_a_link_to_dev_null_is_left_alone(lab: Lab) -> None:
    folder = lab.kb.home / UNITS
    folder.mkdir(parents=True)
    (folder / "fabric-ingest@default.timer").symlink_to("/dev/null")  # what systemctl mask makes

    [(status, detail)] = timer_rows(lab.kb, "--fix")

    assert (status, detail.split(";")[0]) == ("ok", "turned off (masked)")
    assert (folder / "fabric-ingest@default.timer").is_symlink()
    assert not (folder / "fabric-ingest@default.service").exists()
    assert calls(lab.kb) == []


def test_a_first_install_systemd_would_not_turn_on_is_removed_so_fix_tries_again(lab: Lab) -> None:
    systemd_state(lab.kb, "cannot-enable")

    [(status, detail)] = timer_rows(lab.kb, "--fix")

    assert status == "problem"
    assert detail.endswith("removed the units, so --fix tries again")
    assert not (lab.kb.home / UNITS / "fabric-ingest@default.timer").exists()

    (lab.kb.home / "systemctl" / "cannot-enable").unlink()

    assert timer_rows(lab.kb, "--fix") == [("fixed", DAILY)]


def test_a_masked_service_whose_timer_still_fires_is_a_problem(lab: Lab) -> None:
    lab.kb("doctor", "--fix")
    service = lab.kb.home / UNITS / "fabric-ingest@default.service"
    service.unlink()
    service.symlink_to("/dev/null")

    assert timer_rows(lab.kb, "--fix") == [("problem", "the service is masked, but the timer still fires it")]
    assert service.is_symlink()

    systemd_state(lab.kb, "stopped")

    assert timer_rows(lab.kb)[0][1].startswith("turned off (masked)")


def on_claude(lab: Lab) -> None:
    config = lab.kb.home / ".config" / "agent-fabric" / "config.toml"
    config.write_text(config.read_text() + '\n[ingest]\nbackend = "claude"\n')


def test_a_workspace_on_claude_needs_claude_not_codex(lab: Lab, tmp_path: Path) -> None:
    on_claude(lab)
    only_on_path(lab, tmp_path, "claude", "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())
    lab.kb.env["CLAUDE_CONFIG_DIR"] = str(tmp_path / "claude-home")

    result = lab.kb("doctor", "--fix")

    assert timer_rows(lab.kb) == [("ok", DAILY)]
    assert "isn't on PATH" not in result.stdout
    service = unit(lab.kb, "fabric-ingest@default.service")
    assert f'Environment="PATH={tmp_path / "only"}:' in service
    assert f'Environment="CLAUDE_CONFIG_DIR={tmp_path}/claude-home"\n' in service


def test_fix_leaves_the_timer_alone_while_the_workspaces_backend_is_not_on_path(lab: Lab, tmp_path: Path) -> None:
    lab.kb("doctor", "--fix")
    written = unit(lab.kb, "fabric-ingest@default.service")
    on_claude(lab)
    only_on_path(lab, tmp_path, "codex", "gitleaks")
    a_stub(tmp_path / "only", "systemctl", (tmp_path / "stubs" / "systemctl").read_text())

    result = lab.kb("doctor", "--fix")

    assert "claude isn't on PATH" in result.stdout
    assert unit(lab.kb, "fabric-ingest@default.service") == written


def test_a_unit_whose_saved_path_lost_the_workspaces_backend_is_outdated(lab: Lab, tmp_path: Path) -> None:
    on_claude(lab)
    claude = a_stub(tmp_path / "claude-bin", "claude", "#!/bin/sh\n")
    lab.kb.env["PATH"] = f"{claude.parent}:{lab.kb.env['PATH']}"
    lab.kb("doctor", "--fix")
    moved = a_stub(tmp_path / "moved", "claude", "#!/bin/sh\n")
    claude.unlink()
    lab.kb.env["PATH"] = f"{moved.parent}:{lab.kb.env['PATH']}"

    assert timer_rows(lab.kb) == [("outdated", "its PATH no longer finds claude, so each run fails")]


def test_a_backend_kb_doesnt_have_is_a_problem_on_the_ingest_row(lab: Lab) -> None:
    config = lab.kb.home / ".config" / "agent-fabric" / "config.toml"
    config.write_text(config.read_text() + '\n[ingest]\nbackend = "cursor"\n')

    rows = [(row["status"], row["detail"]) for row in doctor(lab.kb)["checks"] if row["check"] == "ingest"]

    assert rows == [("problem", "the backend 'cursor' isn't one this kb has: codex, claude")]


def test_no_timer_for_a_workspace_whose_backend_kb_doesnt_have(lab: Lab) -> None:
    config = lab.kb.home / ".config" / "agent-fabric" / "config.toml"
    config.write_text(config.read_text() + '\n[ingest]\nbackend = "cursor"\n')

    assert timer_rows(lab.kb, "--fix") == []
    assert not (lab.kb.home / UNITS / "fabric-ingest@default.timer").exists()


def test_a_unit_carries_only_its_own_backends_home(lab: Lab, tmp_path: Path) -> None:
    lab.kb.env["CODEX_HOME"] = str(tmp_path / "codex-home")
    lab.kb.env["CLAUDE_CONFIG_DIR"] = str(tmp_path / "claude-home")

    lab.kb("doctor", "--fix")

    service = unit(lab.kb, "fabric-ingest@default.service")
    assert "CODEX_HOME=" in service
    assert "CLAUDE_CONFIG_DIR" not in service
