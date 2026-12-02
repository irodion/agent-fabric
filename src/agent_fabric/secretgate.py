"""Redaction and the gitleaks check over what leaves the machine or enters the wiki (docs/design.md §4.5, §4.7).

It fails closed: if gitleaks is missing or misbehaves, `GateUnavailable` stops the run before anything is sent."""

import json
import re
import subprocess
from collections.abc import Callable, Mapping
from pathlib import Path

REDACTED = "[redacted]"
SECRET_WORD = r"(?:secret|token|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key|credential)"
# The characters of a name or a token. The three patterns below that read a run of them start only where the run
# starts and read it once, possessively, so a long unbroken line takes linear time; starting at each boundary inside
# the run, as `\b` alone did, took a minute on a 200 KB line. A match `\b` started inside a run keeps the run's first
# part in its replacement, so the same text is redacted.
RUN = "A-Za-z0-9_-"
VALUE = r"""(?:"[^"\n]*"?|'[^'\n]*'?|\S+)"""  # a quoted value whole, even with no closing quote


def _key(match: re.Match[str]) -> str:
    """Its lines stay, as blanks: an excerpt is found by line number after this."""
    return REDACTED + "\n" * match[0].count("\n")


PATTERNS: tuple[tuple[re.Pattern[str], str | Callable[[re.Match[str]], str]], ...] = (
    (
        re.compile(r"-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\Z)", re.DOTALL),
        _key,
    ),
    (re.compile(r"\bsk-[A-Za-z0-9_-]{16,}"), REDACTED),
    (re.compile(r"\bgh[pousr]_[A-Za-z0-9]{20,}"), REDACTED),
    (re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}"), REDACTED),
    (re.compile(r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b"), REDACTED),
    # from the run's first `eyJ` at a word's start: a later one in the run fails where it does
    (
        re.compile(rf"(?<![{RUN}])((?:(?!\beyJ)[{RUN}])*+)\beyJ[{RUN}]{{8,}}+\.[{RUN}]{{8,}}+\.[{RUN}]++"),
        rf"\1{REDACTED}",
    ),
    (re.compile(r"\bBearer\s+[A-Za-z0-9._~+/=-]{8,}"), f"Bearer {REDACTED}"),
    # a name with a secret word after the run's first word boundary
    (
        re.compile(
            rf"(?<![{RUN}])((?:\B[{RUN}])*+(?=[{RUN}]*?{SECRET_WORD})[{RUN}]*+)([\"']?\s*[=:]\s*){VALUE}", re.I
        ),
        rf"\1\2{REDACTED}",
    ),
    # a flag: a secret word after the run's first `--`
    (
        re.compile(rf"(?<![{RUN}])((?:(?!--)[{RUN}])*+--(?=[{RUN}]*?{SECRET_WORD})[{RUN}]*+\s+)(?!-){VALUE}", re.I),
        rf"\1{REDACTED}",
    ),
    (re.compile(r"(?<![A-Za-z0-9._%+-])(?!git@)[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}"), REDACTED),
    (re.compile(r"(?:(?<=file://)|(?<![\w./~-]))/(?:home|Users)/[^/\s\"')\]]+"), "~"),
)
ARGS = ("gitleaks", "stdin", "--no-banner", "--log-level", "error", "--redact")
REPORT = ("--report-format", "json", "--report-path", "-", "--exit-code", "0")


class GateUnavailable(Exception):
    """gitleaks can't vouch for the text, so nothing goes through."""


def redact(text: str) -> str:
    for pattern, replacement in PATTERNS:
        text = pattern.sub(replacement, text)
    return text


def scan(text: str, env: Mapping[str, str]) -> list[str]:
    """The ids of the gitleaks rules the text trips, never the secrets themselves: the gate on what enters the wiki,
    where a `gitleaks:allow` in the text allows nothing, as it's the text's, not the user's. A transcript or a note
    can hold one, and a digest's Markers list the lines that carry one."""
    return sorted({rule for rule, _ in findings(text, env, honour_allow=False)})


def findings(text: str, env: Mapping[str, str], *, honour_allow: bool = True) -> list[tuple[str, int]]:
    """Each gitleaks finding in the text: its rule's id and its line, counted from 1; never the secret itself. A
    report with no line gives 0. A line with `gitleaks:allow` on it has none, unless `honour_allow` is false: the
    observer's rules read the user's own lines, where the comment is the user's."""
    home = Path(env["HOME"])
    allow = () if honour_allow else ("--ignore-gitleaks-allow",)
    try:
        done = subprocess.run(
            [*ARGS, *allow, *REPORT],
            input=text,
            cwd=home if home.is_dir() else None,  # not wherever kb was run, which may hold a gitleaks config
            env=dict(env),
            capture_output=True,
            encoding="utf-8",
            errors="replace",
            timeout=60,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as e:
        raise GateUnavailable(f"can't run gitleaks: {e}") from e
    if done.returncode != 0:
        raise GateUnavailable(f"gitleaks exited {done.returncode}")
    try:
        report = json.loads(done.stdout)
        return [(str(finding["RuleID"]), int(finding.get("StartLine") or 0)) for finding in report]
    except (ValueError, TypeError, KeyError, AttributeError) as e:
        raise GateUnavailable("gitleaks gave a report that can't be read") from e
