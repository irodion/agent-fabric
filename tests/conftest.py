"""Seam A: the `kb` CLI called in-process, with its environment, folder, stdin and clock passed in."""

import contextlib
import io
import json
import os
import stat
import subprocess
from collections.abc import Iterator, Mapping
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

import agent_fabric
from agent_fabric import agentsview_unit
from agent_fabric.backends import Backend, Question
from agent_fabric.cli import GO_COMMANDS, Result, run_in
from agent_fabric.context import Context
from agent_fabric.paths import uv_bin_dir

PROJECT = "github.com/me/proj"
PAGE = f"wiki/projects/{PROJECT}.md"
BRANCH = "ingest/2026-10-31"
DEFAULTS = {
    "ref": "says_nothing",
    "session": "says_nothing",
    "claim": "unrelated",
    "doc": "no",
    "useful": "yes",
    "context": "no",
    "sure": "high",
}
# Stands in for gitleaks in the end-to-end tests: reports a rule for any text holding the marker, in gitleaks' own
# report shape, which tests/test_secret_gate.py checks against the real binary.
LEAK = "FAKELEAK"
GITLEAKS = f"""#!/bin/sh
if grep -q {LEAK} -; then
  echo '[{{"RuleID": "fake-rule", "Secret": "not-for-printing"}}]'
else
  echo '[]'
fi
"""

# Stands in for systemctl, so no test reaches the real user manager. It logs each call to $HOME/systemctl.log and
# keeps its state in $HOME/systemctl/: `no-bus` makes every call fail as an agent's sandbox does, `enabled` holds the
# timer's UnitFileState, `stopped` stops it, `active` holds an ActiveState to report instead, `result` is the
# service's last result and `cannot-enable` makes enabling fail. Like systemd, it prints a unit's properties in its
# own order. fabricd.service keeps the same files in $HOME/systemctl/fabricd/, apart from the timers'.
SYSTEMCTL = """#!/bin/sh
PATH=/usr/bin:/bin  # for its own tools, whatever PATH a test gives kb
state="$HOME/systemctl"
mkdir -p "$state"
echo "$*" >> "$HOME/systemctl.log"
if [ -e "$state/no-bus" ]; then
  echo 'Failed to connect to user scope bus via local transport: Operation not permitted' >&2
  exit 1
fi
case "$*" in
  *" agentsview.service")
    # --user first for the user's manager, none for the system's
    if [ "$1" = --user ]; then state="$state/agentsview-user"; else state="$state/agentsview-system"; fi
    mkdir -p "$state"
    case "$*" in
      *"show --property=UnitFileState,ActiveState,Result,NeedDaemonReload agentsview.service")
        [ -e "$state/cannot-show" ] && { echo 'Timeout' >&2; exit 1; }
        enabled=$(cat "$state/enabled" 2>/dev/null)
        active=inactive
        [ "$enabled" = enabled ] && [ ! -e "$state/stopped" ] && active=active
        [ -e "$state/active" ] && active=$(cat "$state/active")
        result=$(cat "$state/result" 2>/dev/null || echo success)
        [ -e "$state/need-reload" ] && reload=yes || reload=no
        printf 'ActiveState=%s\nUnitFileState=%s\n' "$active" "$enabled"
        printf 'Result=%s\nNeedDaemonReload=%s\n' "$result" "$reload" ;;
      *"enable agentsview.service" | *"enable --now agentsview.service")
        [ -e "$state/cannot-enable" ] && { echo 'Access denied' >&2; exit 1; }
        printf enabled > "$state/enabled"
        (cd "$state" && rm -f stopped active result) ;;
      *"restart agentsview.service") (cd "$state" && rm -f stopped active result) ;;
      *"is-enabled agentsview.service") cat "$state/enabled" 2>/dev/null || { echo not-found; exit 1; }
        [ "$(cat "$state/enabled")" = enabled ] || exit 1 ;;
      *"is-enabled --quiet agentsview.service") [ "$(cat "$state/enabled" 2>/dev/null)" = enabled ] || exit 1 ;;
      *) echo "unexpected: $*" >&2; exit 2 ;;
    esac
    exit 0 ;;
  *" fabricd.service" | *" fabric-panel.service")
    unit=${*##* }
    state="$state/${unit%.service}"
    mkdir -p "$state"
    case "$*" in
      "--user show --property=UnitFileState,ActiveState,Result,ExecMainCode,ExecMainStatus,NeedDaemonReload "*)
        [ -e "$state/cannot-show" ] && { echo 'Timeout' >&2; exit 1; }
        enabled=$(cat "$state/enabled" 2>/dev/null)
        active=inactive
        [ "$enabled" = enabled ] && [ ! -e "$state/stopped" ] && active=active
        [ -e "$state/active" ] && active=$(cat "$state/active")
        result=$(cat "$state/result" 2>/dev/null || echo success)
        status=$(cat "$state/status" 2>/dev/null || echo 0)
        printf 'ActiveState=%s\nUnitFileState=%s\n' "$active" "$enabled"
        code=$(cat "$state/code" 2>/dev/null || echo 1)
        printf 'Result=%s\nExecMainCode=%s\nExecMainStatus=%s\n' "$result" "$code" "$status"
        [ -e "$state/need-reload" ] && reload=yes || reload=no
        printf 'NeedDaemonReload=%s\n' "$reload" ;;
      "--user enable $unit" | "--user enable --now $unit")
        [ -e "$state/cannot-enable" ] && { echo 'Access denied' >&2; exit 1; }
        printf enabled > "$state/enabled"
        [ "$3" = --now ] && (cd "$state" && rm -f stopped active result status code) ;;
      "--user restart $unit") (cd "$state" && rm -f stopped active result status code) ;;
      *) echo "unexpected: $*" >&2; exit 2 ;;
    esac
    exit 0 ;;
esac
case "$*" in
  "--user show --property=UnitFileState,ActiveState,Result "*)
    enabled=$(cat "$state/enabled" 2>/dev/null)
    active=inactive
    [ "$enabled" = enabled ] && [ ! -e "$state/stopped" ] && active=active
    [ -e "$state/active" ] && active=$(cat "$state/active")
    printf 'ActiveState=%s\nUnitFileState=%s\nResult=success\n\n' "$active" "$enabled"
    result=$(cat "$state/result" 2>/dev/null || echo success)
    printf 'ActiveState=inactive\nUnitFileState=static\nResult=%s\n' "$result" ;;
  "--user daemon-reload") [ -e "$state/fabricd/cannot-reload" ] && { echo 'Timeout' >&2; exit 1; }
    rm -f "$state/fabricd/need-reload" "$state/fabric-panel/need-reload" "$state/agentsview-user/need-reload" ;;
  daemon-reload) rm -f "$state/agentsview-system/need-reload" ;;  # the system's manager, from the install script
  "--user enable --now "*) [ -e "$state/cannot-enable" ] && { echo 'Access denied' >&2; exit 1; }
    printf enabled > "$state/enabled"; rm -f "$state/stopped" ;;
  "--user disable --now "*) if [ -e "$state/cannot-disable" ]; then echo 'Access denied' >&2; exit 1; fi ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac
"""


