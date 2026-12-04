"""Do the agents' sandboxes let `kb note` and `kb task` write every workspace's inbox and tasks folder?
(docs/design.md §4.10, §4.11, §4.12)

Each check reads one agent's settings file and, with `fix`, adds the folders it lacks to its write list and changes
nothing else. A file it can't read, or can't edit safely, is reported and left alone."""

import json
import os
import re
import shutil
import tomllib
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from agent_fabric.paths import expand, tilde
from agent_fabric.report import Row

CLAUDE_KEY = "sandbox.filesystem.allowWrite"
CODEX_KEY = "sandbox_workspace_write.writable_roots"
CODEX_TABLE = re.compile(r"^[ \t]*\[[ \t]*sandbox_workspace_write[ \t]*\][^\n]*\n", re.MULTILINE)


def _paths(value: object, key: str) -> list[str]:
    if not isinstance(value, list) or not all(isinstance(item, str) for item in value):
        raise ValueError(f"{key} is not a list of paths")
    return value


def cant_read(check: str, shown: str, e: Exception) -> Row:
    reason = (e.strerror or e) if isinstance(e, OSError) else e
    return Row("problem", check, shown, f"can't read it ({reason})")


def cant_write(check: str, shown: str, e: OSError) -> Row:
    return Row("problem", check, shown, f"can't write it ({e.strerror or e})")


