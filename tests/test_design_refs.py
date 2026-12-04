"""Seam: the design's section references (docs/design.md). Every `§N` or `§N.M` that the design, AGENTS.md or the
README cites names a section the design has, so adding, moving or citing a section can't leave a reference that
leads nowhere."""

import re
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
DESIGN = ROOT / "docs" / "design.md"
HEADING = re.compile(r"^#{2,3} (\d+(?:\.\d+)?)\.? ", re.MULTILINE)
EN_DASH = "\N{EN DASH}"
REFERENCE = re.compile(r"§(\d+(?:\.\d+)?)(?:[" + EN_DASH + r"-](\d+(?:\.\d+)?))?")  # with a range's end, as §4.1-4.5
FENCE = re.compile(r"^[ \t]*(```|~~~).*?^[ \t]*\1", re.MULTILINE | re.DOTALL)  # indented in a list item too


def sections(text: str) -> set[str]:
    """The numbered headings outside code blocks, where a line can look like one."""
    return set(HEADING.findall(FENCE.sub("", text)))


def dangling(text: str, known: set[str]) -> list[str]:
    cited = {ref for match in REFERENCE.findall(text) for ref in match if ref}
    return sorted(cited - known)


def test_the_design_has_its_numbered_sections() -> None:
    known = sections(DESIGN.read_text(encoding="utf-8"))
    assert {"4.1", "4.8", "4.10", "4.11", "5", "7", "11"} <= known


@pytest.mark.parametrize("cited_in", ["docs/design.md", "AGENTS.md", "README.md"])
def test_every_section_reference_names_a_section_of_the_design(cited_in: str) -> None:
    known = sections(DESIGN.read_text(encoding="utf-8"))
    assert dangling((ROOT / cited_in).read_text(encoding="utf-8"), known) == []


def test_a_reference_to_a_missing_section_is_found() -> None:
    known = sections("## 4. Components\n\n### 4.1 Capture\n")
    assert dangling("see §4.1 and §4.12, and §4", known) == ["4.12"]


def test_the_end_of_a_range_is_checked() -> None:
    known = sections("## 4. Components\n\n### 4.1 Capture\n")
    assert dangling(f"§4.1{EN_DASH}4.5 and §4.1-4.6", known) == ["4.5", "4.6"]


def test_a_heading_inside_a_code_block_is_no_section() -> None:
    known = sections("## 4. Components\n\n```markdown\n## 12 Not a section\n```\n- x\n  ~~~\n## 13 Nor this\n  ~~~\n")
    assert dangling("§4, §12 and §13", known) == ["12", "13"]