# systemd-run for agentsview's probe: as if the sandbox held, unless $HOME/systemd-run/exit holds another exit.
SYSTEMD_RUN = """#!/bin/sh
PATH=/usr/bin:/bin
echo "$*" >> "$HOME/systemd-run.log"
if [ -e "$HOME/systemctl/no-bus" ]; then
  echo 'Failed to connect to user scope bus via local transport: Operation not permitted' >&2
  exit 1
fi
case "$*" in *" filter") answer=exit-filter ;; *) answer=exit ;; esac  # the network filter's probe, or the sandbox's
exit "$(cat "$HOME/systemd-run/$answer" 2>/dev/null || echo 0)"
"""


def a_stub(folder: Path, name: str, script: str) -> Path:
    folder.mkdir(parents=True, exist_ok=True)
    path = folder / name
    path.write_text(script)
    path.chmod(path.stat().st_mode | stat.S_IEXEC)
    return path


@pytest.fixture(scope="session")
def kb_go(tmp_path_factory: pytest.TempPathFactory) -> Path:
    """kb-go, built once from the tree whose kb is under test (scripts/check.sh --red runs another's): `kb hook` runs
    as it (docs/design.md §6)."""
    binary = tmp_path_factory.mktemp("kb-go") / "kb-go"
    source = Path(agent_fabric.__file__).parents[2] / "go"
    subprocess.run(["go", "build", "-o", str(binary), "./cmd/kb-go"], cwd=source, env=go_env(source), check=True)
    return binary


def install_kb_go(env: Mapping[str, str], binary: Path) -> None:
    """The kb-go under test where scripts/install.sh builds it, beside kb, which the writers run to keep the search
    index current (docs/design.md §4.9)."""
    folder = uv_bin_dir(env)
    folder.mkdir(parents=True, exist_ok=True)
    (folder / "kb-go").symlink_to(binary)


