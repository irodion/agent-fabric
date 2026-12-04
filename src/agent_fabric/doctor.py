"""`kb doctor`: is this machine set up for agent notes? (docs/design.md §4.10)"""

import json
import os
import shlex
import shutil
from collections.abc import Mapping
from dataclasses import dataclass
from datetime import date, datetime
from importlib.resources import files
from pathlib import Path

from agent_fabric import agentsview_unit, config, fabricd_unit, hookfiles, timer
from agent_fabric.backends import not_ours
from agent_fabric.config import Config, read_config
from agent_fabric.lint import findings, summary
from agent_fabric.manifests import Manifest, unmerged
from agent_fabric.paths import config_file, expand, tilde, uv_bin_dir, uv_tool_dir
from agent_fabric.report import Row, render
from agent_fabric.sandboxes import Folders, cant_read, claude_code, codex
from agent_fabric.wikirepo import WIKI_ERRORS, Git, GitError, linked
from agent_fabric.workspaces import Workspace, workspaces_in

BRANCH_WAIT = 7  # days an ingest branch can wait for review before kb doctor says so (docs/design.md §8)
BUILD_KB_GO = "Run scripts/install.sh again with Go (https://go.dev/dl/) installed, and fix any kb-go error it shows"


@dataclass(frozen=True)
class Agents:
    """Which agents this machine has and where they keep their files, decided once before `--fix` writes anything
    (a skill copy creates ~/.claude, which alone doesn't mean Claude Code is installed)."""

    home: Path
    claude: Path  # Claude Code's folder: settings.json, skills/
    codex: Path  # Codex's folder: config.toml, skills/
    copilot: Path  # Copilot CLI's folder: skills/ when COPILOT_HOME moves it
    has_claude: bool
    has_codex: bool
    has_copilot: bool
    has_cursor: bool


def _folder(env: Mapping[str, str], variable: str, default: Path) -> Path:
    folder = expand(env.get(variable) or "", env)
    return folder if folder.is_absolute() else default


def agents(env: Mapping[str, str]) -> Agents:
    home = Path(env["HOME"])
    claude = _folder(env, "CLAUDE_CONFIG_DIR", home / ".claude")  # moves settings, skills and .claude.json
    codex = _folder(env, "CODEX_HOME", home / ".codex")
    copilot = _folder(env, "COPILOT_HOME", home / ".copilot")
    state = home / ".claude.json" if claude == home / ".claude" else claude / ".claude.json"
    return Agents(
        home=home,
        claude=claude,
        codex=codex,
        copilot=copilot,
        has_claude=state.exists() or (claude / "settings.json").exists(),
        has_codex=codex.is_dir(),
        has_copilot=copilot.is_dir(),
        has_cursor=(home / ".cursor").is_dir(),
    )


def skill_folders(found: Agents) -> list[tuple[Path, str]]:
    """The skills folders to keep a copy in, with the agents that read each: Claude Code's folder, which Cursor CLI
    reads too, and ~/.agents/skills for Codex and Copilot CLI (docs/design.md §4.10)."""
    folders = []
    shared = found.home / ".claude" / "skills"  # where Cursor CLI looks, whatever CLAUDE_CONFIG_DIR says
    if found.claude / "skills" == shared:
        if found.has_claude or found.has_cursor:
            folders.append((shared, "Claude Code and Cursor CLI"))
    else:
        if found.has_claude:
            folders.append((found.claude / "skills", "Claude Code"))
        if found.has_cursor:
            folders.append((shared, "Cursor CLI"))
    agents = found.home / ".agents" / "skills"  # Copilot CLI's too, unless COPILOT_HOME moves it
    if found.copilot == found.home / ".copilot":
        if found.has_codex or found.has_copilot:
            folders.append((agents, "Codex and Copilot CLI"))
    else:
        if found.has_codex:
            folders.append((agents, "Codex"))
        if found.has_copilot:
            folders.append((found.copilot / "skills", "Copilot CLI"))
    return folders


def skill_source() -> str:
    return (files("agent_fabric") / "skills" / "kb-note" / "SKILL.md").read_text(encoding="utf-8")


def _writable(folder: Path) -> bool:
    existing = next(p for p in (folder, *folder.parents) if p.exists())
    return os.access(existing, os.W_OK | os.X_OK)


