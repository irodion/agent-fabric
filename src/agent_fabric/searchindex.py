"""A workspace's search index kept current by the writers (docs/design.md §4.9).

An agent's sandbox can't write the index, so a search there reads it as the last process outside left it. fabricd's
digester and kb ingest are the ones that change, or first see changed, the pages a search reads: a digest written to
the wiki, the local folder or the quarantine, and an ingest branch merged into the wiki by hand. After they write,
they have the installed kb-go bring the index up to date, as a search outside a sandbox does before it reads. kb-go is
the index's one writer; with none installed, there's no search to keep current."""

import os
import subprocess
from collections.abc import Mapping

from agent_fabric.paths import installed_kb_go
from agent_fabric.workspaces import Workspace

TIMEOUT = 120  # seconds: past SQLite's 5 s wait for another writer of the index, and a large workspace's first build


def update(workspace: Workspace, env: Mapping[str, str]) -> str | None:
    """Bring the workspace's search index up to date with its pages, making it where there's none: why it couldn't,
    or None."""
    kb_go = installed_kb_go(env)
    if not os.access(kb_go, os.X_OK):
        return None
    command = [str(kb_go), "index", str(workspace.index(env)), *(str(folder) for folder in workspace.pages(env))]
    try:
        done = subprocess.run(
            command, env=dict(env), capture_output=True, text=True, errors="replace", timeout=TIMEOUT, check=False
        )
    except subprocess.TimeoutExpired:
        return f"{kb_go} took over {TIMEOUT} s"
    except OSError as error:
        return f"{kb_go} can't be run: {error.strerror or error}"
    if done.returncode:
        return done.stderr.strip() or f"{kb_go} exited {done.returncode}"
    return None