def stand_in_kb_go(env: Mapping[str, str], script: str) -> None:
    """A stand-in kb-go running `script` where scripts/install.sh builds the real one."""
    a_stub(uv_bin_dir(env), "kb-go", script)


LOCKED_INDEX = "echo 'kb index: database is locked' >&2\nexit 1\n"  # a stand-in kb-go's index that can't be written


@contextlib.contextmanager
def read_only(index: Path) -> Iterator[None]:
    """A search index, and kb's data folder that holds it, as an agent's sandbox has them: neither can be written."""
    index.chmod(0o444)
    index.parent.chmod(0o555)
    try:
        yield
    finally:
        index.parent.chmod(0o755)
        index.chmod(0o644)


def go_env(source: Path) -> dict[str, str]:
    """Go's settings as scripts/check.sh's go_env makes them, for `uv run pytest` alone too: in an agent's sandbox the
    real caches are read-only, so the build cache moves into TMPDIR, and the module cache too where it lacks one of
    the module's."""
    # GOFLAGS as check.sh set it, where it ran first (its -modcacherw goes with a module cache it moved), but never
    # without a -mod: the build must not touch go.mod or go.sum
    flags = os.environ.get("GOFLAGS", "")
    flags = flags if "-mod=" in flags else f"{flags} -mod=readonly".strip()
    env = os.environ | {"GOTOOLCHAIN": "local", "GOFLAGS": flags}
    tmp = Path(os.environ.get("TMPDIR") or "/tmp")

    def setting(name: str) -> Path:
        done = subprocess.run(["go", "env", name], env=env, capture_output=True, text=True, check=True)
        return Path(done.stdout.strip())

    cache = setting("GOCACHE")
    with contextlib.suppress(OSError):
        cache.mkdir(parents=True, exist_ok=True)  # a first run: no cache yet, which doesn't make it read-only
    if not os.access(cache, os.W_OK):
        env["GOCACHE"] = str(tmp / "go-build")
    if not os.access(setting("GOMODCACHE"), os.W_OK):
        listed = subprocess.run(
            ["go", "list", "-deps", "-test", "./..."],
            cwd=source,
            env=env | {"GOPROXY": "off"},
            capture_output=True,
            check=False,
        )
        if listed.returncode:
            env |= {
                "GOPATH": str(tmp / "go"),
                "GOMODCACHE": str(tmp / "go/pkg/mod"),
                "GOFLAGS": "-mod=readonly -modcacherw",
            }
    return env


@dataclass
class Kb:
    home: Path
    cwd: Path
    now: datetime
    request: pytest.FixtureRequest
    env: dict[str, str] = field(default_factory=dict)
    backend: Backend | None = None

    @property
    def kb_go(self) -> Path:
        """Built the first time a test runs it, so that a test that doesn't needs no Go."""
        binary: Path = self.request.getfixturevalue("kb_go")
        return binary

    @property
    def environ(self) -> dict[str, str]:
        """The environment kb runs with: the test's home, and what the test set."""
        return {"HOME": str(self.home), **self.env}

    def __call__(self, *argv: str, stdin: str = "") -> Result:
        env = self.environ
        if argv[:1] and argv[0] in GO_COMMANDS:  # as kb's main hands them over
            return self._go(argv, env, stdin)
        context = Context(env=env, cwd=self.cwd, stdin=io.StringIO(stdin), now=self.now, backend=self.backend)
        return run_in(list(argv), context)

    def _go(self, argv: tuple[str, ...], env: dict[str, str], stdin: str) -> Result:
        """A command kb-go serves, as a process: in this folder, with only this environment, PATH for git, and the
        clock in KB_NOW, which `kb-go hook` reads."""
        env = {"PATH": os.environ["PATH"], **env, "KB_NOW": self.now.isoformat()}
        done = subprocess.run(
            [str(self.kb_go), *argv], input=stdin, cwd=self.cwd, env=env, capture_output=True, text=True, check=False
        )
        return Result(done.returncode, done.stdout, done.stderr)

    def later(self, **delta: float) -> None:
        self.now += timedelta(**delta)