def _on_path(env: Mapping[str, str]) -> Row:
    """Agents run `kb` by name, so the first kb on PATH must be the one scripts/install.sh installed: uv links it
    from ~/.local/bin to its tool folder (docs/design.md §4.10). Another, such as a virtualenv's, runs instead. Their
    hooks run `kb-go` by name, so the first kb-go must be the one it builds in uv's bin folder (docs/design.md §6)."""
    path = env.get("PATH", "")
    found = shutil.which("kb", path=path)
    if found is None:
        step = "Put kb on PATH: run uv tool update-shell, then open a new terminal"
        return Row("problem", "kb", "kb", "not on PATH, where agents look for it", step=step)
    command = Path(found)
    shown = tilde(command, env)
    if not command.resolve().is_relative_to((uv_tool_dir(env) / "agent-fabric").resolve()):
        step = f"Take {tilde(command.parent, env)} off PATH, or remove its kb: agents would run it instead"
        return Row(
            "problem", "kb", shown, "comes first on PATH but isn't the kb scripts/install.sh installed", step=step
        )
    go = shutil.which("kb-go", path=path)
    if go is None:
        detail = "on PATH, but kb-go isn't, and the agents' hooks run it"
        return Row("problem", "kb", shown, detail, step=BUILD_KB_GO)
    if Path(go).parent.resolve() != uv_bin_dir(env).resolve():
        detail = f"on PATH, but another kb-go comes first, {tilde(Path(go), env)}, and the agents' hooks run it"
        step = f"Take {tilde(Path(go).parent, env)} off PATH, or remove its kb-go: the agents' hooks would run it"
        return Row("problem", "kb", shown, detail, step=step)
    return Row("ok", "kb", shown, "on PATH")


def _linked(folder: Path) -> Path | None:
    """The link in an agents' folder's place (an inbox or tasks), or in a workspace root's .fabric/ above it, which
    an agent can write (§4.12): kb-go's store follows neither, so doctor neither says ok to one nor puts it on a
    write list, where an agent could write through it to wherever it leads. os.path.islink, as Path.is_symlink can
    raise before 3.14 where lstat fails."""
    return next(
        (p for p in (folder.parent, folder) if (p == folder or p.name == ".fabric") and os.path.islink(p)), None
    )


def _writable_folder(check: str, folder: Path, env: Mapping[str, str], *, fix: bool) -> Row:
    """A folder agents write from their sandboxes: a workspace's inbox, or its task cards (docs/design.md §4.12)."""
    shown = tilde(folder, env)
    if link := _linked(folder):
        return Row(
            "problem", check, shown, f"{tilde(link, env)} is a symbolic link, which kb won't let agents write through"
        )
    if not _writable(folder):
        return Row("problem", check, shown, "not writable")
    if folder.is_dir():
        return Row("ok", check, shown, "writable")
    if not fix:
        return Row("missing", check, shown, "a sandbox can only grant writes to a folder that exists")
    try:
        folder.mkdir(parents=True)
    except OSError as e:
        return Row("problem", check, shown, f"can't create it ({e.strerror or e})")
    return Row("fixed", check, shown, "created")


@dataclass(frozen=True)
class Workspaces:
    registered: list[Workspace]  # the default and each registered root
    present: list[Workspace]  # those that are there: a root on a disk that isn't mounted isn't
    rows: list[Row]
    known: bool  # whether every root could be read; if not, only the default workspace is known
    config: Config | Exception  # the one read of it, so the rows can't disagree over a file edited mid-run, or why
    # it couldn't be read; with a root kb can't use, still the config, whose default workspace's settings can be read


def _workspaces(env: Mapping[str, str]) -> Workspaces:
    """The workspaces (docs/design.md §4.11), and a row for each root that isn't there, in which nothing is made."""
    read: Config | None = None
    try:
        read = read_config(env)
        every = workspaces_in(read)
    except (OSError, ValueError) as e:  # TOMLDecodeError too, or a root kb can't use
        default = [Workspace(None)]
        row = cant_read("workspace", tilde(config_file(env), env), e)
        return Workspaces(default, default, [row], known=False, config=e if read is None else read)
    present = [workspace for workspace in every if workspace.root is None or workspace.root.is_dir()]
    rows = [
        Row(
            "problem",
            "workspace",
            tilde(workspace.root, env),
            "a registered root that isn't there",
            step="Mount it, or remove its [[workspace]] entry",
        )
        for workspace in every
        if workspace not in present and workspace.root is not None
    ]
    return Workspaces(every, present, rows, known=True, config=read)


