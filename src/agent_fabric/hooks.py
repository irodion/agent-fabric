"""The agents' hooks (docs/design.md §4.10): their events, and what their markers say.

`kb-go hook start|stop` runs at each hook and writes the markers, one per agent session (docs/design.md §6). The
Python kb only reads them: `kb note` for who is at work, `kb doctor` for when a hook last ran."""

import contextlib
import json
from collections.abc import Mapping
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any, NamedTuple

from agent_fabric.paths import hooks_dir
from agent_fabric.workspaces import Workspace

EVENTS = {  # each agent's events for kb's hooks
    "claude-code": {"start": "SessionStart", "stop": "Stop"},
    "codex": {"start": "SessionStart", "stop": "Stop"},
    "copilot": {"start": "sessionStart", "stop": "agentStop"},
    "cursor": {"start": "sessionStart", "stop": "stop"},
}
AT_WORK = timedelta(hours=8)  # since a hook last ran: past this, `kb note` no longer takes a marker's word


class _Session(NamedTuple):
    """What a session's marker holds, of what `kb note` reads; the file's own time says when a hook last ran."""

    project: str | None  # None until a hook has named it
    workspace: str | None  # its root; None: the default workspace, and a marker from before v0.7 (§4.11)


def at_work(workspace: Workspace, project: str, env: Mapping[str, str], now: datetime) -> set[str]:
    """The agents whose hooks ran for this project in this workspace lately, by their markers: how `kb note` knows an
    agent that sets no variable of its own (docs/design.md §4.10). A marker it can't read says nothing."""
    agents = set()
    for marker in hooks_dir(env).glob("*.json"):
        with contextlib.suppress(OSError):
            session = _state(marker)
            if (
                session
                and (session.workspace, session.project) == (_root(workspace), project)
                and _since_a_hook_ran(marker, now) < AT_WORK.total_seconds()
            ):
                agents.add(marker.stem.rpartition("-")[0])  # {agent}-{digest}.json
    return agents


def last_ran(agent: str, env: Mapping[str, str]) -> datetime | None:
    """When a hook last ran for this agent, by its markers: how `kb doctor` knows its hooks work. None: not since the
    last marker was pruned, or a time that's no date."""
    times = []
    for marker in hooks_dir(env).glob(f"{agent}-*.json"):
        with contextlib.suppress(OSError):
            times.append(marker.stat().st_mtime)
    try:
        return datetime.fromtimestamp(max(times), UTC) if times else None
    except (OverflowError, OSError, ValueError):
        return None


def _since_a_hook_ran(marker: Path, now: datetime) -> float:
    """In seconds: a marker's file time can be anything, even ahead of the clock, which counts as that long ago; and
    a float can't overflow as a date can."""
    return abs(now.timestamp() - marker.stat().st_mtime)


def _root(workspace: Workspace) -> str | None:
    return None if workspace.root is None else str(workspace.root)


def _state(marker: Path) -> _Session | None:
    """What the marker holds; None for no marker, or one kb can't read, as kb-go reads it."""
    try:
        state = json.loads(marker.read_text(encoding="utf-8"))
        if not isinstance(state, dict):
            return None
        project, workspace = state.get("project"), state.get("workspace")
        if _time(state["started"]) is None:
            return None
        if "asked_at" in state:
            _time(state["asked_at"])
        return _Session(
            project if isinstance(project, str) else None, workspace if isinstance(workspace, str) else None
        )
    except (FileNotFoundError, ValueError, TypeError, KeyError, OverflowError, RecursionError):
        return None


def _time(value: Any) -> datetime | None:
    return None if value is None else datetime.fromisoformat(value).astimezone(UTC)
