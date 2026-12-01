"""fabricd.service and fabric-panel.service: fabricd and the panel as systemd user units, which `kb doctor --fix`
writes and starts once some workspace allows a project, as it does ingest's timers (docs/design.md §5). The allow list
is the user's say-so to publish, and a machine that only takes notes gets no daemon. A unit the user turned off stays
off, and a unit kb installed is still checked once no project is allowed, but only written or started while one is. A
unit that doesn't start with kb's header is the user's own, and kb leaves it as it is. A `Service` says what differs
between the two."""

import contextlib
import shlex
import shutil
from collections.abc import Callable, Mapping
from dataclasses import dataclass
from pathlib import Path

from agent_fabric.config import BAD_CONFIG, LOCKED, Config, fabricd_settings, panel_settings
from agent_fabric.paths import config_file, expand, tilde, units_dir, uv_bin_dir, uv_tool_dir
from agent_fabric.report import Row
from agent_fabric.timer import (
    BASE_PATH,
    CARRIED,
    HEADER,
    OFF,
    RELOAD,
    SAVED_PATH,
    _masked,
    _quoted,
    _read,
    _systemctl,
    saved_path,
)

NAME = "fabricd.service"
TOOLS = ("gitleaks", "git")  # what a digest's write runs (§4.5), in the order PATH searches them
HOMES = ("COPILOT_HOME",)  # where Copilot CLI's sessions are, when moved
# How long a stop waits before it kills: past a digest write's gitleaks scan (60 s) and wiki commit (120 s, for its
# hooks), with room for the step's git reads; systemd's default, 90 s, would kill a commit halfway.
STOP_WAIT = 300
RUNNING = "running: it follows the agents' sessions and writes their digests"
PANEL_RUNNING = "running: it serves the live panel"


@dataclass(frozen=True)
class Service:
    """A long-running program of kb's, as a unit: what it runs, and how its row talks about it."""

    name: str  # the unit's file name
    check: str  # its row's name in kb doctor's report
    what: str  # how a sentence names it
    program: Callable[[Mapping[str, str]], Path]  # what scripts/install.sh installs, which the unit runs
    unit: Callable[[Mapping[str, str]], str]  # the unit as kb would write it now
    settings: Callable[[Config], object]  # reads its settings: ValueError where it would stop on them, exiting 2
    running: str  # its row's detail while it runs
    by_hand: Callable[[Mapping[str, str]], str]  # how to run it in a terminal, where there's no systemd
    tools: tuple[str, ...] = ()  # what it runs, which the unit's PATH has to find
    lost: str = ""  # what goes wrong once its PATH no longer finds one of them
    locked: bool = False  # whether it exits 3 while another holds its data folder


def installed_fabricd(env: Mapping[str, str]) -> Path:
    """The fabricd scripts/install.sh installs beside kb, which the unit runs: not a virtualenv's."""
    return uv_tool_dir(env) / "agent-fabric" / "bin" / "fabricd"


def installed_kb_go(env: Mapping[str, str]) -> Path:
    """The kb-go scripts/install.sh builds beside kb, which the panel's unit runs."""
    return uv_bin_dir(env) / "kb-go"


def _path(env: Mapping[str, str], tools: tuple[str, ...]) -> str:
    """The folders of the tools a program runs, from the PATH kb runs with: a unit gets none of a shell's PATH."""
    found = (shutil.which(tool, path=env.get("PATH", "")) for tool in tools)
    folders = [str(Path(tool).absolute().parent) for tool in found if tool]
    return ":".join(dict.fromkeys([*folders, *BASE_PATH]))


def _environment(env: Mapping[str, str], tools: tuple[str, ...], homes: tuple[str, ...] = ()) -> str:
    named = [(name, env.get(name) or "") for name in CARRIED] + [
        (name, str(expand(env.get(name) or "", env)))
        for name in homes  # `~` expanded, as Copilot's reader does
    ]
    carried = [(name, value) for name, value in named if Path(value).is_absolute()]
    return "".join(
        f"Environment={_quoted(f'{name}={value}')}\n" for name, value in [("PATH", _path(env, tools)), *carried]
    )


def unit(env: Mapping[str, str]) -> str:
    """fabricd's unit as kb would write it now. A stop signals fabricd alone (`KillMode=mixed`): it waits for the step
    under way, and the git or gitleaks run of that step mustn't be killed with it (§5). A config it can't read stops
    it until the user fixes it and `kb doctor --fix` starts it again, and so does another fabricd on its data folder;
    any other failure restarts it."""
    return (
        f"{HEADER}[Unit]\nDescription=fabricd: digests of the agents' sessions\n\n"
        f"[Service]\nType=exec\n{_environment(env, TOOLS, HOMES)}"
        f"ExecStart={_quoted(str(installed_fabricd(env)), command=True)}\n"
        f"Restart=on-failure\nRestartSec=30\nRestartPreventExitStatus={BAD_CONFIG} {LOCKED}\n"
        f"KillMode=mixed\nTimeoutStopSec={STOP_WAIT}\n\n"
        "[Install]\nWantedBy=default.target\n"
    )


