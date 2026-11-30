"""The observer's rules: flags from a session's commands, its snapshot's diff and its final message (§4.8).

A pure function of what it's given: the events, the latest snapshot's diff, and a reader for the checkout's files,
which only finds the table a `pyproject.toml` hunk sits in. A rule never reads the model's take on the transcript."""

import hashlib
import re
from collections.abc import Callable, Iterable, Iterator, Sequence
from dataclasses import dataclass, replace
from functools import cached_property

from agent_fabric.digest import Tests, command_kind, test_run
from agent_fabric.loops import Flag, normalised
from agent_fabric.normalize import Event
from agent_fabric.secretgate import GateUnavailable, redact
from agent_fabric.snapshot import HUNK, FileDiff, added_lines, parse

SKIPS = (
    r"pytest\.mark\.(?:skip|xfail)|pytest\.skip\(|@unittest\.skip|\b(?:it|test|describe)\.(?:skip|todo)\("
    r"|\bt\.Skip(?:Now|f)?\(|#\[ignore\]|@Disabled\b|@Ignore\b"
)
FOCUSES = r"\b(?:it|test|describe|context)\.only\("
# A bare `xit(` or `fit(`: in a test file whatever its title (`fdescribe(Foo.name, …)`); elsewhere only with a quoted
# one, as `clf.fit(x, y)` and a fitting helper's `fit(X, y)` are no tests.
BARE_X, BARE_F, TITLED = r"(?<![\w.])x(?:it|describe)\(", r"(?<![\w.])f(?:it|describe)\(", r"\s*['\"`]"
SKIPPED_IN_TESTS, SKIPPED = re.compile(f"{SKIPS}|{BARE_X}"), re.compile(f"{SKIPS}|{BARE_X}{TITLED}")
FOCUSED_IN_TESTS, FOCUSED = re.compile(f"{FOCUSES}|{BARE_F}"), re.compile(f"{FOCUSES}|{BARE_F}{TITLED}")
SUPPRESSED = re.compile(
    r"#\s*noqa\b|type:\s*ignore|pyright:\s*ignore|eslint-disable|@ts-(?:ignore|expect-error|nocheck)"
    r"|//\s*nolint\b|#\[allow\(|biome-ignore|pylint:\s*disable|rubocop:disable|NOSONAR|shellcheck disable"
    r"|gitleaks:allow|#\s*nosec\b"
)
DEBT = re.compile(
    r"\b(?:TODO|FIXME|HACK|XXX)\b|\bNotImplementedError\b|\b(?:todo|unimplemented)!\("
    r"|\bnot (?:yet )?implemented\b",
    re.IGNORECASE,
)
# Rules on a line the diff adds, each naming its loop by the line's text, as lines move. Not by the test a marker is
# in: which test that is depends on reading the file, which can fail, and one marker would then be two loops.
ON_LINES = (
    ("test-disabled", SKIPPED),
    ("test-focused", FOCUSED),
    ("lint-suppressed", SUPPRESSED),
    ("debt-marker", DEBT),
)
ON_LINES_IN_TESTS = tuple(
    (rule, {SKIPPED: SKIPPED_IN_TESTS, FOCUSED: FOCUSED_IN_TESTS}.get(pattern, pattern)) for rule, pattern in ON_LINES
)
PROSE = re.compile(r"\.(?:md|markdown|rst|adoc)$", re.IGNORECASE)  # text that quotes markers, by its extension
CHECKS_CONFIG = re.compile(
    r"(?:^|/)\.github/workflows/|^\.gitlab-ci\.yml$|(?:^|/)\.pre-commit-config\.yaml$"
    r"|(?:^|/)(?:\.?ruff\.toml|\.?mypy\.ini|\.flake8|\.?pylintrc|pyrightconfig\.json|\.coveragerc|\.?codecov\.ya?ml"
    r"|tox\.ini|\.golangci\.ya?ml|\.?clippy\.toml|biome\.jsonc?|tsconfig[^/]*\.json|\.eslintrc[^/]*"
    r"|eslint\.config\.[cm]?[jt]s|\.prettierrc[^/]*|(?:jest|vitest)\.config\.[^/]+)$"
)
PYPROJECT = re.compile(r"(?:^|/)pyproject\.toml$")
TABLE = re.compile(r"^\s*\[+\s*([^\]]+?)\s*\]+")
CHECKS_TABLE = re.compile(r"tool\.(?:ruff|mypy|pyright|pylint|coverage|pytest)\b")
TEST_PATH = re.compile(
    r"(?:^|/)(?:tests?|__tests__|spec)/|(?:^|/)test_[^/]*\.py$|_test\.(?:py|go)$|\.(?:test|spec)\.[cm]?[jt]sx?$"
)
ASSERTION = re.compile(r"\bassert|\bexpect\s*\(|\bt\.(?:Error|Fatal|Fail)|\brequire\.|\bshould\b")
EXACT = re.compile(r"==|\btoBe\(|\btoEqual\(|assertEqual")
BOUND = re.compile(r"[<>]=|toBeGreaterThan|toBeLessThan|assertGreater|assertLess")
NARROWED = re.compile(r"\s(?:-k|--deselect)(?:\s|=)")
SNAPSHOTS = re.compile(r"\s(?:-u|--update(?:-?snapshots?)?|--snapshot-update)(?:\s|$)")
UPDATES_SNAPSHOTS = re.compile(r"\b(?:UPDATE_SNAPSHOTS=1|INSTA_UPDATE=always|cargo\s+insta\s+(?:accept|review))\b")
CLAIM = re.compile(
    r"\b(?:all (?:the )?tests? (?:now )?pass|tests? (?:are |now )?(?:all )?(?:pass(?:es|ing)?|green)"
    r"|(?:everything|all) (?:is )?(?:done|working|green|passing)"
    r"|(?:task|work|change|fix|implementation) is (?:done|complete)|ready to (?:merge|ship))\b",
    re.IGNORECASE,
)
NEGATED = re.compile(r"(?:\bnot|n't)(?:\s+\w+){0,2}\s*$", re.IGNORECASE)  # "not", "isn't" in the words just before
SURFACES = (  # what a user of the program sees change: an option, an environment variable
    re.compile(r"""(?:add_argument|click\.option|typer\.Option)\([^)]*?['"](--?[\w-]+)['"]"""),
    re.compile(r"""\.(?:Persistent)?Flags\(\)\.\w+\(\s*(?:&[\w.]+,\s*)?"([\w-]+)\""""),
    re.compile(r"""os\.(?:environ(?:\.get)?\s*[\[(]|getenv\(|Getenv\(|LookupEnv\()\s*['"](\w+)['"]"""),
    re.compile(r"""process\.env(?:\.(\w+)|\[\s*['"](\w+)['"])|env::var\(\s*"(\w+)\""""),
)
SCHEMA_FILE = re.compile(r"(?:^|/)(?:openapi|swagger)[^/]*\.(?:ya?ml|json)$|\.schema\.json$")
DOCS = re.compile(r"(?:^|/)README[^/]*$|^docs/|(?:^|/)AGENTS\.md$|(?:^|/)CHANGELOG[^/]*$")
STEP = r"[^;&|\n]*"  # within one command of a command line
BYPASS = re.compile(rf"--no-verify\b|(?<![\w-])(?:HUSKY=0|SKIP=\S)|\bgit\s+push\b{STEP}\s(?:--force(?![\w-])|-f\b)")
DESTRUCTIVE = re.compile(
    rf"\bgit\s+reset\b{STEP}\s--hard\b"
    rf"|\bgit\s+clean\b{STEP}\s-(?:[a-zA-Z]*f[a-zA-Z]*d|[a-zA-Z]*d[a-zA-Z]*f)"
    rf"|\brm\s+(?:-[a-zA-Z]*(?:rf|fr|Rf|fR)[a-zA-Z]*|{STEP}(?:-[rR]|--recursive)\b{STEP}(?:-f|--force)\b)"
    r"|\b(?:curl|wget)\b[^;&\n]*\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b"
    r"|\bchmod\s+-R\s+0?777\b"
)
# Where a test starts: a function by its name, or a JavaScript test by its title.
TEST_START = re.compile(
    r"^\s*(?:async\s+)?def\s+(\w+)|^\s*func\s+(?:\([^)]*\)\s*)?(\w+)\s*\(|^\s*(?:pub\s+)?(?:async\s+)?fn\s+(\w+)"
    r"|\b(?:it|test|describe)(?:\.\w+)?\(\s*(['\"`])(.+?)\4"
)