def _skills(folders: list[tuple[Path, str]], env: Mapping[str, str], *, fix: bool) -> list[Row]:
    rows: list[Row] = []
    source = skill_source()
    for folder, readers in folders:
        skill = folder / "kb-note" / "SKILL.md"
        shown = tilde(skill, env)
        try:
            current = skill.read_bytes() if skill.is_file() else None
        except OSError as e:
            rows.append(Row("problem", "skill", shown, f"can't read it ({e.strerror or e})"))
            continue
        if current == source.encode("utf-8"):
            rows.append(Row("ok", "skill", shown, f"for {readers}"))
        elif fix:
            action = "updated" if skill.exists() else "added"
            try:
                skill.parent.mkdir(parents=True, exist_ok=True)
                skill.write_text(source, encoding="utf-8")
                rows.append(Row("fixed", "skill", shown, f"{action} for {readers}"))
            except OSError as e:
                rows.append(Row("problem", "skill", shown, f"can't write it ({e.strerror or e})"))
        else:
            rows.append(Row("missing" if current is None else "outdated", "skill", shown, f"for {readers}"))
    return rows


def _old_copy(found: Agents, env: Mapping[str, str], *, fix: bool) -> list[Row]:
    """Codex's copy from before ~/.agents/skills, removed once the new copy is in place (docs/design.md §4.10)."""
    old = found.codex / "skills" / "kb-note" / "SKILL.md"
    new = found.home / ".agents" / "skills" / "kb-note" / "SKILL.md"
    if old == new or not old.is_file():
        return []
    shown = tilde(old, env)
    try:
        in_place = new.is_file() and new.read_bytes() == skill_source().encode("utf-8")
    except OSError:
        in_place = False
    if not fix:
        return [Row("outdated", "skill", shown, "an old copy that Codex would load twice")]
    if not in_place:
        return [Row("outdated", "skill", shown, f"an old copy kept until {tilde(new.parent.parent, env)} has one")]
    try:
        old.unlink()
        if not any(old.parent.iterdir()):
            old.parent.rmdir()
    except OSError as e:
        return [Row("problem", "skill", shown, f"can't remove the old copy ({e.strerror or e})")]
    return [Row("fixed", "skill", shown, "removed the old copy so Codex doesn't load the skill twice")]


def _hooks_choice(
    env: Mapping[str, str], spaces: Workspaces, hooks: tuple[str, ...] | None
) -> tuple[tuple[str, ...] | None, list[Row]]:
    """The hooks to install: `--hooks`, recorded for later runs, or the recorded choice; None if it can't tell."""
    shown = tilde(config_file(env), env)
    if hooks is None:
        if isinstance(spaces.config, Exception):
            return None, [cant_read("hooks", shown, spaces.config)]
        try:
            return spaces.config.hooks(), []
        except ValueError as e:
            return None, [cant_read("hooks", shown, e)]
    try:
        config.record_hooks(env, hooks)
    except (OSError, ValueError):
        step = f"Set hooks = {json.dumps(list(hooks))} under [notes] in {shown}"
        return None, [Row("problem", "hooks", shown, "can't record the choice of hooks", step=step)]
    return hooks, []