def panel_unit(env: Mapping[str, str]) -> str:
    """The panel's unit (§4.8): `kb-go panel`. A config it can't use stops it until the user fixes it; any other
    failure restarts it, as an address that isn't there yet, such as Tailscale's at boot."""
    return (
        f"{HEADER}[Unit]\nDescription=fabric-panel: the live panel of the agents' sessions\n\n"
        f"[Service]\nType=exec\n{_environment(env, ())}"
        f"ExecStart={_quoted(str(installed_kb_go(env)), command=True)} panel\n"
        f"Restart=on-failure\nRestartSec=10\nRestartPreventExitStatus={BAD_CONFIG}\n\n"
        "[Install]\nWantedBy=default.target\n"
    )


FABRICD = Service(
    NAME,
    "fabricd",
    "fabricd",
    installed_fabricd,
    unit,
    fabricd_settings,
    RUNNING,
    lambda env: "fabricd",
    TOOLS,
    "no digest can be written",
    locked=True,
)
PANEL = Service(
    "fabric-panel.service",
    "panel",
    "the panel",
    installed_kb_go,
    panel_unit,
    panel_settings,
    PANEL_RUNNING,
    lambda env: f"{tilde(installed_kb_go(env), env)} panel",
)
SERVICES = (FABRICD, PANEL)


def check(
    service: Service, env: Mapping[str, str], config: Config | Exception, *, wanted: bool, fix: bool
) -> list[Row]:
    """The service's row: none where no project is allowed and kb never installed it. `wanted`: some workspace allows
    a project. `config`: kb's config, or why it couldn't be read, which the service would stop on too."""
    path = _unit_path(service, env)
    shown = tilde(path, env)
    try:
        current = _read(path)
    except (OSError, UnicodeDecodeError) as e:
        return [_unreadable(service, e, env, path)] if wanted else []  # a notes-only machine has no unit to read
    if not wanted and current is None and not path.is_symlink():
        return []
    if (left := _left(service, env, path, current, config)) is not None:
        return [left]
    command = shutil.which("systemctl", path=env.get("PATH", ""))
    if command is None:
        detail = f"no systemd here, so {service.what} runs only when you start it"
        step = f"Run {service.by_hand(env)} in a terminal of its own"
        return [Row("ok", service.check, shown, detail, step=step)]
    if not wanted:  # checked, never written
        return [_state(service, command, env, fix=False, wanted=False)]
    return [_wanted(service, command, env, current, fix=fix)]


def _unit_path(service: Service, env: Mapping[str, str]) -> Path:
    return units_dir(env) / service.name


def _unreadable(service: Service, e: Exception, env: Mapping[str, str], path: Path) -> Row:
    shown = tilde(path, env)
    reason = e.strerror if isinstance(e, OSError) and e.strerror else e
    step = f"Look at {shown}: kb checks and rewrites it once it can read it"
    return Row("problem", service.check, shown, f"can't read the unit ({reason})", step=step)


def _left(
    service: Service, env: Mapping[str, str], path: Path, current: str | None, config: Config | Exception
) -> Row | None:
    """The row of a unit kb leaves as it is: masked, or not kb's, or one the service would stop at the start of."""
    shown = tilde(path, env)
    if _masked(path):
        return Row("ok", service.check, shown, _turned_off(service, "masked"))
    if current is not None and not current.startswith(HEADER):
        step = f"Move {shown} away and run kb doctor --fix, for kb's own unit"
        return Row("ok", service.check, shown, "yours: kb leaves a unit it didn't write as it is", step=step)
    if (e := _settings_error(service, config)) is not None:
        step = f"Fix it in {tilde(config_file(env), env)}, then run kb doctor --fix"
        return Row("problem", service.check, shown, f"can't start: {e}", step=step)
    return None


def _settings_error(service: Service, config: Config | Exception) -> Exception | None:
    """Why the service would stop at start, exiting 2, on this config; None where it reads."""
    if isinstance(config, Exception):
        return config
    try:
        service.settings(config)
    except ValueError as e:
        return e
    return None