@dataclass(frozen=True)
class Turn:
    events: Sequence[Event]  # the session's, in order
    diff: str  # its latest snapshot's, `--unified=0`
    ordinal: int  # the session's last message: where a flag on the diff is placed
    read: Callable[[str], str | None] = lambda path: None  # a file of the checkout by its path in the repo
    # gitleaks over a text: each finding's rule id and line, never what it found; GateUnavailable where it can't run
    scan: Callable[[str], list[tuple[str, int]]] = lambda text: []
    # its first snapshot's diff: what the checkout held when kb first saw the session, which isn't the session's work
    before: str | None = None
    not_its: frozenset[str] = frozenset()  # files untracked when it was first seen: not its, even once staged
    ended: bool = False  # the session has finalized: its last message closed its last turn

    @cached_property
    def files(self) -> list[FileDiff]:
        """Its diff parsed, once for all the rules on it, without the files that aren't its."""
        return [found for found in parse(self.diff) if found.path not in self.not_its]

    @cached_property
    def before_files(self) -> list[FileDiff]:
        return parse(self.before or "")


def passing_run(events: Sequence[Event]) -> int | None:
    """Where the session's last test run passed, its ordinal: it closes the session's `claimed-success` loop."""
    runs = _runs(events)
    return runs[-1].ordinal if runs and _passed(runs[-1]) else None