def _copilot_sync(settings: Path, env: Mapping[str, str]) -> Row:
    """Copilot CLI syncs sessions to the user's GitHub account unless its settings.json turns that off; a false left
    in config.json is ignored (docs/design.md §7). kb reports this and leaves the setting to the user."""
    shown = tilde(settings, env)
    try:
        text = settings.read_text(encoding="utf-8") if settings.exists() else "{}"
        # Copilot CLI starts its config.json with `//` lines, which no line of JSON can start with.
        values = json.loads("\n".join(line for line in text.split("\n") if not line.lstrip().startswith("//")))
        if not isinstance(values, dict):
            raise ValueError("the file is not a JSON object")
    except (OSError, ValueError) as e:
        return cant_read("sync", shown, e)
    if values.get("remoteSessions") is True:
        detail = "remoteSessions is true, which syncs sessions to your GitHub account whatever remoteExport says"
        return Row("problem", "sync", shown, detail, step=f'Set "remoteSessions": false in {shown}')
    if values.get("remoteExport") is not False:
        detail = "remoteExport isn't false, so Copilot CLI syncs sessions to your GitHub account"
        step = f'Set "remoteExport": false in {shown} (a false in config.json is ignored)'
        return Row("problem", "sync", shown, detail, step=step)
    return Row("ok", "sync", shown, "Copilot CLI's session sync is off")


def _ingest_tools(
    env: Mapping[str, str], read: Config, workspaces: list[Workspace], from_shell: list[Workspace]
) -> list[Row]:
    """What `kb ingest` needs, once some workspace has a project for it to publish (docs/design.md §4.5, §4.7), from
    the shell's PATH for the workspaces `from_shell` names. Not for one whose timer systemd runs on a PATH that finds
    them, which the timer's row covers (§5), nor for a root that isn't there, which its workspace row names."""
    shown = tilde(config_file(env), env)
    rows = []
    tools: dict[str, None] = {}  # what the workspaces with a project allowed run from this shell, each once
    for workspace in workspaces:  # each checked, so that a bad list anywhere gets its row
        try:
            if not read.allowed(workspace.root):
                continue
            backend = read.backend(workspace.root)
        except ValueError as e:
            rows.append(Row("problem", "ingest", shown, f"can't read it ({e})"))
            continue
        if problem := not_ours(backend):
            rows.append(Row("problem", "ingest", config.setting(env, workspace.root, "ingest", "backend"), problem))
        if workspace in from_shell:
            tools.update(dict.fromkeys(("gitleaks",) if problem else ("gitleaks", backend)))
    path = env.get("PATH", "")
    rows += [
        Row("problem", "ingest", tool, f"{tool} isn't on PATH, and kb ingest needs it")
        for tool in tools
        if shutil.which(tool, path=path) is None
    ]
    # A codex found here that runs on a node this PATH lacks fails too, and --fix writes no timer for it.
    if not shutil.which("node", path=path) and (
        on_node := [t for t in tools if timer.runs_on_node(shutil.which(t, path=path))]
    ):
        rows.append(Row("problem", "ingest", "node", f"node isn't on PATH, and {' and '.join(on_node)} runs on it"))
    return rows


def _wiki(env: Mapping[str, str], now: datetime, workspace: Workspace) -> list[Row]:
    """`kb lint`'s findings, and a branch left waiting (docs/design.md §4.7, §8). Quiet where there's no wiki yet."""
    folder = workspace.wiki(env)
    shown = tilde(folder, env)
    if workspace.root is not None and (why := linked(folder)):
        return [Row("problem", "wiki", shown, why)]
    if not (folder / ".git").exists():
        return []
    try:
        found = findings(env, now, workspace)
    except WIKI_ERRORS as e:
        return [Row("problem", "wiki", shown, f"kb lint can't check it: {e}")]
    said = summary(found)
    if any(finding.level == "error" for finding in found):
        step = f"Run kb lint --workspace {_named(workspace, env)} to see what's broken, and fix it by hand"
        rows = [Row("problem", "wiki", shown, said, step=step)]
    else:
        rows = [Row("ok", "wiki", shown, f"{said}: kb lint lists them" if found else "no findings")]
    try:
        waiting = unmerged(Git(folder, env))
    except GitError as e:
        return [*rows, Row("problem", "ingest", shown, str(e))]
    if waiting and (days := _days_waiting(waiting, now)) > BRANCH_WAIT:
        step = f"Review {waiting.branch} in {shown} and merge it, or delete it to return its notes to pending"
        rows.append(Row("problem", "ingest", waiting.branch, f"unmerged for {days} days", step=step))
    return rows


def _named(workspace: Workspace, env: Mapping[str, str]) -> str:
    """The workspace as `--workspace` takes it, as a shell word."""
    return "default" if workspace.root is None else shlex.quote(tilde(workspace.root, env))