def _wanted(service: Service, command: str, env: Mapping[str, str], current: str | None, *, fix: bool) -> Row:
    """The unit while a project is allowed: written once the service can run, and checked. An installed unit is
    judged by the PATH it saved; kb's own PATH matters only to the unit it writes."""
    shown = tilde(_unit_path(service, env), env)
    program = service.program(env)
    if not program.is_file():
        detail = f"the unit would run {tilde(program, env)}, which isn't there"
        step = f"Run scripts/install.sh, which installs that {program.name}"
        return Row("problem", service.check, shown, detail, step=step)
    if (stale := _stale(service, current, env)) is None:
        return _state(service, command, env, fix=fix, wanted=True)
    if missing := [tool for tool in service.tools if not shutil.which(tool, path=env.get("PATH", ""))]:
        step = f"Install {missing[0]}, then run kb doctor --fix"
        if current is None:
            detail = f"not installed: it needs {' and '.join(missing)} on PATH"
            return Row("missing", service.check, shown, detail, step=step)
        detail = f"{stale}, which kb rewrites once {' and '.join(missing)} is on PATH"
        return Row("outdated", service.check, shown, detail, step=step)
    if not fix:
        return Row("outdated" if current is not None else "missing", service.check, shown, stale)
    return _write(service, command, env, installed=current is not None)


def _stale(service: Service, current: str | None, env: Mapping[str, str]) -> str | None:
    """Why the unit isn't kb's as it would write it now, or None. The PATH line is left out, as it depends on the
    shell kb runs in: the PATH the unit saved only has to still find the tools."""
    if current is None:
        return f"{service.what} doesn't run on its own"
    if SAVED_PATH.sub("", current) != SAVED_PATH.sub("", service.unit(env)):
        return f"{service.what} runs from an old unit"
    lost = [tool for tool in service.tools if not shutil.which(tool, path=saved_path(current))]
    return f"its PATH no longer finds {' or '.join(lost)}, so {service.lost}" if lost else None


def _write(service: Service, command: str, env: Mapping[str, str], *, installed: bool) -> Row:
    """Through a temporary file and a rename, so systemd never reads half of it; then reloaded and (re)started, so
    the new unit is the one that runs, unless the user turned it off."""
    path = _unit_path(service, env)
    shown = tilde(path, env)
    asked = _ask(service, command, env) if installed else None
    if installed and asked is None:  # whether the user turned it off is unknown: restarted, it would run
        detail = "outdated, and systemd can't be asked now whether it's on, so kb leaves it as it is"
        step = "Run kb doctor --fix again where systemctl --user answers, as outside an agent's sandbox"
        return Row("problem", service.check, shown, detail, step=step)
    off = _off(service, asked) if asked else None
    temporary = path.with_name(f".{service.name}.kb-new")
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        temporary.write_text(service.unit(env), encoding="utf-8")
        temporary.replace(path)
    except OSError as e:
        with contextlib.suppress(OSError):  # best effort: in a read-only folder, unlink fails even on no file
            temporary.unlink(missing_ok=True)
        step = f"Make {tilde(path.parent, env)} writable, then run kb doctor --fix again"
        return Row("problem", service.check, shown, f"can't write it ({e.strerror or e})", step=step)
    if off:
        steps: list[tuple[str, ...]] = [("daemon-reload",)]
    elif installed:
        steps = [("daemon-reload",), ("enable", service.name), ("restart", service.name)]
    else:  # in one step, so that a failure leaves it neither enabled nor running
        steps = [("daemon-reload",), ("enable", "--now", service.name)]
    for args in steps:
        done = _systemctl(command, env, *args)
        if done is None or done.returncode:
            said = done.stderr.strip() if done else "no answer"
            step = RELOAD if off else _start(service)
            if not installed:
                # A unit left behind would read as one the user turned off, and the next --fix would keep it off.
                path.unlink(missing_ok=True)
                _systemctl(command, env, "daemon-reload")
                said += "; removed the unit, so --fix tries again"
            return Row("problem", service.check, shown, f"systemctl {args[0]} failed: {said}", step=step)
    return Row("fixed", service.check, shown, f"rewrote the unit; {off}" if off else service.running)


def _start(service: Service) -> str:
    return f"Run systemctl --user daemon-reload && systemctl --user enable --now {service.name}, and fix what it says"


def _ask(service: Service, command: str, env: Mapping[str, str]) -> dict[str, str] | None:
    """The unit's state and its last result; None where systemd can't be asked, as from an agent's sandbox."""
    done = _systemctl(
        command,
        env,
        "show",
        "--property=UnitFileState,ActiveState,Result,ExecMainCode,ExecMainStatus,NeedDaemonReload",
        service.name,
    )
    if done is None or done.returncode:
        return None
    return dict(line.split("=", 1) for line in done.stdout.splitlines() if "=" in line)


def _off(service: Service, asked: dict[str, str]) -> str | None:
    state = asked.get("UnitFileState", "")
    return _turned_off(service, state) if state in OFF else None


def _turned_off(service: Service, state: str) -> str:
    """How the user turned it off, which --fix keeps, and how to turn it back on. A masked unit of kb's has no file
    (systemctl can't mask a unit whose file is in the same folder), so --fix writes it again after the unmask."""
    if state == "masked":
        return f"turned off (masked); systemctl --user unmask {service.name} && kb doctor --fix turns it back on"
    return f"turned off ({state}); systemctl --user enable --now {service.name} turns it back on"


