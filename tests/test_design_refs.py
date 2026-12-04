"""Seam: the design's section references (docs/design.md). Every `§N` or `§N.M` that the design, AGENTS.md or the
README cites names a section the design has, so adding, moving or citing a section can't leave a reference that
leads nowhere."""

import re
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
DESIGN = ROOT / "docs" / "design.md"
HEADING = re.compile(r"^#{2,3} (\d+(?:\.\d+)?)\.? ", re.MULTILINE)
REFERENCE = re.compile(r"§(\d+(?:\.\d+)?)")


def sections(text: str) -> set[str]:
    return set(HEADING.findall(text))


def dangling(text: str, known: set[str]) -> list[str]:
    return sorted({ref for ref in REFERENCE.findall(text) if ref not in known})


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