def _days_waiting(manifest: Manifest, now: datetime) -> int:
    try:
        return (now.date() - date.fromisoformat(manifest.name[:10])).days
    except ValueError:  # a branch kb didn't name
        return 0


def doctor(
    env: Mapping[str, str], now: datetime, *, fix: bool = False, hooks: tuple[str, ...] | None = None
) -> tuple[int, str]:
    """Check the inbox, the skill copies, the sandboxes' write lists, the agents' hooks, Copilot CLI's session sync,
    what `kb ingest` needs, its timer, fabricd's unit and the wiki; with `fix`, set up what's missing, except the
    sync, ingest's tools and the wiki.
    `hooks` (with `fix`) records which hooks to install."""
    found = agents(env)
    spaces = _workspaces(env)
    workspaces, rows = spaces.present, spaces.rows
    rows = [
        _on_path(env),
        *rows,
        *(
            _writable_folder(check, folder, env, fix=fix)
            for workspace in workspaces
            for check, folder in (("inbox", workspace.inbox(env)), ("tasks", workspace.tasks(env)))
        ),
        *_skills(skill_folders(found), env, fix=fix),
        *_old_copy(found, env, fix=fix),
    ]
    # Copilot CLI has no OS sandbox; Cursor CLI's doesn't run here (docs/design.md §4.10).
    sandboxes = (
        (found.has_claude, claude_code, found.claude / "settings.json"),
        (found.has_codex, codex, found.codex / "config.toml"),
    )
    write: list[tuple[str, Path]] = []
    left: list[Path] = []
    links: list[Path] = []
    for workspace in workspaces:
        for what, folder in (("inbox", workspace.inbox(env)), ("tasks", workspace.tasks(env))):
            if link := _linked(folder):
                left.append(folder)
                links += [] if link in links else [link]
            else:
                write.append((what, folder))
    folders = Folders(write, left, links)
    broken = set()
    for installed, check, settings in sandboxes:
        if installed:
            checked = check(settings, folders, env, fix=fix)
            rows += checked
            if checked[0].status == "problem":  # the file's own; a linked entry's row leaves the file editable
                broken.add(settings)
    hooks_files = (
        (found.has_claude, found.claude / "settings.json", "claude-code"),
        (found.has_codex, found.codex / "hooks.json", "codex"),
        (found.has_copilot, found.copilot / "hooks" / "kb.json", "copilot"),
        (found.has_cursor, found.home / ".cursor" / "hooks.json", "cursor"),
    )
    chosen, problems = _hooks_choice(env, spaces, hooks)
    rows += problems
    for installed, path, agent in hooks_files:
        if not installed or chosen is None:
            continue
        if path in broken:  # never rewrite a settings file with a part kb can't read
            shown = tilde(path, env)
            again = f"After fixing {shown}, run kb doctor --fix again"
            rows.append(Row("problem", "hooks", shown, "left alone until the sandbox problem is fixed", step=again))
        elif hooks_row := hookfiles.check(path, agent, chosen, env, fix=fix):
            rows.append(hooks_row)
    if found.has_copilot:
        rows.append(_copilot_sync(found.copilot / "settings.json", env))
    # A bad root leaves the default's.
    ingest_units = [
        timer.unit_of(workspace, None if isinstance(spaces.config, Exception) else spaces.config)
        for workspace in workspaces
    ]
    timers, running = timer.check(env, spaces.registered, ingest_units, fix=fix, known=spaces.known)
    wanted = any(unit.allowed for unit in ingest_units)
    rows += [
        *(
            _ingest_tools(env, spaces.config, spaces.registered, [w for w in workspaces if w not in running])
            if spaces.known and isinstance(spaces.config, Config)
            else []
        ),
        *timers,
        *agentsview_unit.check(env, spaces.config, wanted=wanted, fix=fix),
        *(
            row
            for service in fabricd_unit.SERVICES
            for row in fabricd_unit.check(service, env, spaces.config, wanted=wanted, fix=fix)
        ),
    ]
    rows += [row for workspace in workspaces for row in _wiki(env, now, workspace)]
    return (0 if all(row.status in ("ok", "fixed") for row in rows) else 1), render(rows, fix=fix)
