"""fabric-panel.service, which `kb doctor --fix` installs and starts beside fabricd once a project is allowed, and `kb
doctor` checks (docs/design.md §4.8, §5). It shares fabricd's unit code, whose states test_fabricd_unit.py covers."""

from pathlib import Path

import pytest
from conftest import Kb, Lab, a_stub
from test_fabricd_unit import UNITS, doctor, installed_fabricd

RUNNING = "running: it serves the live panel"
FIRST = ["--user daemon-reload", "--user enable --now fabric-panel.service"]


def installed_kb_go(kb: Kb, bin_dir: Path | None = None) -> Path:
    """The kb-go scripts/install.sh builds beside kb, which the unit runs."""
    return a_stub(bin_dir or kb.home / ".local" / "bin", "kb-go", "#!/bin/sh\n")


@pytest.fixture(autouse=True)
def installed(lab: Lab) -> None:
    installed_fabricd(lab.kb)
    installed_kb_go(lab.kb)


def rows(kb: Kb, *argv: str) -> list[tuple[str, str]]:
    return [(row["status"], row["detail"]) for row in doctor(kb, *argv)["checks"] if row["check"] == "panel"]


def the_unit(kb: Kb) -> Path:
    return kb.home / UNITS / "fabric-panel.service"


def calls(kb: Kb) -> list[str]:
    log = kb.home / "systemctl.log"
    lines = log.read_text().splitlines() if log.exists() else []
    return [line for line in lines if line.endswith("fabric-panel.service") or line == "--user daemon-reload"]


def config(kb: Kb) -> Path:
    return kb.home / ".config" / "agent-fabric" / "config.toml"


def test_no_panel_until_a_project_is_allowed(lab: Lab) -> None:
    allowed = config(lab.kb).read_text()
    config(lab.kb).write_text("")

    assert rows(lab.kb, "--fix") == []
    assert not the_unit(lab.kb).exists()

    config(lab.kb).write_text(allowed)

    assert rows(lab.kb, "--fix") == [("fixed", RUNNING)]


def test_doctor_reports_a_missing_panel_and_fix_installs_and_starts_it(lab: Lab) -> None:
    assert rows(lab.kb) == [("missing", "the panel doesn't run on its own")]

    assert rows(lab.kb, "--fix") == [("fixed", RUNNING)]
    assert calls(lab.kb)[-2:] == FIRST

    assert rows(lab.kb) == [("ok", RUNNING)]


def test_the_unit_runs_the_installed_kb_go_panel(lab: Lab, tmp_path: Path) -> None:
    lab.kb.env["XDG_CONFIG_HOME"] = str(tmp_path / "config")
    (tmp_path / "config" / "agent-fabric").mkdir(parents=True)
    (tmp_path / "config" / "agent-fabric" / "config.toml").write_text(config(lab.kb).read_text())

    lab.kb("doctor", "--fix")

    text = the_unit(lab.kb).read_text()
    assert f'ExecStart="{lab.kb.home}/.local/bin/kb-go" panel\n' in text
    assert f'Environment="XDG_CONFIG_HOME={tmp_path}/config"\n' in text
    for line in ("Type=exec", "Restart=on-failure", "RestartPreventExitStatus=2"):
        assert f"\n{line}\n" in text
    assert text.endswith("[Install]\nWantedBy=default.target\n")


def test_a_panel_without_kb_go_says_to_install_it(lab: Lab) -> None:
    (lab.kb.home / ".local" / "bin" / "kb-go").unlink()

    [(status, detail)] = rows(lab.kb, "--fix")

    assert status == "problem"
    assert "kb-go, which isn't there" in detail
    assert not the_unit(lab.kb).exists()


@pytest.mark.parametrize(
    ("table", "said"),
    [
        ('listen = "0.0.0.0:8090"', "[panel] listen"),
        ('listen = "[::]:8090"', "[panel] listen"),
        ('listen = "::1:8090"', "[panel] listen"),
        ('listen = "devbox:8090"', "[panel] listen"),
        ('listen = "127.0.0.1:99999"', "[panel] listen"),
        ('listen = "127.0.0.1:+8090"', "[panel] listen"),
        ('listen = "[fe80::1%lo]:8090"', "[panel] listen"),
        ("listen = 8090", "[panel] listen"),
        ("listen = []", "[panel] listen"),
        ('listen = ["127.0.0.1:8090", "0.0.0.0:8091"]', "[panel] listen"),
        ('listen = ["127.0.0.1:8090", 8091]', "[panel] listen"),
        ('listen = ["127.0.0.1:8090", "127.0.0.1:8090"]', "[panel] listen"),
        ('listen = ["[::1]:8090", "[0::1]:08090"]', "[panel] listen"),  # one socket, written two ways
        ('listen = ["127.0.0.1:8090", "[::ffff:127.0.0.1]:8090"]', "[panel] listen"),  # IPv4, mapped into IPv6
        ('listen = "[::ffff:0.0.0.0]:8090"', "[panel] listen"),  # IPv4's wildcard, mapped
        ('hosts = "devbox"', "[panel] hosts"),
        ('hosts = ["devbox:8090"]', "[panel] hosts"),
    ],
)
def test_a_panel_setting_it_would_stop_on_is_a_problem(lab: Lab, table: str, said: str) -> None:
    config(lab.kb).write_text(config(lab.kb).read_text() + f"\n[panel]\n{table}\n")

    [(status, detail)] = rows(lab.kb, "--fix")

    assert status == "problem"
    assert detail.startswith(f"can't start: {said}")
    assert not the_unit(lab.kb).exists()


@pytest.mark.parametrize(
    "table",
    [
        'listen = "100.64.0.7:8079"',
        'listen = "[::1]:8090"',
        'listen = ["127.0.0.1:8090", "100.64.0.7:8079"]',  # loopback and a tailnet's address
        'hosts = ["devbox.example.ts.net"]',
    ],
)
def test_panel_settings_it_takes_start_it(lab: Lab, table: str) -> None:
    config(lab.kb).write_text(config(lab.kb).read_text() + f"\n[panel]\n{table}\n")

    assert rows(lab.kb, "--fix") == [("fixed", RUNNING)]