def replace_file(path: Path, text: str) -> None:
    """Replace the file in one step, through a symlink and keeping its mode: the agent may read it any time. The new
    copy is private from the start, since agent settings can hold tokens, and removed if the replace fails."""
    target = path.resolve()
    target.parent.mkdir(parents=True, exist_ok=True)
    new = target.with_name(f".{target.name}.kb-new")
    new.unlink(missing_ok=True)
    with os.fdopen(os.open(new, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as f:
        try:
            f.write(text.encode("utf-8"))
            f.flush()
            if target.exists():
                shutil.copymode(target, new)
            os.replace(new, target)
        except BaseException:
            new.unlink(missing_ok=True)
            raise


def _claude_roots(settings: Any) -> list[str]:
    """The allowWrite list in the settings, added (empty) where it's missing."""
    if not isinstance(settings, dict):
        raise ValueError("the settings are not a JSON object")
    node: dict[str, Any] = settings
    for key in ("sandbox", "sandbox.filesystem"):
        child = node.setdefault(key.rpartition(".")[2], {})
        if not isinstance(child, dict):
            raise ValueError(f"{key} is not an object")
        node = child
    return _paths(node.setdefault("allowWrite", []), CLAUDE_KEY)


@dataclass(frozen=True)
class Folders:
    """The folders a write list should hold, each with what it is ("inbox" or "tasks", docs/design.md §4.12), every
    workspace's inbox among them; the tasks folders kb leaves off, as kb task won't follow the symbolic link in their
    place or in the .fabric/ above them; and those links."""

    write: list[tuple[str, Path]]
    left: list[Path]
    links: list[Path]

    @property
    def paths(self) -> list[Path]:
        return [path for _, path in self.write]

    @property
    def ours(self) -> list[Path]:
        """Every folder kb gives agents, or would: a list of these alone is kb's to extend."""
        return self.paths + self.left

    def flag(self, row: Row, roots: list[tuple[str, Path]], agent: str, key: str) -> list[Row]:
        """The check's row, and a problem row of its own for the list's entries, as written, at or under one of the
        links, which give an agent the folder the link leads to; kb leaves those to the user to take out. An entry
        that holds a link, such as a workspace root, is the user's own grant, and a folder kb adds itself (an inbox
        under a linked .fabric/, §11) is kb's, so neither is flagged. The check's row stays as it is, so what --fix
        can add is still counted as such."""
        through: dict[str, Path] = {}
        for raw, root in roots:
            plain = Path(os.path.normpath(root))  # `..` read as the path says, not as links lead
            reached = [link for link in self.links if plain.is_relative_to(link)]
            if reached and plain not in self.paths:
                through[raw] = reached[0]
        if not through:
            return [row]
        listed = ", ".join(through)
        leads = ", ".join(dict.fromkeys(str(link) for link in through.values()))
        detail = f"{agent} can write {listed}, through the symbolic link {leads}, which kb task won't follow"
        return [row, Row("problem", "sandbox", row.path, detail, step=f"Remove {listed} from {key} in {row.path}")]

    def one_workspace(self) -> bool:
        return sum(what == "inbox" for what, _ in self.write) <= 1

    def all(self) -> str:
        """Every folder the list should hold, for a message."""
        kinds = list(dict.fromkeys(what for what, _ in self.write))
        if self.one_workspace():
            return " and ".join("the inbox" if what == "inbox" else what for what in kinds)
        but = (
            f", but {len(self.left)} tasks folder{'s' * (len(self.left) > 1)} under a symbolic link"
            if self.left
            else ""
        )
        return "every " + " and ".join("inbox" if what == "inbox" else "tasks folder" for what in kinds) + but

    def named(self, missing: list[Path], env: Mapping[str, str]) -> str:
        """The folders a list lacks, for a message: by what they are where there's one workspace."""
        if self.one_workspace():
            what = dict((path, kind) for kind, path in self.write)
            return " and ".join("the inbox" if what[path] == "inbox" else what[path] for path in missing)
        return ", ".join(tilde(folder, env) for folder in missing)


def claude_code(path: Path, folders: Folders, env: Mapping[str, str], *, fix: bool) -> list[Row]:
    """Claude Code's `settings.json`; the JSON is rewritten whole. The check's row first, then any linked entry's."""
    row, roots = _claude_code(path, folders, env, fix=fix)
    return folders.flag(row, roots, "Claude Code", CLAUDE_KEY)


def _claude_code(
    path: Path, folders: Folders, env: Mapping[str, str], *, fix: bool
) -> tuple[Row, list[tuple[str, Path]]]:
    """The check's row, and the list's entries as read: each as written, and the folder it names."""
    home = Path(env["HOME"])
    shown = tilde(path, env)
    try:
        settings = json.loads(path.read_text(encoding="utf-8")) if path.exists() else {}
        roots = _claude_roots(settings)
    except (OSError, ValueError) as e:
        return cant_read("sandbox", shown, e), []
    # `~/` is the home folder, `/` absolute
    read = [(root, expand(root, env)) for root in roots]
    missing = [folder for folder in folders.paths if not any(folder.is_relative_to(root) for _, root in read)]
    if not missing:
        return Row("ok", "sandbox", shown, f"Claude Code can write {folders.all()}"), read
    if not fix:
        verb = "is" if len(missing) == 1 else "are"
        return Row("missing", "sandbox", shown, f"{folders.named(missing, env)} {verb} not in {CLAUDE_KEY}"), read
    entries = [f"~/{folder.relative_to(home)}" if folder.is_relative_to(home) else str(folder) for folder in missing]
    roots += entries
    try:
        replace_file(path, json.dumps(settings, indent=2, ensure_ascii=False) + "\n")
    except OSError as e:
        return cant_write("sandbox", shown, e), read
    return Row("fixed", "sandbox", shown, f"added {', '.join(entries)} to {CLAUDE_KEY}"), read


def _codex_table(text: str) -> dict[str, Any] | None:
    """The [sandbox_workspace_write] table, if the config has one."""
    table = tomllib.loads(text).get("sandbox_workspace_write")
    if table is None:
        return None
    if not isinstance(table, dict):
        raise ValueError("sandbox_workspace_write is not a table")
    if "writable_roots" in table:
        _paths(table["writable_roots"], CODEX_KEY)
    return table


def _codex_missing(table: dict[str, Any] | None, folders: list[Path]) -> list[Path]:
    roots = (table or {}).get("writable_roots", [])
    return [folder for folder in folders if not any(folder.is_relative_to(root) for root in roots)]


def _codex_edit(text: str, table: dict[str, Any] | None, missing: list[Path], ours: list[Path]) -> str | None:
    """The config with the missing folders added, or None where adding lines can't do it (the user edits it by
    hand). A list kb wrote itself, one line of `ours` (every folder kb gives agents) alone, is kb's to extend: an
    earlier kb wrote one without tasks."""
    listed = ", ".join(json.dumps(str(folder), ensure_ascii=False) for folder in missing)
    if table is not None and "writable_roots" in table:
        return _codex_extend(text, table, listed, ours)
    nl = "\r\n" if "\r\n" in text else "\n"
    line = f"writable_roots = [{listed}]{nl}"
    new = text if not text or text.endswith("\n") else text + nl
    if table is not None and (header := CODEX_TABLE.search(new)):
        new = new[: header.end()] + line + new[header.end() :]
    else:
        new += f"{nl if new else ''}[sandbox_workspace_write]{nl}{line}"
    try:
        return new if not _codex_missing(_codex_table(new), missing) else None
    except ValueError:
        return None


KB_ROOTS = re.compile(r'^writable_roots = \[(?P<items>"[^"\\\r\n]*"(?:, "[^"\\\r\n]*")*)\](?=\r?\n|\Z)', re.MULTILINE)


def _codex_extend(text: str, table: dict[str, Any], listed: str, ours: list[Path]) -> str | None:
    """The config with kb's own writable_roots line extended, where it holds only kb's folders and the result reads
    back as that list and the new ones, with nothing else changed."""
    lines, roots = list(KB_ROOTS.finditer(text)), table["writable_roots"]
    if (
        len(lines) != 1
        or not isinstance(roots, list)
        or not all(isinstance(r, str) and Path(r) in ours for r in roots)
    ):
        return None
    end = lines[0].end("items")
    new = f"{text[:end]}, {listed}{text[end:]}"
    try:
        before, after = tomllib.loads(text), tomllib.loads(new)
    except ValueError:
        return None
    before["sandbox_workspace_write"]["writable_roots"] += json.loads(f"[{listed}]")
    return new if after == before else None


def codex(path: Path, folders: Folders, env: Mapping[str, str], *, fix: bool) -> list[Row]:
    """Codex's config is TOML, which the standard library only reads: a fix adds lines, keeps every other byte,
    and writes only if the result reads back with the folders in it. An existing list is the user's to extend, but
    for the one line kb wrote itself. The check's row first, then any linked entry's."""
    row, roots = _codex(path, folders, env, fix=fix)
    return folders.flag(row, roots, "Codex", CODEX_KEY)


def _codex(path: Path, folders: Folders, env: Mapping[str, str], *, fix: bool) -> tuple[Row, list[tuple[str, Path]]]:
    """The check's row, and the list's entries as read: each as written, and the folder it names."""
    shown = tilde(path, env)
    try:
        text = path.read_bytes().decode("utf-8") if path.exists() else ""  # bytes: keeps CRLF line endings
        table = _codex_table(text)
    except (OSError, ValueError) as e:
        return cant_read("sandbox", shown, e), []
    # strings, as _codex_table checked; read as _codex_missing reads them, with no `~`
    roots = [(root, Path(root)) for root in (table or {}).get("writable_roots", [])]
    return _codex_row(path, (text, table), folders, env, fix=fix), roots


def _codex_row(
    path: Path, config: tuple[str, dict[str, Any] | None], folders: Folders, env: Mapping[str, str], *, fix: bool
) -> Row:
    """The check's row for the config as read: its text and its [sandbox_workspace_write] table."""
    text, table = config
    shown = tilde(path, env)
    missing = _codex_missing(table, folders.paths)
    if not missing:
        return Row("ok", "sandbox", shown, f"Codex can write {folders.all()}")
    named = folders.named(missing, env)
    new = _codex_edit(text, table, missing, folders.ours)  # first, so that without `fix` it says what `fix` would do
    if new is None:
        return Row(
            "problem",
            "sandbox",
            shown,
            f"kb can't add {named} to {CODEX_KEY} without changing other lines",
            step=f"Add {', '.join(str(folder) for folder in missing)} to {CODEX_KEY} in {shown}",
        )
    if not fix:
        return Row("missing", "sandbox", shown, f"{named} {'is' if len(missing) == 1 else 'are'} not in {CODEX_KEY}")
    try:
        replace_file(path, new)
    except OSError as e:
        return cant_write("sandbox", shown, e)
    return Row("fixed", "sandbox", shown, f"added {', '.join(str(folder) for folder in missing)} to {CODEX_KEY}")