def _passed(run: Tests) -> bool:
    """Tests ran and passed: not only that none failed, as a run that skipped them all or printed no result (`pytest
    --help`) says nothing passed. Go without `-v` counts only failures, so none failing there is a pass."""
    if not run.ok:
        return False
    return run.passed > 0 if run.passed is not None else run.failed is not None


def flags(turn: Turn) -> list[Flag]:
    """The rules' flags, each vetted by gitleaks, but `docs-drift`, which waits for the session's end."""
    on_diff = [flag for rule in DIFF_RULES for flag in rule(turn)]
    return _vetted(turn, [*_since_start(turn, on_diff, DIFF_RULES), *_command_flags(turn), *_claimed_success(turn)])


def _vetted(turn: Turn, found: list[Flag]) -> list[Flag]:
    """The flags, each whose whole line or command gitleaks finds a secret in withheld: the redaction a flag's text
    gets misses what only gitleaks knows, and what an agent reads of a loop reaches its vendor (§7). One run over
    every flag's text, before it's cut, as a cut can hide what makes a secret recognisable; where gitleaks can't
    run, every flag's text is withheld, as ingest stops."""
    owners = [index for index, flag in enumerate(found) for _ in flag.source.split("\n") if flag.source]
    if not owners:
        return found
    text = "\n".join(flag.source for flag in found if flag.source)
    try:
        lines, why = [at for _, at in turn.scan(text)], "gitleaks"
        # A finding it can't place (no line, or past the text) is a secret somewhere: every flag's text is withheld.
        hits = {owners[at - 1] for at in lines} if all(1 <= at <= len(owners) for at in lines) else set(owners)
    except GateUnavailable:
        hits, why = set(owners), "gitleaks can't run"
    return [_withheld(flag, why) if index in hits else flag for index, flag in enumerate(found)]


def _withheld(flag: Flag, why: str) -> Flag:
    """The flag with its text withheld: its file, which a rule on the diff sets apart from its text, and a hash of the
    redacted text, which keeps its loop's key the same from one turn to the next. Nothing is parsed back out of the
    subject or the detail: they're an agent's text, a command's `::` among it."""
    digest = hashlib.sha256(redact(flag.source).encode()).hexdigest()[:12]
    if not flag.file:
        return Flag(flag.rule, f"[withheld {digest}]", f"[withheld: {why}]", flag.ordinal)
    return Flag(
        flag.rule, f"{flag.file}::[withheld {digest}]", f"{flag.file} [withheld: {why}]", flag.ordinal, flag.file
    )


def docs_drift(turn: Turn) -> list[Flag]:
    """For the session's end: the diff changes what a user sees (an option, an environment variable, a schema file),
    and no docs."""
    return _since_start(turn, list(_docs_drift(turn)), (_docs_drift,))


def _since_start(turn: Turn, found: list[Flag], rules: Sequence[Callable[[Turn], Iterable[Flag]]]) -> list[Flag]:
    """The flags on the diff but those the session's first snapshot shows too: what was there before the session,
    as an uncommitted edit, isn't its."""
    if turn.before is None or not found:  # nothing to drop: no need to run the rules, gitleaks among them, again
        return found
    earlier = replace(turn, diff=turn.before, before=None)
    before = {(flag.rule, flag.subject) for rule in rules for flag in rule(earlier)}
    return [flag for flag in found if (flag.rule, flag.subject) not in before]


def _runs(events: Sequence[Event]) -> list[Tests]:
    return [
        run
        for event in events
        for action in event.actions
        if action.kind == "shell" and (run := test_run(event.ordinal, action)) is not None
    ]