@pytest.fixture
def kb(tmp_path: Path, monkeypatch: pytest.MonkeyPatch, request: pytest.FixtureRequest) -> Kb:
    # The system's units folder, which kb only reads, in the test's own tmp_path, so a unit there can't leak in.
    monkeypatch.setattr(agentsview_unit, "SYSTEM_UNITS", tmp_path / "etc" / "systemd" / "system")
    home = tmp_path / "home"
    cwd = home / "code" / "scratch"
    cwd.mkdir(parents=True)
    return Kb(home=home, cwd=cwd, now=datetime(2026, 10, 31, 17, 5, 12, tzinfo=UTC), request=request)


@dataclass
class FakeBackend:
    """Answers typed questions: each kind's default, or what `script` gives for a note whose text is in the state.

    A script's value maps a question's kind or its full id to an answer, or is an exception to raise."""

    script: dict[str, Mapping[str, object] | BaseException] = field(default_factory=dict)
    calls: list[tuple[str, list[Question]]] = field(default_factory=list)

    def answer(self, state: str, questions: list[Question]) -> object:
        self.calls.append((state, questions))
        planned: Mapping[str, object] = {}
        for fragment, plan in self.script.items():
            if fragment in state:
                if isinstance(plan, BaseException):
                    raise plan
                planned = plan
        return {q.id: planned.get(q.id, planned.get(q.kind, DEFAULTS[q.kind])) for q in questions}


@dataclass
class Lab:
    """A home with one allowed project in git, a fake model and a stand-in gitleaks, for `kb ingest` and `kb lint`."""

    kb: Kb
    repo: Path
    fake: FakeBackend

    @property
    def wiki(self) -> Path:
        return self.kb.home / "wiki"

    @property
    def inbox(self) -> Path:
        return self.kb.home / ".local" / "share" / "agent-fabric" / "inbox"

    def git(self, *args: str, cwd: Path | None = None) -> str:
        done = subprocess.run(
            ["git", *args], cwd=cwd or self.repo, env=self.kb.environ, capture_output=True, text=True, check=True
        )
        return done.stdout

    def wiki_git(self, *args: str) -> str:
        return self.git(*args, cwd=self.wiki)

    def leave(self, kind: str, text: str, *refs: str) -> str:
        flags = [flag for ref in refs for flag in ("--ref", ref)]
        result = self.kb("note", "--kind", kind, "--agent", "Codex", *flags, text)
        assert result.exit_code == 0, result.stderr
        return result.stdout.split()[0]

    def show(self, rev: str, path: str) -> str:
        return self.wiki_git("show", f"{rev}:{path}")

    def manifest(self, rev: str = BRANCH, name: str = "2026-10-31") -> dict[str, object]:
        loaded: dict[str, object] = json.loads(self.show(rev, f"manifests/{name}.json"))
        return loaded

    def merge(self, branch: str = BRANCH) -> None:
        self.wiki_git("merge", "-q", "--no-edit", branch)

    def commit_in_repo(self, path: str, text: str) -> None:
        (self.repo / path).parent.mkdir(parents=True, exist_ok=True)
        (self.repo / path).write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", f"change {path}")


@pytest.fixture
def lab(kb: Kb, tmp_path: Path) -> Lab:
    stubs = tmp_path / "stubs"
    a_stub(stubs, "gitleaks", GITLEAKS)
    # For `kb doctor`, whatever codex this machine has: in ingest, the fake model answers instead.
    a_stub(stubs, "codex", "#!/bin/sh\nexit 1\n")
    a_stub(stubs, "systemctl", SYSTEMCTL)
    a_stub(stubs, "systemd-run", SYSTEMD_RUN)
    kb.env.update(
        PATH=f"{stubs}:{os.environ['PATH']}",
        GIT_AUTHOR_NAME="Test",
        GIT_AUTHOR_EMAIL="test@example.test",
        GIT_COMMITTER_NAME="Test",
        GIT_COMMITTER_EMAIL="test@example.test",
        GIT_CONFIG_NOSYSTEM="1",
    )
    repo = kb.home / "code" / "proj"
    repo.mkdir(parents=True)
    kb.cwd = repo
    fake = FakeBackend()
    kb.backend = fake
    lab = Lab(kb=kb, repo=repo, fake=fake)
    lab.git("init", "-q", "-b", "main")
    lab.git("remote", "add", "origin", "git@github.com:me/proj.git")
    lab.commit_in_repo("src/app.py", "def main():\n    return 1\n")
    config = kb.home / ".config" / "agent-fabric" / "config.toml"
    config.parent.mkdir(parents=True)
    config.write_text(f'[publish]\nallow = ["{PROJECT}"]\n')
    return lab
