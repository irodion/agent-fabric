"""Which workspace a folder belongs to, and where that workspace keeps its notes (docs/design.md §4.11)."""

from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path

from agent_fabric.config import Config, allowed_projects, ingest_backend, read_config, setting, workspace_roots
from agent_fabric.gitinfo import main_checkout
from agent_fabric.paths import (
    expand,
    inbox_dir,
    index_db,
    ingest_worktree,
    local_dir,
    quarantine_dir,
    wiki_dir,
    workspace_data,
)


@dataclass(frozen=True)
class Workspace:
    root: Path | None  # None: the default workspace

    @property
    def key(self) -> str:
        """How `state.db` names it, in the digests' and loops' `workspace` column: its root, '' for the default."""
        return str(self.root) if self.root else ""

    def inbox(self, env: Mapping[str, str]) -> Path:
        return inbox_dir(env) if self.root is None else self.root / ".fabric" / "inbox"

    def wiki(self, env: Mapping[str, str]) -> Path:
        """Its wiki repo (docs/design.md §4.6): a root's in kb's data, out of the root's `.fabric/`, which an agent
        started at the root can write, while ingest and the digest writer run the wiki's git outside any sandbox."""
        return wiki_dir(env) if self.root is None else workspace_data(self.root, env) / "wiki"

    def old_wiki(self) -> Path | None:
        """Where a root kept its wiki before it moved out of the root's `.fabric/`: never read, only named for the
        user to move or delete (docs/design.md §4.11)."""
        return None if self.root is None else self.root / ".fabric" / "wiki"

    def local(self, env: Mapping[str, str]) -> Path:
        """Its digests that stay on the machine (docs/design.md §4.5)."""
        return local_dir(env) if self.root is None else workspace_data(self.root, env) / "local"

    def index(self, env: Mapping[str, str]) -> Path:
        """Its search index (docs/design.md §4.9), in kb's data, as its local digests are."""
        return index_db(env) if self.root is None else workspace_data(self.root, env) / "index.db"

    def quarantine(self, env: Mapping[str, str]) -> Path:
        """Its digests gitleaks stopped (docs/design.md §4.5)."""
        return quarantine_dir(env) if self.root is None else workspace_data(self.root, env) / "quarantine"

    def worktree(self, env: Mapping[str, str]) -> Path:
        """Where `kb ingest` works, so it never touches the wiki's own checkout (docs/design.md §4.7)."""
        return ingest_worktree(env) if self.root is None else workspace_data(self.root, env) / "ingest-wt"

    def lock(self, env: Mapping[str, str]) -> Path:
        """One ingest at a time in a workspace: a timer can fire during a manual run, and both use one worktree."""
        return self.worktree(env).parent / "ingest.lock"

    def allowed(self, env: Mapping[str, str]) -> tuple[str, ...]:
        """The workspace's allow list (docs/design.md §4.5): the default's under `[publish]`, a root's in its
        `[[workspace]]` entry. ValueError where the file can't be read."""
        return allowed_projects(env, self.root)

    def backend(self, env: Mapping[str, str]) -> str:
        """The backend that answers its ingest's questions (docs/design.md §4.7). ValueError where the file can't be
        read."""
        return ingest_backend(env, self.root)

    def allow_list(self, env: Mapping[str, str]) -> str:
        """Where the allow list is, for a message."""
        return setting(env, self.root, "publish", "allow")


def workspace_of(folder: Path, env: Mapping[str, str]) -> Workspace:
    """The registered root that holds the folder, the inner one where roots nest; the default workspace under none. A
    git checkout is placed by its main checkout, since some agents put worktrees outside the project."""
    return Workspace(innermost(folder, list(read_config(env).folders)))


def innermost(folder: Path, roots: list[Path]) -> Path | None:
    """Of these resolved roots, the innermost that holds the folder's main checkout; None for the default."""
    physical = main_checkout(folder) or folder.resolve()
    return max((root for root in roots if physical.is_relative_to(root)), key=lambda r: len(r.parts), default=None)


def every_workspace(env: Mapping[str, str]) -> list[Workspace]:
    """The default workspace and each registered root, once."""
    return workspaces_in(read_config(env))


def workspaces_in(config: Config) -> list[Workspace]:
    """`every_workspace`, from a config already read. ValueError where a root can't be read."""
    return [Workspace(None), *(Workspace(root) for root in dict.fromkeys(config.folders))]


def machine_workspaces(workspace: Workspace, env: Mapping[str, str]) -> list[Workspace]:
    """Where a machine note written in this workspace goes, this one first: every workspace that shares machine
    notes, or this one alone where it opts out (docs/design.md §4.11). A root that isn't there, such as one on a disk
    that isn't mounted, gets no copy: kb would make the folder, and no session can run in it."""
    config = read_config(env)
    if workspace.root in config.opted_out:
        return [workspace]
    others = [other for other in workspaces_in(config) if other != workspace and other.root not in config.opted_out]
    return [workspace, *(other for other in others if other.root is None or other.root.is_dir())]


def any_inbox(env: Mapping[str, str]) -> bool:
    """Whether some workspace has its inbox: kb is set up on this machine. Reads only the config, never git, and a
    config it can't read leaves the default inbox."""
    try:
        roots = [Workspace(expand(root, env)) for root in workspace_roots(env)]
    except (OSError, ValueError):
        roots = []
    return any(workspace.inbox(env).is_dir() for workspace in (Workspace(None), *roots))


def hook_workspace(folder: Path, env: Mapping[str, str]) -> Workspace:
    """`workspace_of` for the hooks, which must not stop over a broken `[[workspace]]` entry: the default workspace,
    which needs no entry, keeps its reminder (`kb note` names the error)."""
    try:
        return workspace_of(folder, env)
    except (OSError, ValueError):
        return Workspace(None)