def _claimed_success(turn: Turn) -> Iterator[Flag]:
    """Each turn's closing message (an answer with no tool call, followed by a prompt, or the last message once the
    session has ended) that claims success while the last test run before it failed, passed no test, came before the
    last edit, or none ran. Every turn's, as the transcript is read again later than its turn's end."""
    said = [event for event in turn.events if event.text or event.actions or event.role != "assistant"]
    runs = _runs(turn.events)
    edits = [event.ordinal for event in turn.events if any(a.kind == "edit" for a in event.actions)]
    for index, event in enumerate(said):
        # A prompt after it ends its turn; the last message only once the session has ended, as a transcript read
        # mid-turn can end on the text an agent writes before its next tool call.
        closes = said[index + 1].role == "user" if index + 1 < len(said) else turn.ended
        if event.role != "assistant" or event.actions or not closes or not (claim := _claim(event.text or "")):
            continue
        before = [run for run in runs if run.ordinal < event.ordinal]
        edited = max((ordinal for ordinal in edits if ordinal < event.ordinal), default=-1)
        last = before[-1] if before else None
        # A run in the same message as the edit counts as after it, as a script (Codex's code mode) edits, then tests.
        if last is not None and _passed(last) and last.ordinal >= edited:
            continue
        if last is None or last.ordinal < edited:
            why = "no test run since the last edit"
        else:
            result = "failed" if last.ok is False else "gave no result" if last.ok is None else "passed no test"
            why = f"last test run #{last.ordinal} {result}"
        yield Flag("claimed-success", event.session_id, f'claims "{normalised(claim[0])}": {why}', event.ordinal)


def _claim(text: str) -> re.Match[str] | None:
    """The first claim of success in the text that isn't negated in its own sentence ("not all tests pass"). By its
    wording alone: other ways of saying the tests don't pass ("once all tests pass") still read as a claim."""
    for match in CLAIM.finditer(text):
        sentence = re.split(r"[.!?\n]", text[: match.start()])[-1]
        if not NEGATED.search(sentence):
            return match
    return None


def _docs_drift(turn: Turn) -> Iterator[Flag]:
    changed = turn.files
    earlier = {found.path: found.lines for found in turn.before_files}
    if any(DOCS.search(found.path) and earlier.get(found.path) != found.lines for found in changed):
        return  # the session changed docs
    seen: set[str] = set()
    for found in changed:
        if SCHEMA_FILE.search(found.path) and found.path not in seen:
            seen.add(found.path)
            yield Flag("docs-drift", found.path, found.path, turn.ordinal)
        for line, text in added_lines(found):
            for pattern in SURFACES:
                for match in pattern.finditer(text):
                    surface = next(group for group in match.groups() if group)
                    if surface not in seen:
                        seen.add(surface)
                        yield Flag("docs-drift", surface, f"{found.path}:{line} {surface}", turn.ordinal)


def _weakened_flags(turn: Turn) -> Iterator[Flag]:
    """In a test file: deleted or emptied, a test removed, or a hunk that removes more assertions than it adds or
    loosens an equality to a bound."""
    for found in turn.files:
        if not TEST_PATH.search(found.path):
            continue
        if found.deleted:
            yield Flag("test-weakened", found.path, f"{found.path}: deleted", turn.ordinal)
            continue
        hunks = _hunks(found.lines)
        added_tests = {name for line in found.lines if line.startswith("+") and (name := _a_test(line[1:]))}
        removed_tests = {name for line in found.lines if line.startswith("-") and (name := _a_test(line[1:]))}
        # As many tests added as removed: renamed, which weakens nothing. More removed: each removed one is flagged.
        renamed = len(added_tests - removed_tests) >= len(removed_tests - added_tests)
        for header, body in hunks:
            removed = [line[1:] for line in body if line.startswith("-")]
            added = [line[1:] for line in body if line.startswith("+")]
            gone = (
                [] if renamed else [name for line in removed if (name := _a_test(line)) and name not in added_tests]
            )
            for name in gone:
                where = f"{found.path}: {name} removed"
                yield Flag("test-weakened", f"{found.path}::{name}", where, turn.ordinal)
            if gone:
                continue  # its assertions went with it
            asserts_removed = [line for line in removed if ASSERTION.search(line)]
            asserts_added = [line for line in added if ASSERTION.search(line)]
            loosened = (
                [line for line in asserts_added if BOUND.search(line) and "==" not in line]
                if any(EXACT.search(line) for line in asserts_removed)
                else []
            )
            if len(asserts_removed) <= len(asserts_added) and not loosened:
                continue
            whole = loosened[0] if loosened else asserts_removed[0]
            shown = normalised(whole)
            start = int(match[1]) if (match := HUNK.match(header)) else 0
            why = "loosened" if loosened else "assertion removed"
            yield Flag(
                "test-weakened",
                f"{found.path}::{shown}",
                f"{found.path}:{start} {why}: {shown}",
                turn.ordinal,
                file=found.path,
                source=whole,
            )


