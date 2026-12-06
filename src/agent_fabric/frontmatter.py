"""A digest's front-matter values (docs/design.md §4.4): `digest` writes them, and ingest finds a digest's project by
the line the writer wrote, so neither needs the other's imports."""

import json


def line(key: str, value: object) -> str:
    """One line of a digest's front matter, as the writer writes it and ingest looks for it."""
    return f"{key}: {flow(value)}"


def flow(value: object) -> str:
    r"""YAML in flow style: JSON for every scalar and list, which YAML reads as it is, with bare keys for a map.

    Only printable ASCII is left as it is. JSON leaves DEL and C1 controls raw, which YAML forbids, and writes a
    character past U+FFFF as two `\u` halves, which YAML reads as two broken characters; YAML's own `\U` is one."""
    if isinstance(value, dict):
        return "{" + ", ".join(f"{key}: {flow(item)}" for key, item in value.items()) + "}"
    value = clean(value) if isinstance(value, str) else value
    return "".join(_escape(char) for char in json.dumps(value, ensure_ascii=False))


def _escape(char: str) -> str:
    code = ord(char)
    if code < 0x7F:
        return char  # JSON has escaped the controls below 0x20 already
    return f"\\u{code:04x}" if code <= 0xFFFF else f"\\U{code:08x}"


def clean(text: str) -> str:
    """Text as UTF-8 can hold it: a lone surrogate, half an emoji an agent cut by UTF-16 length, becomes U+FFFD."""
    return text.encode("utf-8", "surrogatepass").decode("utf-8", "replace")