def _state(service: Service, command: str, env: Mapping[str, str], *, fix: bool, wanted: bool) -> Row:
    """Whether systemd has the service on and running, and with `fix` starts it if it should run. One that failed is
    left for the user to read why, since started again it would fail again, unless it stopped on a config that now
    reads. While no project is allowed, kb doesn't start it. A unit systemd hasn't reloaded since kb wrote it, as when
    the reload failed, is written and reloaded again."""
    shown = tilde(_unit_path(service, env), env)
    asked = _ask(service, command, env)
    if asked is None:
        return Row("ok", service.check, shown, "installed; can't ask systemd from here whether it runs")
    settled = _settled(service, asked, shown, wanted=wanted)
    # Only a unit kb would run or start: one turned off or failed keeps its row, and a restart wouldn't help it.
    if wanted and asked.get("NeedDaemonReload") == "yes" and (settled is None or settled.detail == service.running):
        return _reloaded(service, command, env, fix=fix)
    if settled is not None:
        return settled
    detail = (
        "stopped on a config it couldn't read, which reads now"
        if _config_failed(asked)
        else "installed but not running"
    )
    if not fix:
        return Row("missing", service.check, shown, detail)
    done = _systemctl(command, env, "enable", "--now", service.name)
    if done is None or done.returncode:
        said = done.stderr.strip() if done else "no answer"
        return Row("problem", service.check, shown, f"systemctl enable failed: {said}", step=_start(service))
    return Row("fixed", service.check, shown, service.running)


def _reloaded(service: Service, command: str, env: Mapping[str, str], *, fix: bool) -> Row:
    if not fix:
        detail = "systemd runs it from the unit as it was before kb rewrote it"
        return Row("outdated", service.check, tilde(_unit_path(service, env), env), detail)
    return _write(service, command, env, installed=True)


def _config_failed(asked: dict[str, str]) -> bool:
    """Whether it stopped on a config it couldn't read (exit 2), which systemd doesn't restart."""
    return asked.get("Result", "success") != "success" and _exited(asked, BAD_CONFIG)


def _exited(asked: dict[str, str], code: int) -> bool:
    """Whether it exited with `code`: ExecMainCode 1 (CLD_EXITED), since after a signal ExecMainStatus is the
    signal's number."""
    return asked.get("ExecMainCode") == "1" and asked.get("ExecMainStatus") == str(code)


def _settled(service: Service, asked: dict[str, str], shown: str, *, wanted: bool) -> Row | None:
    """The row of a unit --fix leaves as it is: turned off, starting, failed, running, or stopped while no project is
    allowed; None for one it starts."""
    active, result = asked.get("ActiveState", ""), asked.get("Result", "success")
    if off := _off(service, asked):
        return _kept_off(service, off, active, shown)
    if active == "activating":  # starting, or waiting out RestartSec after a failure
        return _activating(service, result, shown)
    if (asked.get("UnitFileState"), active) == ("enabled", "active"):
        return Row("ok", service.check, shown, service.running)
    if not wanted:  # stopped, failed or not, as kb would leave it
        detail = "installed, not running: no project is allowed, so --fix leaves it off"
        return Row("ok", service.check, shown, detail)
    if (active == "failed" or result != "success") and not _config_failed(asked):
        return _failed(service, asked, shown)
    return None


def _journal(service: Service) -> str:
    return f"Read journalctl --user -u {shlex.quote(service.name)} and fix the cause"


def _kept_off(service: Service, off: str, active: str, shown: str) -> Row:
    if active == "active":  # disabled without --now: it runs until stopped or a reboot
        step = f"Run systemctl --user stop {service.name}, or it runs until the next reboot"
        return Row("ok", service.check, shown, f"{off}, but it still runs", step=step)
    return Row("ok", service.check, shown, off)


def _failed(service: Service, asked: dict[str, str], shown: str) -> Row:
    restart = f"systemctl --user restart {service.name}"
    if service.locked and _exited(asked, LOCKED):
        detail = "stopped: another fabricd runs on its data folder"
        return Row("problem", service.check, shown, detail, step=f"Stop the other fabricd, then {restart}")
    result = asked.get("Result", "success")
    detail = f"stopped: it failed ({result if result != 'success' else asked.get('ActiveState', '')})"
    return Row("problem", service.check, shown, detail, step=f"{_journal(service)}; {restart}")


def _activating(service: Service, result: str, shown: str) -> Row:
    if result == "success":
        return Row("ok", service.check, shown, "starting")
    detail = f"restarting: it failed ({result}), and systemd starts it again shortly"
    return Row("problem", service.check, shown, detail, step=f"{_journal(service)}, if it keeps failing")