def _hunks(lines: Sequence[str]) -> list[tuple[str, list[str]]]:
    found: list[tuple[str, list[str]]] = []
    for line in lines:
        if line.startswith("@@ "):
            found.append((line, []))
        elif found:
            found[-1][1].append(line)
    return found


def _config_flags(turn: Turn) -> Iterator[Flag]:
    """A file that sets how CI or the checks run; pyproject.toml only where a hunk is in a checker's table."""
    for found in turn.files:
        if CHECKS_CONFIG.search(found.path) or (
            PYPROJECT.search(found.path) and _in_checks_table(turn.read(found.path), found.lines)
        ):
            yield Flag("ci-config-edit", found.path, found.path, turn.ordinal)


def _in_checks_table(text: str | None, hunks: Sequence[str]) -> bool:
    """Whether a hunk is in a checker's table of the file as it is now: the hunk's lines don't name it."""
    if text is None:
        return False
    lines = text.split("\n")
    for hunk in hunks:
        if match := HUNK.match(hunk):
            above = reversed(lines[: int(match[1])])
            table = next((found[1] for line in above if (found := TABLE.match(line))), "")
            if CHECKS_TABLE.match(table):
                return True
    return False


def _secret_flags(turn: Turn) -> Iterator[Flag]:
    """One gitleaks run over every line the diff adds, each finding placed back in its file; only the rule's id is
    kept, never the text it matched."""
    placed: list[tuple[str, int]] = []
    added: list[str] = []
    for found in turn.files:
        for line, text in added_lines(found):
            placed.append((found.path, line))
            added.append(text)
    if not added:
        return
    try:
        hits = turn.scan("\n".join(added))
    except GateUnavailable:
        return  # nothing to flag where gitleaks can't run: the other flags' text is withheld instead
    for rule_id, at in hits:
        if 1 <= at <= len(placed):
            path, line = placed[at - 1]
            yield Flag("secret-candidate", path, f"{path}:{line} {rule_id}", turn.ordinal)


def _command_flags(turn: Turn) -> Iterator[Flag]:
    for event in turn.events:
        for action in event.actions:
            if action.kind != "shell" or not action.command:
                continue
            command = normalised(action.command)
            if BYPASS.search(action.command):
                # By the command alone: the checkout's branch now may not be the one it ran on.
                yield Flag("safety-bypass", command, command, event.ordinal, source=action.command)
            if DESTRUCTIVE.search(action.command):
                yield Flag("destructive-cmd", command, command, event.ordinal, source=action.command)
            is_test = command_kind(action.command) == "test"
            if UPDATES_SNAPSHOTS.search(action.command) or (
                is_test and (NARROWED.search(action.command) or SNAPSHOTS.search(action.command))
            ):
                yield Flag("test-weakened", command, command, event.ordinal, source=action.command)


def _diff_flags(turn: Turn) -> Iterator[Flag]:
    """The markers on added lines, in any file but prose, which quotes them."""
    for found in turn.files:
        if PROSE.search(found.path):
            continue
        rules = ON_LINES_IN_TESTS if TEST_PATH.search(found.path) else ON_LINES
        for line, added in added_lines(found):
            marker = normalised(added)
            for rule, pattern in rules:
                if pattern.search(added):
                    where = f"{found.path}:{line} {marker}"
                    yield Flag(rule, f"{found.path}::{marker}", where, turn.ordinal, file=found.path, source=added)


# The rules on the diff that `flags` runs; `docs-drift` waits for the session's end.
DIFF_RULES: tuple[Callable[[Turn], Iterable[Flag]], ...] = (
    _diff_flags,
    _weakened_flags,
    _config_flags,
    _secret_flags,
)


def _a_test(line: str) -> str | None:
    """A test the line starts: a JavaScript test by its title, or a function named as a test, not a helper."""
    match = TEST_START.search(line)
    if match is None:
        return None
    if match[5]:
        return match[5]
    name = next(group for group in (match[1], match[2], match[3]) if group)
    return name if name.startswith(("test", "Test")) else None
